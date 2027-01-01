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

// AN OPENCODE RUN WHOSE BRIDGE ANOTHER DOCUMENT DECLARES DOES NOT START.
// OpenCode 2.3.2 loads /etc/opencode after OPENCODE_CONFIG_CONTENT and
// replaces a server whole by the last document naming it, so /etc's
// `crewlet` stood in for the bridge while `mcp.list` read as ever
// (measured; the documents below are config.get's shape from that run). The
// script's check over `config.get` refuses a run whose documents declare the
// bridge's name other than once, and lets the run's own alone, beside an
// ordinary server's document. An OpenCode that gives no documents is refused
// for that, never for a server of that name.
//
// Mutations, each red: count from 0 at 1; leave the check out of the
// script; match the bare name, not the key; count what a failed call left.
func TestAnOpenCodeRunWhoseBridgeAnotherDocumentDeclaresDoesNotStart(t *testing.T) {
	t.Parallel()
	own := `{"type":"document","info":{"mcp":{"servers":{"crewlet":{"codemode":false,"disabled":false,"type":"remote","url":"http://127.0.0.1:7/b"}}}}}`
	etc := `{"type":"document","path":"/etc/opencode/opencode.json","info":{"mcp":{"servers":{"crewlet":{"type":"local","command":["node","x"]}}}}}`
	other := `{"type":"document","path":"/w/opencode.json","info":{"mcp":{"servers":{"github":{"type":"local","command":["x"]}},"agent":{"reviewer":{"prompt":"crewlet is the bridge"}}}}}`
	servers := map[string]sandbox.MCPServer{"crewlet": {Name: "crewlet", AlwaysLoaded: true}, "github": {Name: "github"}}
	const taken = "may not take Crewlet's own server's place"
	for _, tc := range []struct {
		name, answer string
		exit         int
		refused      string // why, and empty for a run that starts
	}{
		{"the run's own alone", "[" + own + "]", 0, ""},
		{"the run's own beside an ordinary server", "[" + other + "," + own + "]", 0, ""},
		{"/etc/opencode's crewlet", "[" + own + "," + etc + "]", 0, taken},
		{"a repository's crewlet below the run's", "[" + etc + "," + own + "]", 0, taken},
		{"no document naming it", "[" + other + "]", 0, taken},
		{"no documents", "[" + own, 1, "gave no configuration documents (opencode api config.get, exit 1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			answer := filepath.Join(dir, "config.json")
			if err := os.WriteFile(answer, []byte(tc.answer), 0o600); err != nil {
				t.Fatal(err)
			}
			ans := filepath.Join(dir, "ans")
			script := "endasked= url=http://127.0.0.1:1\n" +
				"bounded() { shift 3; \"$@\"; }\nserverended() { return 1; }\n" +
				fmt.Sprintf("opencode() { cat %s; return %d; }\n", answer, tc.exit) +
				openCodeBridgeDeclared(servers, ans, 5) + "echo STARTED\n"
			out, err := exec.CommandContext(t.Context(), "sh", "-c", script).CombinedOutput()
			started := strings.Contains(string(out), "STARTED")
			if want := tc.refused == ""; started != want || (err == nil) != want {
				t.Errorf("the run started: %v (%v): %s; want %v", started, err, out, want)
			}
			if !strings.Contains(string(out), tc.refused) || tc.refused != taken && strings.Contains(string(out), taken) {
				t.Errorf("the refusal says %q, want %q", out, tc.refused)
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
