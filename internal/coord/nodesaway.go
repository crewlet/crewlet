package coord

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// THE NODES AWAY: every node that takes no work now, with why, who asked and how
// far it has got. ONE RECORD for the whole fleet, every write at the version it
// was read at, so finding nobody else away and going are one step: of two nodes
// told to restart at once, one goes. A node's own process writes its entry and no
// other's, for as long as it answers for the node, and an entry nobody renews
// lapses, so a node that died or was taken away holds nobody up (ADR-3395).

// NodesAway is the record.
type NodesAway struct {
	// Nodes is an entry for each node, in the order they went.
	Nodes []NodeAway `json:"nodes,omitempty"`

	// Version is the store's version of the record as it was read. Not on
	// the wire.
	Version uint64 `json:"-"`
}

// NodeAway is one node's entry.
type NodeAway struct {
	// Node is the node's id, and Boot the process that answers for it: the one
	// that goes, then the one that came back.
	Node string `json:"node"`
	Boot string `json:"boot"`

	Reason AwayReason `json:"reason"`
	State  AwayState  `json:"state"`

	// Mode is what a restart's next start runs as (statelog.MaintenanceMode),
	// empty for one that goes on as its command line says.
	Mode string `json:"mode,omitempty"`

	// By, ByKind and OperatorID are who asked, as [SeatPause.By]'s are, and
	// empty where nobody did: the node was stopped by what runs it.
	By         string        `json:"by,omitempty"`
	ByKind     iam.ActorKind `json:"by_kind,omitempty"`
	OperatorID string        `json:"operator_id,omitempty"`

	// Since is when the node was told.
	//
	//fleettime:local it says when to a person, and nothing is judged by it
	Since time.Time `json:"since"`

	// InFlight is how much of its work a draining node waits for: its turns and
	// the deliveries it is handling.
	InFlight int `json:"in_flight"`

	// Waits says, in a sentence, what a drained node waits for before it goes.
	Waits string `json:"waits,omitempty"`

	// Until is when the entry lapses unless its node writes it again.
	Until fleettime.Deadline `json:"until"`
}

// AwayReason is why a node takes no work.
type AwayReason string

// The reasons.
const (
	// AwayRestart is a node that was told to go down and be started again.
	AwayRestart AwayReason = "restart"
	// AwayDrain is a node that was told to take no work and go on serving.
	AwayDrain AwayReason = "drain"
	// AwayStop is a node that was stopped by what runs it, and owes no return.
	AwayStop AwayReason = "stop"
)

// AwayReasons is the closed set.
var AwayReasons = []AwayReason{AwayRestart, AwayDrain, AwayStop}

// Valid reports whether r is one of [AwayReasons].
func (r AwayReason) Valid() bool { return slices.Contains(AwayReasons, r) }

// AwayState is how far a node has got.
type AwayState string

// The states, in the order a restart passes them.
const (
	// AwayDraining is a node whose running work finishes.
	AwayDraining AwayState = "draining"
	// AwayDrained is a node that runs nothing and holds no seat, and serves.
	AwayDrained AwayState = "drained"
	// AwayWaiting is a drained node that goes once the fleet's broker can spare
	// it ([NodeAway.Waits]).
	AwayWaiting AwayState = "waiting"
	// AwayGone is a node whose process has ended, and is started again.
	AwayGone AwayState = "gone"
	// AwayStarting is a node whose next process has begun and hasn't started.
	AwayStarting AwayState = "starting"
)

// AwayStates is the closed set.
var AwayStates = []AwayState{AwayDraining, AwayDrained, AwayWaiting, AwayGone, AwayStarting}

// Valid reports whether s is one of [AwayStates].
func (s AwayState) Valid() bool { return slices.Contains(AwayStates, s) }

const (
	// MaxNodesAway is the most entries the record holds: as many as one capacity
	// window has participants, and at their widest the record is a small value
	// ([SmallValueBytes]).
	MaxNodesAway = MaxMaintenanceParticipants

	// MaxAwayWaitsBytes is the most [NodeAway.Waits] takes as stored.
	MaxAwayWaitsBytes = 256

	// maxAwayModeBytes is past the longest start mode's name.
	maxAwayModeBytes = 16

	// OverdueKept is how long a restart that never came back stays on the record
	// once it has lapsed. It holds nobody up; it says to whoever looks for the node
	// what became of it, for the day somebody may be asleep.
	OverdueKept = 24 * time.Hour
)

// ErrInvalidNodesAway refuses an entry [NodeAway.Validate] refuses.
var ErrInvalidNodesAway = errors.New("coord: a node's entry among the nodes away was refused")

// ErrNodesAwayFull is an entry the record has no room for: [MaxNodesAway] other
// nodes are away.
var ErrNodesAwayFull = fmt.Errorf("coord: %d other nodes are away already, the most the record holds",
	MaxNodesAway)

// Validate refuses an entry that is not the shape this file promises.
func (n NodeAway) Validate() error {
	switch {
	case n.Node == "" || !plainWithin(n.Node, MaxNodeIDBytes):
		return fmt.Errorf("%w: it must name its node, in at most %d plain bytes", ErrInvalidNodesAway, MaxNodeIDBytes)
	case n.Boot == "" || !plainWithin(n.Boot, MaxIncarnationBytes):
		return fmt.Errorf("%w: it must name the process that answers for %s, in at most %d plain bytes",
			ErrInvalidNodesAway, n.Node, MaxIncarnationBytes)
	case !n.Reason.Valid():
		return fmt.Errorf("%w: %q is no reason", ErrInvalidNodesAway, n.Reason)
	case !n.State.Valid():
		return fmt.Errorf("%w: %q is no state", ErrInvalidNodesAway, n.State)
	case !plainWithin(n.Mode, maxAwayModeBytes):
		return fmt.Errorf("%w: its mode takes more than %d plain bytes", ErrInvalidNodesAway, maxAwayModeBytes)
	case n.ByKind != "" && !n.ByKind.Valid():
		return fmt.Errorf("%w: %q is no kind of author", ErrInvalidNodesAway, n.ByKind)
	case n.InFlight < 0:
		return fmt.Errorf("%w: it waits for %d pieces of work", ErrInvalidNodesAway, n.InFlight)
	case TextBytes(n.Waits) > MaxAwayWaitsBytes:
		return fmt.Errorf("%w: what it waits for takes %d bytes stored, and at most %d",
			ErrInvalidNodesAway, TextBytes(n.Waits), MaxAwayWaitsBytes)
	case n.Since.IsZero() || n.Until.IsZero():
		return fmt.Errorf("%w: it needs when %s was told and when it lapses", ErrInvalidNodesAway, n.Node)
	}
	if err := checkActor("a node's entry among the nodes away", n.By, n.OperatorID); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidNodesAway, err)
	}
	return nil
}

// Validate refuses a record holding an entry [NodeAway.Validate] refuses, one node
// twice, or more nodes than it has room for.
func (a NodesAway) Validate() error {
	if len(a.Nodes) > MaxNodesAway {
		return fmt.Errorf("%w: it holds %d nodes, and at most %d", ErrInvalidNodesAway, len(a.Nodes), MaxNodesAway)
	}
	for i, n := range a.Nodes {
		if err := n.Validate(); err != nil {
			return err
		}
		if _, twice := (NodesAway{Nodes: a.Nodes[:i]}).Of(n.Node); twice {
			return fmt.Errorf("%w: %s is on it twice", ErrInvalidNodesAway, n.Node)
		}
	}
	return nil
}

// Standing reports whether the entry holds the rest of the fleet: it hasn't lapsed.
func (n NodeAway) Standing(now fleettime.Clock) bool { return !n.Until.Passed(now) }

// kept reports whether the entry stays on the record: while it stands, and for
// [OverdueKept] past that where it owed a return.
func (n NodeAway) kept(now fleettime.Clock) bool {
	if n.Reason == AwayRestart {
		return !n.Until.Plus(OverdueKept).Passed(now)
	}
	return n.Standing(now)
}

// Now is every entry that belongs on the record: who is away, and every restart that is
// overdue.
func (a NodesAway) Now(now fleettime.Clock) []NodeAway { return a.trimmed(now, "").Nodes }

// Of is node's entry, and whether it has one.
func (a NodesAway) Of(node string) (NodeAway, bool) {
	i := slices.IndexFunc(a.Nodes, func(n NodeAway) bool { return n.Node == node })
	if i < 0 {
		return NodeAway{}, false
	}
	return a.Nodes[i], true
}

// Others is every entry that stands and isn't node's.
func (a NodesAway) Others(node string, now fleettime.Clock) []NodeAway {
	var others []NodeAway
	for _, n := range a.Nodes {
		if n.Node != node && n.Standing(now) {
			others = append(others, n)
		}
	}
	return others
}

// With is the record with entry in its node's place, or last where the node had
// none, and without what no longer belongs on it. A full record gives up its oldest
// overdue restart, which holds nobody up, and with none is [ErrNodesAwayFull].
func (a NodesAway) With(entry NodeAway, now fleettime.Clock) (NodesAway, error) {
	out := a.trimmed(now, "")
	if i := slices.IndexFunc(out.Nodes, func(n NodeAway) bool { return n.Node == entry.Node }); i >= 0 {
		out.Nodes[i] = entry
		return out, nil
	}
	if len(out.Nodes) >= MaxNodesAway {
		overdue := slices.IndexFunc(out.Nodes, func(n NodeAway) bool { return !n.Standing(now) })
		if overdue < 0 {
			return a, ErrNodesAwayFull
		}
		out.Nodes = slices.Delete(out.Nodes, overdue, overdue+1)
	}
	out.Nodes = append(out.Nodes, entry)
	return out, nil
}

// Without is the record without node's entry, and without what no longer belongs
// on it.
func (a NodesAway) Without(node string, now fleettime.Clock) NodesAway { return a.trimmed(now, node) }

// trimmed is a copy of the record without node and what [NodeAway.kept] drops.
func (a NodesAway) trimmed(now fleettime.Clock, node string) NodesAway {
	a.Nodes = slices.DeleteFunc(slices.Clone(a.Nodes), func(n NodeAway) bool {
		return n.Node == node || !n.kept(now)
	})
	return a
}

// NodesAwayClass is the record's class in the positions register.
const NodesAwayClass = "nodes_away"

// nodesAwayEntry is the one entry the class holds.
const nodesAwayEntry = "fleet"

// NodesAwayKey is the record's key.
func NodesAwayKey() string { return NodesAwayEntryKey(nodesAwayEntry) }

// NodesAwayEntryKey spells an entry's key in the class, whose one entry
// [NodesAwayKey] names.
func NodesAwayEntryKey(entry string) string { return DocumentKey(NodesAwayClass, entry) }

// NodesAwayEntryOf names the entry a key holds, false for any other key.
func NodesAwayEntryOf(key string) (string, bool) {
	entry, ok := serverOf(NodesAwayClass, key)
	return entry, ok && entry == nodesAwayEntry
}

// NodesAwayRecords is the fleet's one record of the nodes away.
//
// Every read RAISES rather than answering empty when the store cannot be read:
// "nobody is away" lets a node go that the second fact must not.
type NodesAwayRecords interface {
	// NodesAway reads the record, empty where none was ever written.
	NodesAway(ctx context.Context) (NodesAway, error)

	// SetNodesAway writes a at the version it was read at (0: none written yet),
	// and reports false, writing nothing, where another write moved it first.
	SetNodesAway(ctx context.Context, a NodesAway) (NodesAway, bool, error)
}
