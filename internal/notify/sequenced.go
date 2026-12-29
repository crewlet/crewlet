package notify

import (
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// Sequenced is the instant the app that sent a delivery gives what it
// announces, read off its payload (the time a module's file names), and Late, the
// longest that app may deliver one late: its retry window, or how far back it
// sends one again that it is asked for ([moduleLate]).
//
// THE APP'S CLOCK, because it is ONE clock for a whole conversation: replies
// to one thread that reach two of this fleet's nodes are stamped at receipt by
// two nodes' readings of fleet time, which differ by up to both measures'
// error, while the app ordered them itself (ADR-0203, "An event's instant").
type Sequenced struct {
	At   time.Time
	Late time.Duration
}

// Received is the instant a delivery received at receipt wakes under: the
// app's, held to [receipt − Late, receipt], so a clock ahead of the fleet's or
// a body naming a far instant cannot place a wake after it arrived or before
// the app could have sent it. A zero At, or a delivery with no receipt, is the
// receipt itself. Read at receipt, so every copy of one delivery (a replay, a
// peer's handling) wakes under the one instant.
func (s Sequenced) Received(receipt time.Time) time.Time {
	if s.At.IsZero() || receipt.IsZero() {
		return receipt
	}
	at := s.At.UTC()
	if earliest := receipt.Add(-s.Late); at.Before(earliest) {
		return earliest.UTC()
	}
	if at.After(receipt) {
		return receipt.UTC()
	}
	return at
}

// writtenWithin is how long before the instant that an app gives what it tells of an agent may have written that:
// TWO MINUTES. The instant may be the one the app made the delivery at, seconds after the writing, and its clock ahead
// of the fleet's. Longer would take in runs that had stopped before.
const writtenWithin = 2 * time.Minute

// Written is between when what a delivery received at receipt tells of may have been written, for whoever asks what the
// agent that wrote it was at work with then ([Options.WordsBetween]): up to the app's instant, which is NOT HELD TO
// Late as [Sequenced.Received] holds it, since a wake's place among others can be moved and a run's time can't.
//
// AN ARRIVAL IS NO TIME OF WRITING: where the app gives no instant, one that failed may have come again days after it,
// so it is any time from as far back as this app may deliver late. No further than the runs are kept that would say it.
func (s Sequenced) Written(receipt time.Time) (from, to time.Time) {
	within, to := writtenWithin, receipt
	switch {
	case s.At.IsZero():
		within = max(within, min(s.Late, coord.LedgerRetention))
	case s.At.Before(receipt):
		to = s.At
	}
	return to.Add(-within).UTC(), to.UTC()
}

// Sequence stamps every copy a delivery routed with the app's instant: one
// event, one instant, whomever each copy wakes.
func Sequence(out []Routed, s Sequenced) []Routed {
	for i := range out {
		out[i].Sequenced = s
	}
	return out
}
