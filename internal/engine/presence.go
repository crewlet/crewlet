package engine

import (
	"context"
	"fmt"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/presence"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/signedask"
)

// PRESENCE'S ENGINE WIRING: one hub of rooms on EVERY node, over the queue's
// ephemeral broadcast and the fleet keyring, because an API node holds sockets
// in rooms and a seats node holds the agents whose tool calls put them there;
// and beside it who is using the dashboard ([presence.People]), which whichever
// node notifies people's devices has to know of every node's sockets.

// newPresenceWire is the one-way sealed channel presence frames cross the
// fleet on, built from the keyring every state-log record is signed under and
// believing a frame within the allowance presence states for two nodes'
// clocks ([presence.FrameClockAllowance]). It fails only on a bootstrap
// [config.Bootstrap.Validate] would already have refused.
func newPresenceWire(ring recordseal.Keyring) (*presence.Wire, error) {
	wire, err := signedask.NewOneWay[presence.Frame](presence.Channel, ring,
		presence.FrameClockAllowance)
	if err != nil {
		return nil, fmt.Errorf("engine: the presence channel's seal: %w", err)
	}
	return wire, nil
}

// newPeopleWire is the one-way sealed channel the nodes tell each other on whom
// their dashboards say are using them, built as [newPresenceWire] is.
func newPeopleWire(ring recordseal.Keyring) (*presence.PeopleWire, error) {
	wire, err := signedask.NewOneWay[presence.PeopleFrame](presence.PeopleChannel, ring,
		presence.FrameClockAllowance)
	if err != nil {
		return nil, fmt.Errorf("engine: the channel of who is using the dashboard: %w", err)
	}
	return wire, nil
}

// armPresence starts this node's presence hub, an answerer of its peers' asks
// and the rebroadcast of its rooms, and who is using the dashboard. A node with
// no broker has no peer to tell and no room anybody else could see, so it runs
// neither.
func (e *Engine) armPresence(ctx context.Context) error {
	if e.backends == nil || e.backends.Queue == nil {
		return nil
	}
	opts := presence.Options{Queue: e.backends.Queue, Wire: e.presenceWire, Node: e.id,
		// THE FLEET'S READ BUDGET, bounding every scatter a person waits
		// on: a new room waits no longer for peers than a history read.
		AskBudget: eventfan.FleetReadBudget}
	// A NIL RECORDER STAYS A NIL INTERFACE, as the datastore writer's does.
	if e.metrics != nil {
		opts.Metrics = e.metrics
	}
	// THE NODE'S OBJECTIVE METER, timing presence's joins and moves.
	if e.objectives != nil {
		opts.Objectives = e.objectives
	}
	hub, err := presence.New(opts)
	if err != nil {
		return fmt.Errorf("engine: presence: %w", err)
	}
	if err = hub.Start(ctx); err != nil {
		return fmt.Errorf("engine: presence: %w", err)
	}
	e.presence = hub
	people, err := presence.NewPeople(presence.PeopleOptions{Queue: e.backends.Queue, Wire: e.peopleWire})
	if err != nil {
		return fmt.Errorf("engine: %w", err)
	}
	if err = people.Start(ctx); err != nil {
		return fmt.Errorf("engine: %w", err)
	}
	e.people = people
	return nil
}

// stopPresence tells the fleet this node's members left and ends the hub and
// who is using the dashboard, before the broker closes.
func (e *Engine) stopPresence(ctx context.Context) {
	if e.presence != nil {
		e.presence.Stop(context.WithoutCancel(ctx))
	}
	if e.people != nil {
		e.people.Stop(context.WithoutCancel(ctx))
	}
}

// Presence is this node's presence hub, or nil on an engine with no broker.
func (e *Engine) Presence() *presence.Hub { return e.presence }

// PeopleUsing is who is using the dashboard, on any node, or nil where [Engine.Presence] is.
func (e *Engine) PeopleUsing() *presence.People { return e.people }

// PresenceDomain is the key domain this node's presence frames are sealed
// under, for the gate that holds every channel's apart.
func (e *Engine) PresenceDomain() string { return e.presenceWire.Domain() }

// ArtifactDataToolDeps are the datastore tools' own half on this node: the
// datastore through the estate router and this node's turn guardrail. The
// tools act only beside the artifacts tools' half ([ArtifactToolDeps]), which
// carries the presence hub and is the zero value where the node takes no
// artifact uploads, so they are served exactly where those are.
func ArtifactDataToolDeps(e *Engine) builtin.ArtifactDataDeps {
	if e == nil || e.router == nil {
		return builtin.ArtifactDataDeps{}
	}
	return builtin.ArtifactDataDeps{Store: e.router.ArtifactData(), Turns: e.dataTurns}
}
