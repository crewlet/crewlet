package executor

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// AN OPENCODE RUN WHOSE CONFIGURATION OPENCODE DID NOT TAKE DOES NOT START: it would have neither its system
// text nor any of its seat's tools, and `mcp.list` would name no server that failed. `config.get` lists every
// document OpenCode goes by, and the run's own declares the bridge. An OpenCode that gives no documents is refused
// for that; and nothing else of the bridge's name stops a run, which the launch tells from a server.
//
// Mutations, each red: leave the check out of the script; match the bare name, not the key; take what a failed call left.
func TestAnOpenCodeRunWhoseConfigurationWasNotTakenDoesNotStart(t *testing.T) {
	t.Parallel()
	own := `{"type":"document","info":{"mcp":{"servers":{"crewlet":{"codemode":false,"disabled":false,"type":"remote","url":"http://127.0.0.1:7/b"}}}}}`
	other := `{"type":"document","path":"/w/opencode.json","info":{"mcp":{"servers":{"github":{"type":"local","command":["x"]}}},"agents":{"reviewer":{"system":"crewlet is the bridge"}}}}`
	named := `{"type":"document","path":"/w/opencode.json","info":{"agents":{"crewlet":{"system":"review"}}}}`
	servers := map[string]sandbox.MCPServer{"crewlet": {Name: "crewlet", AlwaysLoaded: true}, "github": {Name: "github"}}
	for _, tc := range []struct {
		name, answer string
		exit         int
		refused      string // why, and empty for a run that starts
	}{
		{"the run's own alone", "[" + own + "]", 0, ""},
		{"the run's own beside another server", "[" + other + "," + own + "]", 0, ""},
		{"the run's own beside an agent of the bridge's name", "[" + named + "," + own + "]", 0, ""},
		{"a box's documents alone", "[" + other + "]", 0, "did not take the run's own configuration"},
		{"no documents", "[" + own, 1, "gave no configuration documents (opencode api config.get, exit 1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			answer := filepath.Join(dir, "config.json")
			if err := os.WriteFile(answer, []byte(tc.answer), 0o600); err != nil {
				t.Fatal(err)
			}
			script := "endasked= url=http://127.0.0.1:1\n" +
				"bounded() { shift 3; \"$@\"; }\nserverended() { return 1; }\n" +
				fmt.Sprintf("opencode() { cat %s; return %d; }\n", answer, tc.exit) +
				openCodeBridgeDeclared(servers, filepath.Join(dir, "ans"), 5) + "echo STARTED\n"
			out, err := exec.CommandContext(t.Context(), "sh", "-c", script).CombinedOutput()
			started := strings.Contains(string(out), "STARTED")
			if want := tc.refused == ""; started != want || (err == nil) != want || !strings.Contains(string(out), tc.refused) {
				t.Errorf("the run started: %v (%v): %s; want %v, saying %q", started, err, out, want, tc.refused)
			}
		})
	}
	paths := PathsFor(sandbox.NewFakeSandbox("box-1"))
	script := OpenCode{}.Script(sandbox.RunRequest{MCPServers: servers}, Session{ID: "s"}, paths, "")
	if !strings.Contains(script, "config.get") {
		t.Error("a run with the bridge is started without the check over config.get")
	}
	if got := openCodeBridgeDeclared(map[string]sandbox.MCPServer{"github": {Name: "github"}}, "a", 5); got != "" {
		t.Errorf("a run with no bridge is checked: %q", got)
	}
}
