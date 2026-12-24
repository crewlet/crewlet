package mcpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/mcpapi"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// fakeRestarter records each restart it is asked for, and refuses the ones
// refusals names.
type fakeRestarter struct {
	refusals map[string]error

	mu    sync.Mutex
	asked []string
}

func (f *fakeRestarter) RestartServer(_ context.Context, name, seat string, mode coord.MCPRestartMode,
	by iam.Actor) (mcpapi.Restart, error) {

	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, string(mode)+" of "+name+"/"+seat+" by "+by.Name)
	if err, refused := f.refusals[name+"/"+seat]; refused {
		return mcpapi.Restart{}, err
	}
	return mcpapi.Restart{Server: name, Seat: seat, Node: "node-a",
		At: time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)}, nil
}

func (f *fakeRestarter) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

// recordedAudit keeps every MCP server gesture published.
type recordedAudit struct {
	mu   sync.Mutex
	rows []types.MCPServerActed
}

func (a *recordedAudit) Publish(_ context.Context, _ string, ev *events.Event) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if row, ok := ev.Data.(*types.MCPServerActed); ok {
		a.rows = append(a.rows, *row)
	}
	return nil
}

func (a *recordedAudit) last(t *testing.T) types.MCPServerActed {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.rows) == 0 {
		t.Fatal("nothing was audited")
	}
	return a.rows[len(a.rows)-1]
}

// restartSurface is the surface over restarter, auditing into audit.
func restartSurface(t *testing.T, restarter mcpapi.Restarter, audit *recordedAudit) *mcpapi.Service {
	t.Helper()
	company, err := config.ParseCompany([]byte("name: Acme\n"))
	if err != nil {
		t.Fatal(err)
	}
	svc, err := mcpapi.New(mcpapi.Options{Clock: fleettime.New(nil, nil), Company: func() *config.Company { return company },
		Registry: &fakeRegistry{}, Detail: noDetail, Restarter: restarter, Checker: &fakeChecker{}, Values: valueStore(t),
		SignIns: &fakeSignIns{}, Audit: audit})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

// post asks for one gesture, `restart` or `retry`, as a principal, with body.
func post(t *testing.T, svc *mcpapi.Service, as iam.Principal, gesture, server, body string) (int, map[string]any) {
	t.Helper()
	mux := http.NewServeMux()
	if err := svc.Routes(mux); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(iam.WithPrincipal(t.Context(), as), http.MethodPost,
		"/mcp-servers/"+server+"/"+gesture, strings.NewReader(body))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("a %s answered %d with %q", gesture, w.Code, w.Body.String())
	}
	return w.Code, out
}

// THE DASHBOARD READS WHAT BOTH ROUTES SEND: the `202` is the request as
// recorded, and Settings › MCP & tools reads it as `McpRestartAnswer`
// (`contract/mcp.ts`), held here both ways, required members sent by every
// answer.
//
// Mutation: drop `node` from McpRestartAnswer, and this is red.
func TestTheRestartReadsWhatTheRouteSends(t *testing.T) {
	t.Parallel()
	svc := restartSurface(t, &fakeRestarter{}, &recordedAudit{})
	var sent []map[string]any
	for _, gesture := range []string{"restart", "retry"} {
		for _, body := range []string{"", `{"seat": "ceo"}`} {
			code, answer := post(t, svc, caller(iam.GrantAdmin), gesture, "tracker", body)
			if code != http.StatusAccepted {
				t.Fatalf("a %s answered %d %v", gesture, code, answer)
			}
			sent = append(sent, answer)
		}
	}
	members, err := clientsource.Interface(clientsource.Tree(t), "McpRestartAnswer")
	if err != nil {
		t.Fatalf("%v: this gate cannot run without the dashboard's declaration", err)
	}
	declared := map[string]bool{}
	for _, m := range members {
		if m.Optional {
			t.Errorf("McpRestartAnswer declares %s optional, and every answer sends it", m.Name)
		}
		declared[m.Name] = true
	}
	for _, answer := range sent {
		holdKeys(t, "the restart's answer", answer, slices.Sorted(maps.Keys(declared))...)
	}
}

// A RESTART AND A RETRY ARE EACH ASKED OF THE FLEET, a retry only for what is
// down, for every instance or one seat's, whatever the age of an admin's proof.
// A member is refused by the guard, and the engine's refusals say what to
// change. EVERY CALL IS AUDITED, refusals included, as one `mcp_server_acted`
// naming the gesture, the server and the seat, never what a server is started
// with.
//
// Mutation: mount a route on config.write or on the other's mode, answer a
// refusal as a success, or leave a refused call out of the audit, and this is
// red.
func TestARestartAndARetryAreAskedOfTheFleetAndAuditedRefusalsIncluded(t *testing.T) {
	t.Parallel()
	for gesture, want := range map[string]struct {
		mode   coord.MCPRestartMode
		action types.MCPServerAction
	}{
		"restart": {coord.MCPRestartAll, types.MCPServerRestart},
		"retry":   {coord.MCPRestartDown, types.MCPServerRetry},
	} {
		t.Run(gesture, func(t *testing.T) {
			t.Parallel()
			restarter := &fakeRestarter{refusals: map[string]error{
				"nothing/":       fmt.Errorf("%w: nothing", mcpapi.ErrNoSuchServer),
				"wiki/":          fmt.Errorf("%w: wiki", mcpapi.ErrServerOff),
				"search/ceo":     fmt.Errorf("%w: search", mcpapi.ErrSeatOnShared),
				"tracker/nobody": fmt.Errorf("%w: nobody", mcpapi.ErrNoSuchSeat),
				"tracker/cto":    fmt.Errorf("%w: cto", mcpapi.ErrSeatNotGranted),
				"broken/":        errors.New("coord: the store could not be reached"),
			}}
			audit := &recordedAudit{}
			svc := restartSurface(t, restarter, audit)
			admin := caller(iam.GrantAdmin)

			code, body := post(t, svc, admin, gesture, "tracker", "")
			if code != http.StatusAccepted || body["server"] != "tracker" || body["seat"] != "" ||
				body["node"] != "node-a" || body["at"] != "2026-11-01T09:00:00Z" {
				t.Fatalf("a %s of every instance answered %d %v", gesture, code, body)
			}
			holdKeys(t, "the answer", body, "server", "seat", "at", "node")
			if row := audit.last(t); row.Action != want.action || row.Server != "tracker" || row.Seat != "" ||
				row.Outcome != types.AuditApplied || row.ActorName != "jane.doe" {
				t.Errorf("audited %+v, want jane's applied %s of tracker", row, want.action)
			}
			if code, body := post(t, svc, admin, gesture, "tracker", `{"seat": "ceo"}`); code != http.StatusAccepted ||
				body["seat"] != "ceo" {
				t.Errorf("one seat's %s answered %d %v", gesture, code, body)
			}
			if row := audit.last(t); row.Seat != "ceo" || row.Outcome != types.AuditApplied {
				t.Errorf("one seat's %s audited %+v", gesture, row)
			}
			if asked, all := restarter.calls(), []string{string(want.mode) + " of tracker/ by jane.doe",
				string(want.mode) + " of tracker/ceo by jane.doe"}; !slices.Equal(asked, all) {
				t.Errorf("a %s asked the fleet for %q, want %q", gesture, asked, all)
			}

			member := caller(slices.DeleteFunc(slices.Clone(iam.AllGrants), func(g iam.Grant) bool { return g == iam.GrantAdmin })...)
			if code, body := post(t, svc, member, gesture, "tracker", ""); code != http.StatusForbidden {
				t.Errorf("a member holding every app answered %d %v", code, body)
			}
			if row := audit.last(t); row.Outcome != types.AuditRefused || row.Refusal == "" || row.Server != "tracker" ||
				row.Action != want.action {
				t.Errorf("the guard's refusal audited %+v, want a refused %s with its code", row, want.action)
			}

			for _, tc := range []struct {
				server, body string
				status       int
				code         string
			}{
				{"nothing", "", http.StatusNotFound, "not_found"},
				{"wiki", "", http.StatusConflict, "conflict"},
				{"search", `{"seat":"ceo"}`, http.StatusBadRequest, "invalid_body"},
				{"tracker", `{"seat":"nobody"}`, http.StatusNotFound, "no_such_seat"},
				{"tracker", `{"seat":"cto"}`, http.StatusConflict, "seat_not_granted"},
			} {
				code, body := post(t, svc, admin, gesture, tc.server, tc.body)
				if code != tc.status || body["error"] != tc.code || body["detail"] == "" {
					t.Errorf("%s %s %s answered %d %v, want %d %s with why", gesture, tc.server, tc.body, code, body,
						tc.status, tc.code)
				}
				if row := audit.last(t); row.Outcome != types.AuditRefused || row.Refusal != tc.code {
					t.Errorf("%s %s %s audited %+v, want refused %s", gesture, tc.server, tc.body, row, tc.code)
				}
			}
			if code, _ := post(t, svc, admin, gesture, "broken", ""); code != http.StatusServiceUnavailable {
				t.Errorf("a store that could not be written answered %d, want 503", code)
			}
			if row := audit.last(t); row.Outcome != types.AuditFailed {
				t.Errorf("a failed %s audited %+v", gesture, row)
			}

			before := len(restarter.calls())
			if code, body := post(t, svc, admin, gesture, "tracker", `{"seat":"ceo","mode":"all"}`); code != http.StatusBadRequest ||
				body["error"] != "invalid_body" {
				t.Errorf("a body with a field the route does not read answered %d %v", code, body)
			}
			if len(restarter.calls()) != before {
				t.Errorf("a body the route refused still asked for a %s", gesture)
			}
		})
	}
}

// EVERY ROUTE IS DECIDED ON ITS OWN VERB: the catalogue and the detail are
// `tools.read`, everybody's in two readings, a restart is `tools.restart` and
// a retry, which ends nothing that serves, `tools.retry`, each declared as
// acting on the server its path names and keeping it, and a saved server's
// test is `tools.check`, recording its latest. A draft's and an address's are
// `tools.draft`, recording nothing: what they run is the caller's, so the verb
// the Advisor may take alone never reaches them. Neither sits under
// /mcp-servers/{name}, where it would shadow a server of its name.
func TestEveryMCPRouteTakesItsVerb(t *testing.T) {
	t.Parallel()
	svc := restartSurface(t, &fakeRestarter{}, &recordedAudit{})
	mux := &recordingMux{ServeMux: http.NewServeMux(), policies: map[string]authz.Policy{}}
	if err := svc.Routes(mux); err != nil {
		t.Fatal(err)
	}
	want := map[string]authz.Action{
		"GET /mcp-catalogue":               authz.ActionToolsRead,
		"GET /mcp-servers/{name}":          authz.ActionToolsRead,
		"POST /mcp-servers/{name}/retry":   authz.ActionToolsRetry,
		"POST /mcp-servers/{name}/restart": authz.ActionToolsRestart,
		"POST /mcp-servers/{name}/check":   authz.ActionToolsCheck,
		"POST /mcp-checks":                 authz.ActionToolsDraft,
		"POST /mcp-probe":                  authz.ActionToolsDraft,
		// A STORED VALUE IS A CREDENTIAL, never the assistant's: its
		// pointer's config.write is asked in the handler (values.go).
		"PUT /mcp-servers/{name}/values/{key}": authz.ActionSecretWrite,
		// A TOOL'S LEVEL IS THE CONFIGURATION'S, written as any write of
		// it: checked on dry_run and summarised (tools.go).
		"PUT /mcp-servers/{name}/tools": authz.ActionConfigWrite,
		// A SIGN-IN MAKES THE CREDENTIAL, as a stored value does.
		"POST /mcp-servers/{name}/oauth":   authz.ActionSecretWrite,
		"DELETE /mcp-servers/{name}/oauth": authz.ActionSecretWrite,
		"GET /mcp-sign-ins/{id}":           authz.ActionConfigRead,
		// A CHANGED TOOL'S REVIEW, which can let a tool run unasked again
		// (changes.go).
		"POST /mcp-servers/{name}/changes": authz.ActionConfigWrite,
		// A HELD CALL'S ANSWER, decided again on the run's seat once the
		// handler has read it (approvals.go).
		"POST /mcp-approvals/{id}": authz.ActionToolsApprove,
		// AND THE CALL WHOLE, read by whoever may answer it.
		"GET /mcp-approvals/{id}": authz.ActionToolsApprove,
	}
	for pattern, action := range want {
		if got, ok := mux.policies[pattern]; !ok || got.Action != action {
			t.Errorf("%s is mounted with %+v, want %s", pattern, got, action)
		}
	}
	for pattern, effect := range map[string]authz.Effect{
		"POST /mcp-servers/{name}/retry":   authz.EffectRewrites,
		"POST /mcp-servers/{name}/restart": authz.EffectRewrites,
		"POST /mcp-servers/{name}/check":   authz.EffectRewrites,
		"POST /mcp-checks":                 authz.EffectReads,
		"POST /mcp-probe":                  authz.EffectReads,
		"POST /mcp-servers/{name}/oauth":   authz.EffectCreates,
		"POST /mcp-approvals/{id}":         authz.EffectRewrites,
	} {
		if got := mux.policies[pattern]; got.Effect != effect {
			t.Errorf("%s declares effect %q, want %q", pattern, got.Effect, effect)
		}
	}
	if tools := mux.policies["PUT /mcp-servers/{name}/tools"]; !tools.DryRun || !tools.Summary {
		t.Errorf("PUT /mcp-servers/{name}/tools declares %+v, want a dry run and a summary", tools)
	}
	if changes := mux.policies["POST /mcp-servers/{name}/changes"]; changes.DryRun || !changes.Summary {
		t.Errorf("POST /mcp-servers/{name}/changes declares %+v, want a summary and no dry run", changes)
	}
	if len(mux.policies) != len(want) {
		t.Errorf("mounted %d routes, want %d", len(mux.policies), len(want))
	}
	if _, err := mcpapi.New(mcpapi.Options{Clock: fleettime.New(nil, nil), Company: func() *config.Company { return nil },
		Detail: noDetail, Checker: &fakeChecker{}, Audit: &recordedAudit{}}); err == nil {
		t.Error("a surface with no restarter was built")
	}
	if _, err := mcpapi.New(mcpapi.Options{Clock: fleettime.New(nil, nil), Company: func() *config.Company { return nil },
		Detail: noDetail, Restarter: &fakeRestarter{}, Checker: &fakeChecker{},
		Values: valueStore(t), SignIns: &fakeSignIns{}}); err == nil {
		t.Error("a surface with no audit was built")
	}
}

type recordingMux struct {
	*http.ServeMux
	policies map[string]authz.Policy
}

func (m *recordingMux) MountedWith(pattern string, p authz.Policy) { m.policies[pattern] = p }
