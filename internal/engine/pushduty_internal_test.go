package engine

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// dutyMember is a data node of backend's fleet as far as a duty's lease goes, and what has its copy
// of the company's rows go out of service, or come back.
func dutyMember(t *testing.T, backend coord.Backend, id string) (e *Engine, out func(bool)) {
	t.Helper()
	n, err := node.New(node.Config{Queue: memory.New(), Coord: backend, NodeID: id, Owner: id + ":1",
		Seats: func() []placement.Seat { return nil },
		Turn:  func(context.Context, string, []*events.Event) queue.Result { return queue.Ack() }})
	if err != nil {
		t.Fatal(err)
	}
	view, now := staleView(t)
	var wrong atomic.Bool
	e = dataNodeOver(t, view, now, func(context.Context, *core) copyVerdict {
		if wrong.Load() {
			return wrongOn(trackerName, iamdomain.Domain{}.Name())
		}
		return soundCopy()
	})
	e.node, e.backends.Coord = n, backend
	e.profile = placement.NodeProfile{ID: id, Roles: placement.Roles(placement.RoleIngress)}
	out = func(is bool) {
		wrong.Store(is)
		e.local.mu.Lock()
		e.local.slot = verdictSlot{}
		e.local.mu.Unlock()
		judged(t.Context(), e.local, trackerName)
	}
	out(false)
	return e, out
}

// ONE NODE TELLS PEOPLE WHAT IS NEW, and only one fit to: a node whose copy of the
// company's rows is out of service never asks for the lease, whatever its roles, and
// one that stops being fit gives it back at once.
//
// Mutation: claim it whatever the node's copy is, or keep it once unfit.
func TestTheLeaseOnTellingPeopleIsAFitNodes(t *testing.T) {
	t.Parallel()
	ctx, backend := t.Context(), coordmemory.New()
	unfit, out := dutyMember(t, backend, "a")
	out(true)
	first, out := dutyMember(t, backend, "b")
	second, _ := dutyMember(t, backend, "c")
	for _, c := range []struct {
		name string
		node *Engine
		want bool
	}{{"a node whose copy is out of service", unfit, false}, {"a node in service", first, true}, {"its peer", second, false}} {
		held, err := c.node.PushClaim()(ctx)
		if err != nil || held != c.want {
			t.Errorf("%s holds the lease %t (%v), want %t", c.name, held, err, c.want)
		}
	}

	claim := first.PushClaim()
	if held, err := claim(ctx); err != nil || !held {
		t.Fatalf("the holder's renewal: %t, %v", held, err)
	}
	out(true)
	if held, err := claim(ctx); err != nil || held {
		t.Errorf("a holder whose copy is out of service holds it still: %t, %v", held, err)
	}
	if lease, err := backend.Get(ctx, coord.WorkerResource(pushDutyName)); err != nil || lease != nil {
		t.Errorf("the lease was not given back: %+v, %v", lease, err)
	}
	if held, err := second.PushClaim()(ctx); err != nil || !held {
		t.Errorf("its peer does not take it: %t, %v", held, err)
	}
}
