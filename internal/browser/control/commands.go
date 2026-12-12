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
// most coord.MaxBrowserControlEnds of them ended, the newest kept and none
// refused. Its job's mu guards it.
type commandQueue struct {
	// seq is the newest number a command took, 0 before the first.
	seq     int64
	waiting []browser.Command
}

// ended queues the engine's words for how epoch ended, dropping the oldest
// ended waiting past coord.MaxBrowserControlEnds: the box keeps no more
// untold either.
func (q *commandQueue) ended(epoch int64, words string) {
	q.seq++
	q.waiting = append(q.waiting, browser.Command{Seq: q.seq, Kind: browser.CommandEnded, Epoch: epoch, Words: words})
	ended := 0
	for _, c := range q.waiting {
		if c.Kind == browser.CommandEnded {
			ended++
		}
	}
	if ended > coord.MaxBrowserControlEnds {
		at := slices.IndexFunc(q.waiting, func(c browser.Command) bool { return c.Kind == browser.CommandEnded })
		q.waiting = slices.Delete(q.waiting, at, at+1)
	}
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
