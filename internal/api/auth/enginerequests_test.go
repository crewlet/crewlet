package auth_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// theAdvisor is the principal the engine's own requests are made as.
func theAdvisor() iam.Principal {
	return iam.Principal{ID: uuid.New(), Login: "engine:advisor", Kind: iam.KindEngine,
		Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantAdmin}}
}

func ownRequests(t *testing.T, h http.Handler) (*auth.EngineRequests, iam.Principal) {
	t.Helper()
	as := theAdvisor()
	own, err := auth.NewEngineRequests(as)
	if err != nil {
		t.Fatal(err)
	}
	if err := own.Bind(h); err != nil {
		t.Fatal(err)
	}
	return own, as
}

// THE ENGINE'S OWN REQUEST IS THE ENGINE, AND NOTHING OFF THE WIRE EVER IS.
//
// Sent in process, a request reaches its handler as the principal it was built
// for, recorded as the system and under that name, presenting no credential, on
// a node with a development principal too. The same request over the wire is
// nobody, whatever name its bearer spells. What a handler sends on from inside
// one is its own sender's: the mark stays with the request it was put on.
//
// Mutation: resolve the engine's request after the development principal, mark
// it by a header, or keep the caller's context for the request, and a case here
// is somebody else.
func TestTheEnginesOwnRequestIsTheEngineAndNothingOffTheWireIs(t *testing.T) {
	t.Parallel()
	rig := newAssistRig(t)
	own, as := ownRequests(t, rig.handler)
	call := exec.Request{Method: http.MethodPost, Path: "/llm/providers/fast/retry", Body: []byte(`{}`)}
	var nested served
	var recorded iam.Actor
	g := rig.mustDerive(readRequest())
	rig.answerOf = func(w http.ResponseWriter, r *http.Request) {
		recorded = auth.AttributionOf(r.Context())
		if r.URL.Path == call.Path {
			outer := rig.seen()
			_, _ = rig.disp.Do(r.Context(), g, get("/agents"))
			nested = rig.seen()
			rig.mu.Lock()
			rig.last = outer
			rig.mu.Unlock()
			recorded = auth.AttributionOf(r.Context())
		}
		w.WriteHeader(http.StatusAccepted)
	}
	resp, err := own.Do(t.Context(), call)
	if err != nil || resp.Status != http.StatusAccepted {
		t.Fatalf("the engine's own request answered %+v (%v)", resp, err)
	}
	saw := rig.seen()
	if !saw.ran || saw.how != iam.Resolved || saw.principal.ID != as.ID || saw.principal.Kind != iam.KindEngine ||
		saw.body != `{}` || saw.header.Get("Authorization") != "" || saw.header.Get("Cookie") != "" {
		t.Errorf("the handler saw %+v, want the engine with no credential", saw)
	}
	if want := (iam.Actor{Name: "engine:advisor", Kind: iam.ActorSystem, OperatorID: "engine:advisor"}); recorded != want {
		t.Errorf("the request is recorded as %+v, want %+v", recorded, want)
	}
	if nested.principal.Kind != iam.KindPerson {
		t.Errorf("a request the handler sent on was made as %+v, want its own sender's person", nested.principal)
	}

	rig.answerOf = nil
	for _, bearer := range []string{"", "engine:advisor", as.ID.String()} {
		wire := httptest.NewRequest(call.Method, call.Path, nil)
		wire.Header = saw.header.Clone()
		wire.RemoteAddr = saw.remote
		if bearer != "" {
			wire.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		rig.handler.ServeHTTP(rec, wire)
		if got := rig.seen(); rec.Code != http.StatusUnauthorized || got.ran {
			t.Errorf("the same request over the wire with the bearer %q answered %d and ran %v", bearer,
				rec.Code, got.ran)
		}
	}

	b := devBootstrap(t)
	dev, err := auth.NewDevPrincipal("alice", &b)
	if err != nil {
		t.Fatal(err)
	}
	var who iam.Principal
	guarded := auth.New(&b, fleettime.New(nil, nil)).WithDevPrincipal(dev).Middleware(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { who, _ = auth.Caller(w, r) }))
	developed, _ := ownRequests(t, guarded)
	if _, err := developed.Do(t.Context(), call); err != nil || who.Kind != iam.KindEngine {
		t.Errorf("beside a development principal the engine's own request was made as %+v (%v)", who, err)
	}
}

// THE ENGINE'S OWN REQUESTS REACH NO SURFACE A GRANT IS REFUSED, AND NO PATH NO
// ROW DECIDES: each is refused before the handler runs. And a sender is built
// for the engine alone, bound once, and sends nothing before it is.
//
// Mutation: drop the path check, or the kind's, and this goes red.
func TestTheEnginesOwnRequestsAreBounded(t *testing.T) {
	t.Parallel()
	ran := []string{}
	own, _ := ownRequests(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		ran = append(ran, r.URL.Path)
	}))
	for _, path := range []string{"/auth/login", "/ws/events", "/webhooks/github", "/operator/mcp",
		"/assistant/conversations", "/operate/account", "/git/PAY/site.git/info/refs", "/health", "/"} {
		if _, err := own.Do(t.Context(), exec.Request{Method: http.MethodPost, Path: path}); !errors.Is(err, auth.ErrNoEngineRoute) {
			t.Errorf("%s answered %v, want it refused as no route of the engine's own", path, err)
		}
	}
	if _, err := own.Do(t.Context(), get("/agents")); err != nil || !slices.Equal(ran, []string{"/agents"}) {
		t.Errorf("the handler ran for %v (%v), want the one guarded path", ran, err)
	}
	if err := own.Bind(http.NotFoundHandler()); err == nil {
		t.Error("the sender was bound twice")
	}

	person, machine, through, nameless := theAdvisor(), theAdvisor(), theAdvisor(), theAdvisor()
	person.Kind, person.Login = iam.KindPerson, "ana.admin"
	machine.Kind, machine.Login = iam.KindMachine, "ci:release"
	through.Via, nameless.Login = iam.MachineTokenName(uuid.Must(uuid.NewV7()).String()), ""
	for name, p := range map[string]iam.Principal{"a person": person, "a machine": machine,
		"the engine through a credential": through, "the engine naming nothing": nameless} {
		if _, err := auth.NewEngineRequests(p); err == nil {
			t.Errorf("a sender was built for %s", name)
		}
	}
	unbound, err := auth.NewEngineRequests(theAdvisor())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unbound.Do(t.Context(), get("/agents")); !errors.Is(err, auth.ErrUnbound) {
		t.Errorf("a sender bound to nothing answered %v", err)
	}
	if err := unbound.Bind(nil); err == nil {
		t.Error("a sender was bound to no handler")
	}
}
