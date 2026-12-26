package executor

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// EACH HARNESS READS THE NAMES IT SHOWS ITS MODEL A TOOL UNDER, as the tool of the
// server that lists it and as no other: not another server's of the same name, not
// another tool of that server, and, where a session's servers carry its nonce, not a
// name without one, which is a server's the home itself declares. The name its profile
// has the engine's own tools shown under is one of them.
//
// Mutations: join the two in another harness's form, read a name by its tool alone or
// by its server's alone, or take one that carries no nonce, and a case goes red.
func TestEachHarnessReadsTheNamesItShowsATool(t *testing.T) {
	t.Parallel()
	type tool struct{ server, name string }
	own, vendor, dotted := tool{"crewlet", "submit_work"}, tool{"my-server", "get-issue"}, tool{"my.server", "get.issue"}
	nonce := sessionNonce("s")
	grok := func(server string) string {
		full, ok := grokServerName(server, nonce)
		if !ok {
			t.Fatalf("Grok Build takes no server named %s", server)
		}
		return full
	}
	muse := func(server string) string {
		return underscored(museServerNames(map[string]sandbox.MCPServer{server: {}}, nonce)[0])
	}
	shown := map[string]map[tool][]string{
		ClaudeCodeName: {own: {"mcp__crewlet__submit_work"}, vendor: {"mcp__my-server__get-issue"},
			dotted: {"mcp__my_server__get_issue"}},
		CodexName: {own: {"mcp__crewlet__submit_work"}, vendor: {"mcp__my-server__get-issue", "mcp__my_server__get_issue"},
			{"mcp__hosted", "search"}: {"mcp__hosted__search"}},
		QwenCodeName: {own: {"mcp__crewlet__submit_work"}, vendor: {"mcp__my-server__get-issue"}},
		OpenCodeName: {own: {"crewlet_submit_work"}, vendor: {"my-server_get-issue"}, dotted: {"my_server_get_issue"}},
		CopilotName:  {own: {"crewlet-submit_work"}, vendor: {"my-server-get-issue"}},
		GrokName:     {own: {grok("crewlet") + "__submit_work"}, vendor: {grok("my-server") + "__get-issue"}},
		MuseName: {own: {"mcp__" + muse("crewlet") + "__submit_work"},
			vendor: {"mcp__" + muse("my-server") + "__get-issue", "mcp__" + muse("my-server") + "__get_issue"}},
		KimiName:   {own: {"mcp__crewlet__submit_work"}, vendor: {"mcp__my-server__get-issue", "mcp__my_server__get_issue"}},
		HermesName: {own: {"mcp__crewlet__submit_work"}, vendor: {"mcp__my_server__get_issue"}},
		PiName:     {own: {"mcp__crewlet__submit_work"}, vendor: {"mcp__my_server__get-issue", "mcp__my_server__get_issue"}},
		// Told each tool by its own name, which the bridge reads itself.
		AntigravityCLIName: {},
	}
	for _, harness := range Registered() {
		names, stated := shown[harness.Name()]
		if !stated {
			t.Errorf("this test gives no name %s shows a tool under", harness.Name())
			continue
		}
		reads := func(name string, of tool) bool { return harness.NamesTool(name, of.server, of.name) }
		nonced := false
		for of, forms := range names {
			for _, name := range forms {
				if !reads(name, of) {
					t.Errorf("%s does not read %q, its own name for %s's %s", harness.Name(), name, of.server, of.name)
				}
				if reads(name, tool{"other", of.name}) || reads(name, tool{of.server, "other"}) {
					t.Errorf("%s reads %q, its name for %s's %s, as another server's or another tool", harness.Name(), name,
						of.server, of.name)
				}
				if plain := strings.Replace(name, "_"+nonce, "", 1); plain != name {
					nonced = true
					if reads(plain, of) || reads(strings.Replace(name, nonce, "server", 1), of) {
						t.Errorf("%s reads %q, or a word in the nonce's place, as a tool of the run's own %s", harness.Name(),
							plain, of.server)
					}
				}
			}
		}
		if reads(own.name, own) {
			t.Errorf("%s reads a tool's own name as one it made: that one is the bridge's to read", harness.Name())
		}
		profile, ok := harnessprofile.Builtin(harness.Name())
		if !ok {
			t.Fatalf("no built-in profile is named %s", harness.Name())
		}
		prefix := profile.ModelToolPrefix()
		if want := prefix != "" && !nonced; reads(prefix+own.name, own) != want {
			t.Errorf("%s reads %q, the name its profile gives the engine's tool: %v, want %v", harness.Name(),
				prefix+own.name, !want, want)
		}
	}
}
