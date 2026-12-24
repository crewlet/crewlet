package catalog_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/authz"
)

// aloneRoutes are the changes the authority table lets the engine make unasked, as an App
// mounts them, beside two of [apiRoutes]' kind it does not.
var aloneRoutes = []catalog.Route{
	{Pattern: "POST /mcp-servers/{name}/retry", Action: authz.ActionToolsRetry, Effect: authz.EffectRewrites},
	{Pattern: "POST /mcp-servers/{name}/restart", Action: authz.ActionToolsRestart, Effect: authz.EffectRewrites},
	{Pattern: "POST /mcp-servers/{name}/check", Action: authz.ActionToolsCheck, Effect: authz.EffectRewrites},
	{Pattern: "POST /llm/providers/{key}/host-login/check", Action: authz.ActionModelsCheck, Effect: authz.EffectRewrites},
	{Pattern: "GET /llm/providers/{key}/check", Action: authz.ActionModelsCheck},
	{Pattern: "POST /gitlet/repair", Action: authz.ActionCodeRepair, Effect: authz.EffectRewrites},
	{Pattern: "PATCH /config", Action: authz.ActionOrgWrite},
}

func alone(t *testing.T) *catalog.Alone {
	t.Helper()
	a, err := catalog.NewAlone(aloneRoutes)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// WHAT CREWLET MAY SEND BY ITSELF IS WHAT THE AUTHORITY TABLE MARKS, and no more: each such
// change of the route table with what the API reference says of it, never a neighbour a person
// sends and never a read. Asked for one it is told the whole of that one's documentation; for
// any other, what there is. Mutations: list every change; list the reads; answer for a route
// that is a person's.
func TestWhatCrewletMaySendIsWhatTheTableMarks(t *testing.T) {
	t.Parallel()
	a := alone(t)
	want := []string{"POST /gitlet/repair", "POST /llm/providers/{key}/host-login/check",
		"POST /mcp-servers/{name}/check", "POST /mcp-servers/{name}/retry"}
	if got := a.Patterns(); !slices.Equal(got, want) {
		t.Errorf("it may send %q, want %q", got, want)
	}
	list, err := a.Document("")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(list), "\n")
	if len(lines) != len(want) {
		t.Fatalf("the list is %q, want a line for each of %q", lines, want)
	}
	for i, line := range lines {
		if about, named := strings.CutPrefix(line, want[i]+": "); !named || len(about) < 40 {
			t.Errorf("a line of the list is %q, want %s and what it does", line, want[i])
		}
	}
	whole, err := a.Document(want[3])
	if err != nil || len(whole) < 3*len(lines[3]) || !strings.HasPrefix(whole, want[3]+"\n") {
		t.Errorf("one route's documentation is %.400q (%v), want the reference's own section", whole, err)
	}
	for _, route := range []string{"POST /mcp-servers/{name}/restart", "GET /llm/providers/{key}/check", "PATCH /config"} {
		if text, err := a.Document(route); err == nil || !strings.Contains(err.Error(), want[3]) {
			t.Errorf("%s is answered %.80q (%v), want it refused naming what there is", route, text, err)
		}
	}
	if _, err := a.Document("POST /mcp-servers/linear/retry"); err == nil || !strings.Contains(err.Error(), want[3]) ||
		!strings.Contains(err.Error(), "linear") {
		t.Errorf("a filled-in address is answered %v, want the route it is and its value", err)
	}
}

// A REQUEST IS NAMED BY ITS ROUTE AND SAID IN WORDS AN ADMINISTRATOR READS: what it does and
// to what, never the address. One that would do nothing, that names a route that is a
// person's or that leaves a wildcard open is refused, and no request is made of it. Mutations:
// say the address; let a dry run through; take the body as it comes.
func TestARequestIsNamedAsItIsSentAndSaid(t *testing.T) {
	t.Parallel()
	a := alone(t)
	for name, c := range map[string]struct {
		args            catalog.Args
		path, did, body string
	}{
		"tried again": {catalog.Args{"route": "POST /mcp-servers/{name}/retry", "path": map[string]any{"name": "linear"},
			"body": map[string]any{"seat": "dev"}}, "/mcp-servers/linear/retry",
			"Tried again what is down of MCP server linear", `{"seat":"dev"}`},
		"tested": {catalog.Args{"route": "POST /mcp-servers/{name}/check", "path": map[string]any{"name": "my docs"}},
			"/mcp-servers/my%20docs/check", "Tested MCP server my docs", ""},
		"a sign-in": {catalog.Args{"route": "POST /llm/providers/{key}/host-login/check", "path": map[string]any{"key": "fast"}},
			"/llm/providers/fast/host-login/check", "Checked the sign-in of model fast", ""},
		"what names nothing": {catalog.Args{"route": "POST /gitlet/repair"}, "/gitlet/repair",
			"Had the damaged copies of repositories repaired", ""},
	} {
		got, err := a.Name(c.args)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got.Request.Method != http.MethodPost || got.Request.Path != c.path || got.Did != c.did ||
			string(got.Request.Body) != c.body || got.Route != c.args["route"] {
			t.Errorf("%s: %+v (body %s), want %s said as %q", name, got, got.Request.Body, c.path, c.did)
		}
	}
	server := map[string]any{"name": "linear"}
	for name, args := range map[string]catalog.Args{
		"a person's":        {"route": "POST /mcp-servers/{name}/restart", "path": server},
		"a filled-in one":   {"route": "POST /mcp-servers/linear/retry"},
		"no value":          {"route": "POST /mcp-servers/{name}/retry"},
		"a value for none":  {"route": "POST /mcp-servers/{name}/retry", "path": map[string]any{"name": "linear", "why": "x"}},
		"a check of itself": {"route": "POST /mcp-servers/{name}/retry", "path": server, "query": map[string]any{"dry_run": "true"}},
		"too much": {"route": "POST /mcp-servers/{name}/retry", "path": server,
			"body": map[string]any{"seat": strings.Repeat("a", catalog.GenericBodyBytes)}},
	} {
		if got, err := a.Name(args); err == nil {
			t.Errorf("%s: named as %+v, want it refused", name, got)
		}
	}
}

// NOTHING IS SENT THAT NOTHING SAYS IN WORDS: a route the table marks and [resource.Done] says
// nothing of stops the node from starting, in the change that marks it. Mutation: list it all
// the same, and a finding's history holds an empty line.
func TestARouteCrewletMaySendSaysWhatItDid(t *testing.T) {
	t.Parallel()
	_, err := catalog.NewAlone([]catalog.Route{{Pattern: "POST /mcp-servers/{name}/prod", Action: authz.ActionToolsRetry,
		Effect: authz.EffectRewrites}})
	if err == nil || !strings.Contains(err.Error(), "/mcp-servers/{name}/prod") {
		t.Errorf("a route nothing says in words is answered %v, want it refused by its name", err)
	}
}
