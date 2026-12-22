// Package jobsupervisor is the process a `direct` box's job runs under:
// `crewlet job-supervisor [--left FILE] <grace> <command...>`, this same binary,
// which starts the command as its child and, once it is over, ends everything it
// left.
//
// # Why a process, and not the engine
//
// A job is a tree an agent controls. A process in it that starts a session of
// its own (setsid, a double fork, a daemon) leaves the job's process group, and
// once its parent exits nothing in the kernel's table ties it to the job: it is
// init's child, like any other. Signalling the group never reaches it.
//
// Linux ties it back for a process that asked to be a CHILD SUBREAPER: an
// orphan is handed to its nearest living ancestor that is one, not to init. So
// with one above the job, everything the job ever starts stays below it
// whatever it does to its session, its group or its environment, and
// [procgroup.Under] finds it.
//
// macOS has no subreaper, and launchd takes every orphan. It ties a process
// back by who is RESPONSIBLE for it, which a fork and an exec pass on whatever
// the process does, so a supervisor there makes itself responsible for itself,
// and everything the job starts names it ([gather]). That is an undocumented
// facility of the kernel: looked up, never linked, and where a macOS lacks it
// ([Report.Await]) a supervisor reaches its group and its living descendants, and
// the rest is left to the box's mark (below).
//
// The engine is not that ancestor. It would inherit the orphans of every job
// and of every other child it has with no way to tell them apart, it would have
// to reap them beside os/exec's own waits, and its restart, which a direct job
// outlives on purpose, would let go of them all.
//
// # What it does
//
// It leads the job's session and process group, so the pid and start time a box
// records are its own, and the job is over when it exits. It starts the command
// in that same group with the streams and environment it was given, reaps
// whatever dies below it, and ends what is left ([procgroup.EndUntil]: SIGTERM,
// the grace, SIGKILL until nothing is) when either happens:
//
//   - the command ends, however it ends, the engine running or not;
//   - it is sent SIGTERM, which is how the engine ends a job before its time.
//
// Then it exits. On Linux what is left is the kernel's word, never a listing's:
// as a subreaper, whatever descends from it is its child or below one, so its
// wait answering ECHILD is nothing left, where a chain forking and exiting
// faster than /proc is read can slip past every listing. On macOS ECHILD says
// only that its own children are gone, and the listings, read until they settle,
// say the rest. No other signal ends it but SIGKILL, which the engine sends
// only after it has killed what it finds below it.
//
// It holds the job open, however long, while it finds something new to end:
// gone, it would leave that to nobody. What it leaves is what it can do no more
// about ([procgroup.EndUntil]): a process still there a whole grace after its
// SIGKILL, which can start nothing; one that has refused the signal for as long,
// another user's (a daemon started through sudo), with what that goes on
// starting; or one the kernel says is there and nothing has named for a whole
// grace. Beside one that refuses it goes on for twelve graces at most, whatever
// is still found. It names them on stderr, which in a box is /dev/null, and in
// the file it was given ([Argv]), which the engine logs: no sweep of the engine's
// finds another user's process, whose environment it may not read. Who refuses is
// in the file from its first refusal, since the engine kills a supervisor before
// it would leave one. On macOS another user's process is not in its listings, and
// is left with nothing said.
//
// # It says how its job started
//
// Whoever starts it leaves a pipe at descriptor 3, says so in its environment
// ([Listen]), and hears one line:
// the job runs, with what the kernel refused the supervisor, or it does not, and
// why. Without it a kernel's refusal would be said on a job's stderr, which
// nobody reads, and a binary that does not dispatch this command would lose
// every job it starts with no reason given. A cell is probed the same way
// ([Probe]), by starting one: a filter may refuse the call a supervisor makes
// and allow the same call with another value.
//
// # What it cannot do
//
// A direct job runs as the engine's own user, so it can kill its supervisor,
// and what it had already detached is then nobody's. The box's environment
// marks every process started in it, and the engine looks for the mark when the
// box is kept or released, and as soon as it has killed a supervisor itself
// (internal/sandbox). A run that kills its supervisor AND clears its processes'
// environment leaves them running: `direct` is no isolation boundary, and
// docs/concepts/code-sandbox.md says so.
//
// # It reads nothing but its argument
//
// As internal/mcprelay does, and for its reason: the environment is the box's,
// not the engine's. The command arrives on argv, which is where a job's command
// line already was.
//
// Linux and macOS alone: elsewhere a job starts with no supervisor.
package jobsupervisor

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"time"
)

// Command is the subcommand a supervisor runs as, one name for the binary's
// dispatch, the argv a box starts and the test binaries that stand in for the
// engine ([DispatchIfSupervisor]).
const Command = "job-supervisor"

// leftFlag names the file for what a supervisor leaves ([Argv]).
const leftFlag = "--left"

// Argv is the command that supervises argv: exe is this binary, and grace is
// what each process argv leaves behind is given between SIGTERM and SIGKILL.
// What it cannot end it writes to the file left, "" for nowhere, as a [Record]:
// who refuses SIGKILL as soon as one does, and what it leaves as it exits. No
// file is there where that is nothing, and one it did not write is not touched.
func Argv(exe string, grace time.Duration, left string, argv []string) []string {
	full := []string{exe, Command}
	if left != "" {
		full = append(full, leftFlag, left)
	}
	return append(append(full, grace.String()), argv...)
}

// Run supervises the command in args, `[--left FILE] <grace> <command...>`, and
// returns once nothing it started is running. The command's own result is not
// reported: a job writes its result to its box's files, which is all its reader
// reads.
func Run(args []string, stderr io.Writer) error {
	var left string
	if len(args) > 1 && args[0] == leftFlag {
		left, args = args[1], args[2:]
	}
	if len(args) < 2 {
		fmt.Fprintf(stderr, "usage: crewlet %s [%s FILE] <grace> <command...>\n", Command, leftFlag)
		return errors.New("job-supervisor: expects a grace and the command to run")
	}
	grace, err := time.ParseDuration(args[0])
	if err != nil || grace <= 0 {
		return fmt.Errorf("job-supervisor: %q is not a grace: want a duration such as 5s", args[0])
	}
	return supervise(grace, left, args[1:], stderr)
}

// DispatchIfSupervisor runs this process as a supervisor when it was started as
// one and exits; otherwise it returns at once.
//
// For every test binary that starts a job in a direct box: the box names its
// own executable, under `go test` the test binary, which without this runs its
// suite instead, and the start fails saying so ([Report.Await]). The binary's own
// dispatch is [Run] in its command switch.
func DispatchIfSupervisor() {
	if len(os.Args) < 2 || os.Args[1] != Command {
		return
	}
	code := 0
	if err := Run(os.Args[2:], os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 1
	}
	// NOT os.Exit: a race-built binary that exits 0 sleeps a second in the race
	// runtime's finaliser, and a box's job is over only when this process is.
	syscall.Exit(code)
}
