package types

import (
	"errors"
	"strconv"
	"time"

	"github.com/crewlet/crewlet/internal/events"
)

// A seat told what changed in its own access (ADR-0104).

func init() {
	events.Register[AgentCapabilityTold]()
}

// AgentCapabilityTold fires when a turn's first launch carried the seat what
// changed in its access since it was last told, or its first snapshot of it:
// the fleet trail of the told record the access log keeps.
//
// Lines are the change lines the turn was shown, in the engine's words, and
// carry no credential: what a seat holds and at what level, never a value. The
// seat's activity rather than a step of its turn, so it names no turn: the told
// record on the access log names it.
type AgentCapabilityTold struct {
	AgentHandle string `json:"agent_handle"`

	// Digest is the snapshot's digest, Baseline a seat's first told record.
	Digest   string `json:"digest"`
	Baseline bool   `json:"baseline,omitempty"`

	// Changes is how many changes the turn was told, and Lines the first of
	// them as the turn read them.
	Changes int      `json:"changes"`
	Lines   []string `json:"lines,omitempty"`

	// RevisionFrom and RevisionTo are the company revisions the changes span.
	RevisionFrom string `json:"revision_from,omitempty"`
	RevisionTo   string `json:"revision_to,omitempty"`

	ToldAt time.Time `json:"told_at"`
}

// EventType is the "agent_capability_told" wire type.
func (AgentCapabilityTold) EventType() string { return "agent_capability_told" }

// SummaryFor names the seat and how much it was told.
func (e AgentCapabilityTold) SummaryFor(actor string) string {
	who := e.AgentHandle
	if actor != "" {
		who = actor
	}
	if e.Changes == 0 {
		return who + " was told its access for the first time"
	}
	if e.Changes == 1 {
		return who + " was told 1 change to its access"
	}
	return who + " was told " + strconv.Itoa(e.Changes) + " changes to its access"
}

// ToldPosition is a place on the access log's stream, where a seat's told
// records are: what a note was told through, or where an access change lies.
// Packed is statelog.Position.Packed, the one form a column compares, and
// KeyedTo the stream's creation instant, its identity: a stream remade from
// scratch counts from 1 again, so a position read on another stream orders
// nothing. It lives here, not as a statelog.Position, because store imports
// this package and statelog imports store.
type ToldPosition struct {
	Stream  string    `json:"stream"`
	Packed  int64     `json:"packed"`
	KeyedTo time.Time `json:"keyed_to"`
}

// ErrUnordered says two told positions cannot be ordered: either is unknown,
// or they lie on different streams.
var ErrUnordered = errors.New("the two told positions are not on one known stream")

// Before reports whether p lies strictly before q on one stream. Unknown or
// foreign is [ErrUnordered], never false: false reads as "after", which would
// clear a note a change may have made wrong.
func (p ToldPosition) Before(q ToldPosition) (bool, error) {
	if !p.Ordered() || !q.Ordered() || p.Stream != q.Stream || !p.KeyedTo.Equal(q.KeyedTo) {
		return false, ErrUnordered
	}
	return p.Packed < q.Packed, nil
}

// Ordered reports whether p names a place on a known stream.
func (p ToldPosition) Ordered() bool {
	return p.Stream != "" && p.Packed > 0 && !p.KeyedTo.IsZero()
}
