package executor

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// EVERY RUNNER'S SCRIPT SAYS ITS HARNESS IS OVER, fresh run or continued: one
// that does not is never timed, and a script that hangs on its way out holds
// its run for good.
//
// Mutation: leave it out of the end protocol, and every runner goes red.
func TestEveryRunnersScriptSaysItsHarnessIsOver(t *testing.T) {
	t.Parallel()
	p := Paths{Home: "/home/user"}
	const id, fresh = "01a1ff62-fbda-7aa2-af57-6c0abeb8e50b", "01a1ff62-fbda-7aa2-af57-6c0abeb8e50c"
	for _, h := range Registered() {
		req := sandbox.RunRequest{Brief: "x", Model: "m", Limits: sandbox.Limits{MaxTurns: 3}}
		scripts := map[string]string{"fresh": h.Script(req, h.Session(req), p, "")}
		req.Resume = id
		scripts["continued"] = h.Script(req, Session{ID: id, Continues: true, Fresh: fresh}, p, "")
		for run, script := range scripts {
			if !strings.Contains(script, sayHarnessOver(p)) {
				t.Errorf("%s's %s run never says its harness is over", h.Name(), run)
			}
		}
	}
}

// EVERY RUNNER'S HARNESS IS STARTED BY ITS PROGRAM'S NAME, fresh, continued or held: the
// script's child execs it, and exec takes an assignment before the name for the program.
// What a harness alone is handed goes before, as an export ([asCommand]).
//
// Mutation: put an assignment before one of the commands → red.
func TestEveryRunnersHarnessIsStartedByItsName(t *testing.T) {
	t.Parallel()
	p := Paths{Home: "/home/user"}
	starts := regexp.MustCompile(`\|\| exit 143; exec (\S+)`)
	for _, h := range Registered() {
		for run, req := range map[string]sandbox.RunRequest{"fresh": {Brief: "x", Model: "m"},
			"continued": {Brief: "x", Model: "m", Resume: "01a1ff62-fbda-7aa2-af57-6c0abeb8e50b"},
			"held":      {Brief: "x", Model: "m", Hold: "http://127.0.0.1:1/hold"}} {
			script := h.Script(req, h.Session(req), p, "")
			started := starts.FindAllStringSubmatch(script, -1)
			if len(started) == 0 && !strings.Contains(script, `codexrun "$@" <&3`) && !strings.Contains(script, `hermesrun "$@" <&3`) {
				t.Errorf("%s's %s run starts no harness this case knows", h.Name(), run)
			}
			for _, s := range started {
				if strings.Contains(s[1], "=") {
					t.Errorf("%s's %s run has exec start %q, which is no program", h.Name(), run, s[1])
				}
			}
		}
	}
}

// A HARNESS LAUNCHED AGAIN IS AT WORK: the marker that says the last one is over
// is gone before it starts, so a poll never times it as a script on its way out
// (Hermes and Copilot launch theirs again).
//
// Mutation: leave the marker for the next launch, and the second harness finds
// it there.
func TestAHarnessLaunchedAgainFindsNoHarnessOver(t *testing.T) {
	t.Parallel()
	p := Paths{Home: t.TempDir()}
	if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	seen := p.WorkDir() + "/seen"
	harness := "sh -c 'cat " + p.Done() + " >> " + seen + " 2> /dev/null; echo started >> " + seen + "'"
	script := endPrologue(p, sandbox.JobStopGrace) + endHarness("") + "k=no\n" + launchHarness(harness, p) +
		"cat " + p.Done() + " >> " + seen + "\n" + launchHarness(harness, p)
	if out, err := exec.CommandContext(t.Context(), "sh", "-c", script).CombinedOutput(); err != nil {
		t.Fatalf("the script: %v\n%s", err, out)
	}
	got, err := os.ReadFile(seen)
	if want := "started\n" + harnessOver + "\nstarted\n"; err != nil || string(got) != want {
		t.Fatalf("the launches and what stood between them read %q, %v; want %q", got, err, want)
	}
	if done, err := os.ReadFile(p.Done()); err != nil || isDone(done) || len(done) == 0 {
		t.Errorf("after the second harness the marker holds %q, %v; want its harness over", done, err)
	}
}
