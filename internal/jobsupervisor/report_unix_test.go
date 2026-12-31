//go:build linux || darwin

package jobsupervisor_test

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/jobsupervisor"
	"github.com/crewlet/crewlet/internal/procgroup"
	"github.com/crewlet/crewlet/internal/programtest"
)

// reported starts argv under a supervisor with env beside its own environment,
// and is what the supervisor reported within bound.
func reported(t *testing.T, bound time.Duration, env string, argv ...string) (gap string, err error) {
	t.Helper()
	full := jobsupervisor.Argv(os.Args[0], shortGrace, "", argv)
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
// a job holding the pipe would keep a descriptor of the engine's for its life,
// and one told of it would tell a supervisor it starts of a pipe it has not.
//
// Mutation: say nothing once the command has started; leave the pipe open to
// the command, or the word of it in the command's environment.
func TestASupervisorSaysItsJobRuns(t *testing.T) {
	t.Parallel()
	held := filepath.Join(t.TempDir(), "held")
	gap, err := reported(t, within, "X=1", "/bin/sh", "-c", "(: >&3) 2> /dev/null && echo held > "+held+
		"; env | grep -q '^CREWLET_JOB_SUPERVISOR_REPORT=' && echo told >> "+held+"; exit 0")
	if err != nil || gap != "" {
		t.Fatalf("the supervisor reported %q, %v; want its job running and no gap", gap, err)
	}
	if _, err := os.Stat(held); err == nil {
		t.Error("the job was given its supervisor's pipe, or told of it")
	}
	if gap, err := jobsupervisor.Probe(os.Args[0], within); err != nil || gap != "" {
		t.Errorf("the probe answered %q, %v", gap, err)
	}
}

// A PROBE IS HANDED NOTHING OF THE ENGINE'S ENVIRONMENT, which holds its secrets,
// and answers all the same.
//
// Mutation: start it with its environment unset, and it is handed the key.
func TestAProbeIsHandedNoSecret(t *testing.T) {
	t.Setenv("CREWLET_TEST_KEY", "a-key-of-the-engine's")
	dir := t.TempDir()
	exe, handed := filepath.Join(dir, "crewlet"), filepath.Join(dir, "handed")
	if err := programtest.WriteFile(exe, []byte("#!/bin/sh\necho \"${CREWLET_TEST_KEY-nothing}\" > '"+handed+
		"'\nexec '"+os.Args[0]+"' \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if gap, err := jobsupervisor.Probe(exe, within); err != nil || gap != "" {
		t.Errorf("the probe answered %q, %v", gap, err)
	}
	if got, err := os.ReadFile(handed); err != nil || string(got) != "nothing\n" {
		t.Errorf("the supervisor was handed %q (%v), want nothing", got, err)
	}
}

// A SUPERVISOR TOLD OF NO PIPE SAYS NOTHING, whatever is at its report's
// descriptor, and runs its job: on macOS the Go runtime's kqueue reads as a
// pipe, and a supervisor that took it for its report closed it and died.
//
// Mutation: take any pipe at the descriptor for the report, and this one hears
// the start.
func TestASupervisorToldOfNoPipeSaysNothing(t *testing.T) {
	t.Parallel()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	ran := filepath.Join(t.TempDir(), "ran")
	full := jobsupervisor.Argv(os.Args[0], shortGrace, "", []string{"/bin/sh", "-c", "echo ran > " + ran})
	cmd := exec.CommandContext(t.Context(), full[0], full[1:]...)
	cmd.ExtraFiles = []*os.File{write}
	procgroup.Detach(cmd)
	err = cmd.Start()
	_ = write.Close()
	if err != nil {
		t.Fatalf("starting a supervisor: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the supervisor ended with %v", err)
	}
	if heard, err := io.ReadAll(read); err != nil || len(heard) > 0 {
		t.Errorf("a pipe it was not told of heard %q (%v)", heard, err)
	}
	if _, err := os.Stat(ran); err != nil {
		t.Errorf("its job did not run: %v", err)
	}
}

// A SUPERVISOR TOLD OF A PIPE THAT IS NOT THERE STARTS NOTHING, and says which
// variable told it: its line would go to whatever is at the descriptor, and
// close it. Another pipe there is what a kqueue the runtime put there reads as
// on macOS, which only the pipe's identity tells apart; a file named by its own
// identity is no pipe at all; and a variable set empty names nothing.
//
// Mutation: compare the descriptor alone, trust the variable without looking,
// take any named descriptor for a pipe, or read an empty variable as unset, and
// the job runs, its line at the descriptor.
func TestASupervisorToldOfAnotherPipeStartsNothing(t *testing.T) {
	t.Parallel()
	identity := func(t *testing.T, f *os.File) string {
		info, err := f.Stat()
		if err != nil {
			t.Fatal(err)
		}
		at := info.Sys().(*syscall.Stat_t)
		return fmt.Sprintf("3:%d:%d", at.Dev, at.Ino)
	}
	// Each puts something at the supervisor's descriptor 3, and says the word
	// it is told and how to read what reached the descriptor once it is over.
	for name, at := range map[string]func(t *testing.T) (held *os.File, word string, heard func() []byte){
		"another pipe": func(t *testing.T) (*os.File, string, func() []byte) {
			named, unnamed, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = named.Close(), unnamed.Close() })
			return pipeAt(t, identity(t, unnamed))
		},
		"a file named by its own identity": func(t *testing.T) (*os.File, string, func() []byte) {
			held, err := os.Create(filepath.Join(t.TempDir(), "held"))
			if err != nil {
				t.Fatal(err)
			}
			return held, identity(t, held), func() []byte {
				wrote, err := os.ReadFile(held.Name())
				if err != nil {
					t.Fatal(err)
				}
				return wrote
			}
		},
		"an empty variable": func(t *testing.T) (*os.File, string, func() []byte) {
			return pipeAt(t, "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ran := filepath.Join(t.TempDir(), "ran")
			held, word, heard := at(t)
			full := jobsupervisor.Argv(os.Args[0], shortGrace, "", []string{"/bin/sh", "-c", "echo ran > " + ran})
			cmd := exec.CommandContext(t.Context(), full[0], full[1:]...)
			cmd.Env = append(os.Environ(), "CREWLET_JOB_SUPERVISOR_REPORT="+word)
			cmd.ExtraFiles = []*os.File{held}
			var said strings.Builder
			cmd.Stderr = &said
			procgroup.Detach(cmd)
			err := cmd.Run()
			_ = held.Close()
			if err == nil {
				t.Error("the supervisor ended well")
			}
			if !strings.Contains(said.String(), "CREWLET_JOB_SUPERVISOR_REPORT") {
				t.Errorf("the supervisor said %q, naming no variable", said.String())
			}
			if _, err := os.Stat(ran); err == nil {
				t.Error("its job ran")
			}
			if wrote := heard(); len(wrote) > 0 {
				t.Errorf("its descriptor heard %q", wrote)
			}
		})
	}
}

// pipeAt is a pipe's write end to hand a supervisor as its descriptor 3, word,
// and what reached the pipe once the end is closed.
func pipeAt(t *testing.T, word string) (*os.File, string, func() []byte) {
	t.Helper()
	read, held, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = read.Close() })
	return held, word, func() []byte {
		heard, err := io.ReadAll(read)
		if err != nil {
			t.Fatal(err)
		}
		return heard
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
