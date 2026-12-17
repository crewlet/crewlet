//go:build unix

package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// sweepProc is one process a case's process table holds.
type sweepProc struct {
	pid, parent, group, session int
	start                       int
	name, state                 string
}

// sweepShells are the shells a box's image runs /bin/sh as, those this machine
// has.
func sweepShells(t *testing.T) map[string][]string {
	t.Helper()
	shells := map[string][]string{"sh": {"/bin/sh"}}
	for _, name := range []string{"dash", "bash", "busybox"} {
		at, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		shells[name] = []string{at}
		if name == "busybox" {
			shells[name] = []string{at, "sh"}
		}
	}
	return shells
}

// A SWEEP TAKES THE JOB'S PROCESSES AND NO OTHER, judged by when each started
// and by its line of parents, over a process table written as the kernel
// writes one.
//
// Mutation: judge by the start alone, and an exec of the engine's, what it
// runs and what a setup command's server started are taken; take a line that
// meets a process the listing missed for the job's, and a torn one is; read a
// process's words from its first line, and one whose name holds a newline
// escapes; drop the check that pid 1 is the box's own, and the host's later
// processes are taken.
func TestASweepTakesTheJobsProcessesAndNoOther(t *testing.T) {
	t.Parallel()
	// The job: its first process, a child, one in a session of its own, and one
	// that named itself to be misread.
	job := []sweepProc{
		{pid: 30, parent: 1, group: 29, session: 29, start: 500},
		{pid: 31, parent: 30, group: 29, session: 29, start: 510},
		{pid: 33, parent: 1, group: 33, session: 33, start: 600},
		{pid: 35, parent: 33, group: 35, session: 35, start: 600, name: "a) S 0 0\n) S 0"},
	}
	others := []sweepProc{
		{pid: 1, parent: 0, group: 1, session: 1, start: 1},
		{pid: 7, parent: 1, group: 7, session: 7, start: 2},
		// A setup command's server, and what it started during the job.
		{pid: 20, parent: 1, group: 20, session: 20, start: 100},
		{pid: 21, parent: 20, group: 20, session: 20, start: 900},
		// An exec of the engine's during the job, and what it runs.
		{pid: 40, parent: 0, group: 40, session: 40, start: 700},
		{pid: 41, parent: 40, group: 40, session: 40, start: 701},
		{pid: 34, parent: 1, group: 34, session: 34, start: 650, state: "Z"},
		// Its parent is one the listing missed.
		{pid: 36, parent: 99, group: 36, session: 36, start: 800},
	}
	own := []sweepProc{{pid: 50, parent: 0, group: 50, session: 50, start: 950}}
	// The box shares the host's pid 1: the exec's line of parents is the
	// container runtime's, down from it.
	shared := []sweepProc{
		{pid: 12, parent: 1, group: 12, session: 12, start: 3},
		{pid: 50, parent: 12, group: 50, session: 50, start: 950},
	}
	recorded := jobStart{start: 500, group: 29}
	for _, tc := range []struct {
		name  string
		job   jobStart
		first int
		table [][]sweepProc
		want  string
	}{
		{"its start recorded", recorded, 30, [][]sweepProc{job, others, own}, "live 30 31 33 35"},
		{"its first process gone", recorded, 30, [][]sweepProc{job[2:], others, own}, "live 33 35"},
		{"its exec led no group", jobStart{start: 500}, 30, [][]sweepProc{job, others, own}, "live 30 31 33 35"},
		{"nothing recorded", jobStart{}, 30, [][]sweepProc{job, others, own}, "live 30 31 33 35"},
		{"nothing recorded and its first process gone", jobStart{}, 30, [][]sweepProc{job[2:], others, own}, sweepUnidentified},
		{"nothing of it left", recorded, 30, [][]sweepProc{others, own}, "live"},
		{"the host's processes shared", recorded, 30, [][]sweepProc{job, others, shared}, "live 30 31"},
		{"the host's processes shared, and no group", jobStart{start: 500}, 30, [][]sweepProc{job, others, shared}, sweepUnidentified},
	} {
		for shell, argv := range sweepShells(t) {
			t.Run(tc.name+"/"+shell, func(t *testing.T) {
				t.Parallel()
				proc := t.TempDir()
				for _, group := range tc.table {
					for _, p := range group {
						writeStat(t, proc, p)
					}
				}
				script := sweepKnown(tc.job, tc.first) + sweepScan + sweepReady + `echo "live$live"`
				for from, to := range map[string]string{"/proc/": proc + "/", `"$$"`: "50"} {
					if !strings.Contains(script, from) {
						t.Fatalf("the premise: the sweep no longer names %s", from)
					}
					script = strings.ReplaceAll(script, from, to)
				}
				out, err := exec.CommandContext(t.Context(), argv[0], append(argv[1:], "-c", script)...).CombinedOutput() //nolint:gosec // the case's own script
				if got := strings.TrimSpace(string(out)); err != nil || got != tc.want {
					t.Fatalf("the sweep found %q (%v), want %q", got, err, tc.want)
				}
			})
		}
	}
}

// writeStat writes p's line as /proc/<pid>/stat holds it, under dir.
func writeStat(t *testing.T, dir string, p sweepProc) {
	t.Helper()
	name, state := p.name, p.state
	if name == "" {
		name = "sh"
	}
	if state == "" {
		state = "S"
	}
	at := filepath.Join(dir, fmt.Sprint(p.pid))
	if err := os.Mkdir(at, 0o700); err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf("%d (%s) %s %d %d %d%s %d 0 0\n", p.pid, name, state, p.parent, p.group, p.session,
		strings.Repeat(" 0", 15), p.start)
	if err := os.WriteFile(filepath.Join(at, "stat"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
}

// WHAT A SWEEP COULD NOT DO IS AN ERROR THAT SAYS SO, and an end that left
// nothing is none.
//
// Mutation: read the exit status alone, and a job left running reads ended.
func TestASweepsAnswerSaysWhatIsLeft(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		res  ExecResult
		want string
	}{
		{ExecResult{}, ""},
		{ExecResult{Stdout: "a banner\n" + sweepLeft + " 41 42\n"}, "pids 41 42"},
		{ExecResult{Stdout: sweepUnidentified + "\n"}, ErrJobUnidentified.Error()},
		{ExecResult{ExitCode: 127, Stderr: "no shell"}, "no shell"},
	} {
		err := swept("box-1", 30, tc.res)
		if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("swept(%+v) = %v, want it to say %q", tc.res, err, tc.want)
		}
	}
}
