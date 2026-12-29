package coord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsoncarry"
	"github.com/crewlet/crewlet/internal/words"
)

// A NODE'S REMOVAL is somebody's word, for the whole fleet, that a node is no part of it any more: its machine
// goes, or is to do something else. What that comes to takes minutes, and may have to wait for somebody: others
// keep the copies it kept, it goes down, and neither the broker nor a state log counts it. So it is a wish on the
// record. One node sees to it, step by step, and says here how far it has come (internal/engine's noderemoval.go).
//
// IT STANDS UNTIL SOMEBODY TAKES IT BACK, for as long as the id is to stay out. The positions register keeps every
// node id's row for life ([PositionRegister]), and what must be read by every node waits for each that has one. And
// a node that starts under an id that is out asks for this before it joins the others, and stays down
// ([NodeRemoval.StaysOut]).
//
// ONE RECORD SAYS BOTH, whoever wrote either: how far a removal has come means nothing without it.

// NodeRemoval is one node that somebody removed.
type NodeRemoval struct {
	// Node is its id, and the record's key.
	Node string `json:"node"`

	// By, ByKind and OperatorID are who removed it, as [SeatPause.By]'s are.
	By         string        `json:"by"`
	ByKind     iam.ActorKind `json:"by_kind"`
	OperatorID string        `json:"operator_id,omitempty"`

	// At is when. They go one after another in this order, and of two asked for at once either may be the first.
	//
	//fleettime:local it says when to a person, and nothing ends or begins by it
	At time.Time `json:"at"`

	// Now is that nothing waits for the work it runs.
	Now bool `json:"now,omitempty"`

	// WithoutRoles is the roles that the company does without from then on, though it needs each and no other node has it,
	// as a presence states a node's own. WithoutCopies is that the node, which is down, won't start again, so that what
	// nothing else has goes with it. EITHER IS WHAT SOMEBODY WAS TOLD OF AS THEY GAVE IT UP, and nothing more: a role that
	// only this node has since is another one, and a node that runs again gives its copies to others first.
	WithoutRoles  string `json:"without_roles,omitempty"`
	WithoutCopies bool   `json:"without_copies,omitempty"`

	// OpID names what it comes to on the state logs. It is minted once, so that whichever node goes on with the
	// removal writes the evictions another one began.
	OpID string `json:"op_id"`

	// Step is how far it has come, and Since when it last came further, or began to wait.
	Step  RemovalStep       `json:"step"`
	Since fleettime.Started `json:"since"`

	// Copies is how many streams have a copy there still that another node could keep, for [RemovalMoves].
	Copies int `json:"copies,omitempty"`

	// Waits is a sentence on what has to come first, empty where nothing does, and Unless which loss has the removal go
	// past that, empty where none does.
	Waits  string      `json:"waits,omitempty"`
	Unless RemovalLoss `json:"unless,omitempty"`

	// Behind is another node whose removal comes first, empty where none does.
	Behind string `json:"behind,omitempty"`

	// StaysOut is that the node is not to join the others any more: from when it went by its own judgement, or was found down
	// and nothing is lost with it, until somebody has it back. It holds however far back Step goes where something started
	// the node all the same. ONE THAT WAS ONLY TOLD TO GO DOWN MAY START AGAIN: until it goes, the others may turn out to
	// need it.
	StaysOut bool `json:"stays_out,omitempty"`

	// Extra is what a later build keeps on the record that this one can't read.
	Extra map[string]json.RawMessage `json:"-"`

	// StoredAt is the instant the store took it, by the store's clock, the clock every node's positions row is
	// stored by ([NodePositions.StoredAt]). Filled by every read, never written.
	StoredAt Stored[InPositions] `json:"-"`

	// Version is the store's version of the record as it was read. Not on the wire.
	Version uint64 `json:"-"`
}

// RemovalStep is how far a node's removal has come. Each is left for the next, for an earlier one where something
// is there again that belongs to it, or for [RemovalReturns].
type RemovalStep string

const (
	// RemovalMoves is that others are being given the copies which the node keeps.
	RemovalMoves RemovalStep = "moving"
	// RemovalStops is that it finishes its work and goes down as soon as the others can do without it.
	RemovalStops RemovalStep = "stopping"
	// RemovalLeaves is that it went, or was down and nothing is lost with it, and that the broker and the state logs
	// stop counting it.
	RemovalLeaves RemovalStep = "leaving"
	// RemovalOut is that it is out: it runs no more, and nothing counts it.
	RemovalOut RemovalStep = "out"
	// RemovalReturns is that somebody took it back: it may run again, and the state logs count it once it has
	// caught up with them. The record goes then.
	RemovalReturns RemovalStep = "returning"
)

// RemovalSteps is the closed set, in order.
var RemovalSteps = []RemovalStep{RemovalMoves, RemovalStops, RemovalLeaves, RemovalOut, RemovalReturns}

// Valid reports whether s is one of [RemovalSteps].
func (s RemovalStep) Valid() bool { return slices.Contains(RemovalSteps, s) }

// Left reports whether the node went, so that it had nothing then which the others lacked.
func (s RemovalStep) Left() bool { return s == RemovalLeaves || s == RemovalOut }

// RemovalLoss is something that a node's removal can take from the company for good, by the field that says it may.
type RemovalLoss string

const (
	// LosesRoles is [NodeRemoval.WithoutRoles], of a node that runs.
	LosesRoles RemovalLoss = "without_roles"
	// LosesCopies is [NodeRemoval.WithoutCopies], of one that is down.
	LosesCopies RemovalLoss = "without_copies"
)

// RemovalLosses is the closed set.
var RemovalLosses = []RemovalLoss{LosesRoles, LosesCopies}

// Valid reports whether l is one of [RemovalLosses].
func (l RemovalLoss) Valid() bool { return slices.Contains(RemovalLosses, l) }

// GivesUp reports whether the company does without role once the node is gone.
func (r NodeRemoval) GivesUp(role string) bool {
	return slices.Contains(strings.Split(r.WithoutRoles, ","), role)
}

var nodeRemovalFields = jsoncarry.Names(NodeRemoval{})

// MarshalJSON writes the record with what a later build keeps on it.
func (r NodeRemoval) MarshalJSON() ([]byte, error) {
	type plain NodeRemoval
	return jsoncarry.Encode(plain(r), r.Extra)
}

// UnmarshalJSON reads the record, and keeps what this build can't read.
func (r *NodeRemoval) UnmarshalJSON(data []byte) error {
	type plain NodeRemoval
	var p plain
	extra, err := jsoncarry.Decode(data, &p, nodeRemovalFields)
	if err != nil {
		return err
	}
	*r = NodeRemoval(p)
	r.Extra = extra
	return nil
}

const (
	// MaxRemovalOpIDBytes is the longest [NodeRemoval.OpID].
	MaxRemovalOpIDBytes = 64

	// MaxRemovalWaitsBytes is the most [NodeRemoval.Waits] takes as stored.
	MaxRemovalWaitsBytes = 512
)

// ErrInvalidNodeRemoval refuses a record [NodeRemoval.Validate] refuses.
var ErrInvalidNodeRemoval = errors.New("coord: a node's removal was refused")

// Validate refuses a removal of no node, by nobody, or that takes too much.
func (r NodeRemoval) Validate() error {
	var why string
	switch {
	case r.Node == "" || !plainWithin(r.Node, MaxNodeIDBytes):
		why = fmt.Sprintf("it names no node id: at most %d plain bytes", MaxNodeIDBytes)
	case r.By == "" || !r.ByKind.Valid():
		why = "it needs who removed the node, and what sort of author that is"
	case r.At.IsZero() || r.Since.IsZero():
		why = "it needs when the node was removed, and since when it stands where it does"
	case r.OpID == "" || !plainWithin(r.OpID, MaxRemovalOpIDBytes):
		why = fmt.Sprintf("it needs what its evictions go by: at most %d plain bytes", MaxRemovalOpIDBytes)
	case !r.Step.Valid():
		why = fmt.Sprintf("%q is none of its steps: %s", r.Step, words.Or(RemovalSteps))
	case r.Step.Left() && !r.StaysOut:
		why = fmt.Sprintf("it stands at %q, and may start again", r.Step)
	case r.Step == RemovalReturns && r.StaysOut:
		why = "somebody has the node back, and it may not start again"
	case !plainWithin(r.WithoutRoles, MaxNodeRolesBytes):
		why = fmt.Sprintf("what it gives up is no list of roles: at most %d plain bytes", MaxNodeRolesBytes)
	case r.Copies < 0:
		why = fmt.Sprintf("%d streams can't have a copy there", r.Copies)
	case r.Unless != "" && !r.Unless.Valid():
		why = fmt.Sprintf("%q is nothing that the company can do without: %s", r.Unless, words.Or(RemovalLosses))
	case r.Behind != "" && !plainWithin(r.Behind, MaxNodeIDBytes):
		why = fmt.Sprintf("what comes first is no node id: at most %d plain bytes", MaxNodeIDBytes)
	case TextBytes(r.Waits) > MaxRemovalWaitsBytes:
		why = fmt.Sprintf("what it waits for takes %d bytes stored, and at most %d", TextBytes(r.Waits), MaxRemovalWaitsBytes)
	default:
		if err := checkActor("a node's removal", r.By, r.OperatorID); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidNodeRemoval, err)
		}
		return nil
	}
	return fmt.Errorf("%w: %s", ErrInvalidNodeRemoval, why)
}

// Gone reports whether nothing waits for the node any more: it is out, and wrote nothing since, by the instant
// the store took what it wrote last (zero for nothing). A node that writes is one that runs.
func (r NodeRemoval) Gone(wrote Stored[InPositions]) bool {
	return r.Step == RemovalOut && !r.StoredAt.Before(wrote)
}

// UTC is r with its instant in UTC, as the store keeps it.
func (r NodeRemoval) UTC() NodeRemoval {
	r.At = r.At.UTC()
	return r
}

// NodeRemovalClass is the removals' key class in the positions register.
const NodeRemovalClass = "removed"

// NodeRemovalKey is the key of node's removal.
func NodeRemovalKey(node string) string { return DocumentKey(NodeRemovalClass, node) }

// NodeRemovalNode names the node whose removal key holds, false for any other key.
func NodeRemovalNode(key string) (string, bool) {
	segments, ok := DocumentSegments(key)
	if !ok || len(segments) != 2 || segments[0] != NodeRemovalClass || segments[1] == "" {
		return "", false
	}
	return segments[1], true
}

// NodeRemovals is the fleet's record of the nodes that were removed.
//
// Every read RAISES rather than answering empty: a removal that wasn't read is a node that starts although it
// was removed, or one long gone that everything waits for.
type NodeRemovals interface {
	// NodeRemovals reads every one there is, by node.
	NodeRemovals(ctx context.Context) ([]NodeRemoval, error)

	// NodeRemoval reads node's, false where it has none.
	NodeRemoval(ctx context.Context, node string) (NodeRemoval, bool, error)

	// SetNodeRemoval writes r at the version it was read at (0: the node has none yet), and reports false,
	// writing nothing, where another write moved it first.
	SetNodeRemoval(ctx context.Context, r NodeRemoval) (NodeRemoval, bool, error)

	// DropNodeRemoval takes node's back at the version it was read at, and reports false, changing nothing, where
	// another write moved it first. A version of zero never holds.
	DropNodeRemoval(ctx context.Context, node string, version uint64) (bool, error)

	// WatchNodeRemovals streams every one there is, the marker, then each change. The channel closes when ctx ends
	// or the watch stops hearing the store.
	WatchNodeRemovals(ctx context.Context) (<-chan NodeRemovalUpdate, error)
}

// NodeRemovalUpdate is one answer of [NodeRemovals.WatchNodeRemovals].
type NodeRemovalUpdate struct {
	// Node is whose it is, and Removal the record, nil where it is there no more. The marker has neither.
	Node    string
	Removal *NodeRemoval

	// Current marks the end of what existed when the watch started; every update after it is a change.
	Current bool
}
