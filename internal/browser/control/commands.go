package control

import (
	"encoding/json"
	"slices"
	"strconv"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
)

// commandQueue is a job's commands for its box (the package doc's "The
// commands"): numbered from 1, each waiting until a poll's after passes it, at
// most coord.MaxBrowserControlEnds of them ended and as many told, the newest
// of each kept and none refused, and a person's batches, which the job bounds
// (batch.go). Its job's mu guards it.
type commandQueue struct {
	// seq is the newest number a command took, 0 before the first.
	seq     int64
	waiting []browser.Command
}

// ended queues the engine's words for how epoch ended, dropping the oldest
// ended waiting past coord.MaxBrowserControlEnds: the box keeps no more
// untold either.
func (q *commandQueue) ended(epoch int64, words string) {
	q.bounded(browser.Command{Kind: browser.CommandEnded, Epoch: epoch, Words: words})
}

// told queues that a wait told the model how epoch ended ([Job.Wait]),
// dropping the oldest told waiting past coord.MaxBrowserControlEnds: the box
// keeps no more untold ends for one to drop.
func (q *commandQueue) told(epoch int64) {
	q.bounded(browser.Command{Kind: browser.CommandTold, Epoch: epoch})
}

// bounded queues c, dropping the oldest command of its kind waiting past
// coord.MaxBrowserControlEnds.
func (q *commandQueue) bounded(c browser.Command) {
	q.push(c)
	same := func(w browser.Command) bool { return w.Kind == c.Kind }
	kept := 0
	for _, w := range q.waiting {
		if same(w) {
			kept++
		}
	}
	if kept > coord.MaxBrowserControlEnds {
		at := slices.IndexFunc(q.waiting, same)
		q.waiting = slices.Delete(q.waiting, at, at+1)
	}
}

// batch queues b's command for its box under epoch, answering the number it
// took; the job bounds a person's batches, not the queue.
func (q *commandQueue) batch(epoch int64, b browser.Batch) int64 {
	return q.push(b.Command(epoch))
}

// push numbers c next and queues it, answering its number.
func (q *commandQueue) push(c browser.Command) int64 {
	q.seq++
	c.Seq = q.seq
	q.waiting = append(q.waiting, c)
	return q.seq
}

// waits reports whether the command numbered seq still waits for a poll's
// after to pass it.
func (q *commandQueue) waits(seq int64) bool {
	return slices.ContainsFunc(q.waiting, func(c browser.Command) bool { return c.Seq == seq })
}

// withdraw drops the command numbered seq where it still waits, as ended
// drops one: the relay skips a number it never sees.
func (q *commandQueue) withdraw(seq int64) {
	q.waiting = slices.DeleteFunc(q.waiting, func(c browser.Command) bool { return c.Seq == seq })
}

// pass drops every command up to after, which the relay took.
func (q *commandQueue) pass(after int64) {
	q.waiting = slices.DeleteFunc(q.waiting, func(c browser.Command) bool { return c.Seq <= after })
}

// fit is what an answer carries of the queue beside hold: every waiting
// command in order that fits room, the first always, and the cursor that
// passes them, the last one's seq or, with none waiting, the newest
// numbered. room is the bytes the answer's bound leaves beside its hub's own
// fields, the hold null, the cursor 0 and the commands none, so what the hold
// and the cursor add past those counts against it too. The commands are a
// list of their own, never the queue's, and never nil.
func (q *commandQueue) fit(room int, hold *browser.Hold) (int64, []browser.Command) {
	used := 0
	if hold != nil {
		used = encodedLen(hold) - len("null")
	}
	carried := make([]browser.Command, 0, len(q.waiting))
	for _, c := range q.waiting {
		next := used + encodedLen(c)
		if len(carried) > 0 {
			next += len(",")
		}
		cursor := len(strconv.FormatInt(c.Seq, 10)) - len("0")
		if len(carried) > 0 && next+cursor > room {
			break
		}
		used = next
		carried = append(carried, c)
	}
	if len(carried) == 0 {
		return q.seq, carried
	}
	return carried[len(carried)-1].Seq, carried
}

// encodedLen is how many bytes v takes in a poll's answer, as encoding/json
// writes it there; a value it cannot write takes none, which no hold or
// command, of strings and numbers alone, is.
func encodedLen(v any) int {
	raw, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return len(raw)
}
