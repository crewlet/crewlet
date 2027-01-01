package coord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsoncarry"
	"github.com/crewlet/crewlet/internal/nodejoin"
	"github.com/crewlet/crewlet/internal/words"
)

// A MACHINE JOINS THROUGH WHICHEVER NODE ANSWERS IT, each time it asks, and a person decides through another. So
// what has become of its code stands here for all of them, and every change is written at the version it was read
// at (internal/engine's nodejoin.go).
//
// WHAT THE MACHINE IS GIVEN IS NOT HERE. Each node makes it from its own file and seals it for the machine, so
// that no copy of the company's keys is kept for a machine that may never come for them.

// NodeJoin is a machine that may become a node: the code that somebody made for it, and what came of that.
type NodeJoin struct {
	// ID is the code's first half ([nodejoin.Code.ID]), and the record's key.
	ID string `json:"id"`

	// Sealed is the whole code under the fleet's keys, for whichever node the machine reaches.
	Sealed string `json:"sealed"`

	// By, ByKind and OperatorID are who made it, as [SeatPause.By]'s are.
	By         string        `json:"by"`
	ByKind     iam.ActorKind `json:"by_kind"`
	OperatorID string        `json:"operator_id,omitempty"`

	// At is when.
	//
	//fleettime:local it says when to a person, and nothing ends or begins by it
	At time.Time `json:"at"`

	// Step is how far it has come.
	Step nodejoin.Step `json:"step"`

	// Until is when it is over by itself. FROM THEN ON IT IS NO JOIN ANY MORE, whether or not it is still here.
	Until fleettime.Deadline `json:"until"`

	// Key is the public half of the machine's key, Machine what it said of itself as it first asked, and From the
	// address that came from. They are there from [nodejoin.Asked] on, and never another machine's.
	Key     []byte            `json:"key,omitempty"`
	Machine *nodejoin.Machine `json:"machine,omitempty"`
	From    string            `json:"from,omitempty"`

	// AskedAt is when it first asked.
	AskedAt fleettime.Started `json:"asked_at,omitzero"`

	// Node is the id that it goes by once it is one, for as long as it may become one.
	Node string `json:"node,omitempty"`

	// Extra is what a later build keeps on the record that this one can't read.
	Extra map[string]json.RawMessage `json:"-"`

	// Version is the store's version of the record as it was read. Not on the wire.
	Version uint64 `json:"-"`
}

var nodeJoinFields = jsoncarry.Names(NodeJoin{})

// MarshalJSON writes the record with what a later build keeps on it.
func (j NodeJoin) MarshalJSON() ([]byte, error) {
	type plain NodeJoin
	return jsoncarry.Encode(plain(j), j.Extra)
}

// UnmarshalJSON reads the record, and keeps what this build can't read.
func (j *NodeJoin) UnmarshalJSON(data []byte) error {
	type plain NodeJoin
	var p plain
	extra, err := jsoncarry.Decode(data, &p, nodeJoinFields)
	if err != nil {
		return err
	}
	*j = NodeJoin(p)
	j.Extra = extra
	return nil
}

const (
	// MaxJoinSealedBytes is the longest [NodeJoin.Sealed]: a code's 35 characters, sealed, are about 90.
	MaxJoinSealedBytes = 256

	// MaxJoinFromBytes is the longest [NodeJoin.From], an IP address and its zone.
	MaxJoinFromBytes = 64
)

// ErrInvalidNodeJoin refuses a record [NodeJoin.Validate] refuses.
var ErrInvalidNodeJoin = errors.New("coord: a node's join was refused")

// Validate refuses a join of no code, by nobody, one whose parts don't go with how far it has come, or that takes
// too much.
func (j NodeJoin) Validate() error {
	asked := j.Step != nodejoin.Open
	named := j.Step == nodejoin.Approved || j.Step == nodejoin.Given
	var why string
	switch {
	case !nodejoin.ValidID(j.ID):
		why = "its code has no id"
	case j.Sealed == "" || !plainWithin(j.Sealed, MaxJoinSealedBytes):
		why = fmt.Sprintf("it needs its code, sealed: at most %d plain bytes", MaxJoinSealedBytes)
	case j.By == "" || !j.ByKind.Valid():
		why = "it needs who made the code, and what sort of author that is"
	case j.At.IsZero() || j.Until.IsZero():
		why = "it needs when the code was made, and when it is over"
	case !j.Step.Valid():
		why = fmt.Sprintf("%q is none of its steps: %s", j.Step, words.Or(nodejoin.Steps))
	case asked != (j.Machine != nil) || asked != (len(j.Key) == nodejoin.PublicKeyBytes) || asked == j.AskedAt.IsZero():
		why = fmt.Sprintf("at %q it needs the machine that asked, its key and when, and before that none of them", nodejoin.Asked)
	case !plainWithin(j.From, MaxJoinFromBytes):
		why = fmt.Sprintf("the machine came from no address: at most %d plain bytes", MaxJoinFromBytes)
	case named != (j.Node != "") || !plainWithin(j.Node, MaxNodeIDBytes):
		why = fmt.Sprintf("at %q it stands for the node %q: a node's id is at most %d plain bytes, and goes with a yes", j.Step,
			j.Node, MaxNodeIDBytes)
	default:
		if err := checkActor("a node's join", j.By, j.OperatorID); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidNodeJoin, err)
		}
		if j.Machine != nil {
			if err := j.Machine.Validate(); err != nil {
				return fmt.Errorf("%w: %w", ErrInvalidNodeJoin, err)
			}
		}
		return nil
	}
	return fmt.Errorf("%w: %s", ErrInvalidNodeJoin, why)
}

// UTC is j with its instant in UTC, as the store keeps it.
func (j NodeJoin) UTC() NodeJoin {
	j.At = j.At.UTC()
	return j
}

// Clone is j with parts of its own.
func (j NodeJoin) Clone() NodeJoin {
	j.Key, j.Extra = slices.Clone(j.Key), maps.Clone(j.Extra)
	if j.Machine != nil {
		m := *j.Machine
		j.Machine = &m
	}
	return j
}

// NodeJoinClass is the joins' key class in the positions register.
const NodeJoinClass = "joining"

// NodeJoinKey is the key of the join whose code has id.
func NodeJoinKey(id string) string { return DocumentKey(NodeJoinClass, id) }

// NodeJoinID names the join whose key holds, false for any other key.
func NodeJoinID(key string) (string, bool) {
	segments, ok := DocumentSegments(key)
	if !ok || len(segments) != 2 || segments[0] != NodeJoinClass || segments[1] == "" {
		return "", false
	}
	return segments[1], true
}

// NodeJoins is the fleet's record of the machines that may become nodes.
type NodeJoins interface {
	// NodeJoins reads every one there is, by id, those that are over too.
	NodeJoins(ctx context.Context) ([]NodeJoin, error)

	// NodeJoin reads the one whose code has id, false where there is none.
	NodeJoin(ctx context.Context, id string) (NodeJoin, bool, error)

	// SetNodeJoin writes j at the version it was read at (0: its id has none yet), and reports false, writing
	// nothing, where another write moved it first.
	SetNodeJoin(ctx context.Context, j NodeJoin) (NodeJoin, bool, error)

	// DropNodeJoin removes one at the version it was read at, and reports false, changing nothing, where another
	// write moved it first. A version of zero never holds.
	DropNodeJoin(ctx context.Context, id string, version uint64) (bool, error)
}
