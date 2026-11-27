package screen

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/signedask"
)

// FrameChannel is the one-way channel a seat's holder broadcasts its job's
// screen on (internal/signedask), in a key domain of its own: sealed, so a
// forged message cannot show a person a page the box never showed, and not
// encrypted (the package doc's "What leaves the holder").
const FrameChannel = "browser.frame"

// ClockAllowance is how far apart the browser's channels let two nodes' clocks
// stand (internal/signedask's ClockAllowance): the most any two machines stand
// apart while no node raises `clock_skew` ([objstore.AssumedClockSkew],
// twice). A live message is believed until its `until` plus this, two hours
// and thirty seconds at most, and what keeps a copy of one harmless that long
// is that a follower takes only the hub its newest answer named, and only
// what is newer than it took.
const ClockAllowance = 2 * objstore.AssumedClockSkew

// Wires are a node's halves of the browser's channels, built once from the
// fleet keyring ([NewWires]) and shared by everything on the node that sends
// or hears a seat's browser. Immutable and safe for concurrent use.
type Wires struct {
	frames *signedask.OneWay[liveMessage]
}

// NewWires builds a node's halves of the browser's channels from the fleet
// keyring, refusing one signedask refuses: no active key, or none at all.
func NewWires(ring recordseal.Keyring) (*Wires, error) {
	frames, err := signedask.NewOneWay[liveMessage](FrameChannel, ring, signedask.ClockAllowance(ClockAllowance))
	if err != nil {
		return nil, fmt.Errorf("screen: the seal of a seat's browser screen: %w", err)
	}
	return &Wires{frames: frames}, nil
}

// FrameDomain is the key domain the screen is sealed under, for the gate that
// holds every channel's domains apart from every other's.
func (w *Wires) FrameDomain() string { return w.frames.Domain() }
