package engine

import (
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// idsHeld is the meter every signed channel's guard on this node is bound to:
// the `crewlet.signedask.ids_held` gauge by channel, one tally a channel's
// guards all move ([metrics.Recorder.Tally]), so a channel with several
// guards (one per relayed exchange) reads their sum, and a take moves it by
// an atomic add, never the recorder's lock. Bound here rather than in
// signedask, which internal/sandbox links and which may link nothing under
// internal/statelog. A nil recorder counts nothing.
func idsHeld(rec *metrics.Recorder) signedask.Meter {
	return func(channel string) func(by int64) {
		return rec.Tally(metrics.SignedaskIDsHeld, metrics.Attrs{"channel": channel}).Shift
	}
}
