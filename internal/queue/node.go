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

	// Process is the engine process this client runs in ([WithProcess]).
	// Empty in a test harness or a tool, which run no node's engine.
	Process string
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

// WithProcess names the engine process a client runs in (internal/incarnation).
// A broker embedded in that process says it to the cluster's other members, whose
// nodes tell it from the process that ran before it under the same node's name.
func WithProcess(process string) Option {
	return func(o *Options) { o.Process = process }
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
// ONLY WHEN EMPTY: the node is an ORIGIN, not a last hop, which stored rows
// (EventRecord.Node), a turn's page and an operator's logs rely on; a relay
// (a parked delivery handed back, a dead letter) keeps it, and which store
// holds the row is a different fact (ADR-0025). The instant is the event's
// likewise, kept by a relay and by a producer that sealed one to retry (the
// store keys a row on it and the id). A shallow COPY: one event published to
// two topics at once is legitimate, so writing the caller's would race.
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
