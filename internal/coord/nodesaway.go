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
)

// THE NODES AWAY: every node that takes no work now, with why, who asked and how
// far it has got. ONE RECORD for the whole fleet, every write at the version it
// was read at, so finding nobody else away and going are one step: of two nodes
// told to restart at once, one goes. A node's own process writes its entry and no
// other's, for as long as it answers for the node, and an entry nobody renews
// lapses, so a node that died or was taken away holds nobody up (ADR-3395).
//
// WHAT A LATER BUILD WROTE STAYS AS IT IS: every write is of the whole record, so in a
// fleet of two releases each writes again what the other's nodes say of themselves. An
// entry is judged as its node puts it on the record ([NodesAway.With]), never one that
// was read, and what this build can't read of one is kept beside it.

// NodesAway is the record.
type NodesAway struct {
	// Nodes is an entry for each node, in the order they went.
	Nodes []NodeAway `json:"nodes,omitempty"`

	// Extra is what a later build keeps on the record that this one can't read.
	Extra map[string]json.RawMessage `json:"-"`

	// Version is the store's version of the record as it was read. Not on
	// the wire.
	Version uint64 `json:"-"`
}

// NodeAway is one node's entry.
type NodeAway struct {
	// Node is the node's id, and Boot the process that answers for it: the one
	// that goes, then the one that came back. A stopped node has none once its engine
	// ended, until what stands in for that one answers, or once that ended too.
	Node string `json:"node"`
	Boot string `json:"boot"`

	Reason AwayReason `json:"reason"`
	State  AwayState  `json:"state"`

	// By, ByKind and OperatorID are who asked, as [SeatPause.By]'s are, and
	// empty where nobody did ([NodeAway.Ordered]): the node was stopped or
	// started by what runs it, or its engine failed.
	By         string        `json:"by,omitempty"`
	ByKind     iam.ActorKind `json:"by_kind,omitempty"`
	OperatorID string        `json:"operator_id,omitempty"`

	// Since is when the node was told, its engine first failed, or what runs it started it.
	//
	//fleettime:local it says when to a person, and nothing is judged by it
	Since time.Time `json:"since"`

	// InFlight is how much of its work a draining node waits for: its turns, the
	// deliveries it is handling, and the runs in its boxes whose seats it keeps.
	InFlight int `json:"in_flight"`

	// Waits says, in a sentence, what a drained node waits for before it goes.
	Waits string `json:"waits,omitempty"`

	// Failed is what keeps its engine from running, from the first start that failed
	// until one that didn't.
	Failed *NodeFailure `json:"failed,omitempty"`

	// LastCopies is what a start of the node can take away for good, for whoever starts it: of one that
	// somebody stopped, and until it is started again, or that somebody forced to restart.
	LastCopies LastCopies `json:"last_copies,omitzero"`

	// Trying is how long its engine has been starting: each start since it last ran, for
	// as long as that one said so, added up by the clocks of the processes themselves.
	Trying time.Duration `json:"trying,omitempty"`

	// Roles is what the node does as it takes work, comma-separated, as its presence says it: this does while it
	// holds none. Empty where no engine of it has said so, or it is stopped.
	Roles string `json:"roles,omitempty"`

	// Files is how far the node is with where the company's files are, as its status says it while
	// it takes work: files go through it while it takes none as well. Nil unless its engine runs.
	Files *FilesStatus `json:"files,omitempty"`

	// Keys is which of the fleet's keys the node has, as its status says it while it takes work:
	// it seals and signs while it takes none as well. Nil unless its engine runs.
	Keys *KeysStatus `json:"keys,omitempty"`

	// Until is when the entry lapses unless its node writes it again.
	Until fleettime.Deadline `json:"until"`

	// Extra is what a later build says of its node that this one can't read.
	Extra map[string]json.RawMessage `json:"-"`
}

// LastCopies is the streams whose last whole copy a node may hold, which its broker stopped writing: the
// next start can cut each down to what the others hold. The zero value is none.
type LastCopies struct {
	// Streams is how many, and Known whether the others' copies are known to lack messages.
	Streams int  `json:"streams"`
	Known   bool `json:"known,omitempty"`
}

// NodeFailure is a node's engine that can't start, or couldn't go on: what the last start of
// it came to.
type NodeFailure struct {
	// Error is what the engine ended on, in its own words, cut to [MaxAwayErrorBytes]:
	// the whole of it is in the node's log.
	Error string `json:"error" untrusted:"fence"`

	// Version is the release that was started, empty where no process of one could be, or
	// where one was killed before it could say.
	Version string `json:"version,omitempty"`

	// Tries is how many have failed in a row, and Since when the first of them did
	// ([NodeFailure.Following]).
	Tries int `json:"tries"`
	//fleettime:local both say when to a person, and nothing is judged by them
	Since time.Time `json:"since"`

	// NextTry is when the next is started, by the node itself: zero where that is up to
	// what runs the node.
	NextTry time.Time `json:"next_try,omitzero"`

	// Extra is what a later build says of it that this one can't read.
	Extra map[string]json.RawMessage `json:"-"`
}

// Following is f as the next failure of a row whose last one was before. THE RECORD COUNTS THE
// ROW: whoever sees a start fail knows of it alone, or of those since it began to look itself.
func (f NodeFailure) Following(before NodeFailure) NodeFailure {
	f.Tries = max(f.Tries, before.Tries+1)
	if before.Since.Before(f.Since) {
		f.Since = before.Since
	}
	return f
}

var (
	nodesAwayFields   = jsoncarry.Names(NodesAway{})
	nodeAwayFields    = jsoncarry.Names(NodeAway{})
	nodeFailureFields = jsoncarry.Names(NodeFailure{})
)

// MarshalJSON writes the record with what a later build keeps on it.
func (a NodesAway) MarshalJSON() ([]byte, error) {
	type plain NodesAway
	return jsoncarry.Encode(plain(a), a.Extra)
}

// UnmarshalJSON reads the record, and keeps what this build can't read.
func (a *NodesAway) UnmarshalJSON(data []byte) error {
	type plain NodesAway
	var p plain
	extra, err := jsoncarry.Decode(data, &p, nodesAwayFields)
	if err != nil {
		return err
	}
	*a = NodesAway(p)
	a.Extra = extra
	return nil
}

// MarshalJSON writes the entry with what a later build says in it.
func (n NodeAway) MarshalJSON() ([]byte, error) {
	type plain NodeAway
	return jsoncarry.Encode(plain(n), n.Extra)
}

// UnmarshalJSON reads the entry, and keeps what this build can't read.
func (n *NodeAway) UnmarshalJSON(data []byte) error {
	type plain NodeAway
	var p plain
	extra, err := jsoncarry.Decode(data, &p, nodeAwayFields)
	if err != nil {
		return err
	}
	*n = NodeAway(p)
	n.Extra = extra
	return nil
}

// MarshalJSON writes the failure with what a later build says of it.
func (f NodeFailure) MarshalJSON() ([]byte, error) {
	type plain NodeFailure
	return jsoncarry.Encode(plain(f), f.Extra)
}

// UnmarshalJSON reads the failure, and keeps what this build can't read.
func (f *NodeFailure) UnmarshalJSON(data []byte) error {
	type plain NodeFailure
	var p plain
	extra, err := jsoncarry.Decode(data, &p, nodeFailureFields)
	if err != nil {
		return err
	}
	*f = NodeFailure(p)
	f.Extra = extra
	return nil
}

// AwayReason is why a node takes no work.
type AwayReason string

// The reasons.
const (
	// AwayRestart is a node that goes down and is started again: it was told to, its engine
	// failed, or it crashed.
	AwayRestart AwayReason = "restart"
	// AwayDrain is a node that was told to take no work and go on serving.
	AwayDrain AwayReason = "drain"
	// AwayStop is a node that goes down and owes no return: somebody told it to, and what
	// stands in for its engine then takes their word to start it ([AwayStopped]), or what
	// runs it stopped it, and nothing is left there to ask ([NodeAway.Ordered]).
	AwayStop AwayReason = "stop"
	// AwayStart is a node that starts and never ran before. Somebody is adding it and sees
	// whether it does, so it owes no return either.
	AwayStart AwayReason = "start"
)

// AwayReasons is the closed set.
var AwayReasons = []AwayReason{AwayRestart, AwayDrain, AwayStop, AwayStart}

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
	// AwayJoining is a node whose engine has started and takes no work yet: its presence is
	// still held for the process before it, which was killed, for what is left of its lease.
	AwayJoining AwayState = "joining"
	// AwayFailed is a node whose engine couldn't start, or go on, and is tried again
	// ([NodeAway.Failed]): meanwhile a process that stands in for it answers for the node.
	AwayFailed AwayState = "failed"
	// AwayStopped is a node whose engine ended because somebody told it to stay down, until
	// somebody starts it: a process that stands in for it answers for the node.
	AwayStopped AwayState = "stopped"
)

// AwayStates is the closed set.
var AwayStates = []AwayState{AwayDraining, AwayDrained, AwayWaiting, AwayGone, AwayStarting, AwayJoining, AwayFailed,
	AwayStopped}

// Valid reports whether s is one of [AwayStates].
func (s AwayState) Valid() bool { return slices.Contains(AwayStates, s) }

const (
	// MaxNodesAway is the most entries the record holds of nodes on their way down or back:
	// a whole fleet may be told to restart at once.
	MaxNodesAway = WidestFleet

	// MaxNodesStopped is the most it holds beside them of nodes that were stopped. A ROOM OF
	// THEIR OWN, since each may stay so for weeks, and three times as large: with most of a
	// large fleet down for the night the rest can still be restarted.
	MaxNodesStopped = 3 * MaxNodesAway

	// MaxNodesAwayBytes is the most the record takes as stored: both rooms full, every entry
	// at its widest, and a tenth more for what a later build says beside it.
	MaxNodesAwayBytes = 64 << 10

	// MaxAwayWaitsBytes is the most [NodeAway.Waits] takes as stored.
	MaxAwayWaitsBytes = 256

	// MaxAwayErrorBytes is the most [NodeFailure.Error] takes as stored: the first of what
	// an engine ends on says what to look at, and the node's own log has the rest.
	MaxAwayErrorBytes = 1 << 10

	// maxAwayVersionBytes is past the longest version a build of this engine has.
	maxAwayVersionBytes = 64

	// OverdueKept is how long a restart that never came back stays on the record
	// once it has lapsed. It holds nobody up; it says to whoever looks for the node
	// what became of it, for the day somebody may be asleep.
	OverdueKept = 24 * time.Hour

	// StoppedKept is how long a stopped node stays on it with nobody left to answer for it:
	// its machine is switched off, as a stop is often for. A month is longer than servicing
	// one takes, and a server nobody has started by then is one to start or to remove,
	// which its absence from the record says.
	StoppedKept = 30 * 24 * time.Hour
)

// ErrInvalidNodesAway refuses an entry [NodeAway.Validate] refuses.
var ErrInvalidNodesAway = errors.New("coord: a node's entry among the nodes away was refused")

// ErrNodesAwayFull is an entry the record has no room for: [MaxNodesAway] other nodes are away,
// or [MaxNodesStopped] others were stopped.
var ErrNodesAwayFull = errors.New("coord: the record of the nodes away is full")

// Validate refuses an entry that is not the shape this file promises.
func (n NodeAway) Validate() error {
	switch {
	case n.Node == "" || !plainWithin(n.Node, MaxNodeIDBytes):
		return fmt.Errorf("%w: it must name its node, in at most %d plain bytes", ErrInvalidNodesAway, MaxNodeIDBytes)
	case n.Boot == "" && !n.stopped() || !plainWithin(n.Boot, MaxIncarnationBytes):
		return fmt.Errorf("%w: it must name the process that answers for %s, in at most %d plain bytes",
			ErrInvalidNodesAway, n.Node, MaxIncarnationBytes)
	case !n.Reason.Valid():
		return fmt.Errorf("%w: %q is no reason", ErrInvalidNodesAway, n.Reason)
	case !n.State.Valid():
		return fmt.Errorf("%w: %q is no state", ErrInvalidNodesAway, n.State)
	case !plainWithin(n.Roles, MaxNodeRolesBytes):
		return fmt.Errorf("%w: its roles take more than %d plain bytes", ErrInvalidNodesAway, MaxNodeRolesBytes)
	case n.ByKind != "" && !n.ByKind.Valid():
		return fmt.Errorf("%w: %q is no kind of author", ErrInvalidNodesAway, n.ByKind)
	case n.InFlight < 0:
		return fmt.Errorf("%w: it waits for %d pieces of work", ErrInvalidNodesAway, n.InFlight)
	case n.Trying < 0:
		return fmt.Errorf("%w: it says that %s has been starting for %v", ErrInvalidNodesAway, n.Node, n.Trying)
	case TextBytes(n.Waits) > MaxAwayWaitsBytes:
		return fmt.Errorf("%w: what it waits for takes %d bytes stored, and at most %d",
			ErrInvalidNodesAway, TextBytes(n.Waits), MaxAwayWaitsBytes)
	case n.LastCopies.Streams < 0 || n.LastCopies.Known && n.LastCopies.Streams == 0:
		return fmt.Errorf("%w: it says that %s may hold the last copies of %d streams", ErrInvalidNodesAway, n.Node,
			n.LastCopies.Streams)
	case n.Since.IsZero() || n.Until.IsZero():
		return fmt.Errorf("%w: it needs when %s was told and when it lapses", ErrInvalidNodesAway, n.Node)
	case n.State == AwayFailed && n.Failed == nil:
		return fmt.Errorf("%w: it doesn't say what keeps %s's engine from running", ErrInvalidNodesAway, n.Node)
	case n.Failed != nil && n.Waits != "":
		return fmt.Errorf("%w: %s has nothing left to wait for once its engine failed", ErrInvalidNodesAway, n.Node)
	case n.Files != nil && (!n.Runs() || n.Failed != nil):
		return fmt.Errorf("%w: %s runs no engine that files could go through", ErrInvalidNodesAway, n.Node)
	case n.Keys != nil && (!n.Runs() || n.Failed != nil):
		return fmt.Errorf("%w: %s runs no engine that could have the fleet's keys", ErrInvalidNodesAway, n.Node)
	case n.stopped() && (n.Reason != AwayStop || !n.Ordered()):
		return fmt.Errorf("%w: it doesn't say who stopped %s", ErrInvalidNodesAway, n.Node)
	case n.stopped() && (n.Roles != "" || n.InFlight != 0 || n.Waits != "" || n.Failed != nil || n.Trying != 0):
		return fmt.Errorf("%w: %s is stopped, so it neither works, nor waits, nor starts", ErrInvalidNodesAway, n.Node)
	}
	if n.Failed != nil {
		if err := n.Failed.validate(); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidNodesAway, err)
		}
	}
	if err := checkActor("a node's entry among the nodes away", n.By, n.OperatorID); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidNodesAway, err)
	}
	return nil
}

// validate refuses a failure that says too little or takes too much.
func (f NodeFailure) validate() error {
	switch {
	case f.Error == "" || TextBytes(f.Error) > MaxAwayErrorBytes:
		return fmt.Errorf("the engine's error takes %d bytes stored: it is needed, and takes at most %d",
			TextBytes(f.Error), MaxAwayErrorBytes)
	case !plainWithin(f.Version, maxAwayVersionBytes):
		return fmt.Errorf("the engine's version takes more than %d plain bytes", maxAwayVersionBytes)
	case f.Tries < 1 || f.Since.IsZero():
		return errors.New("an engine that failed did so at least once, and at some time")
	}
	return nil
}

// Validate refuses a record that says more than one thing of a node, says it of none, or
// holds more nodes than it has room for. What each entry says is its own node's to answer
// for ([NodesAway.With]).
func (a NodesAway) Validate() error {
	for _, stopped := range []bool{false, true} {
		if held, most, are := a.held(stopped); held > most {
			return fmt.Errorf("%w: it holds %d nodes that are %s, and at most %d", ErrInvalidNodesAway, held, are, most)
		}
	}
	for i, n := range a.Nodes {
		if n.Node == "" {
			return fmt.Errorf("%w: an entry names no node", ErrInvalidNodesAway)
		}
		if _, twice := (NodesAway{Nodes: a.Nodes[:i]}).Of(n.Node); twice {
			return fmt.Errorf("%w: %s is on it twice", ErrInvalidNodesAway, n.Node)
		}
	}
	return nil
}

// Standing reports whether somebody still answers for what the entry says: it hasn't lapsed.
func (n NodeAway) Standing(now fleettime.Clock) bool { return !n.Until.Passed(now) }

// Underway reports whether the node is on its way down or back, and so keeps another one from
// going. ONE THAT WAS STOPPED IS ON NEITHER, and may stay so for weeks: what the fleet can't
// spare beside it is for its broker and its roles to say, as of a node that was removed.
func (n NodeAway) Underway(now fleettime.Clock) bool { return !n.stopped() && n.Standing(now) }

// Ordered reports whether somebody asked for it, and not only what runs the node.
func (n NodeAway) Ordered() bool { return n.ByKind != "" }

// stopped reports whether the node is down until somebody starts it.
func (n NodeAway) stopped() bool { return n.State == AwayStopped }

// Runs reports whether the node's engine runs while the entry stands: it takes no work, and
// goes on serving and driving what it has. A state only a later build knows is taken for one
// in which it does, since what follows from an engine that is down can't be undone.
func (n NodeAway) Runs() bool {
	return !slices.Contains([]AwayState{AwayGone, AwayStarting, AwayFailed, AwayStopped}, n.State)
}

// kept reports whether the entry stays on the record: while it stands, and past that for
// [StoppedKept] where the node was stopped, and for [OverdueKept] where it owed a return.
func (n NodeAway) kept(now fleettime.Clock) bool {
	switch {
	case n.stopped():
		return !n.Until.Plus(StoppedKept).Passed(now)
	case n.Reason == AwayRestart:
		return !n.Until.Plus(OverdueKept).Passed(now)
	}
	return n.Standing(now)
}

// Now is every entry that belongs on the record: who is away, every restart that is overdue,
// and every stopped node nobody answers for any longer.
func (a NodesAway) Now(now fleettime.Clock) []NodeAway { return a.trimmed(now, "").Nodes }

// Of is node's entry, and whether it has one.
func (a NodesAway) Of(node string) (NodeAway, bool) {
	i := slices.IndexFunc(a.Nodes, func(n NodeAway) bool { return n.Node == node })
	if i < 0 {
		return NodeAway{}, false
	}
	return a.Nodes[i], true
}

// Others is every node but node that is on its way down or back ([NodeAway.Underway]).
func (a NodesAway) Others(node string, now fleettime.Clock) []NodeAway {
	var others []NodeAway
	for _, n := range a.Nodes {
		if n.Node != node && n.Underway(now) {
			others = append(others, n)
		}
	}
	return others
}

// held is how many nodes the record holds that were stopped, or that weren't, with the most it
// has room for and what they are.
func (a NodesAway) held(stopped bool) (nodes, most int, are string) {
	for _, n := range a.Nodes {
		if n.stopped() == stopped {
			nodes++
		}
	}
	if stopped {
		return nodes, MaxNodesStopped, "stopped"
	}
	return nodes, MaxNodesAway, "away"
}

// With is the record with entry in its node's place, or last where the node had
// none, and without what no longer belongs on it. An entry [NodeAway.Validate] refuses
// isn't put on it. Where the entry's room is full, the oldest in it that has lapsed gives its
// place up, which holds nobody up; with none it is [ErrNodesAwayFull].
func (a NodesAway) With(entry NodeAway, now fleettime.Clock) (NodesAway, error) {
	if err := entry.Validate(); err != nil {
		return a, err
	}
	if entry.Files != nil {
		files := fitFiles(*entry.Files, MaxAwayUnopenedWhyBytes)
		entry.Files = &files
	}
	if entry.Keys != nil {
		keys := fitKeys(*entry.Keys)
		entry.Keys = &keys
	}
	out := a.trimmed(now, "")
	if i := slices.IndexFunc(out.Nodes, func(n NodeAway) bool { return n.Node == entry.Node }); i >= 0 {
		out.Nodes[i] = entry
	} else {
		out.Nodes = append(out.Nodes, entry)
	}
	held, most, are := out.held(entry.stopped())
	if held <= most {
		return out, nil
	}
	lapsed := slices.IndexFunc(out.Nodes, func(n NodeAway) bool {
		return n.Node != entry.Node && n.stopped() == entry.stopped() && !n.Standing(now)
	})
	if lapsed < 0 {
		return a, fmt.Errorf("%w: %d other nodes are %s", ErrNodesAwayFull, most, are)
	}
	out.Nodes = slices.Delete(out.Nodes, lapsed, lapsed+1)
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
	// NodesAway reads the record, empty and at version 0 where none was ever written.
	NodesAway(ctx context.Context) (NodesAway, error)

	// SetNodesAway writes a at the version it was read at (0: none written yet),
	// and reports false, writing nothing, where another write moved it first.
	SetNodesAway(ctx context.Context, a NodesAway) (NodesAway, bool, error)
}
