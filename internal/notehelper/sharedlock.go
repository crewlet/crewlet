package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// errLockKept is a lock not had within the wait its caller set.
var errLockKept = errors.New("another run kept the lock")

// noLock is the token the engine's shell answers where the directory takes no
// new file, so no lock can be made there: nothing of a run's can be renamed into
// place there either.
const noLock = "-"

// sharedLock is the lock of the records beside a path other runs share, held by
// the engine's own shell (internal/sandbox/executor's heldLock), so that a run's
// shell and this helper wait for each other, and pass a lock whose holder died,
// by one rule. It is let go of by [sharedLock.release], or as the helper ends.
type sharedLock struct {
	at, token string
	shell     *exec.Cmd
	input     io.Closer
	stderr    bytes.Buffer // the shell's, whole once it ended
}

// takeSharedLock runs shell, on the path at its records begin with and args, until
// it says the token it holds the lock by, for wait at most (0: as long as shell
// itself waits; [errLockKept] past it, even where the shell answered as it was
// told to end: it lets go of the lock then). NOT ENDED WITH ctx: a shell killed
// outright would leave the lock to its lease, and [sharedLock.release] ends it.
func takeSharedLock(ctx context.Context, shell string, wait time.Duration, at string, args ...string) (*sharedLock, error) {
	l := &sharedLock{at: at}
	cmd := exec.CommandContext(context.WithoutCancel(ctx), "sh", append([]string{"-c", shell, "crewlet-lock", at}, args...)...) //nolint:gosec // the engine's own shell
	cmd.Stderr = &l.stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		return nil, err
	}
	var bound *time.Timer
	if wait > 0 {
		bound = time.AfterFunc(wait, func() {
			_ = cmd.Process.Signal(syscall.SIGTERM) // whose trap lets go of the lock
		})
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	late := bound != nil && !bound.Stop()
	l.shell, l.input = cmd, in
	if l.token = strings.TrimSpace(line); err == nil && l.token != "" && !late {
		return l, nil
	}
	l.release()
	if late {
		return nil, errLockKept
	}
	return nil, errors.New(strings.TrimSpace(l.stderr.String()))
}

// ours reports whether the lock is still held, no other run having broken it as
// one whose holder died; true where none could be made ([noLock]).
func (l *sharedLock) ours() bool {
	if l.token == noLock {
		return true
	}
	raw, err := os.ReadFile(l.at + ".lock")
	return err == nil && string(raw) == l.token
}

// release lets go of the lock.
func (l *sharedLock) release() {
	_ = l.input.Close()
	_ = l.shell.Wait()
}
