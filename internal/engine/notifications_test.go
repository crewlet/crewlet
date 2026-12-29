package engine_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// The registry is DERIVED from one org, so an apply must build a new one: a
// reused one resolves parties against an org no longer running, and a seat an
// apply added stays unreachable with nothing failing.
func TestThePartyRegistryFollowsTheAppliedCompany(t *testing.T) {
	t.Parallel()
	e := newEngine(t, engine.Options{Company: moduletest.CompanyAtDesk(t, founderAtDesk("u-founder"))})

	reg := e.Registry()
	if reg == nil {
		t.Fatal("the engine indexed no parties")
	}
	for _, handle := range []string{"ceo", "cto", "founder"} {
		if _, ok := reg.ByHandle(handle); !ok {
			t.Errorf("%s is not addressable", handle)
		}
	}
	// A human seat's declared contact ids resolve to the seat, not a stranger.
	if p, ok := reg.ByExternalID("desk", "u-founder"); !ok || p.Handle != "founder" {
		t.Fatalf("the founder's account at the desk resolved to %+v", p)
	}
	if p, _ := reg.ByHandle("founder"); !p.Human {
		t.Fatal("the founder is not marked human")
	}

	// THE APPLY. A new seat must become addressable without a restart.
	grown := parsedCompany(t, companyDoc+`
  - name: Staff Engineer
    handle: staff
    llm: alpha
`)
	if _, _, err := e.Apply(t.Context(), grown, time.Now()); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	if _, ok := e.Registry().ByHandle("staff"); !ok {
		t.Fatal("a seat added by an apply is not addressable")
	}
	// A NEW registry: the old org's answers must not survive the apply.
	if e.Registry() == reg {
		t.Fatal("the apply reused the previous registry")
	}
}

// A node with no company (`crewlet validate`, or one that has applied no
// revision) answers "nobody matches" rather than panicking.
func TestARegistryIsNeverNil(t *testing.T) {
	t.Parallel()
	e := newEngine(t, engine.Options{})
	if got := e.Registry(); got == nil {
		t.Fatal("Registry returned nil")
	}
	// With no chat backend the driver set is EMPTY, not nil, so a turn
	// reports its phase without asking about this node's wiring.
	driver := e.Status()
	if driver == nil {
		t.Fatal("Status returned nil")
	}
	if got := driver.Backends(); len(got) != 0 {
		t.Fatalf("a company with no chat backend drives %v", got)
	}
	session := driver.Begin(
		context.Background(), "ceo", "turn-1", "plan", map[string]string{
			"transport": "slack", "channel": "C1", "ts": "p1",
		})
	if session != nil {
		t.Fatal("a company with no chat backend raised an indicator")
	}
	// And every method on that nil session is a no-op.
	session.Phase("execute")
	session.End(context.Background(), false)
}

// The valve is FLEET-WIDE or it is nothing: the loop it exists to catch
// bounces between nodes, so a per-process substitute would report a limit it
// is not enforcing.
func TestTheValveIsOffWithoutAStore(t *testing.T) {
	t.Parallel()
	// The default engine has a store, so the valve is available; what is
	// held is that the cap is read LIVE off the epoch, not captured, so an
	// apply changes it without a restart.
	e := newEngine(t, engine.Options{})
	if got := e.Company().Config.NotificationRateLimit; got != 0 {
		t.Fatalf("the shipped default cap is %d, want off", got)
	}

	limited := parsedCompany(t, strings.Replace(companyDoc,
		"name: Acme", "name: Acme\nnotification_rate_limit: 5", 1))
	if _, _, err := e.Apply(t.Context(), limited, time.Now()); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got := e.Company().Config.NotificationRateLimit; got != 5 {
		t.Fatalf("the applied cap is %d, want 5", got)
	}
}

// A COMPANY WITH NO KNOWLEDGE BACKEND ANSWERS A NIL INTERFACE, not a typed
// nil: consumers check `searcher == nil`, and a typed nil passes it and
// answers as though a search found nothing. A company that declares nothing
// runs Doclet, so `backend: none` is how it says none.
func TestNoKnowledgeBackendIsANilInterface(t *testing.T) {
	t.Parallel()
	doc := companyDoc + `
knowledge:
  backend: none
`
	e := newEngine(t, engine.Options{Company: parsedCompany(t, doc)})
	if err := e.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := e.Knowledge(); got != nil {
		t.Fatalf("a company with no knowledge base got %T", got)
	}
}

// A COMPANY THAT DECLARES NOTHING RUNS DOCLET, its searcher this node's own
// index: the default almost every company runs, where a nil Knowledge() would
// leave every seat no search tool.
func TestTheDefaultKnowledgeBackendIsDoclet(t *testing.T) {
	t.Parallel()
	e := newEngine(t, engine.Options{})
	if err := e.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	searcher := e.Knowledge()
	if searcher == nil {
		t.Fatal("a company that declares no backend got no searcher")
	}
	if got := searcher.Backend(); got != doclet.Backend {
		t.Errorf("the default searcher answers for %q, want Doclet's %q", got, doclet.Backend)
	}
}

// ROUTING FOLLOWS THE COMPANY THAT RUNS: a connection routes from the node's start or
// from the apply that brings it, stops with the apply that takes it out, which is the
// gesture after a leaked secret, and routes again once it is back. A parser built once at
// boot would go on waking agents, or never begin to, until a restart.
//
// The first company of a node that booted with none is such an apply, as every company
// created from the dashboard begins: boot starts the inbound edge only for a company it
// has, so the apply must start one.
func TestRoutingFollowsTheAppliedRevision(t *testing.T) {
	t.Parallel()
	for name, booted := range map[string]func(*testing.T) *engine.Engine{
		"booted with it": func(t *testing.T) *engine.Engine {
			return newEngine(t, engine.Options{Company: moduletest.CompanyAtDesk(t, companyDoc)})
		},
		"booted without it":      func(t *testing.T) *engine.Engine { return newEngine(t, engine.Options{}) },
		"booted with no company": unconfiguredEngine,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := booted(t)
			if err := e.Start(t.Context()); err != nil {
				t.Fatalf("Start: %v", err)
			}
			routed := e.RoutedSources()
			if got, want := slices.Contains(routed, "desk"), name == "booted with it"; got != want {
				t.Errorf("at its start the node routes %v", routed)
			}
			// Nil, not empty: an unconfigured node cannot say what routes.
			if (routed == nil) != (name == "booted with no company") {
				t.Errorf("at its start the node says it routes %#v", routed)
			}
			for _, connected := range []bool{true, false, true} {
				next := parsedCompany(t, companyDoc)
				if connected {
					next = moduletest.CompanyAtDesk(t, companyDoc)
				}
				if _, _, err := e.Apply(t.Context(), next, time.Now()); err != nil {
					t.Fatalf("Apply: %v", err)
				}
				if got := e.RoutedSources(); slices.Contains(got, "desk") != connected {
					t.Errorf("with the desk connected = %v, the node routes %v", connected, got)
				}
			}
		})
	}
}
