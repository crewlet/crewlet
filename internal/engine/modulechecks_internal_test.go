package engine

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// A CONNECTION'S CHECKS STAND BESIDE THE BUILT-IN ONES for a plan and for a
// watch, sent with the company's key as it is now, and go the moment the
// connection does. Two connections to one module have the checks each its own.
func TestAModulesChecksAreTheConnections(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "sk-1" {
			w.WriteHeader(http.StatusUnauthorized)
		}
		fmt.Fprint(w, `{"team": {"name": "Acme"}, "state": "open"}`)
	}))
	defer srv.Close()
	const queue = `
checks:
  queue:
    about: What a queue is doing.
    needs: Read queues
    args: {queue: {from: {setting: tags}}}
    get: "{company.url}/api/queues/{args.queue}"
    fields: {state: state}
`
	one := fmt.Sprintf(`  desk: {settings: {url: %q, key: "${DESK_KEY}", tags: [vip]}}`+"\n", srv.URL)
	two := fmt.Sprintf(`  desk_eu: {module: desk, settings: {url: %q, key: old, tags: [late]}}`+"\n", srv.URL)
	e := connectedEngine(t, "integrations:\n"+one)
	for _, c := range []struct {
		name, integrations string
		offered            []string
		reads              bool
	}{
		// THE SECOND ONE'S KEY IS DEAD, so its check is offered to nobody.
		{"two connections", "integrations:\n" + one + two, []string{"desk.queue"}, true},
		{"none", "", nil, false},
	} {
		runs(t, e, c.integrations, moduletest.Desk+queue)
		for _, seat := range []string{"", "ada"} {
			held, err := e.checkReads()(t.Context(), seat, true)
			if err != nil {
				t.Fatal(err)
			}
			var offered []string
			for _, p := range held.Bounds.Probes {
				offered = append(offered, p.Integration+"."+p.Name)
			}
			if !slices.Equal(offered, c.offered) {
				t.Errorf("%s, %q: offers %q, want %q", c.name, seat, offered, c.offered)
			}
			run, err := e.checkReads()(t.Context(), seat, false)
			if err != nil {
				t.Fatal(err)
			}
			spec := check.Spec{Kind: check.KindVendorProbe, Integration: "desk", Probe: "queue",
				Target: map[string]string{"queue": "vip"}, Cond: check.Condition{Op: check.OpEquals, Value: "open"}}
			if err := spec.Validate(held.Bounds); (err == nil) != c.reads {
				t.Errorf("%s, %q: the check is held to %v", c.name, seat, err)
			}
			got, err := check.Evaluate(t.Context(), spec, check.Env{Probes: run.Probes, Probers: run.Probers}, nil)
			if (got.Outcome == check.OutcomePassed) != c.reads {
				t.Errorf("%s, %q: came to %+v, %v", c.name, seat, got, err)
			}
			spec.Target["queue"] = "late"
			if err := spec.Validate(held.Bounds); err == nil {
				t.Errorf("%s, %q: one connection's check reads another's queue", c.name, seat)
			}
		}
	}
}

// A MODULE'S VENDOR THAT ASKS TO WAIT is waited for, as a built-in one is.
func TestAWatchWaitsForAModulesVendor(t *testing.T) {
	t.Parallel()
	for outcome, want := range map[module.Outcome]bool{module.Busy: true, module.Down: false, module.Refused: false} {
		if got := watchRateLimited(fmt.Errorf("check: %w", &call.Error{Outcome: outcome})); got != want {
			t.Errorf("%s is a rate limit: %v", outcome, got)
		}
	}
}
