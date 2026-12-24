package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/gitlet/cache"
	"github.com/crewlet/crewlet/internal/gitlet/host"
	"github.com/crewlet/crewlet/internal/iam"
)

// codeRepairs is the fleet's Gitlet servers as a repair asks them: how often
// they were, and what they answer.
type codeRepairs struct {
	asked  int
	answer engine.CodeRepairs
	err    error
}

func (c *codeRepairs) RepairCode(context.Context) (engine.CodeRepairs, error) {
	c.asked++
	return c.answer, c.err
}

// gitletServers is a coverage of servers, answered by all but those missing.
func gitletServers(missing string, ids ...string) eventfan.Coverage {
	out := eventfan.Coverage{Nodes: []eventfan.NodeCoverage{}, Complete: missing == "" && len(ids) > 0}
	for _, id := range ids {
		node := eventfan.NodeCoverage{ID: id, Answered: id != missing}
		if !node.Answered {
			node.Error = "did not answer inside 5s"
		}
		out.Nodes = append(out.Nodes, node)
	}
	return out
}

// repairApp is a node of roles over surface, with a credential of an
// administrator's and one of a member's, and the audit it writes.
func repairApp(t *testing.T, roles []string, surface api.CodeSurface) (*api.App, *recordedAudit) {
	t.Helper()
	audit := &recordedAudit{}
	b := config.DefaultBootstrap()
	authorize(&b, config.APIToken{ID: "founder", Token: "founder-secret"},
		config.APIToken{ID: "ci", Token: "ci-secret", Grants: []iam.Grant{iam.GrantGitlet}})
	b.Node.Roles = roles
	return newApp(t, api.Options{Bootstrap: &b, Code: surface, Audit: audit}), audit
}

// askRepair is one `POST /gitlet/repair` with body, and its answer.
func askRepair(t *testing.T, a *api.App, token, body string) (int, http.Header, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/gitlet/repair", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	a.ServeHTTP(w, r)
	var said map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &said); err != nil {
		t.Fatalf("the repair answered %d %q: %v", w.Code, w.Body, err)
	}
	return w.Code, w.Header(), said
}

// WHAT A REPAIR ANSWERS IS WHAT BEGAN, AND NEVER MORE THAN IS KNOWN: 202 with the
// copies being repaired, whoever else did not answer; "nothing was damaged" only
// where every Gitlet server said so, since the Advisor reads it as a problem that
// is gone; and 503, to be asked again, where a server that may hold one did not
// answer, none runs, or none could be asked, naming the server and never quoting
// an error. A field in its body is refused before any server is asked: somebody
// who names a repository means that one. Each asking leaves one audit record with
// how it ended, a member's refused one too.
//
// Mutation: answer nothing_damaged whatever the coverage, ask before the body is
// read, or leave the guard's refusal unrecorded, and a row goes red.
func TestARepairOfTheDamagedCopiesAnswersWhatBegan(t *testing.T) {
	t.Parallel()
	web := engine.CodeCopy{Repository: "web", Node: "git-a", Why: cache.UnrepairedStoreUnread}
	began := func(missing string) engine.CodeRepairs {
		return engine.CodeRepairs{Copies: 3, Named: []engine.CodeCopy{web}, Coverage: gitletServers(missing, "git-a", "git-b")}
	}
	none := func(missing string, ids ...string) engine.CodeRepairs {
		return engine.CodeRepairs{Named: []engine.CodeCopy{}, Coverage: gitletServers(missing, ids...)}
	}
	for name, c := range map[string]struct {
		fleet       codeRepairs
		token, body string
		status      int
		code, says  string
		retry       string
		untouched   bool
		outcome     types.AuditOutcome
	}{
		"copies are being repaired": {fleet: codeRepairs{answer: began("")}, status: 202, outcome: types.AuditApplied},
		"an empty object is no field": {fleet: codeRepairs{answer: began("")}, body: "{}", status: 202,
			outcome: types.AuditApplied},
		"copies are being repaired and a server is silent": {fleet: codeRepairs{answer: began("git-b")}, status: 202,
			outcome: types.AuditApplied},
		"no server knows of one": {fleet: codeRepairs{answer: none("", "git-a", "git-b")}, status: 409,
			code: "nothing_damaged", outcome: types.AuditRefused},
		"none that answered does": {fleet: codeRepairs{answer: none("git-b", "git-a", "git-b")}, status: 503,
			code: "unavailable", says: `"git-b" did not answer`, retry: "10", outcome: types.AuditFailed},
		"no server runs": {fleet: codeRepairs{answer: none("")}, status: 503, code: "unavailable",
			says: "Gitlet server is running", retry: "10", outcome: types.AuditFailed},
		"none could be asked": {fleet: codeRepairs{err: errors.New("nats: no servers at 10.0.0.7")}, status: 503,
			code: "unavailable", says: "could not ask", retry: "10", outcome: types.AuditFailed},
		"this node's Gitlet is stopping": {fleet: codeRepairs{err: fmt.Errorf("engine: %w", host.ErrStopping)}, status: 503,
			code: "unavailable", says: "stopping", retry: "30", outcome: types.AuditFailed},
		"one repository is named": {fleet: codeRepairs{answer: began("")}, body: `{"repository":"web"}`, status: 400,
			code: "invalid_body", says: "takes no fields", untouched: true, outcome: types.AuditRefused},
		"a member asks": {fleet: codeRepairs{answer: began("")}, token: "ci-secret", status: 403, code: "unauthorized",
			untouched: true, outcome: types.AuditRefused},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet := c.fleet
			// A NODE THAT IS NO GITLET SERVER, which asks those that are.
			a, audit := repairApp(t, []string{"data", "ingress"}, fixedCode{repairer: &fleet})
			token, actor := "founder-secret", "token:founder"
			if c.token != "" {
				token, actor = c.token, "token:ci"
			}
			status, header, said := askRepair(t, a, token, c.body)
			code, _ := said["error"].(string)
			detail, _ := said["detail"].(string)
			if status != c.status || code != c.code || header.Get("Retry-After") != c.retry || !strings.Contains(detail, c.says) ||
				strings.Contains(detail, "10.0.0.7") {
				t.Errorf("answered %d %v, retry after %q; want %d %q saying %q, retry after %q", status, said,
					header.Get("Retry-After"), c.status, c.code, c.says, c.retry)
			}
			if (fleet.asked == 0) != c.untouched {
				t.Errorf("the Gitlet servers were asked %d times, want them left alone: %t", fleet.asked, c.untouched)
			}
			copies := 0
			if status == http.StatusAccepted {
				copies = 3
				want := map[string]any{"repairing": 3.0, "copies": []any{map[string]any{"repository": "web", "node": "git-a",
					"why": "store_unread"}}}
				coverage, _ := said["coverage"].(map[string]any)
				nodes, _ := coverage["nodes"].([]any)
				delete(said, "coverage")
				if !reflect.DeepEqual(said, want) || len(nodes) != 2 || coverage["complete"] != c.fleet.answer.Coverage.Complete {
					t.Errorf("answered %v over %v, want %v over both servers", said, coverage, want)
				}
			}
			_, events := audit.take()
			if len(events) != 1 {
				t.Fatalf("one asking left %d audit records, want one", len(events))
			}
			refusal := ""
			if c.outcome == types.AuditRefused {
				refusal = c.code
			}
			want := types.NewCodeRepairRequested(types.CodeRepairRequested{ActorName: actor, ActorKind: string(iam.ActorOperator),
				OperatorID: actor, Copies: copies, Outcome: c.outcome, Refusal: refusal})
			if got, ok := events[0].Data.(*types.CodeRepairRequested); !ok || *got != want {
				t.Errorf("its audit record is %+v, want %+v", events[0].Data, want)
			}
		})
	}
}

// THE DASHBOARD READS WHAT THE ROUTE SENDS: the button's answer
// (`CodeRepairAnswer`, `contract/code.ts`) and each copy it names are declared
// both ways, every member sent by every answer.
//
// Mutation: rename a field of the answer on one side alone, and this is red.
func TestTheRepairButtonReadsWhatTheRouteSends(t *testing.T) {
	t.Parallel()
	fleet := &codeRepairs{answer: engine.CodeRepairs{Copies: 1,
		Named:    []engine.CodeCopy{{Repository: "web", Node: "git-a", Why: cache.UnrepairedFailed}},
		Coverage: gitletServers("", "git-a")}}
	a, _ := repairApp(t, nil, fixedCode{repairer: fleet})
	status, _, said := askRepair(t, a, "founder-secret", "")
	named, _ := said["copies"].([]any)
	if status != http.StatusAccepted || len(named) != 1 {
		t.Fatalf("the repair answered %d %v, want one copy named", status, said)
	}
	first, _ := named[0].(map[string]any)
	for declaration, sent := range map[string]map[string]any{"CodeRepairAnswer": said, "CodeRepairCopy": first} {
		members, err := clientsource.Interface(clientsource.Tree(t), declaration)
		if err != nil {
			t.Fatalf("%v: this gate cannot run without the dashboard's declaration", err)
		}
		declared := map[string]bool{}
		for _, m := range members {
			if declared[m.Name] = true; m.Optional {
				t.Errorf("%s declares %s optional, and every answer sends it", declaration, m.Name)
			}
		}
		if got, want := slices.Sorted(maps.Keys(declared)), slices.Sorted(maps.Keys(sent)); !slices.Equal(got, want) {
			t.Errorf("%s declares %v and the route sends %v", declaration, got, want)
		}
	}
}

// A NODE THAT SERVES NONE OF GITLET SAYS WHY, in the words its other code routes
// answer with, and asks nobody. Mutation: ask whatever the surface says, and a
// company that hosts no code panics the handler.
func TestARepairIsAnsweredWhyWhereGitletIsNotServed(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		why    error
		status int
		code   string
	}{"the company hosts no code": {engine.ErrCodeNotHosted, 404, "not_found"},
		"the node is applying": {engine.ErrCodeApplying, 503, "applying"}} {
		a, _ := repairApp(t, nil, fixedCode{why: c.why})
		if status, _, said := askRepair(t, a, "founder-secret", ""); status != c.status || said["error"] != c.code {
			t.Errorf("%s: answered %d %v, want %d %s", name, status, said, c.status, c.code)
		}
	}
}

// THE ADVISOR ASKS IT BY ITSELF, through the same route: the engine's own request
// is admitted with nobody present, the servers are asked once, its audit record
// names the Advisor, and what a model reads of the answer is which copies are
// being repaired and which servers said so.
//
// Mutation: mount it on `fleet.operate`, and the Advisor has no such request.
func TestTheAdvisorHasTheDamagedCopiesRepaired(t *testing.T) {
	t.Parallel()
	fleet, audit := &codeRepairs{answer: engine.CodeRepairs{Copies: 1,
		Named:    []engine.CodeCopy{{Repository: "web", Node: "git-a", Why: cache.UnrepairedStoreUnread}},
		Coverage: gitletServers("", "git-a")}}, &recordedAudit{}
	world := parityWorldOf(t, rosterCompany)
	world.AdvisorModel = lookModels{}
	opts := api.Options{Audit: audit, Code: fixedCode{repairer: fleet},
		Runtime: advisorNode{log: &memAdvisor{recorded: make(chan struct{})}, fakeRuntime: &fakeRuntime{state: api.RuntimeState{Posture: "serve"}}}}
	world.mount(&opts)
	d, err := api.AdvisorLook(newApp(t, opts)).Read(t.Context(), time.Now().UTC(),
		[]advisor.Lookable{{Explainable: advisor.Explainable{ID: "f-1"}}})
	if err != nil {
		t.Fatal(err)
	}
	request, err := d.Acts.Name(t.Context(), map[string]any{"route": "POST /gitlet/repair"})
	if err != nil || request.Did != "Had the damaged copies of repositories repaired" {
		t.Fatalf("the repair is named %+v (%v), want it said in words", request, err)
	}
	reply, err := request.Send(t.Context())
	if err != nil || reply.Status != http.StatusAccepted || fleet.asked != 1 {
		t.Fatalf("it was answered %+v (%v) and asked %d times, want it taken once", reply, err, fleet.asked)
	}
	answer, _ := reply.Answer.(map[string]any)
	if answer["repairing"] != 1.0 || answer["copies"] == nil || answer["coverage"] == nil {
		t.Errorf("a model reads %v of the answer, want the copies and the servers", reply.Answer)
	}
	_, events := audit.take()
	if len(events) != 1 {
		t.Fatalf("it left %d audit records, want one", len(events))
	}
	if got, ok := events[0].Data.(*types.CodeRepairRequested); !ok || got.OperatorID != "engine:advisor" || got.Copies != 1 {
		t.Errorf("its audit record is %+v, want the Advisor's", events[0].Data)
	}
}
