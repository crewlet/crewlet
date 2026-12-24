package api_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisor/modelpass"
	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/mcpapi"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
)

// WHAT THE ADVISOR MAY SEND BY ITSELF IS THESE SIX REQUESTS, of all a node serves, each on the
// verb that says so. PINNED ROUTE BY ROUTE: a route mounted on one of those verbs joins the
// list in a reviewed diff here, with what a wrong moment for it could do. Mutation: mount a
// draft's test on `tools.check`, and the engine may run a server nobody saved.
func TestWhatTheAdvisorMaySendIsExactlyTheIntendedSet(t *testing.T) {
	t.Parallel()
	app := everySurfaceApp(t)
	want := map[string]authz.Action{
		"POST /llm/providers/{key}/check":            authz.ActionModelsCheck,
		"POST /llm/providers/{key}/host-login/check": authz.ActionModelsCheck,
		"POST /llm/providers/{key}/retry":            authz.ActionModelsRetry,
		"POST /mcp-servers/{name}/check":             authz.ActionToolsCheck,
		"POST /mcp-servers/{name}/retry":             authz.ActionToolsRetry,
		"POST /gitlet/repair":                        authz.ActionCodeRepair,
	}
	alone, err := catalog.NewAlone(app.AssistantRoutes())
	if err != nil {
		t.Fatal(err)
	}
	policies := app.Policies()
	got := alone.Patterns()
	for _, pattern := range got {
		if action, intended := want[pattern]; !intended || policies[pattern].Action != action {
			t.Errorf("the Advisor may send %s, mounted on %q: want it on the list with that verb", pattern, policies[pattern].Action)
		}
	}
	if len(got) != len(want) {
		t.Errorf("the Advisor may send %q, want the %d of the list", got, len(want))
	}
	// AND EVERY OTHER WRITE IS A PERSON'S, whatever class the table gives it: none is mounted on a
	// verb the engine takes and left out of what it is told of.
	for pattern, policy := range policies {
		alone, _ := authz.AloneOf(policy.Action)
		if method, _, _ := strings.Cut(pattern, " "); alone && method != http.MethodGet && !slices.Contains(got, pattern) {
			t.Errorf("%s is mounted on %s, which the engine takes alone, and is not on the list", pattern, policy.Action)
		}
	}
}

// restarted is a restarter that keeps what it was asked.
type restarted struct {
	mu    sync.Mutex
	asked []string
	by    []iam.Actor
}

func (r *restarted) RestartServer(_ context.Context, name, seat string, mode coord.MCPRestartMode,
	by iam.Actor) (mcpapi.Restart, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked, r.by = append(r.asked, string(mode)+" "+name+" "+seat), append(r.by, by)
	return mcpapi.Restart{Server: name, Seat: seat, At: time.Now(), Node: "node-1"}, nil
}

// lookModels is an Advisor's model no case runs.
type lookModels struct{ modelpass.Models }

// WHAT A LOOK DOES BY ITSELF GOES THROUGH THIS NODE'S OWN API, as the engine: the route does it
// once, and its audit line says the Advisor did, beside every person's. In a company that
// turned it off a look is handed nothing to do. Mutations: leave the App's half out of the
// duty; send it as somebody else; hand it over whatever the setting says.
func TestALookActsThroughThisNodesOwnAPI(t *testing.T) {
	t.Parallel()
	const servers = `
mcp_servers:
  - {name: linear, transport: http, url: "https://mcp.example.com/linear"}
`
	for name, c := range map[string]struct {
		setting string
		may     bool
	}{"by default": {"", true}, "turned on": {"advisor: {acts_alone: true}\n", true}, "turned off": {"advisor: {acts_alone: false}\n", false}} {
		asked, audit := &restarted{}, &recordedAudit{}
		world := parityWorldOf(t, rosterCompany+servers+c.setting)
		world.AdvisorModel = lookModels{}
		opts := api.Options{Audit: audit, Runtime: advisorNode{log: &memAdvisor{recorded: make(chan struct{})},
			fakeRuntime: &fakeRuntime{state: api.RuntimeState{Posture: "serve"}, restarter: asked}}}
		world.mount(&opts)
		look := api.AdvisorLook(newApp(t, opts))
		d, err := look.Read(t.Context(), time.Now().UTC(), []advisor.Lookable{{Explainable: advisor.Explainable{ID: "f-1"}}})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if (d.Acts != nil) != c.may {
			t.Errorf("%s: a look is handed %v to do, want something: %t", name, d.Acts, c.may)
		}
		if d.Acts == nil {
			continue
		}
		request, err := d.Acts.Name(t.Context(), map[string]any{"route": "POST /mcp-servers/{name}/retry",
			"path": map[string]any{"name": "linear"}})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		reply, err := request.Send(t.Context())
		if err != nil || reply.Status != http.StatusAccepted {
			t.Errorf("%s: it was answered %+v (%v), want it taken", name, reply, err)
		}
		if want := []string{string(coord.MCPRestartDown) + " linear "}; !slices.Equal(asked.asked, want) {
			t.Errorf("%s: the servers were asked %q, want %q", name, asked.asked, want)
		}
		_, events := audit.take()
		if len(events) != 1 {
			t.Fatalf("%s: %d audit lines, want one", name, len(events))
		}
		line, ok := events[0].Data.(*types.MCPServerActed)
		if !ok || line.OperatorID != "engine:advisor" || line.ActorKind != string(iam.ActorSystem) || line.Server != "linear" {
			t.Errorf("%s: its audit line is %+v, want the Advisor's", name, events[0].Data)
		}
	}
}
