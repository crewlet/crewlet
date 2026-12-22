//go:build linux || darwin

package procgroup

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
)

// marked starts argv with entry for its whole environment.
func marked(t *testing.T, entry string, argv ...string) int {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...)
	cmd.Env = []string{entry}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd.Process.Pid
}

// A PROCESS THAT KEEPS REPLACING ITS PROGRAM IS IN EVERY LISTING, though about
// one reading in six of its environment is empty on Linux, on macOS some
// readings are torn, and on both bash, which runs the script, splits the
// variable at its '=' for a moment as it imports it (#2800).
//
// Mutation: read the environment once; take the split variable for none.
func TestAProcessReplacingItsProgramIsAlwaysListed(t *testing.T) {
	t.Parallel()
	bash := prereqtest.OnPath(t, "bash", "the case's script runs under it, as it imports its environment", "install bash")
	script := filepath.Join(t.TempDir(), "again")
	// Bash reads the script each time, so the kernel never runs a file this
	// process wrote, which a child forked meanwhile may hold open (ETXTBSY).
	if err := os.WriteFile(script, []byte("exec '"+bash+"' \"$0\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	entry := "CREWLET_PROCGROUP_AGAIN=" + strconv.Itoa(os.Getpid())
	pid := marked(t, entry, bash, script)
	for i := range 200 {
		procs, err := WithEnv(entry)
		if err != nil || !slices.ContainsFunc(procs, func(r Running) bool { return r.PID == pid }) {
			t.Fatalf("listing %d = %v, %v; want pid %d in it", i, procs, err, pid)
		}
	}
}

// WHAT END SAYS IS GONE HAS EXITED, found by its environment, which the kernel
// takes first.
//
// Mutation: go by the listing alone.
func TestWhatEndEndedByItsEnvironmentHasExited(t *testing.T) {
	t.Parallel()
	for i := range 40 {
		entry := "CREWLET_PROCGROUP_END=" + strconv.Itoa(os.Getpid()) + "." + strconv.Itoa(i)
		pid := marked(t, entry, "/bin/sh", "-c", "while :; do :; done")
		list := func() ([]Running, error) { return WithEnv(entry) }
		if err := End(t.Context(), list, 0, 30*time.Second); err != nil {
			t.Fatal(err)
		}
		if proc, found, err := Inspect(pid); err != nil || found && !proc.Zombie {
			t.Fatalf("round %d: pid %d is still running (%v)", i, pid, err)
		}
	}
}
