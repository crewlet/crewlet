package mcpbridge_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/tools"
)

// reporting is a tool that takes the names of tools its caller called: a list in
// `deliveries` and one in `seen_in` ([tools.Citing]), beside a `note` that holds words.
type reporting struct{ stubTool }

func (r *reporting) Cites() []string { return []string{"deliveries", "seen_in"} }

func (r *reporting) Parameters() map[string]any {
	text := map[string]any{"type": "string"}
	return map[string]any{"type": "object", "properties": map[string]any{
		"deliveries": map[string]any{"type": "array", "items": text}, "seen_in": text, "note": text}}
}

// A TOOL A RUN CITES IS READ AS THE TOOL IT WAS SHOWN, whatever name its harness showed
// it under: the tool called is handed the cited tool's own name, and the run's record
// holds that name too, so a check now and every later reader compare one name. Only for
// the tool of the server the name says: one of a server the run was not given, one that
// two tools answer to and any other word stay as the run wrote them, as an argument that
// names no tool does.
//
// Mutations: read no name by the harness, read one by its tool whatever server it says,
// take the first of two tools, rewrite an argument the tool does not declare, or rewrite
// none, and a case goes red.
func TestAToolARunCitesIsReadAsTheToolItWasShown(t *testing.T) {
	t.Parallel()
	surface := func(tool tools.Callable) *tools.Surface {
		reg := tools.NewRegistry()
		for _, of := range []struct {
			tool   tools.Callable
			origin string
		}{
			{tool, tools.OriginBuiltin}, {&stubTool{name: "read_page"}, tools.OriginBuiltin},
			{&stubTool{name: "create_issue"}, tools.Origin("github")}, {&stubTool{name: "create_ticket"}, tools.Origin("jira")},
		} {
			if err := reg.Register(of.tool, of.origin); err != nil {
				t.Fatalf("Register(%s): %v", of.tool.Name(), err)
			}
		}
		return tools.NewSurface("execute", reg.Snapshot(),
			[]string{"report", "read_page", "create_issue", "create_ticket"}).ForTurn(seatTurn())
	}
	// The harness of the run: it joins a server and its tool with a slash, and has one
	// name it shows every tool under.
	shows := func(name, server, tool string) bool { return name == server+"/"+tool || name == "a tool" }
	for name, tc := range map[string]struct {
		shows func(name, server, tool string) bool
		cited []any
		want  []any
	}{
		"the engine's own":            {shows, []any{"crewlet/read_page"}, []any{"read_page"}},
		"a server's":                  {shows, []any{"github/create_issue", "jira/create_ticket"}, []any{"create_issue", "create_ticket"}},
		"its own name":                {shows, []any{"create_issue"}, []any{"create_issue"}},
		"another server's":            {shows, []any{"jira/create_issue", "gitlab/create_issue"}, []any{"jira/create_issue", "gitlab/create_issue"}},
		"two tools answer to it":      {shows, []any{"a tool"}, []any{"a tool"}},
		"no tool":                     {shows, []any{"crewlet/", "no such tool"}, []any{"crewlet/", "no such tool"}},
		"a harness that says nothing": {nil, []any{"crewlet/read_page", "read_page"}, []any{"crewlet/read_page", "read_page"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tool := &reporting{stubTool{name: "report"}}
			f := openServers(t, surface(tool), func(s *mcpbridge.Session) { s.NamesTool = tc.shows })
			sent := map[string]any{"deliveries": tc.cited, "note": "crewlet/read_page"}
			want := map[string]any{"deliveries": tc.want, "note": "crewlet/read_page"}
			if one, ok := tc.cited[0].(string); ok {
				sent["seen_in"], want["seen_in"] = one, tc.want[0]
			}
			if res := callTool(t, dial(t, f.endpoint), "report", sent); res.IsError {
				t.Fatalf("the call answered %q", text(res))
			}
			if got := tool.seen(); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
				t.Errorf("the tool was handed %v, want %v", got, want)
			}
			if rows := f.ledger.rows(); len(rows) != 1 || !reflect.DeepEqual(rows[0].Args, want) {
				t.Errorf("the run's record holds %+v, want the one call with the arguments %v", rows, want)
			}
		})
	}
}

// A TOOL LISTED UNDER AN ALIAS IS CITED BY IT, bare or as the harness shows it: the only
// names the run was ever given for it.
//
// Mutation: look for a cited name among the tools' own alone, and the run's record holds
// a name no tool of it has.
func TestAToolCitedByItsAliasIsReadAsThatTool(t *testing.T) {
	t.Parallel()
	tool := &reporting{stubTool{name: "report"}}
	reg := tools.NewRegistry()
	if err := reg.Register(tool, tools.OriginBuiltin); err != nil {
		t.Fatalf("Register(report): %v", err)
	}
	if err := reg.Register(&stubTool{name: "get-issue"}, tools.Origin("github")); err != nil {
		t.Fatalf("Register(get-issue): %v", err)
	}
	surface := unseated{tools.NewSurface("execute", reg.Snapshot(), []string{"report", "get-issue"}).ForTurn(seatTurn())}
	f := openServers(t, nil, func(s *mcpbridge.Session) {
		s.Surface = surface
		s.NamesTool = func(name, server, tool string) bool { return name == server+"/"+tool }
	})
	own, _ := listed(t, f.endpoint)
	own = slices.DeleteFunc(own, func(name string) bool { return name == "report" })
	if len(own) != 1 || own[0] == "get-issue" {
		t.Fatalf("the engine's server lists %v beside report, want get-issue under an alias", own)
	}
	if res := callTool(t, dial(t, f.endpoint), "report",
		map[string]any{"deliveries": []any{own[0], "crewlet/" + own[0]}, "seen_in": own[0]}); res.IsError {
		t.Fatalf("the call answered %q", text(res))
	}
	want := map[string]any{"deliveries": []any{"get-issue", "get-issue"}, "seen_in": "get-issue"}
	if got := tool.seen(); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Errorf("the tool was handed %v, want %v", got, want)
	}
}
