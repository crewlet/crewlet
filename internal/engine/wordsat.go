package engine

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// wroteWithin is how far apart the instant a vendor gives a message and the run that wrote it may read:
// TWO MINUTES. The vendor's clock and this fleet's are each set by NTP to well under a second, so what it
// covers is a payload that names no instant, whose delivery is dated as it arrives: seconds, where the
// vendor's edge is slow. Longer would take what an agent wrote for a colleague for the words of the
// outsider it served next.
const wroteWithin = 2 * time.Minute

// wordsAt is whose words from outside the company the runs of the agent handle had when it wrote in a vendor's
// app at the instant at ([notify.Options.WordsAt]), read off the runs that are still kept: one is until its
// session is, some time past its end.
//
// THE ONE THAT WROTE IS NOT TOLD FROM THE OTHERS THE AGENT HAD THEN, so any with such words says them: an
// agent that serves an outsider and a colleague at once is taken at its word for neither. Where two have
// different outsiders', and where none was at work then that is still kept, it can't be told
// ([types.WordsUntold]), but in a company without email, which nobody outside writes to.
func (e *Engine) wordsAt(ctx context.Context, handle string, at time.Time) string {
	rt := e.sandbox.Load()
	if rt == nil || rt.pending == nil {
		return e.untold()
	}
	runs, err := rt.pending.ListActiveForSeat(ctx, handle)
	if err != nil {
		log.WarnContext(ctx, "vendor_notice_writer_unread", "agent", handle, "error", err.Error(),
			"detail", "an agent wrote in another app and its runs could not be read, so what it wrote starts work "+
				"that begins no email to somebody who has not written")
		return e.untold()
	}
	return wordsOfRuns(runs, at, e.untold())
}

// wordsOfRuns is whose words the runs of one agent had at the instant at, and none where no run is one of
// that time.
func wordsOfRuns(runs []sandbox.PendingRun, at time.Time, none string) string {
	words, wrote := "", false
	for _, run := range runs {
		if run.CreatedAt.After(at.Add(wroteWithin)) {
			continue
		}
		wrote = true
		switch of, came := sandbox.CarrierOf(run).OutsidersWords(); {
		case !came:
		case words != "" && words != of:
			return types.WordsUntold
		default:
			words = of
		}
	}
	if !wrote {
		return none
	}
	return words
}

// untold is what a question of whose words an agent's work had is answered where nothing says: that it can't be
// told, and none in a company without email.
func (e *Engine) untold() string {
	if c := e.Company(); c != nil && c.Config != nil && c.Config.EmailOn() {
		return types.WordsUntold
	}
	return ""
}
