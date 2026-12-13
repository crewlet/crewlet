package authz_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// A PERSON'S GESTURE ABOUT A SEAT IS ADMITTED ON THEIR OWN RECORD, before the
// handler has read the seat.
//
// authz.CallersOwnRecord names the record a caller's verb is decided on: a
// bound person's seat, an unbound person's login, a machine token's owner's
// seat and a credential acting as itself by its login. A route mounted on it
// admits each by the verb's self arm, and an agent seat is still refused the
// human-only verb. Mutation: name an empty owner, and every caller is refused
// as naming no record.
func TestAPersonsGestureAboutASeatIsAdmittedOnTheirOwnRecord(t *testing.T) {
	t.Parallel()
	bound := person("jane.doe")
	bound.Seat = "cto"
	token := person("ana.ruiz")
	token.Seat, token.Via = "ops-lead", iam.MachineTokenName(uuid.NewString())
	policy := authz.Policy{Action: authz.ActionToolsApprove, Object: authz.CallersOwnRecord}
	guard := authz.ContextGuard(authz.NoChart{}, fleettime.New(nil, nil))
	mux := http.NewServeMux()
	ran := 0
	if err := authz.NewRouter(mux, guard, fleettime.New(nil, nil)).Handle("GET /approvals/{id}", policy,
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			ran++
			w.WriteHeader(http.StatusOK)
		})); err != nil {
		t.Fatal(err)
	}
	as := func(p iam.Principal) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "http://x/approvals/a1", nil)
		return r.WithContext(iam.WithPrincipal(r.Context(), p))
	}
	for _, c := range []struct {
		name  string
		p     iam.Principal
		owner string
	}{
		{"a person bound to a seat, by the seat", bound, "cto"},
		{"a person bound to none, by their login", person("sam.lee"), "sam.lee"},
		{"a machine token, by its owner's seat", token, "ops-lead"},
		{"a credential acting as itself, by its login", machine("ci-bot"), "ci-bot"},
	} {
		if got := authz.CallersOwnRecord(as(c.p)); got.Kind != authz.KindPerson || got.Owner != c.owner {
			t.Errorf("%s: the caller's own record is %s %q, want person %q", c.name, got.Kind,
				got.Owner, c.owner)
		}
		if d := guard(as(c.p), policy); !d.Allowed || d.Reason != authz.ReasonSelf {
			t.Errorf("%s: decided %+v, want admitted as self", c.name, d)
		}
		before := ran
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, as(c.p))
		if rec.Code != http.StatusOK || ran != before+1 {
			t.Errorf("%s: the route answered %d and ran its handler %d time(s), want it "+
				"admitted once", c.name, rec.Code, ran-before)
		}
	}

	before := ran
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, as(seat("eng")))
	if body := envelope(t, rec); rec.Code != http.StatusForbidden ||
		body[authz.DetailReason] != string(authz.ReasonSeatRefused) || ran != before {
		t.Errorf("an agent seat on its own record answered %d %v, want refused as a seat "+
			"before the handler", rec.Code, body)
	}
}
