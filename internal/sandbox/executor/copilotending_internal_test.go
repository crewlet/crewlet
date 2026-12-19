package executor

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/boxscripttest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// THE ENGINE'S END IS MARKED BEFORE COPILOT HEARS IT: a Copilot run's script,
// asked to end, writes the mark its extension reads ([Paths.CopilotEnding])
// before it signals the harness, so the extension Copilot then sends SIGTERM
// knows the run is ending, not reloading, and stays to refuse the main agent's
// prompts (copilot_steer.js, STOPPED IS STOPPED). A harness ended by the
// request finds the mark as its SIGTERM comes.
//
// Mutation: end Copilot's harness with the plain endharness, or mark after the
// signal, and the case fails.
func TestACopilotRunsEndIsMarkedBeforeItsHarnessIsSignalled(t *testing.T) {
	p := Paths{Home: t.TempDir()}
	req := sandbox.RunRequest{Brief: "x", Model: "m", Limits: sandbox.Limits{MaxTurns: 3}}
	if script := boxscripttest.InShell((Copilot{}).Command(req, (Copilot{}).Session(req), p, "")); !strings.Contains(script,
		copilotEndHarness(p)) {
		t.Fatal("a Copilot run's script ends its harness with no end mark")
	}
	if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	started, seen := filepath.Join(dir, "started"), filepath.Join(dir, "seen")
	if err := syscall.Mkfifo(started, 0o600); err != nil {
		t.Fatal(err)
	}
	harness := filepath.Join(dir, "harness")
	q := shellword.Quote
	body := `trap 'if [ -f ` + q(p.CopilotEnding()) + ` ]; then echo marked; else echo unmarked; fi >> ` + q(seen) +
		`; exit 143' TERM
echo started > ` + q(started) + `
while :; do sleep 0.1; done
`
	if err := os.WriteFile(harness, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	script := endPrologue(p, sandbox.JobStopGrace) + copilotEndHarness(p) + "k=no\n" + launchHarness("sh "+q(harness), p)
	cmd := exec.CommandContext(t.Context(), "sh", "-c", script)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// THE FIFO OPENS once the harness writes to it: it has started, its trap set.
	if _, err := os.ReadFile(started); err != nil {
		t.Fatal(err)
	}
	record, err := os.ReadFile(p.JobScript())
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(record))
	pid, err := strconv.Atoi(fields[len(fields)-1])
	if err != nil {
		t.Fatalf("the job's script recorded %q", record)
	}
	if err := syscall.Kill(pid, syscall.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if got, err := os.ReadFile(seen); err != nil || string(got) != "marked\n" {
		t.Fatalf("the harness's SIGTERM found %q, %v; want the end marked", got, err)
	}
}
