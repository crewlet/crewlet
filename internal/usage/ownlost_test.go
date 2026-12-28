package usage_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/usage"
)

// awayDuringARestore is node-a stopped with two older days moved into a tail its peer
// never applied, and answers those days, the log as the peer reads it, and the last
// record before the tail. No generation rises: a peer whose rows started anew and which
// re-anchored since stands where node-a last saw it, 1, 0 and 1 again.
func awayDuringARestore(t *testing.T) (l *fleetLog, seen *seenGenerations, c *clock, days [2]time.Time, before uint64) {
	t.Helper()
	noon := time.Date(2026, 9, 23, 12, 0, 0, 0, santiago)
	days = [2]time.Time{daysBack(noon, 5, 10), daysBack(noon, 3, 10)}
	l = &fleetLog{t: t, own: openStore(t), peer: openStore(t), peerFollow: true, held: map[string]bool{}}
	// NAMED, as the engine names every file it opens: a pass still owed is recorded as
	// answered for no copy.
	nameTheCopy(t, l.own, "first")
	ev := &events{t: t, db: l.own}
	ev.phase(days[0], "seat-1", "t1", "execute", "", 7, 1)
	ev.phase(days[1], "seat-1", "t2", "execute", "", 7, 1)
	seen = &seenGenerations{}
	seen.set(usage.Generations{"node-a": 0, "node-b": 1})
	c = &clock{t: noon}
	p := fleetPublisher(t, l.own, l, c, seen)
	if err := p.Flush(t.Context()); err != nil {
		t.Fatalf("the first flush: %v", err)
	}
	before = l.seq

	l.follow(false)
	for i, day := range days {
		keep(t.Context(), t, l.own, "late-"+day.Format(time.DateOnly),
			custodyPhase(t, "late-"+day.Format(time.DateOnly), day.Add(time.Hour), santiago, "seat-1", 70))
		c.set(noon.Add(time.Duration(i+1) * time.Minute))
		if err := p.Flush(t.Context()); err != nil {
			t.Fatalf("the flush into the tail: %v", err)
		}
	}
	if l.seq < before+2 {
		t.Fatalf("the premise: the tail holds %d records, want both days", l.seq-before)
	}
	l.follow(true)
	l.reset()
	c.set(noon.Add(10 * time.Minute))
	return l, seen, c, days, before
}

// A NODE THAT WAS AWAY WHILE ITS LOG WAS RESTORED PUBLISHES EVERY DAY AGAIN, though no
// generation rose, and still owes them all where it is killed after the first: by then
// its newest record is on the log again, and only what it wrote down first says so.
//
// Mutations: no look at the start, and neither day arrives; the finding kept in memory
// alone, and the second day is lost with the process.
func TestANodeAwayDuringARestorePublishesEveryDayAgainThroughACrash(t *testing.T) {
	t.Parallel()
	l, seen, c, days, before := awayDuringARestore(t)
	l.restore(before)

	killed := errors.New("killed")
	func() {
		defer func() {
			if got := recover(); got != nil && got != any(killed) {
				panic(got)
			}
		}()
		l.onSend = func() { l.onSend = func() { panic(killed) } }
		_ = fleetPublisher(t, l.own, l, c, seen).Flush(t.Context())
		t.Error("the node was not killed, so nothing is staged")
	}()
	held := 0
	for _, day := range days {
		if spendOn(t, l.peer, day)["seat-1"] == 77 {
			held++
		}
	}
	if held != 1 {
		t.Fatalf("the premise: killed after its first record, %d of the days are on the peer, want 1", held)
	}

	l.onSend = nil
	if err := fleetPublisher(t, l.own, l, c, seen).Flush(t.Context()); err != nil {
		t.Fatalf("the next start's flush: %v", err)
	}
	for _, day := range days {
		if got := spendOn(t, l.peer, day); got["seat-1"] != 77 {
			t.Errorf("the peer holds %v on %s, want node-a's 77", got, day.Format(time.DateOnly))
		}
	}
	// AND ONCE: settled, a start finds its newest record and owes nothing.
	l.reset()
	if err := fleetPublisher(t, l.own, l, c, seen).Flush(t.Context()); err != nil {
		t.Fatalf("the flush after the pass: %v", err)
	}
	if n := l.sentOn(days[0].Format(time.DateOnly)); n != 0 {
		t.Errorf("a start after the pass sent %d record(s) five days back", n)
	}
}

// ONLY A RECORD THE LOG LOST OWES A PASS, never an ordinary restart: this node's newest
// record is there, or trimmed from the front, or lost.
//
// Mutations: any record at the sequence counts as this node's, or any of its day's
// whoever wrote it; one trimmed counts as lost, and every node long away publishes its
// whole history; the current life's record is asked about alone.
func TestOnlyALostRecordOwesEveryDayAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(l *fleetLog)
		owes   bool
	}{
		"it is there":           {change: func(*fleetLog) {}},
		"it was trimmed":        {change: func(l *fleetLog) { delete(l.at, l.seq); l.seq++; l.first = l.seq }},
		"nothing is there":      {change: func(l *fleetLog) { delete(l.at, l.seq); l.seq += 10 }, owes: true},
		"the log ends below it": {change: func(l *fleetLog) { delete(l.at, l.seq); l.seq-- }, owes: true},
		"another node's is there": {change: func(l *fleetLog) {
			l.at[l.seq] = heldRecord{subject: usage.Domain{}.Stream().SubjectPrefix + ".seat.node-ab.2026-09-23.seat-1"}
		}, owes: true},
		// THE FILE BEGAN A LIFE MEANWHILE, which has published nothing: the days are an earlier one's.
		"nothing is there, and a life began": {change: func(l *fleetLog) {
			delete(l.at, l.seq)
			l.seq += 10
			if err := l.own.TakeUsageStart(l.t.Context(), "node-b", time.Time{}); err != nil {
				l.t.Fatal(err)
			}
		}, owes: true},
		// A DAY OF THIS NODE'S A PEER PUT BACK, at the sequence its own was lost from.
		"its day is there, written by another node": {change: func(l *fleetLog) {
			held := l.at[l.seq]
			held.body = bytes.Replace(held.body, []byte(`"writer":"node-a"`), []byte(`"writer":"node-b"`), 1)
			l.at[l.seq] = held
		}, owes: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l, seen, c, days, _ := awayDuringARestore(t)
			tc.change(l)
			if err := fleetPublisher(t, l.own, l, c, seen).Flush(t.Context()); err != nil {
				t.Fatalf("the start's flush: %v", err)
			}
			if n := l.sentOn(days[0].Format(time.DateOnly)); (n > 0) != tc.owes {
				t.Errorf("a start sent %d record(s) five days back, want any: %v", n, tc.owes)
			}
		})
	}
}

// NOTHING IS PUBLISHED BEFORE THE LOOK WAS MADE: a day sent on a tick that could not
// read the log would be this node's newest record, and the next look would find it.
//
// Mutation: publish on a tick whose look failed.
func TestNothingIsPublishedBeforeTheLogWasLookedAt(t *testing.T) {
	t.Parallel()
	l, seen, c, days, before := awayDuringARestore(t)
	l.restore(before)
	ev := &events{t: t, db: l.own}
	ev.phase(c.now().Add(-time.Minute), "seat-1", "t9", "execute", "", 1, 1)
	unread := errors.New("the broker does not answer")
	records := &unreadRecords{fleetLog: l, err: unread}
	p := fleetPublisherReading(t, l.own, l, records, c, seen)
	if err := p.Flush(t.Context()); !errors.Is(err, unread) {
		t.Fatalf("a flush over an unread log: %v, want it said", err)
	}
	if len(l.sent) != 0 {
		t.Fatalf("a flush that could not look at the log sent %v", l.sent)
	}
	records.err = nil
	if err := p.Flush(t.Context()); err != nil {
		t.Fatalf("the next flush: %v", err)
	}
	if got := spendOn(t, l.peer, days[0]); got["seat-1"] != 77 {
		t.Errorf("once the log is read the peer holds %v five days back, want 77", got)
	}
}

// unreadRecords is a log whose records cannot be read while err is set.
type unreadRecords struct {
	*fleetLog
	err error
}

func (r *unreadRecords) At(ctx context.Context, seq uint64) (string, []byte, time.Time, bool, error) {
	if r.err != nil {
		return "", nil, time.Time{}, false, r.err
	}
	return r.fleetLog.At(ctx, seq)
}
