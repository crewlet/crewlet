package engine

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// wordsBetween is whose words from outside the company the runs of the agent handle had that may have written
// something in a vendor's app between from and to ([notify.Options.WordsBetween]), read off those that are still
// kept: a run is until its session is, some time past its end. kept is false where none is.
//
// THE ONE THAT WROTE IS NOT TOLD FROM THE OTHERS THE AGENT HAD THEN, so any with such words says them: an
// agent that serves an outsider and a colleague at once is taken at its word for neither. Where two have
// different outsiders', where none of then is kept and where the runs can't be read, it can't be told
// ([types.WordsUntold]), but in a company without email, which nobody outside writes to.
func (e *Engine) wordsBetween(ctx context.Context, handle string, from, to time.Time) (of string, kept bool) {
	untold := ""
	if c := e.Company(); c != nil && c.Config != nil && c.Config.EmailOn() {
		untold = types.WordsUntold
	}
	rt := e.sandbox.Load()
	if rt == nil || rt.pending == nil {
		return untold, true
	}
	runs, err := rt.pending.ListActiveForSeat(ctx, handle)
	if err != nil {
		log.WarnContext(ctx, "vendor_notice_writer_unread", "agent", handle, "error", err.Error(),
			"detail", "an agent wrote in another app and its runs could not be read, so what it wrote starts work "+
				"that begins no email to somebody who has not written")
		return untold, true
	}
	for _, run := range runs {
		if !actedBetween(run, from, to) {
			continue
		}
		kept = true
		switch words, came := sandbox.CarrierOf(run).OutsidersWords(); {
		case came && of == "":
			of = words
		case came && of != words:
			of = types.WordsUntold
		}
	}
	if !kept {
		return untold, false
	}
	return of, true
}

// actedBetween reports whether run may have done something between from and to: it had begun by then, and had
// not stopped before ([sandbox.Stopped]).
//
// BEGUN BY NO MARGIN: a run's record is made before its box is, seconds before the run can write anything, which
// is more than clocks set by NTP differ by. With a margin, a run that began after another had written would
// answer for that one.
func actedBetween(run sandbox.PendingRun, from, to time.Time) bool {
	stopped := sandbox.Stopped(run)
	return !run.CreatedAt.After(to) && (stopped.IsZero() || !stopped.Before(from))
}
