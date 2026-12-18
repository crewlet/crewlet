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
// runs: `gone` reads ps's state where it cannot read the kernel's (a darwin
// box), so a zombie its parent has not reaped is over, and a process ps names
// running, or of which it says nothing, still runs, as `kill -0` found it.
//
// Mutation: take ps's zombie for running, or its silence for gone.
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
			forEachShell(t, func(t *testing.T, sh boxShell) {
				bin := t.TempDir()
				executor.WriteHostProgram(t, filepath.Join(bin, "ps"),
					"#!/bin/sh\n[ -z "+shellword.Quote(state)+" ] && exit 1\nprintf '%s\\n' "+shellword.Quote(state)+"\n")
				argv := sh.argv
				if len(argv) == 0 {
					argv = []string{"sh"}
				}
				// The case's own process: `kill -0` finds it, so ps decides.
				script := sh.prelude + gone + "if gone " + strconv.Itoa(os.Getpid()) + "; then echo gone; else echo runs; fi\n"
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
