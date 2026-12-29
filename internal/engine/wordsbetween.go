package engine

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// wordsBetween is whose words from outside the company the runs of the agent handle had that may have written
// something in a vendor's app between from and to ([notify.Options.WordsBetween]): those whose record is still
// there, and those that had such words and are over. kept is false where none of then is known, since nothing is
// kept of a run without such words once its record goes.
//
// THE ONE THAT WROTE IS NOT TOLD FROM THE OTHERS THE AGENT HAD THEN, so any with such words says them: an
// agent that serves an outsider and a colleague at once is taken at its word for neither. Where two have
// different outsiders', where none of then is known and where the runs can't be read, it can't be told
// ([types.WordsUntold]), but in a company without email, which nobody outside writes to.
//
// FROM NO INSTANT, ONLY A RECORD THAT IS THERE SAYS ANYTHING: what an agent did at any time until now would be
// answered for by every run it ever had that is over. OF NOBODY, for the handle "", NO RUN SAYS ANYTHING, and none
// of a time before those that are over are kept ([coord.LedgerRetention]): one that had such words may be forgotten.
func (e *Engine) wordsBetween(ctx context.Context, handle string, from, to time.Time) (of string, kept bool) {
	untold := ""
	if c := e.Company(); c != nil && c.Config != nil && c.Config.EmailOn() {
		untold = types.WordsUntold
	}
	rt := e.sandbox.Load()
	if handle == "" || rt == nil || rt.pending == nil ||
		!from.IsZero() && to.Before(e.now().Add(-coord.LedgerRetention)) {
		return untold, true
	}
	runs, err := rt.pending.ListActiveForSeat(ctx, handle)
	var over coord.RunsOver
	if err == nil && !from.IsZero() {
		// AFTER ITS RUNS, or one that ends in between is in neither ([sandbox.PendingStore.RunsOver]).
		over, err = rt.pending.RunsOver(ctx, handle)
	}
	if err != nil {
		log.WarnContext(ctx, "vendor_notice_writer_unread", "agent", handle, "error", err.Error(),
			"detail", "an agent wrote in another app and its runs could not be read, so what it wrote starts work "+
				"that begins no email to somebody who has not written")
		return untold, true
	}
	say := func(words string, came bool) {
		kept = true
		switch {
		case came && of == "":
			of = words
		case came && of != words:
			of = types.WordsUntold
		}
	}
	for _, run := range runs {
		if actedBetween(run.CreatedAt, sandbox.Stopped(run), from, to) {
			say(sandbox.CarrierOf(run).OutsidersWords())
		}
	}
	for _, run := range over.Runs {
		if actedBetween(run.Began, run.Ended, from, to) {
			say(run.WordsOf, true)
		}
	}
	if !over.Dropped.IsZero() && !over.Dropped.Before(from) {
		say(types.WordsUntold, true) // one of those there was no more room for
	}
	if !kept {
		return untold, false
	}
	return of, true
}

// actedBetween reports whether a run that began at began and stopped at stopped, zero while it may act, may have
// done something between from and to: it had begun by then, and had not stopped before ([sandbox.Stopped]).
//
// BEGUN BY NO MARGIN: a run's record is made before its box is, seconds before the run can write anything, which
// is more than clocks set by NTP differ by. With a margin, a run that began after another had written would
// answer for that one.
func actedBetween(began, stopped, from, to time.Time) bool {
	return !began.After(to) && (stopped.IsZero() || !stopped.Before(from))
}
