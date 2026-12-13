package queue

import (
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// Option is a setting the CONTRACT defines for a client of any backend, as
// opposed to a backend's own tuning, which each takes in its own shape. It
// exists because stamping an event's origin node and its instant must be
// identical on every broker: one stamp per backend could disagree, and the
// conformance suite could only certify each against itself.
type Option func(*Options)

// Options is what a backend resolves its [Option]s into, once, when its client
// is built.
type Options struct {
	// Node is the resolved id (config.ResolveNodeID) of the node this
	// client publishes for. Empty only in a test harness; the engine's own
	// client always names one.
	Node string

	// Mint is the instant an event that names none is stamped with
	// ([WithMint]). Nil is this process's wall clock, as for a test harness
	// or a tool, which has no fleet time to read.
	Mint func() fleettime.Started
}

// WithNode names the node a client publishes for. Every event published
// through the client that names no origin of its own is stamped with it — see
// [Options.Stamp].
func WithNode(id string) Option {
	return func(o *Options) { o.Node = id }
}

// WithMint names the instant every event published through the client that
// names none of its own is stamped with — see [Options.Stamp]. The engine's
// is its one mint of every event instant it makes: the latest edge of its
// fleet reading held to fleettime.WindowClockErr, never waiting for a measure
// (ADR-0203, "An event's instant").
func WithMint(mint func() fleettime.Started) Option {
	return func(o *Options) { o.Mint = mint }
}

// Resolve applies opts in order, the last one to set a field winning.
func Resolve(opts ...Option) Options {
	var o Options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	return o
}

// Stamp returns ev as this client publishes it: carrying o.Node as
// [events.Event.Node] when it names no origin of its own, and o.Mint's instant
// as [events.Event.Timestamp] when it names none. Every backend calls it FIRST
// in Publish, before the event is serialized or any listener sees it.
//
// ONLY WHEN EMPTY, so the node is an ORIGIN, not a last hop: a node relaying
// another's event (a parked delivery handed back, a dead letter) must not
// rename where the work ran, which stored rows (internal/store's
// EventRecord.Node), a turn's page and an operator's logs rely on. Which store
// holds the row is a different fact (ADR-0025). And the instant is the
// event's, not the hop's: a relay keeps it, and so does a producer that sealed
// one to retry (the store keys a row on the instant and the id). It stamps a
// shallow COPY: one event published to two topics from two goroutines is
// legitimate, so writing the caller's struct would race.
func (o Options) Stamp(ev *events.Event) *events.Event {
	if ev == nil {
		return ev
	}
	node, instant := o.Node != "" && ev.Node == "", ev.Timestamp.IsZero()
	if !node && !instant {
		return ev
	}
	stamped := *ev
	if node {
		stamped.Node = o.Node
	}
	if instant {
		stamped.Timestamp = o.mint().Shown()
	}
	return &stamped
}

// mint is o.Mint's instant, or the wall clock's where it names none.
func (o Options) mint() fleettime.Started {
	if o.Mint == nil {
		return fleettime.New(nil, nil).Started()
	}
	return o.Mint()
}
