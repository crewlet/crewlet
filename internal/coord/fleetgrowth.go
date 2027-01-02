package coord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsoncarry"
	"github.com/crewlet/crewlet/internal/words"
)

// A GROWTH is somebody's word that the company's data, which one server keeps, is to be kept by three. That one sees to it
// (internal/engine's fleetgrowduty.go), and says here how far it has come.
//
// THE RECORD MOVES WITH THE COMPANY. It is in the store that the three begin with, as it was when the one went down, so that
// whichever of the two stores a server comes back to says what became of it: the three's that it is done, and the one's own, where
// that runs again, that it failed.

// FleetGrowth is the last growth that was asked for. There is one at a time.
type FleetGrowth struct {
	// ID tells it from every other, and names the places that the servers keep the data in from then on.
	ID string `json:"id"`

	// Keeper is the node that keeps the data until it has moved. Servers are the three that do from then on, the keeper first, and Port
	// is where they listen for each other.
	Keeper  string              `json:"keeper"`
	Servers []FleetGrowthServer `json:"servers"`
	Port    int                 `json:"port"`

	// Now is that no server waits for the work it runs.
	Now bool `json:"now,omitempty"`

	// By, ByKind and OperatorID are who asked for it, as [SeatPause.By]'s are.
	By         string        `json:"by"`
	ByKind     iam.ActorKind `json:"by_kind"`
	OperatorID string        `json:"operator_id,omitempty"`

	// At is when.
	//
	//fleettime:local it says when to a person, and nothing ends or begins by it
	At time.Time `json:"at"`

	// Step is how far it has come, and Since when it last came further, or began to wait.
	Step  FleetGrowthStep   `json:"step"`
	Since fleettime.Started `json:"since"`

	// Waits is a sentence on what has to come first, empty where nothing does, and Why one on what a growth failed by.
	Waits string `json:"waits,omitempty"`
	Why   string `json:"why,omitempty"`

	// Extra is what a later build keeps on the record that this one can't read.
	Extra map[string]json.RawMessage `json:"-"`

	// Version is the store's version of the record as it was read. Not on the wire.
	Version uint64 `json:"-"`
}

// FleetGrowthServer is one of the three, and where the two others reach it.
type FleetGrowthServer struct {
	Node    string `json:"node"`
	Address string `json:"address"`
}

// FleetGrowthStep is how far a growth has come.
type FleetGrowthStep string

const (
	// FleetGrowthPrepares is that the two others finish their work and get ready. Nothing stands still.
	FleetGrowthPrepares FleetGrowthStep = "preparing"
	// FleetGrowthMoves is that the keeper finishes its own, and that the company stands still from when it goes down.
	FleetGrowthMoves FleetGrowthStep = "moving"
	// FleetGrowthDone is that the three keep the data.
	FleetGrowthDone FleetGrowthStep = "done"
	// FleetGrowthFailed is that the keeper goes on alone, as before.
	FleetGrowthFailed FleetGrowthStep = "failed"
)

// FleetGrowthSteps is the closed set, in order.
var FleetGrowthSteps = []FleetGrowthStep{FleetGrowthPrepares, FleetGrowthMoves, FleetGrowthDone, FleetGrowthFailed}

// Valid reports whether s is one of [FleetGrowthSteps].
func (s FleetGrowthStep) Valid() bool { return slices.Contains(FleetGrowthSteps, s) }

// Over reports whether nothing is to become of it any more.
func (s FleetGrowthStep) Over() bool { return s == FleetGrowthDone || s == FleetGrowthFailed }

var fleetGrowthFields = jsoncarry.Names(FleetGrowth{})

// MarshalJSON writes the record with what a later build keeps on it.
func (g FleetGrowth) MarshalJSON() ([]byte, error) {
	type plain FleetGrowth
	return jsoncarry.Encode(plain(g), g.Extra)
}

// UnmarshalJSON reads the record, and keeps what this build can't read.
func (g *FleetGrowth) UnmarshalJSON(data []byte) error {
	type plain FleetGrowth
	var p plain
	extra, err := jsoncarry.Decode(data, &p, fleetGrowthFields)
	if err != nil {
		return err
	}
	*g = FleetGrowth(p)
	g.Extra = extra
	return nil
}

const (
	// FleetGrowthServers is how many servers keep the data once a company has grown: of three, one can be away.
	FleetGrowthServers = 3

	// MaxFleetGrowthIDBytes is the longest [FleetGrowth.ID], and MaxFleetGrowthAddressBytes the longest [FleetGrowthServer.Address], a DNS name's.
	MaxFleetGrowthIDBytes      = 64
	MaxFleetGrowthAddressBytes = 253

	// MaxFleetGrowthSaysBytes is the most each of [FleetGrowth.Waits] and [FleetGrowth.Why] takes as stored.
	MaxFleetGrowthSaysBytes = 1 << 10
)

// ErrInvalidFleetGrowth refuses a record [FleetGrowth.Validate] refuses.
var ErrInvalidFleetGrowth = errors.New("coord: a growth was refused")

// Validate refuses a growth onto other than three servers, by nobody, or that takes too much.
func (g FleetGrowth) Validate() error {
	why := ""
	switch {
	case g.ID == "" || !plainWithin(g.ID, MaxFleetGrowthIDBytes):
		why = fmt.Sprintf("it needs an id: at most %d plain bytes", MaxFleetGrowthIDBytes)
	case len(g.Servers) != FleetGrowthServers || g.Keeper == "" || g.Servers[0].Node != g.Keeper:
		why = fmt.Sprintf("it needs %d servers, the one that keeps the data first", FleetGrowthServers)
	case g.Port < 1 || g.Port > 65535:
		why = fmt.Sprintf("there is no port %d", g.Port)
	case g.By == "" || !g.ByKind.Valid():
		why = "it needs who asked for it, and what sort of author that is"
	case g.At.IsZero() || g.Since.IsZero():
		why = "it needs when it was asked for, and since when it stands where it does"
	case !g.Step.Valid():
		why = fmt.Sprintf("%q is none of its steps: %s", g.Step, words.Or(FleetGrowthSteps))
	case g.Step == FleetGrowthFailed && g.Why == "":
		why = "it failed, and doesn't say why"
	case TextBytes(g.Waits) > MaxFleetGrowthSaysBytes || TextBytes(g.Why) > MaxFleetGrowthSaysBytes:
		why = fmt.Sprintf("what it waits for, or failed by, takes more than %d bytes stored", MaxFleetGrowthSaysBytes)
	}
	for i, s := range g.Servers {
		switch {
		case why != "":
		case s.Node == "" || !plainWithin(s.Node, MaxNodeIDBytes):
			why = fmt.Sprintf("one of its servers has no node id: at most %d plain bytes", MaxNodeIDBytes)
		case slices.ContainsFunc(g.Servers[:i], func(o FleetGrowthServer) bool { return o.Node == s.Node }):
			why = s.Node + " is two of its servers"
		case s.Address == "" || !plainWithin(s.Address, MaxFleetGrowthAddressBytes):
			why = fmt.Sprintf("where %s is reached takes at most %d plain bytes, and is needed", s.Node, MaxFleetGrowthAddressBytes)
		}
	}
	if why != "" {
		return fmt.Errorf("%w: %s", ErrInvalidFleetGrowth, why)
	}
	if err := checkActor("a growth", g.By, g.OperatorID); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidFleetGrowth, err)
	}
	return nil
}

// UTC is g with its instant in UTC, as the store keeps it, and servers of its own.
func (g FleetGrowth) UTC() FleetGrowth {
	g.At, g.Servers = g.At.UTC(), slices.Clone(g.Servers)
	return g
}

// The record's class in the positions register, and the one entry it holds.
const (
	FleetGrowthClass = "fleet_growth"
	fleetGrowthEntry = "fleet"
)

// FleetGrowthKey is the record's key.
func FleetGrowthKey() string { return FleetGrowthEntryKey(fleetGrowthEntry) }

// FleetGrowthEntryKey spells an entry's key in its class, whose one entry [FleetGrowthKey] names.
func FleetGrowthEntryKey(entry string) string { return DocumentKey(FleetGrowthClass, entry) }

// FleetGrowthEntryOf names the entry a key of its class holds, false for any other key.
func FleetGrowthEntryOf(key string) (string, bool) {
	entry, ok := serverOf(FleetGrowthClass, key)
	return entry, ok && entry == fleetGrowthEntry
}

// FleetGrowths is the fleet's record of the last growth.
//
// Every read RAISES rather than answering empty: a server that waits for the data goes back to its work where there is no growth, and one
// that couldn't be read is none of its business.
type FleetGrowths interface {
	// FleetGrowth reads it, false where nobody ever asked for one.
	FleetGrowth(ctx context.Context) (FleetGrowth, bool, error)

	// SetFleetGrowth writes g at the version it was read at (0: none written yet), and reports false, writing nothing, where another
	// write moved it first.
	SetFleetGrowth(ctx context.Context, g FleetGrowth) (FleetGrowth, bool, error)

	// WatchFleetGrowth streams it, the marker, then the writes, of which a reader that is behind may be handed the last alone. The
	// channel closes when ctx ends or the watch stops hearing the store.
	WatchFleetGrowth(ctx context.Context) (<-chan FleetGrowthUpdate, error)
}

// FleetGrowthUpdate is one answer of [FleetGrowths.WatchFleetGrowth].
type FleetGrowthUpdate struct {
	// Growth is it, nil where nobody ever asked for one (or on the marker).
	Growth *FleetGrowth

	// Current marks the end of what existed when the watch started; every update after it is a change.
	Current bool
}
