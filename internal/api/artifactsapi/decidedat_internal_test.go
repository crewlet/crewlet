package artifactsapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// A ROUTED REQUEST IS DECIDED ON ITS ROUTE'S READING, AND A CALL NO ROUTE
// DECIDED ON ONE READING OF THE GATE'S CLOCK.
//
// The purge route admits on a recent proof and the handler decides the purge
// again once it has read the artifact's head; on the gate's live clock a proof
// that lapsed in between refused, as stale, the purge the route had just
// admitted. A tool reaches the same gate with no route in front of it, and
// there the gate's clock is read once. Here the clock moves a minute at every
// read. Mutation: decide on g.Clock whatever the context carries and the
// routed half fails; decide on it unpinned and the unrouted half does.
func TestAGateDecidesARoutedRequestOnItsRoutesReading(t *testing.T) {
	t.Parallel()
	var reads atomic.Int64
	start := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	clock := fleettime.New(func() time.Time {
		return start.Add(time.Duration(reads.Add(1)) * time.Minute)
	}, nil)
	g := Gate{Clock: clock}
	at := g.decidedAt(context.Background())
	if first, second := at.Started(), at.Started(); !first.Equal(second) {
		t.Errorf("a call no route decided read %s then %s: two readings",
			first.Shown(), second.Shown())
	}

	mux := http.NewServeMux()
	router := authz.NewRouter(mux, func(*http.Request, authz.Policy) authz.Decision {
		return authz.Decision{Allowed: true, Reason: authz.ReasonGrant}
	}, clock)
	var routed, decided fleettime.Started
	var stamped bool
	if err := router.Handle("POST /artifacts/{id}/purge",
		authz.Policy{Action: authz.ActionArtifactPurge},
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			on, ok := authz.RouteInstant(r.Context())
			if stamped = ok; ok {
				routed = on.Started()
			}
			decided = g.decidedAt(r.Context()).Started()
		})); err != nil {
		t.Fatal(err)
	}
	mux.ServeHTTP(httptest.NewRecorder(),
		httptest.NewRequest(http.MethodPost, "/artifacts/a/purge", nil))
	if !stamped {
		t.Fatal("the route pinned no reading on the request it admitted")
	}
	if !decided.Equal(routed) {
		t.Errorf("a routed purge is decided on %s, want the route's %s",
			decided.Shown(), routed.Shown())
	}
}
