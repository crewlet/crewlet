package authz

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// movingClock is a fleet clock a test moves by hand, or that moves on its own
// by step at every read.
type movingClock struct {
	mu   sync.Mutex
	at   time.Time
	step time.Duration
}

func (m *movingClock) now() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	at := m.at
	m.at = m.at.Add(m.step)
	return at
}

func (m *movingClock) set(at time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.at = at
}

// A REQUEST IS DECIDED ON THE ONE READING ITS ROUTE PINNED.
//
// The route asks how recently the caller proved who they are, and a handler
// that decides more once the body is read — [Admit], a configuration write's
// parts — asks again. Each on a live clock would find stale, a moment later,
// the proof the route admitted the request on. Here the proof is fresh when
// the route decides and stale the moment after, and the handler's two checks
// (the guard again, and Decide on [DecidedAt]) still admit it. Mutation:
// stamp the live clock in decidedNow, or have DecidedAt return it, and the
// handler's checks refuse.
func TestEveryCheckOfARequestIsDecidedOnItsRoutesReading(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	window := time.Hour
	moving := &movingClock{at: t0}
	clock := fleettime.New(moving.now, nil)
	admin := iam.Principal{
		ID: uuid.Must(uuid.NewV7()), Kind: iam.KindPerson, Login: "jane.doe",
		Seat: "jane", Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantAdmin},
		ReauthAt: clock.Proved().Lapse(window),
	}
	moving.set(t0.Add(window - time.Second))
	p := Policy{Action: ActionConfigWrite}
	guard := ContextGuard(NoChart{}, clock)
	var route, again, onReading Decision
	router := NewRouter(http.NewServeMux(), func(r *http.Request, p Policy) Decision {
		route = guard(r, p)
		// THE MOMENT AFTER: the proof has lapsed on the live clock.
		moving.set(t0.Add(window + time.Second))
		return route
	}, clock)
	handler := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		again = guard(r, p)
		onReading = Decide(r.Context(), admin, p.Action, Object{}, NoChart{}, DecidedAt(r.Context(), clock))
	})
	ctx := iam.WithPrincipal(context.Background(), admin)
	router.wrap(p, handler).ServeHTTP(httptest.NewRecorder(),
		httptest.NewRequestWithContext(ctx, http.MethodPut, "/config", nil))
	if !route.Allowed {
		t.Fatalf("control: the route refused a proof fresh when it decided: %+v", route)
	}
	if !again.Allowed || !onReading.Allowed {
		t.Errorf("the handler's checks of the request the route admitted were %+v and %+v, "+
			"want both admitted on the route's reading", again, onReading)
	}
	if Decide(ctx, admin, p.Action, Object{}, NoChart{}, clock).Allowed {
		t.Error("control: the proof is fresh on the live clock past its window")
	}
}

// A CONTEXT NO ROUTE DECIDED IS DECIDED ON ONE READING OF THE SURFACE'S OWN
// CLOCK: DecidedAt pins it, so two judgements of what it returns agree however
// far the clock has moved between them. Mutation: return own unpinned and the
// two stamps differ.
func TestAContextNoRouteDecidedIsDecidedOnOneReadingOfItsOwnClock(t *testing.T) {
	t.Parallel()
	moving := &movingClock{at: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC), step: time.Minute}
	at := DecidedAt(context.Background(), fleettime.New(moving.now, nil))
	if first, second := at.Started(), at.Started(); !first.Equal(second) {
		t.Errorf("one decision's clock read %s then %s", first.Shown(), second.Shown())
	}
	if _, routed := RouteInstant(context.Background()); routed {
		t.Error("a context no route decided reports a route's reading")
	}
}

// A SURFACE BEHIND ANOTHER ROUTER IS THE SAME REQUEST.
//
// A route's wrapper stamps the request with the reading it is decided on, and
// one mounted behind another router's route keeps the reading the first one
// pinned, so the handler and every guard on the way decide the request on one
// reading, here of a clock that moves at every read. Mutation: stamp the
// request unconditionally and the inner route's reading is its own.
func TestARouteBehindAnotherKeepsTheFirstReading(t *testing.T) {
	t.Parallel()
	moving := &movingClock{at: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC), step: time.Minute}
	clock := fleettime.New(moving.now, nil)
	var outer, inner, handler fleettime.Started
	allow := Decision{Allowed: true, Reason: ReasonEverybody}
	read := func(r *http.Request) fleettime.Started {
		at, ok := RouteInstant(r.Context())
		if !ok {
			t.Error("a routed request carries no route's reading")
			return fleettime.Started{}
		}
		return at.Started()
	}
	final := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { handler = read(r) })
	innerRouter := NewRouter(http.NewServeMux(), func(r *http.Request, _ Policy) Decision {
		inner = read(r)
		return allow
	}, clock)
	outerRouter := NewRouter(http.NewServeMux(), func(r *http.Request, _ Policy) Decision {
		outer = read(r)
		return allow
	}, clock)
	p := Policy{Action: ActionConfigRead}
	wrapped := outerRouter.wrap(p, innerRouter.wrap(p, final))
	wrapped.ServeHTTP(httptest.NewRecorder(),
		httptest.NewRequest(http.MethodGet, "/config", nil))
	if outer.IsZero() || !inner.Equal(outer) || !handler.Equal(outer) {
		t.Errorf("the outer route decided on %s, the inner on %s and the handler read %s: "+
			"one request, three readings", outer.Shown(), inner.Shown(), handler.Shown())
	}
}

// A ROUTER NOBODY GAVE THE FLEET'S TIME SERVES NOTHING ON THE WALL CLOCK: its
// first request panics on the zero clock's read, naming fleettime.New, before
// the guard decides anything. Mutation: default a zero clock to the wall in
// decidedNow and the request is served.
func TestARouterWithNoClockNeverDecidesOnTheWallClock(t *testing.T) {
	t.Parallel()
	guarded := false
	router := NewRouter(http.NewServeMux(), func(*http.Request, Policy) Decision {
		guarded = true
		return Decision{Allowed: true, Reason: ReasonEverybody}
	}, fleettime.Clock{})
	defer func() {
		got, _ := recover().(string)
		if !strings.Contains(got, "fleettime.New") || guarded {
			t.Errorf("a request on a router with no clock recovered %q, guarded %v; want "+
				"a panic naming fleettime.New before any decision", got, guarded)
		}
	}()
	p := Policy{Action: ActionConfigRead}
	router.wrap(p, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(
		httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/config", nil))
}
