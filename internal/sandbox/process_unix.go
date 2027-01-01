//go:build unix

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/procgroup"
)

// [Local] is POSIX alone: each guarantee it gives is a POSIX primitive —
// process groups and killpg to reach a harness's whole tree, SIGSTOP/SIGCONT
// for the clarification pause, the kernel's start time for the pid-reuse
// guard. No other platform builds the engine at all (internal/store's
// platform.go), so there is no fallback to refuse at run time.

// runHost runs one command on the engine host and captures it ([hostProc]).
//
// ITS OWN TIMEOUT, or the caller's deadline, IS EXIT 124; A CALLER THAT
// CANCELLED IS AN ERROR wrapping that cancellation. The tree dies either way,
// but a cancelled command ran out of nothing: as 124 it would read as the box
// timing out, or an image the runtime would not start, for a launch this node
// cancelled.
func runHost(ctx context.Context, cmd hostCommand) (ExecResult, error) {
	timeout := cmd.timeout
	if timeout <= 0 {
		timeout = ControlTimeout
	}
	caller := ctx
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var stdout, stderr capture
	state, err := hostProc(ctx, cmd, &stdout, &stderr)
	switch {
	case state != nil:
		code, said := hostExit(state, stderr.String())
		return ExecResult{ExitCode: code, Stdout: stdout.String(), Stderr: said}, err
	case ctx.Err() == nil:
		return ExecResult{}, err
	case cancelledBy(caller):
		return ExecResult{Stdout: stdout.String(), Stderr: stderr.String()},
			fmt.Errorf("sandbox: %s was stopped by its caller: %w", cmd.argv[0], caller.Err())
	}
	// THE NOTICE, THEN WHAT IT SAID: stderr is where a stuck child explains
	// itself (a registry auth prompt, a stalled pull, a missing image), and the
	// timeout line alone leaves nothing to act on.
	detail := fmt.Sprintf("timed out after %s", timeout)
	if said := strings.TrimSpace(stderr.String()); said != "" {
		detail += "\n" + said
	}
	return ExecResult{ExitCode: 124, Stdout: stdout.String(), Stderr: detail}, nil
}

// killedWait is how long a command killed at ctx's end is waited for: to be
// reaped, and for the output it had written, which is in its pipes already, to be
// copied. Both take milliseconds on a node with any time to spare, and a caller
// whose timeout has passed is owed its answer.
const killedWait = time.Second

// hostProc runs cmd on the engine host, its output to stdout and stderr, and
// answers how it exited, once everything it started has let go of that output.
// Where ctx ends first its whole session is killed, and it answers no state and
// ctx's error within [killedWait], or once stdout and stderr have taken what they
// were being given: a Write of the caller's is never cut. A process that left the
// session lives on.
//
// The command gets its own session, as a launched job does, so a kill takes
// the whole tree: a stuck child of `docker run` outlives a kill of the process
// the engine holds. Not exec.CommandContext, whose Cancel kills the immediate
// child only.
func hostProc(ctx context.Context, cmd hostCommand, stdout, stderr io.Writer) (*os.ProcessState, error) {
	if len(cmd.argv) == 0 {
		return nil, errors.New("sandbox: runHost needs a command")
	}
	// A MISSING ENVIRONMENT IS NOT AN EMPTY ONE: os/exec hands a child whose
	// Env is nil the ENGINE's — its keyring, Tier A tokens and every
	// credential. Refused, so a caller that forgets leaks none of it.
	if cmd.env == nil {
		return nil, fmt.Errorf("sandbox: %s was about to run with no "+
			"environment of its own, which os/exec would fill with the engine's; "+
			"it was not started", cmd.argv[0])
	}
	if cmd.missing != nil {
		return nil, cmd.missing
	}
	proc := exec.Command(cmd.argv[0], cmd.argv[1:]...) //nolint:noctx // ctx is enforced below, on the GROUP
	proc.Dir = cmd.cwd
	proc.Env = hostbox.Environ(cmd.env)
	procgroup.Detach(proc)
	// THE COPIES OF ITS INPUT AND ITS OUTPUT ARE OURS, NOT os/exec's, whose Wait
	// waits for them. A source that blocks (a read's range, sent once the read has
	// its header) would hold the return of a command that exited, or was killed,
	// without reading it: held ([heldReader]), it is let go of as this returns. And
	// a process the command left behind may hold its output open for as long as it
	// lives: the command is reaped, and counted ([procgroup.Tally.Wait]), all the
	// same.
	pipes, err := openPipes(cmd.stdin != nil, os.Pipe)
	if err != nil {
		return nil, fmt.Errorf("sandbox: the pipes of %q: %w", cmd.argv[0], err)
	}
	defer closeAll(pipes.stdin, pipes.stdout, pipes.stderr)
	proc.Stdout, proc.Stderr = pipes.itsStdout, pipes.itsStderr
	if cmd.stdin != nil {
		proc.Stdin = pipes.itsStdin
	}
	err = proc.Start()
	// The command has its own of these now, or never will.
	closeAll(pipes.itsStdin, pipes.itsStdout, pipes.itsStderr)
	if err != nil {
		return nil, fmt.Errorf("sandbox: starting %q: %w", cmd.argv[0], err)
	}
	pid := proc.Process.Pid
	// IDENTIFIED BEFORE ANYTHING CAN REAP IT, while its pid is certainly its own: the
	// kill may come once it is reaped, when only this tells its group from a later
	// process's. One that cannot be told is ended now.
	leader, err := procgroup.Identify(pid)
	if err != nil {
		logSignal("kill", pid, procgroup.Kill(pid))
		_, _ = proc.Process.Wait()
		return nil, fmt.Errorf("sandbox: %q was ended as it started, since no later signal to it could be "+
			"checked: %w", cmd.argv[0], err)
	}
	var held *heldReader
	if cmd.stdin != nil {
		held = &heldReader{r: readUnder(ctx, cmd.stdin)}
		defer held.release()
		go func() {
			_, _ = io.Copy(pipes.stdin, held)
			_ = pipes.stdin.Close()
		}()
	}
	var copies sync.WaitGroup
	var failed [2]error
	copies.Go(func() { failed[0] = copyOutput(stdout, pipes.stdout) })
	copies.Go(func() { failed[1] = copyOutput(stderr, pipes.stderr) })
	var state *os.ProcessState
	done, reaped := make(chan error, 1), make(chan struct{})
	go func() {
		var unwaited error
		state, unwaited = waitOf(proc.Process, cmd.env[BoxMarkVar])
		close(reaped)
		copies.Wait()
		// A copy that failed says nothing of a command that failed itself, which
		// may be why.
		if unwaited == nil && state.Success() {
			unwaited = errors.Join(failed[:]...)
		}
		done <- unwaited
	}()
	select {
	case err := <-done:
		if err != nil {
			return state, err
		}
		return state, stdinUnread(held)
	case <-ctx.Done():
	}
	killSession(leader, reaped)
	select {
	case err := <-done:
		if err != nil {
			localLog.Warn("local_sandbox_wait_failed", "pgid", pid, "error", err.Error())
		}
	case <-time.After(killedWait):
		// THE COPIES END WITH THE COMMAND, not with what holds its output, which is
		// told that nobody reads; and nothing is written to the caller's after this.
		closeAll(pipes.stdout, pipes.stderr)
		copies.Wait()
		localLog.Warn("local_sandbox_command_outlived", "pgid", pid, "detail", "the command was killed at its "+
			"timeout or its caller's cancel, and a process it started runs on in a session of its own with its "+
			"output open, or it could not be ended itself")
	}
	return nil, ctx.Err()
}

// killSession kills what is left of the session of a command, and never a group that
// has its pid by now ([procgroup.Leader.Current]). WHERE THAT CANNOT BE READ, as on a
// node with no file descriptor free, it kills all the same until reaped says that the
// leader is, since no other kill comes. The pid is the leader's own until the reap, which
// reaped tells a goroutine's turn late: a kill in that turn, its check failed too, could
// reach a group that took the pid.
func killSession(leader procgroup.Leader, reaped <-chan struct{}) {
	current, err := leader.Current()
	if err != nil {
		select {
		case <-reaped:
		default:
			current, err = true, nil
		}
	}
	switch {
	case err != nil:
		localLog.Warn("local_sandbox_signal_withheld", "signal", "kill", "pgid", leader.PID, "error", err.Error(),
			"detail", "whether the process group is still the command's could not be read, so the signal is not "+
				"sent: it may be another's by now")
	case current:
		logSignal("kill", leader.PID, procgroup.Kill(leader.PID))
	}
}

// hostPipes is a command's pipes: this process's end of each, and the command's. stdin
// is nil for a command that is given nothing.
type hostPipes struct {
	stdin, stdout, stderr          *os.File
	itsStdin, itsStdout, itsStderr *os.File
}

// openPipes opens a command's pipes by pipe, all of them or none. NOT os/exec's
// (StdoutPipe): each keeps the command's end to itself, open until the collector
// finds it where a later one fails, which is where a node is short of descriptors.
func openPipes(fed bool, pipe func() (r, w *os.File, err error)) (hostPipes, error) {
	var p hostPipes
	var err error
	if fed {
		p.itsStdin, p.stdin, err = pipe()
	}
	if err == nil {
		p.stdout, p.itsStdout, err = pipe()
	}
	if err == nil {
		p.stderr, p.itsStderr, err = pipe()
	}
	if err != nil {
		closeAll(p.stdin, p.itsStdin, p.stdout, p.itsStdout)
		return hostPipes{}, err
	}
	return p, nil
}

// closeAll closes files, those that are nil or closed already left as they are.
func closeAll(files ...*os.File) {
	for _, f := range files {
		_ = f.Close() // [os.ErrInvalid] for nil, [os.ErrClosed] for one closed.
	}
}

// copyOutput copies what a command writes until everything that has it open is done
// with it, or from is closed. It closes from: where to takes no more, what still
// writes is told so.
func copyOutput(to io.Writer, from io.ReadCloser) error {
	defer func() { _ = from.Close() }()
	_, err := io.Copy(to, from)
	return err
}

// boxTally is what the processes of each direct box use, by its id, and this
// process apart from them.
var boxTally = procgroup.NewTally(BoxMarkVar)

// waitOf waits for child, started in the direct box named or in none (""): what it
// had is then that box's, not this process's.
func waitOf(child *os.Process, box string) (*os.ProcessState, error) {
	if box == "" {
		return child.Wait()
	}
	return boxTally.Wait(child, box)
}

// hostExit is the status a finished host process reports, and what it said on
// stderr, with a SIGNAL read the way a shell reads one: 128 plus its number,
// and the signal named after whatever the process printed.
//
// os.ProcessState.ExitCode answers -1 for a signalled process, but ExitCode is
// read everywhere as an exit status: a setup shell killed by OOM would read
// "failed (exit -1)", a status no process exits with, naming no signal. 128+n
// matches how a shell reports its child (137 for SIGKILL) and how `docker
// exec` reports a container box's command.
func hostExit(state *os.ProcessState, stderr string) (int, string) {
	status, ok := state.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() {
		return state.ExitCode(), stderr
	}
	signal := status.Signal()
	note := fmt.Sprintf("killed by signal %d (%s)", int(signal), signal)
	if said := strings.TrimRight(stderr, "\n"); said != "" {
		note = said + "\n" + note
	}
	return 128 + int(signal), note
}

// askEnd sends script, a pid a direct box's job recorded for itself, the end
// request — SIGUSR1 — only while it is a living member of the job's recorded
// group ([procgroup.Leader.SignalMember]).
func askEnd(job procgroup.Leader, script int) error {
	return job.SignalMember(script, syscall.SIGUSR1)
}
