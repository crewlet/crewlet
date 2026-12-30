package harnesscheck

import (
	"cmp"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// firstStep is what the first command of [fullBrief]'s session prints: a request
// that holds it goes on in the session whole.
const firstStep = "full-step-40"

// compactedNote has the harness compact its session right after a note came, and
// holds what the engine reads of that note to what the next request held: a note
// the compaction kept whole is not told again, and one it dropped never passes
// for read. The session says which in a form of the harness's own, so a release
// that writes it another way is seen here.
//
// Mutation: have the engine take no message a compaction kept for read, and it
// goes red.
func (f *fact) compactedNote(t *testing.T, point sandbox.BoxPoint) {
	c := f.check
	if point.Mark != "" || point.Never {
		f.declined("no session can be brought to a point its box does not say: %s", point.Why)
		return
	}
	c.model.sizeNext(point.Tokens, false)
	box := c.box(t)
	run := c.run(t, box, "note-compacted", sandbox.RunRequest{Brief: fullBrief}, beside{told: fullSteps})
	take, _ := run.bridge.inbox.handed()
	if run.err != nil || !run.Success || take == nil {
		f.broke("no session could be compacted after a note: success %t, the note handed %t, %v %.600s", run.Success,
			take != nil, run.err, run.Error)
		return
	}
	receipts := c.runner.ReadMainThread(t.Context(), box, sandbox.MainThreadAsk{Session: run.SessionID,
		Release: run.HarnessVersion, Takes: []sandbox.AskedTake{*take}, Ended: true, Clock: checkClock}).Receipts
	last := len(run.asked) - 1
	for last > 0 && len(run.asked[last].Request.Tools) == 0 {
		last--
	}
	next := run.asked[last].Request
	kept, read := next.Holds(noteWord), slices.Contains(slices.Concat(receipts.Held, receipts.Restarted), take.Take)
	switch why := cmp.Or(receipts.Why, "it reads as never handed over"); {
	case next.Brought(firstStep):
		f.broke("a session at the %d tokens its box compacts at went on whole, so nothing was held of a note", point.Tokens)
	case read && !kept:
		f.broke("the compaction dropped the note, and the run's session reads as if the model had it")
	case kept && !read:
		f.broke("the compaction kept the note and the model answered it, and the run's session does not show it: %s", why)
	case !kept:
		f.declined("its compaction keeps no note that came right before it, so it is told again")
	}
}
