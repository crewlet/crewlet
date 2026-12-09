package engine

import (
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// idsHeld is the meter every signed channel's guard on this node reports to:
// the `crewlet.signedask.ids_held` gauge by channel, moved by each guard's own
// change ([metrics.Recorder.Tally]), so a channel with several guards (one per
// relayed exchange) reads their sum. Bound here rather than in signedask,
// which internal/sandbox links and which may link nothing under
// internal/statelog. A nil recorder counts nothing.
func idsHeld(rec *metrics.Recorder) signedask.Meter {
	return func(channel string, by int) {
		rec.Tally(metrics.SignedaskIDsHeld, metrics.Attrs{"channel": channel}).Shift(int64(by))
	}
}
