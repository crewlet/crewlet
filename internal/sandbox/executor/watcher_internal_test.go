package executor

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// HeldMove is the stand-ins, by the program each is for, that hold the first mv
// of a file to to in the run's script of p, its watcher's ([watcher]), until
// the script, its harness over, either waits for the watcher or moves one there
// itself. They say so in the directory held: `holding` once the first is held,
// `first` once it is over.
//
// THE SECOND THEN MEETS THE FIRST at the worst point: with last, the first's
// file lands after the second's; without, the second has begun as the first
// moves the file both were given. The script WAITS where it has probed six
// times for something it ended to go: a watcher killed outright is gone by the
// next.
func HeldMove(t *testing.T, p Paths, held, to string, last bool) map[string]string {
	t.Helper()
	q := shellword.Quote
	found := func(name string) string {
		at, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		return q(at)
	}
	mv, sleep := found("mv"), found("sleep")
	second := `: > "$h/second"; until [ -e "$h/first" ]; do ` + sleep + ` 0.01; done; exec ` + mv + ` "$@"`
	if last {
		second = mv + ` "$@"; code=$?; : > "$h/second"; exit "$code"`
	}
	return map[string]string{
		"sleep": "#!/bin/sh\nh=" + q(held) + `
if [ -e "$h/holding" ] && [ -s ` + q(p.Done()) + ` ] && read -r _ script < ` + q(p.JobScript()) + ` && [ "$PPID" = "$script" ]; then
  echo >> "$h/probes"; [ "$(wc -l < "$h/probes")" -lt 6 ] || : > "$h/waits"
fi
exec ` + sleep + ` "$@"
`,
		"mv": "#!/bin/sh\nh=" + q(held) + `
for to; do :; done
[ "$to" = ` + q(to) + ` ] || exec ` + mv + ` "$@"
if ( set -C; : > "$h/holding" ) 2> /dev/null; then
  until [ -e "$h/waits" ] || [ -e "$h/second" ]; do ` + sleep + ` 0.01; done
  ` + mv + ` "$@"; code=$?; : > "$h/first"; exit "$code"
fi
` + second + "\n",
	}
}

// A CLAUDE CODE SUB-AGENT STARTED AS THE RUN ENDS STAYS NAMED: the watcher's
// naming, begun before the sub-agent wrote, is over before the script names the
// transcripts for the last time, so it never puts its older list back.
//
// Mutations, each red: stop the watcher with a bare kill and keep the last
// naming's file apart, and the older list lands last; drop the watcher's trap,
// and its mv outlives it, its file taken by the script's.
func TestAClaudeRunsLastNamingStandsOverItsWatchers(t *testing.T) {
	t.Parallel()
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	_, p := threadsBox(t)
	transcript := p.ClaudeConfigDir() + "/projects/" + claudeProjectDir + "/" + claudeThreadsSession + "/subagents/agent-a1.jsonl"
	bin, held := t.TempDir(), t.TempDir()
	programs := HeldMove(t, p, held, p.ClaudeAgentRecords(), true)
	programs["claude"] = `#!/bin/sh
if [ "$1" = --version ]; then echo "2.1.330 (Claude Code)"; exit 0; fi
until [ -e ` + shellword.Quote(held) + `/holding ]; do sleep 0.01; done
mkdir -p ` + filepath.Dir(transcript) + `; echo '{"type":"assistant","message":{"id":"msg_1"}}' > ` + transcript + "\n"
	for name, body := range programs {
		writeHostProgram(t, filepath.Join(bin, name), []byte(body), 0o700)
	}
	out, err := os.Create(filepath.Join(bin, "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()
	// A FILE, as a run's wrapper runs it: it may be longer than one argument.
	if err = os.WriteFile(p.HarnessScript(), []byte(claudeScript(sandbox.RunRequest{Brief: "x"},
		Session{ID: claudeThreadsSession}, p, "", sandbox.JobStopGrace)), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), sh, p.HarnessScript()) //nolint:gosec // the script under test
	cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + p.Home}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader("x"), out, out
	runErr := cmd.Run()
	// A MUTANT'S HELD mv MAY OUTLIVE THE SCRIPT: the names are read once it is over.
	giveUp := time.After(20 * time.Second) //fixedwait:liveness
	for _, err = os.Stat(filepath.Join(held, "first")); err != nil; _, err = os.Stat(filepath.Join(held, "first")) {
		select {
		case <-giveUp:
			said, _ := os.ReadFile(out.Name())
			t.Fatalf("the watcher's naming never ended; the script: %v:\n%s", runErr, said)
		case <-time.After(20 * time.Millisecond): //fixedwait:liveness
		}
	}
	said, _ := os.ReadFile(out.Name())
	if runErr != nil || strings.Contains(string(said), "mv: ") {
		t.Errorf("the script: %v; want it to end well, no mv of its own failing:\n%s", runErr, said)
	}
	if named, err := os.ReadFile(p.ClaudeAgentRecords()); err != nil || string(named) != "0 "+transcript+"\n" {
		t.Errorf("the script named %q (%v), want the transcript its harness wrote last", named, err)
	}
}
