package engine

import (
	"cmp"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A LAUNCH SIGNS IN AS ITS ENTRY STANDS ONCE IT HAS WAITED ([entryNow]). A key
// replaced meanwhile is the new one, and the job's record names that sign-in, so a
// run that spends its plan sits the entry out. One taken out or re-routed ends a
// first launch before its box, named with no address or key and classed as no
// fault of the configuration. A relaunch, with a person's answer or a round sent
// back, goes on under the entry as its turn had it, key and route together.
//
// Not parallel: it reads the process-wide logger. Mutations, each red: hand over
// the launch's own entry; the running one's whatever its route; record the
// sign-in the request was built with; end a relaunch; let one go on under the
// new route; read a company with no entry left as no change.
func TestALaunchSignsInAsItsEntryStandsOnceItsWaitsAreOver(t *testing.T) {
	const oldURL, newURL = "https://gateway-a.example.com/v1", "https://gateway-b.example.com/v1"
	entry := func(t *testing.T, key, url, token string) (*Company, *org.Role) {
		return chainCompany(t, chainMember{key: key, agent: "claude-code", model: "claude-golden",
			env: map[string]string{"ANTHROPIC_BASE_URL": url, "GATEWAY_API_KEY": token}})
	}
	for name, tc := range map[string]struct {
		// key, url and token are the running company's entry's.
		key, url, token string
		same            bool
		happened        string
	}{
		"its key alone changed":     {key: "plan", url: oldURL, token: "key-now", same: true},
		"its key and route changed": {key: "plan", url: newURL, token: "key-now", happened: "was changed to another"},
		"it was taken out":          {key: "other", url: oldURL, token: "key-now", happened: "was taken out"},
		"every entry was taken out": {happened: "was taken out"},
	} {
		for launch, relaunched := range map[string]*runner.Continuation{
			"a first launch": nil, "a relaunch with an answer": {SessionID: "sess-ask", Brief: "use main"}, "a relaunch sent back": {},
		} {
			t.Run(name+", "+launch, func(t *testing.T) {
				logs := captureEngineLogs(t)
				c, seat := entry(t, "plan", oldURL, "key-before")
				e, jobs := launchRig(t, c, bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
					Material: runtoken.OneKey("k", "test-key"), BaseURL: "https://engine.example.com"}))
				l := launcherOn(e, c, seat, "t1")
				resumed := launch != "a first launch"
				if resumed {
					if _, err := l.LaunchExecutor(t.Context(), launchRequest(l, nil)); err != nil {
						t.Fatalf("the turn's first launch: %v", err)
					}
					l = launcherOn(e, c, seat, "t1")
					l.relaunchRefusedIn = &sandbox.BudgetWindow{}
				}
				now, _ := entry(t, cmp.Or(tc.key, "none"), cmp.Or(tc.url, oldURL), tc.token)
				if tc.key == "" {
					now.Models = nil
				}
				now.catalogue = c.catalogue
				e.epoch.current.Store(now)

				req := launchRequest(l, nil)
				if resumed && relaunched.Brief != "" {
					req.Continue = relaunched
				}
				_, err := l.LaunchExecutor(t.Context(), req)
				started := jobs.Started()
				if !tc.same && !resumed {
					if err == nil || len(started) != 0 {
						t.Fatalf("the launch answered %v over %d jobs, want a refusal and none", err, len(started))
					}
					said := err.Error()
					if !strings.Contains(said, "providers.llm.plan "+tc.happened) || strings.Contains(said, "gateway-") ||
						strings.Contains(said, "key-") {
						t.Errorf("the refusal says %q, want the entry and what happened to it, and no address or key", said)
					}
					if why, classed := sandbox.WhyOf(err); classed {
						t.Errorf("the refusal is classed %q, which counts it toward the seat's pause", why)
					}
					if box := directBoxes(t, c).Box("box-1"); box != nil {
						t.Error("a refused launch made its box")
					}
					return
				}
				if err != nil {
					t.Fatalf("LaunchExecutor: %v", err)
				}
				token, signedIn := "key-now", now
				if !tc.same {
					token, signedIn = "key-before", c
				}
				env := started[len(started)-1].Env
				if env["ANTHROPIC_BASE_URL"] != oldURL || env["GATEWAY_API_KEY"] != token {
					t.Errorf("the job signs in at %q with %q, want %q with %q, both of one revision",
						env["ANTHROPIC_BASE_URL"], env["GATEWAY_API_KEY"], oldURL, token)
				}
				row, found, err := e.sandbox.Load().pending.Get(t.Context(), "t1")
				if err != nil || !found || row.Ending != nil || row.Status != sandbox.StatusLaunching {
					t.Fatalf("the run's row: %+v, found %v (%v); want it launched and not ended", row, found, err)
				}
				if want := string(planOf(t, signedIn).SignInID()); want == "" || row.Launch.SignInID != want {
					t.Errorf("the job's record names the sign-in %q, want %q, the one it was handed", row.Launch.SignInID, want)
				}
				if warned := len(logs.about("sandbox_relaunch_on_a_replaced_entry", "provider_key", "plan")); (warned == 1) == tc.same {
					t.Errorf("a relaunch on a replaced entry was told %d times", warned)
				}
				if !tc.same {
					return
				}
				e.noteRunEnded(t.Context(), now, row, sandbox.RunEnding{Error: "You've hit your 5-hour limit",
					Text:  "You've hit your 5-hour limit",
					Event: `{"type":"result","is_error":true,"api_error_status":429,"result":"You've hit your 5-hour limit"}`,
					At:    time.Now()})
				if state := planOf(t, now).Plan().State(time.Now()); len(state.SittingOut) == 0 {
					t.Errorf("a run that spent the entry's plan did not sit it out: %+v", state)
				}
			})
		}
	}
}

// directBoxes is c's double for the direct cell, which its launches make boxes on.
func directBoxes(t *testing.T, c *Company) *sandbox.FakeProvider {
	t.Helper()
	p, err := c.catalogue.Provider(sandbox.Direct)
	if err != nil {
		t.Fatalf("the direct cell: %v", err)
	}
	fake, ok := p.(*sandbox.FakeProvider)
	if !ok {
		t.Fatalf("the direct cell is a %T, want the double", p)
	}
	return fake
}
