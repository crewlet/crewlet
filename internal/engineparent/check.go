package engineparent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Installed is the path the next engine of this process's node is started from: this
// process's own, its links left to be followed, so that what is installed there by then is
// what runs. ASKED AS THE PROCESS STARTS: once another release is there, nothing tells the
// path this one was started by from any other.
func Installed() string { return program(os.Args[0]) }

// NextProgram is that path as a caretaker knows it: the name its parent process started it by. Its own program is that
// one's ("When the engine fails" in the package doc), and so is what [Installed] finds.
func NextProgram() string { return os.Args[0] }

// WouldFail is an engine that wouldn't start, and why, as the program it would be started
// from says.
type WouldFail struct {
	Reason string
	// Version is that program's release, empty where it couldn't be started itself.
	Version string
}

func (w *WouldFail) Error() string { return "the engine wouldn't start: " + w.Reason }

// checkGrace is how long a program asked whether it would start has to end once nobody
// waits for its answer. What it could be in is one request to where a keyring is kept.
const checkGrace = time.Second

// Check asks program whether an engine started from it with args would start: nil where it
// would, a [*WouldFail] where it wouldn't, and any other error where that couldn't be
// told. THE ENVIRONMENT IS THIS PROCESS'S, as the next engine's is below a parent; what
// starts one on its own may give it another.
func Check(ctx context.Context, program string, args ...string) error {
	cmd := exec.CommandContext(ctx, program, slices.Concat([]string{Command, "-" + CheckFlag}, args)...) //nolint:gosec // this program
	// NOTHING IT PRINTS IS THIS NODE'S LOG: what counts is said on its pipe, and the rest
	// only tells of one that ended without a word there.
	printed := &beginning{}
	cmd.Stderr, cmd.WaitDelay = printed, checkGrace
	c, err := start(cmd)
	if notStarted, ok := errors.AsType[*fs.PathError](err); ok && !lacksRoom(err) {
		return &WouldFail{Reason: notStarted.Error()}
	}
	if err != nil {
		return fmt.Errorf("starting %s to ask whether it would start: %w", program, err)
	}
	<-c.over
	switch said := <-c.said; {
	case said.Failed != nil:
		return &WouldFail{Reason: said.Failed.Error, Version: said.Failed.Version}
	case cmd.ProcessState.Success():
		return nil
	case ctx.Err() != nil:
		return fmt.Errorf("%s gave no answer: %w", program, context.Cause(ctx))
	case cmd.ProcessState.Exited():
		// ONE THAT CAN'T EVEN SAY WHY is no engine either: it panics, or is another program.
		return &WouldFail{Reason: fmt.Sprintf("%s ended without an answer (%s): %s", program, cmd.ProcessState, printed)}
	}
	return fmt.Errorf("%s was ended before it answered (%s)", program, cmd.ProcessState)
}

// lacksRoom reports a machine with no room for one more process, which says nothing of the
// program that was to be one.
func lacksRoom(err error) bool {
	return errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.ENOMEM)
}

// beginningMost is how much of what a program prints says how it ended: a panic's first
// lines, or the usage of one that is no `crewlet`.
const beginningMost = 1 << 10

// beginning keeps the first of what is written to it.
type beginning struct{ kept []byte }

func (b *beginning) Write(p []byte) (int, error) {
	b.kept = append(b.kept, p[:min(len(p), beginningMost-len(b.kept))]...)
	return len(p), nil
}

func (b *beginning) String() string {
	return strings.TrimSpace(strings.ToValidUTF8(string(b.kept), ""))
}
