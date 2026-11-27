package screen

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/signedask"
)

// The browser's channels (internal/signedask), each the stem of key domains of
// its own.
const (
	// ViewChannel is the instruction channel a viewer's node asks a seat's
	// holder on, a watch or a read: the holder carries a watch out, having
	// the box's browser show its screen to the fleet and listing who watches
	// (the package doc's "A watch is asked of the seat's holder").
	ViewChannel = "browser.view"
	// FrameChannel is the one-way channel a seat's holder broadcasts its
	// job's screen on: sealed, so a forged message cannot show a person a
	// page the box never showed, and not encrypted (the package doc's "What
	// leaves the holder").
	FrameChannel = "browser.frame"
)

// ClockAllowance is how far apart the browser's channels let two nodes' clocks
// stand (internal/signedask's ClockAllowance): the most any two machines stand
// apart while no node raises `clock_skew` ([objstore.AssumedClockSkew],
// twice). A live message is believed until its `until` plus this, two hours
// and thirty seconds at most, and what keeps a copy of one harmless that long
// is that a follower takes only the hub its newest answer named, and only
// what is newer than it took. A seat's holder keeps the id of each watch,
// unwatch or read it admits until the request's deadline plus this
// (signedask's guard), about a hundred bytes an id, so a viewer node's pace
// bounds what it holds: its followers ask a launch's holder at most once a
// second ([renewFloor]), 7,200 ids, and its reads at most once each ten
// seconds ([readReuse]), 720 more, about 0.8 MB in all.
const ClockAllowance = 2 * objstore.AssumedClockSkew

// Wires are a node's halves of the browser's channels, built once from the
// fleet keyring ([NewWires]) and shared by everything on the node that sends
// or hears a seat's browser. Immutable and safe for concurrent use.
type Wires struct {
	views  *signedask.Channel[viewRequest, viewReply]
	frames *signedask.OneWay[liveMessage]
}

// NewWires builds a node's halves of the browser's channels from the fleet
// keyring, refusing one signedask refuses: no active key, or none at all.
func NewWires(ring recordseal.Keyring) (*Wires, error) {
	views, err := signedask.New[viewRequest, viewReply](ViewChannel, ring, signedask.ClockAllowance(ClockAllowance))
	if err != nil {
		return nil, fmt.Errorf("screen: the signature of a watch of a seat's browser: %w", err)
	}
	frames, err := signedask.NewOneWay[liveMessage](FrameChannel, ring, signedask.ClockAllowance(ClockAllowance))
	if err != nil {
		return nil, fmt.Errorf("screen: the seal of a seat's browser screen: %w", err)
	}
	return &Wires{views: views, frames: frames}, nil
}

// ViewDomains is the two key domains a watch and its reply are signed under,
// for the gate that holds every channel's domains apart from every other's.
func (w *Wires) ViewDomains() (request, reply string) { return w.views.Domains() }

// FrameDomain is the key domain the screen is sealed under, for the gate that
// holds every channel's domains apart from every other's.
func (w *Wires) FrameDomain() string { return w.frames.Domain() }
