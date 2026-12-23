package stream

import (
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/iam"
)

// atDashboards is whom sockets said are using them, in order.
type atDashboards struct {
	mu   sync.Mutex
	told []uuid.UUID
}

func (a *atDashboards) Using(person uuid.UUID) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.told = append(a.told, person)
}

func (a *atDashboards) said() []uuid.UUID {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.told)
}

// A SOCKET SAYS ITS OWN PERSON IS AT THE DASHBOARD, each time its page does and
// never because it is open: whoever is told of it leaves that person's devices
// alone. A frame names nobody, and one that tries to changes nothing.
//
// Mutations: note the person as the socket opens; take the id off the frame;
// drop the case, and everybody is told on their phone what they are looking at.
func TestASocketSaysItsOwnPersonIsAtTheDashboard(t *testing.T) {
	t.Parallel()
	svc, at := newDecidingService(t, authz.NoChart{}), &atDashboards{}
	svc.people = at
	ana, bob := person("ana"), person("bob")
	s := serve(t, svc, socketCase{principal: ana, opened: sessionOf(ana), decide: resolvedAs(ana)})
	s.open(t)
	if got := at.said(); len(got) != 0 {
		t.Fatalf("a dashboard nobody touched says it is used by %v", got)
	}
	s.write(t, map[string]any{"kind": "in_use"})
	s.write(t, map[string]any{"kind": "in_use", "person": bob.ID.String(), "id": 7})
	s.open(t)
	if got := at.said(); !slices.Equal(got, []uuid.UUID{ana.ID, ana.ID}) {
		t.Errorf("ana's socket says the dashboard is used by %v, want ana (%s) twice", got, ana.ID)
	}
}

// ONLY A PERSON IS AT A DASHBOARD: a seat's or a machine's socket has no devices
// to leave alone, and one on a node with no broker has nobody to tell. The socket
// goes on working in each case.
//
// Mutation: note whoever the socket was opened as, or call a hub that is not there.
func TestNobodyButAPersonIsAtTheDashboard(t *testing.T) {
	t.Parallel()
	for _, kind := range []iam.Kind{iam.KindSeat, iam.KindMachine, iam.KindEngine} {
		svc, at := newDecidingService(t, authz.NoChart{}), &atDashboards{}
		svc.people = at
		p := person("ana")
		p.Kind = kind
		s := serve(t, svc, socketCase{principal: p, opened: sessionOf(p), decide: resolvedAs(p)})
		s.write(t, map[string]any{"kind": "in_use"})
		s.open(t)
		if got := at.said(); len(got) != 0 {
			t.Errorf("a %s is said to be using the dashboard: %v", kind, got)
		}
	}
	ana := person("ana")
	s := serve(t, newDecidingService(t, authz.NoChart{}),
		socketCase{principal: ana, opened: sessionOf(ana), decide: resolvedAs(ana)})
	s.write(t, map[string]any{"kind": "in_use"})
	s.open(t)
}
