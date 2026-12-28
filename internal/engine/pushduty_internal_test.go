package engine

import (
	"context"
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
)

// dutyMember is a member of backend's fleet as far as a duty's lease goes.
func dutyMember(t *testing.T, backend coord.Backend, id string, mode statelog.MaintenanceMode) *Engine {
	t.Helper()
	n, err := node.New(node.Config{Queue: memory.New(), Coord: backend, NodeID: id, Owner: id + ":1",
		Seats: func() []placement.Seat { return nil },
		Turn:  func(context.Context, string, []*events.Event) queue.Result { return queue.Ack() }})
	if err != nil {
		t.Fatal(err)
	}
	return &Engine{mode: mode, node: n, backends: &Backends{Coord: backend},
		profile: placement.NodeProfile{ID: id, Roles: placement.Roles(placement.RoleIngress)}}
}

// ONE NODE TELLS PEOPLE WHAT IS NEW, and only one fit to: a node in a mode that
// writes nothing never asks for the lease, whatever its roles, and one that
// stops being fit gives it back at once.
//
// Mutation: claim it whatever the node's mode, or keep it once unfit.
func TestTheLeaseOnTellingPeopleIsAFitNodes(t *testing.T) {
	t.Parallel()
	ctx, backend := t.Context(), coordmemory.New()
	first, second := dutyMember(t, backend, "a", statelog.ModeNormal), dutyMember(t, backend, "b", statelog.ModeNormal)
	idle := dutyMember(t, backend, "c", statelog.ModeMaintenance)
	for _, c := range []struct {
		name string
		node *Engine
		want bool
	}{{"a node in maintenance", idle, false}, {"a node in service", first, true}, {"its peer", second, false}} {
		held, err := c.node.PushClaim()(ctx)
		if err != nil || held != c.want {
			t.Errorf("%s holds the lease %t (%v), want %t", c.name, held, err, c.want)
		}
	}

	claim := first.PushClaim()
	if held, err := claim(ctx); err != nil || !held {
		t.Fatalf("the holder's renewal: %t, %v", held, err)
	}
	first.mode = statelog.ModeMaintenance
	if held, err := claim(ctx); err != nil || held {
		t.Errorf("a holder that writes nothing any more holds it still: %t, %v", held, err)
	}
	if lease, err := backend.Get(ctx, coord.WorkerResource(pushDutyName)); err != nil || lease != nil {
		t.Errorf("the lease was not given back: %+v, %v", lease, err)
	}
	if held, err := second.PushClaim()(ctx); err != nil || !held {
		t.Errorf("its peer does not take it: %t, %v", held, err)
	}
}
