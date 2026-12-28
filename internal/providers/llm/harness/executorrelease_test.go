package harness

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/programtest"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/childrun"
)

// codexEntry is a codex entry whose binary is a stand-in exiting probe for
// its executor probe (`app-server --help`).
func codexEntry(t *testing.T, probe int) *Provider {
	t.Helper()
	dir := t.TempDir()
	// THE BINARY IN A DIRECTORY OF ITS OWN: the entry keeps its captures
	// under <StateDir>/codex, where a binary named codex would sit.
	bin := filepath.Join(t.TempDir(), "codex")
	script := "#!/bin/sh\n[ \"$1\" = app-server ] && exit " + strconv.Itoa(probe) + "\necho 'codex-cli 0.171.0'\n"
	if err := programtest.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { forgetWorkspace(dir) })
	p, err := New(Config{Key: "sub", Harness: "codex", StateDir: dir, Timeout: time.Second, MaxConcurrent: 1,
		Overrides: map[string]any{"binary": bin}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return p
}

// A DIRECT BOX'S CODEX IS HELD TO ITS RUNNER'S FLOOR AND PROBE, since a direct
// box runs this host's own, and one naming no release (a pre-release) is
// refused as its run's script refuses it; a container box runs its image's,
// which its run's script holds to the floor, so there it is a line and no
// problem. A harness whose runner states neither reports nothing here.
//
// Mutation: drop the floor's or the probe's check, take a pre-release for a
// release, or raise either for a container cell, and a case goes red.
func TestADirectBoxsCodexIsHeldToItsRunnersFloorAndProbe(t *testing.T) {
	t.Parallel()
	direct := DiagnoseOptions{ExecutorSeats: []string{"swe"}, ExecutorHarnesses: []string{"codex"}, Cell: directCell}
	for name, tc := range map[string]struct {
		probe   int
		version string
		opts    DiagnoseOptions
		problem string
	}{
		"at the floor, with an app-server": {0, "codex-cli 0.171.0", direct, ""},
		"newer":                            {0, "codex-cli 0.172.0", direct, ""},
		"below the floor":                  {0, "codex-cli 0.170.2", direct, "drives 0.171.0 or later"},
		"a pre-release":                    {0, "codex-cli 0.172.0-alpha.1", direct, "names no release"},
		"a pre-release of three parts":     {0, "codex-cli 0.172.0-rc", direct, "names no release"},
		"no app-server":                    {1, "codex-cli 0.171.0", direct, "would fail; install a release at or past 0.171.0"},
		"a container cell": {1, "codex-cli 0.150.0", DiagnoseOptions{ExecutorSeats: []string{"swe"},
			ExecutorHarnesses: []string{"codex"}, Cell: "container"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			line, problem := codexEntry(t, tc.probe).executorRelease(t.Context(), tc.opts, tc.version)
			if line == "" {
				t.Error("the executor check says nothing of the release")
			}
			if newer := strings.Contains(line, "newer than the runner's 0.171.0: it runs"); newer != (name == "newer") {
				t.Errorf("the line %q says the release is newer: %v", line, newer)
			}
			if (tc.problem == "" && problem != "") || (tc.problem != "" && !strings.Contains(problem, tc.problem)) {
				t.Errorf("the problem is %q, want one saying %q", problem, tc.problem)
			}
		})
	}
	claude := doctorEntry(t, "claude-code")
	if line, problem := claude.executorRelease(t.Context(), DiagnoseOptions{ExecutorSeats: []string{"swe"},
		ExecutorHarnesses: []string{"claude-code"}, Cell: directCell}, "2.1.310"); line != "" || problem != "" {
		t.Errorf("a runner stating no floor reports %q, %q", line, problem)
	}
}

// A DIRECT BOX'S HERMES IS ASKED WHAT ITS RUN NEEDS OF IT, a Python module run
// through its launcher, and a `hermes` of the right release that runs none is a
// problem naming that program, its exit, its own words, and the launcher's folder
// first on PATH; never an older release, which stays the cause where a profile
// states no other.
//
// Mutation: ask for the client's help instead, or give either harness the other's
// advice, and a case goes red.
func TestADirectBoxsHermesIsHeldToItsLauncher(t *testing.T) {
	t.Parallel()
	direct := DiagnoseOptions{ExecutorSeats: []string{"swe"}, ExecutorHarnesses: []string{"hermes"}, Cell: directCell}
	const release = "Hermes Agent v0.23.3 (2026.9.24)"
	for name, tc := range map[string]struct {
		module string
		wants  []string
	}{
		"the launcher": {"echo 'The Zen of Python, by Tim Peters'; exit 0", nil},
		"a virtual environment's own": {"echo \"hermes: 'this' is not a command.\" >&2; echo 'Run hermes --help.' >&2; exit 2",
			[]string{"hermes --run-module this` exited 2", "it said: hermes: 'this' is not a command. Run hermes --help.",
				"virtual environment's own", "first on the engine's PATH"}},
		"one that says nothing": {"exit 3", []string{"exited 3", "it said: nothing"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, bin := t.TempDir(), filepath.Join(t.TempDir(), "hermes")
			script := "#!/bin/sh\n[ \"$1 $2\" = '--run-module this' ] && { " + tc.module + "; }\necho '" + release + "'\n"
			if err := programtest.WriteFile(bin, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { forgetWorkspace(dir) })
			p, err := New(Config{Key: "sub", Harness: "hermes", Model: "openrouter/auto", StateDir: dir, Timeout: time.Second,
				MaxConcurrent: 1, Env: map[string]string{"OPENROUTER_API_KEY": "sk-or-x"}, Overrides: map[string]any{"binary": bin}})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			_, problem := p.executorRelease(t.Context(), direct, release)
			if len(tc.wants) == 0 && problem != "" {
				t.Errorf("the problem is %q, want none", problem)
			}
			for _, want := range append(tc.wants, bin) {
				if len(tc.wants) > 0 && !strings.Contains(problem, want) {
					t.Errorf("the problem lacks %q: %q", want, problem)
				}
			}
			if strings.Contains(problem, "install a release") {
				t.Errorf("the problem names an older release for its cause: %q", problem)
			}
		})
	}
}

// A PROBE THAT RAN OUT OF ITS TIME FAILED, and is said to have, whatever status its
// ending left: only one that ended by itself, well, is no failure.
//
// Mutation: read the exit status alone, or say that its runs would be refused, and a
// case goes red.
func TestAProbeThatDidNotFinishFailed(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		res  rawResult
		want string
	}{
		"ended well":             {rawResult{}, ""},
		"refused":                {rawResult{Result: childrun.Result{ExitCode: 2}}, "exited 2"},
		"out of time":            {rawResult{timedOut: true}, "did not finish within 7s"},
		"out of time and killed": {rawResult{timedOut: true, Result: childrun.Result{ExitCode: -1}}, "did not finish within 7s"},
		"cut inside a line":      {rawResult{Result: childrun.Result{CutLine: true}}, "did not finish: its stdout ended inside a line"},
	} {
		if got := probeFailed(&tc.res, 7*time.Second); (tc.want == "") != (got == "") || !strings.HasPrefix(got, tc.want) {
			t.Errorf("%s: the probe failed as %q, want %q", name, got, tc.want)
		}
		said := probeMeans(&tc.res, "/bin/one", "sub", "it is likely another")
		if told := strings.Contains(said, "would be refused"); told == tc.res.timedOut || !strings.HasSuffix(said, ": it is likely another") {
			t.Errorf("%s: the problem goes on %q: want its runs refused only where the program answered", name, said)
		}
	}
}
