package builtin_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// A TOOL A ROUTED REQUEST CALLS IS DECIDED ON THE READING ITS ROUTE PINNED
// ([authz.DecidedAt]), not on the gate's own clock. A person whose proof is
// fresh when the route decides and lapsed the moment after is still admitted
// to a step-up verb on the routed context, and the SAME principal on a
// context no route decided is refused for a stale proof.
//
// Mutation: decide [builtin.Decide] on its own clock again and the routed
// call is refused step_up.
func TestAToolGateDecidesARoutedRequestOnItsRoutesReading(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	var at atomic.Pointer[time.Time]
	set := func(v time.Time) { at.Store(&v) }
	set(t0)
	clock := fleettime.New(func() time.Time { return *at.Load() }, nil)
	gate := builtin.Decide(authz.NoChart{}, clock)
	person := iam.Principal{
		ID: uuid.Must(uuid.NewV7()), Kind: iam.KindPerson, Login: "jane.doe",
		Seat: "jane", Stage: iam.StageActive,
		Grants: []iam.Grant{iam.GrantAdmin}, ReauthAt: clock.Proved().Lapse(time.Hour),
	}
	set(t0.Add(time.Hour - time.Second))
	routed := false
	var routedErr error
	mux := http.NewServeMux()
	router := authz.NewRouter(mux, func(*http.Request, authz.Policy) authz.Decision {
		return authz.Decision{Allowed: true, Reason: authz.ReasonEverybody}
	}, clock)
	err := router.Handle("POST /worklet/items", authz.Policy{Action: authz.ActionConfigWrite},
		http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			routed = true
			// THE MOMENT AFTER: the proof has lapsed on the gate's clock.
			set(t0.Add(time.Hour + time.Second))
			routedErr = gate(iam.WithPrincipal(r.Context(), person),
				authz.ActionConfigWrite, authz.Object{})
		}))
	if err != nil {
		t.Fatal(err)
	}
	mux.ServeHTTP(httptest.NewRecorder(),
		httptest.NewRequest(http.MethodPost, "/worklet/items", nil))
	if !routed {
		t.Fatal("the route never reached its handler, so nothing was asked")
	}
	if routedErr != nil {
		t.Errorf("a step-up verb asked of the tool gate on a request routed while "+
			"its proof was fresh = %v, want the admission its route made", routedErr)
	}
	unroutedErr := gate(iam.WithPrincipal(context.Background(), person),
		authz.ActionConfigWrite, authz.Object{})
	var refused *builtin.DecisionRefused
	if !errors.As(unroutedErr, &refused) || refused.Decision.Reason != authz.ReasonStepUp {
		t.Errorf("the same lapsed proof on a context no route decided = %v, want "+
			"a refusal for a stale proof — without it this case cannot tell the "+
			"route's reading from the gate's own", unroutedErr)
	}
}
