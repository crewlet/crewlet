package executor_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// WITH NO /proc, A PROCESS PS CALLS A ZOMBIE IS GONE, under every shell a box
// with no /proc runs: `gone` reads ps's state where it cannot read the
// kernel's (a darwin box), so a zombie its parent has not reaped is over, and a
// process ps names running, or of which it says nothing, still runs, as
// `kill -0` found it.
//
// Mutation: take ps's zombie for running, or its silence for gone, or ask
// ps of another process: the stand-in answers only of the one asked about.
func TestWithNoProcAProcessPsCallsAZombieIsGone(t *testing.T) {
	t.Parallel()
	const probe = "[ -r /proc/self/stat ]"
	if strings.Count(executor.GoneFunction, probe) != 1 {
		t.Fatalf("gone no longer reads /proc through %q:\n%s", probe, executor.GoneFunction)
	}
	gone := strings.Replace(executor.GoneFunction, probe, "false", 1)
	for state, want := range map[string]bool{"Z": true, "Z+": true, "S": false, "": false} {
		t.Run(strconv.Quote(state), func(t *testing.T) {
			t.Parallel()
			forEachShellWithoutProc(t, func(t *testing.T, sh boxShell) {
				bin, pid := t.TempDir(), strconv.Itoa(os.Getpid())
				executor.WriteHostProgram(t, filepath.Join(bin, "ps"), "#!/bin/sh\n"+
					"[ \"$*\" = "+shellword.Quote("-o stat= -p "+pid)+" ] || { echo \"ps asked $*\" >&2; exit 2; }\n"+
					"[ -z "+shellword.Quote(state)+" ] && exit 1\nprintf '%s\\n' "+shellword.Quote(state)+"\n")
				argv := sh.argv
				if len(argv) == 0 {
					argv = []string{"sh"}
				}
				// The case's own process: `kill -0` finds it, so ps decides.
				script := sh.prelude + gone + "if gone " + pid + "; then echo gone; else echo runs; fi\n"
				cmd := exec.CommandContext(t.Context(), argv[0], append(slices.Clone(argv[1:]), "-c", script)...) //nolint:gosec // the script under test
				cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("gone under %s: %v\n%s", sh.name, err, out)
				}
				if got := strings.TrimSpace(string(out)); got != map[bool]string{true: "gone", false: "runs"}[want] {
					t.Errorf("with ps saying %q, gone answers %q", state, got)
				}
			})
		})
	}
}

// forEachShellWithoutProc runs test, in parallel, under every sh in
// [boxShells] a box with no /proc may run: a darwin host's direct box, whose
// sh is never busybox. Busybox is left out, not skipped: a build that prefers
// its applets runs its own ps, never the stand-in on PATH, and that ps reads
// /proc, so no box runs it there.
func forEachShellWithoutProc(t *testing.T, test func(t *testing.T, sh boxShell)) {
	t.Helper()
	var shells []boxShell
	for _, sh := range boxShells(t) {
		name := "sh"
		if len(sh.argv) > 0 {
			name = sh.argv[0]
		}
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatalf("%s, found once, is no longer on PATH: %v", name, err)
		}
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			path = resolved
		}
		if filepath.Base(path) != "busybox" {
			shells = append(shells, sh)
		}
	}
	if len(shells) == 0 {
		t.Fatal("no sh on PATH but busybox: a box with no /proc runs dash or bash; put either on PATH")
	}
	for _, sh := range shells {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			test(t, sh)
		})
	}
}
