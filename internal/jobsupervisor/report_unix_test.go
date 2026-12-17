//go:build linux || darwin

package jobsupervisor_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/jobsupervisor"
	"github.com/crewlet/crewlet/internal/procgroup"
)

// reported starts argv under a supervisor with env beside its own environment,
// and is what the supervisor reported within bound.
func reported(t *testing.T, bound time.Duration, env string, argv ...string) (gap string, err error) {
	t.Helper()
	full := jobsupervisor.Argv(os.Args[0], shortGrace, argv)
	cmd := exec.CommandContext(t.Context(), full[0], full[1:]...)
	cmd.Env = append(os.Environ(), env)
	procgroup.Detach(cmd)
	report, err := jobsupervisor.Listen(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer report.Close()
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting a supervisor: %v", err)
	}
	gap, err = report.Await(bound)
	if err != nil {
		_ = procgroup.Kill(cmd.Process.Pid)
	}
	_ = cmd.Wait()
	return gap, err
}

// A JOB THAT RUNS IS SAID TO RUN, and the pipe it was said on is no part of it:
// a job holding the pipe would keep a descriptor of the engine's for its life.
//
// Mutation: say nothing once the command has started; leave the pipe open to
// the command.
func TestASupervisorSaysItsJobRuns(t *testing.T) {
	t.Parallel()
	held := filepath.Join(t.TempDir(), "held")
	gap, err := reported(t, within, "X=1", "/bin/sh", "-c", "(: >&3) 2> /dev/null && echo held > "+held+"; exit 0")
	if err != nil || gap != "" {
		t.Fatalf("the supervisor reported %q, %v; want its job running and no gap", gap, err)
	}
	if _, err := os.Stat(held); err == nil {
		t.Error("the job was given its supervisor's pipe")
	}
	if gap, err := jobsupervisor.Probe(os.Args[0], within); err != nil || gap != "" {
		t.Errorf("the probe answered %q, %v", gap, err)
	}
}

// A JOB THAT DOES NOT RUN IS AN ERROR THAT SAYS WHY: a command that cannot be
// started, and a binary that runs something else as the supervisor, whether it
// is over or goes on.
//
// Mutation: answer a silent binary as a running job, or report a failed start
// as a started one.
func TestAStartWithNoJobSaysWhy(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		bound     time.Duration
		env, want string
		argv      []string
	}{
		"no such command": {within, "X=1", "/nonexistent: no such file", []string{"/nonexistent"}},
		"a binary that exits": {within, undispatchedEnv + "=exits", "jobsupervisor.DispatchIfSupervisor",
			[]string{"/bin/sh", "-c", ":"}},
		"a binary that holds on": {100 * time.Millisecond, undispatchedEnv + "=holds on",
			"jobsupervisor.DispatchIfSupervisor", []string{"/bin/sh", "-c", ":"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if gap, err := reported(t, tc.bound, tc.env, tc.argv...); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("reported %q, %v; want an error naming %q", gap, err, tc.want)
			}
		})
	}
}
