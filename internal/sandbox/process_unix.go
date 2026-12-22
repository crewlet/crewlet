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
	"syscall"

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

// hostProc runs cmd on the engine host, its output to stdout and stderr, and
// answers how it exited. Where ctx ends first its whole session is killed and
// reaped, and it answers no state and ctx's error.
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
	proc := exec.Command(cmd.argv[0], cmd.argv[1:]...) //nolint:noctx // ctx is enforced below, on the GROUP
	proc.Dir = cmd.cwd
	proc.Env = hostbox.Environ(cmd.env)
	procgroup.Detach(proc)
	// THE COPY OF ITS INPUT IS OURS, NOT os/exec's, whose Wait waits for it: a
	// source that blocks (a read's range, sent once the read has its header)
	// would hold the reap of a command that exited, or was killed, without
	// reading it. Held ([heldReader]), it is released at the reap; Wait closes
	// the pipe, so a copy into a command that is gone fails.
	var feed io.WriteCloser
	if cmd.stdin != nil {
		var err error
		if feed, err = proc.StdinPipe(); err != nil {
			return nil, fmt.Errorf("sandbox: a pipe for %q's input: %w", cmd.argv[0], err)
		}
	}
	proc.Stdout, proc.Stderr = stdout, stderr
	if err := proc.Start(); err != nil {
		return nil, fmt.Errorf("sandbox: starting %q: %w", cmd.argv[0], err)
	}
	var held *heldReader
	if feed != nil {
		held = &heldReader{r: readUnder(ctx, cmd.stdin)}
		defer held.release()
		go func() {
			_, _ = io.Copy(feed, held)
			_ = feed.Close()
		}()
	}
	done := make(chan error, 1)
	go func() { done <- waitOf(proc, cmd.env[BoxMarkVar]) }()
	select {
	case waited := <-done:
		if err := exitOnly(waited); err != nil {
			return proc.ProcessState, err
		}
		return proc.ProcessState, stdinUnread(held)
	case <-ctx.Done():
		logSignal("kill", proc.Process.Pid, procgroup.Kill(proc.Process.Pid))
		// Reap it, so the liveness probe does not read a zombie as alive.
		// Wait answers the kill's own exit; anything else (the output copy
		// failing) is logged, not lost.
		if err := exitOnly(<-done); err != nil {
			localLog.Warn("local_sandbox_wait_failed", "pgid", proc.Process.Pid, "error", err.Error())
		}
		return nil, ctx.Err()
	}
}

// boxTally is what the processes of each direct box use, by its id, and this
// process apart from them.
var boxTally = procgroup.NewTally(BoxMarkVar)

// waitOf waits for proc, started in the direct box named or in none (""): what it
// had is then that box's, not this process's.
func waitOf(proc *exec.Cmd, box string) error {
	if box == "" {
		return proc.Wait()
	}
	return boxTally.Wait(proc, box)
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

// exitOnly swallows a non-zero exit, which every caller reads off ExitCode,
// and surfaces only a genuine failure to run the command.
func exitOnly(err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return nil
	}
	return err
}

// askEnd sends script, a pid a direct box's job recorded for itself, the end
// request — SIGUSR1 — only while it is a living member of the job's recorded
// group ([procgroup.Leader.SignalMember]).
func askEnd(job procgroup.Leader, script int) error {
	return job.SignalMember(script, syscall.SIGUSR1)
}
