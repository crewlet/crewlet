//go:build linux

package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/procgroup"
)

// thisEngineOOMScoreAdj is the test process's own oom_score_adj: it is the
// engine every box this suite starts descends from.
func thisEngineOOMScoreAdj(t *testing.T) int {
	t.Helper()
	engine, err := readOOMScoreAdj(selfOOMScoreAdjFile)
	if err != nil {
		t.Fatalf("this host does not report the engine's oom_score_adj: %v", err)
	}
	return engine
}

// requireAheadOfTheEngine fails t unless reported — a box process's
// oom_score_adj as the kernel gave it — is what a box runs at beside this
// engine, and above the engine's own wherever the ceiling leaves room.
func requireAheadOfTheEngine(t *testing.T, what, reported string) {
	t.Helper()
	engine := thisEngineOOMScoreAdj(t)
	got, err := strconv.Atoi(strings.TrimSpace(reported))
	if err != nil {
		t.Fatalf("%s reported oom_score_adj %q: %v", what, reported, err)
	}
	if want := boxOOMScoreAdj(engine); got != want {
		t.Fatalf("%s runs at oom_score_adj %d beside an engine at %d, want %d", what, got, engine, want)
	}
	if engine < oomScoreAdjMax && got <= engine {
		t.Fatalf("%s runs at oom_score_adj %d beside an engine at %d: the kernel can take the engine first",
			what, got, engine)
	}
}

// Every process a direct box runs goes before its engine when memory runs
// out: an exec or setup command and what it starts, and the detached job and
// what it starts. Its supervisor does not ([TestAJobGoesBeforeItsSupervisor]).
func TestEveryProcessADirectBoxRunsGoesBeforeItsEngine(t *testing.T) {
	t.Parallel()
	box := mustCreate(t, newDirect(t), Spec{})

	res, err := box.Exec(t.Context(), "cat /proc/self/oom_score_adj", ExecOptions{})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("Exec: %v (exit %d, stderr %q)", err, res.ExitCode, res.Stderr)
	}
	requireAheadOfTheEngine(t, "a command an exec started", res.Stdout)

	_, err = box.StartBackground(t.Context(),
		"cat /proc/self/oom_score_adj > adj.tmp && mv adj.tmp adj && exec sleep 60", ExecOptions{})
	if err != nil {
		t.Fatalf("StartBackground: %v", err)
	}
	reported := filepath.Join(box.Home(), WorkspaceSubdir, "adj")
	var child []byte
	waitFor(t, 5*time.Second, func() bool {
		child, err = os.ReadFile(reported)
		return err == nil
	}, "the job never reported its oom_score_adj")
	requireAheadOfTheEngine(t, "a command the detached job started", string(child))
}

// A container box is started ahead of its engine — the runtime gives every
// `exec` into it the container's value — and an operator's own
// --oom-score-adj in run_args still wins, spliced after the backend's.
func TestAContainerBoxGoesBeforeItsEngineUnlessItsOperatorSaysOtherwise(t *testing.T) {
	t.Parallel()
	score, ok := boxOOMScore()
	if !ok {
		t.Fatal("this host does not report the engine's oom_score_adj")
	}
	requireAheadOfTheEngine(t, "a container box", strconv.Itoa(score))
	l := &Local{
		opts: LocalOptions{
			Placement: Container, Image: "img",
			RunArgs: []string{"--oom-score-adj", "-5"},
		},
		cli: containerCLI{path: fakeRuntime(t, "docker", dockerRootlessFormat, `[name=seccomp]`, 0)},
	}
	argv := l.runArgv(t.Context(), boxLayout{id: "b", root: t.TempDir()}, "crewlet-sbx-b", l.opts.Image)

	ours := slices.Index(argv, "--oom-score-adj")
	if ours < 0 || argv[ours+1] != strconv.Itoa(score) {
		t.Fatalf("argv = %v, want --oom-score-adj %d", argv, score)
	}
	theirs := slices.Index(argv[ours+2:], "--oom-score-adj")
	if theirs < 0 || argv[ours+2+theirs+1] != "-5" {
		t.Fatalf("argv = %v; the operator's --oom-score-adj must come after the backend's, "+
			"where the runtime takes the last, or it cannot override", argv)
	}
}

// THE JOB GOES BEFORE ITS SUPERVISOR when memory runs out: a supervisor the
// kernel took first would leave what it was holding to nobody.
func TestAJobGoesBeforeItsSupervisor(t *testing.T) {
	t.Parallel()
	box := mustCreate(t, newDirect(t), Spec{})
	pidFile := filepath.Join(t.TempDir(), "pid")
	if _, err := box.StartBackground(t.Context(), "echo $$ > "+pidFile+"; "+staying, ExecOptions{}); err != nil {
		t.Fatalf("StartBackground: %v", err)
	}
	job, supervisor := readPID(t, pidFile), recordedLeader(t, box).PID
	proc, found, err := procgroup.Inspect(job)
	if err != nil || !found || proc.Parent != supervisor || proc.Group != supervisor {
		t.Fatalf("the job's shell is %+v (%v, %v), want it a child of %d in its group", proc, found, err, supervisor)
	}
	if of := oomScoreAdj(t, job); of <= oomScoreAdj(t, supervisor) {
		t.Fatalf("the job's oom_score_adj %d is not above its supervisor's %d", of, oomScoreAdj(t, supervisor))
	}
}

// oomScoreAdj is pid's OOM priority as the kernel has it.
func oomScoreAdj(t *testing.T, pid int) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "oom_score_adj"))
	if err != nil {
		t.Fatal(err)
	}
	score, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	return score
}
