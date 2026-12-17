package jobsupervisor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/crewlet/crewlet/internal/procgroup"
)

// Memory is what a supervisor holds of its node's memory for as long as its job
// runs. Measured on linux/amd64 with the release build: 9.2 to 9.5 MiB of
// anonymous memory over three runs, which grows with neither the job nor its
// length. Its program's pages are the engine's own, held once for both.
const Memory = 10 << 20

// Available reports whether this kernel lets the engine's processes be child
// subreapers; the error is why not: a seccomp filter over the engine, since
// every kernel from 3.4 has it. Asked by the call [Run] makes, with the value
// that changes nothing: the engine is no subreaper, and stays none.
func Available() error {
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 0, 0, 0, 0); err != nil {
		return fmt.Errorf("the kernel refused PR_SET_CHILD_SUBREAPER: %w", err)
	}
	return nil
}

// supervise is [Run] for a parsed command.
func supervise(grace time.Duration, argv []string, stderr io.Writer) error {
	// CAUGHT BEFORE THE COMMAND STARTS, so an end asked for in between is
	// acted on. Caught, never ignored: an ignored signal stays ignored in the
	// command this starts, a caught one does not. Every other signal that would
	// end a process is dropped: one sent to the job's group is for the job.
	asked := make(chan os.Signal, 1)
	signal.Notify(asked, syscall.SIGTERM)
	signal.Notify(make(chan os.Signal, 1), syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT,
		syscall.SIGUSR1, syscall.SIGUSR2, syscall.SIGPIPE, syscall.SIGALRM)

	// Refused, the command still runs and ends with its group: the engine said
	// so once, when it probed the cell ([Available]).
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		fmt.Fprintf(stderr, "crewlet %s: a process this job detaches outlives it: %v\n", Command, err)
	}
	// NOT os/exec: its Wait and the reaping below would race for the command's
	// exit, and this process must reap children it never started.
	job, err := syscall.ForkExec(argv[0], argv, &syscall.ProcAttr{
		Env: os.Environ(), Files: []uintptr{0, 1, 2}})
	if err != nil {
		return fmt.Errorf("job-supervisor: starting %s: %w", argv[0], err)
	}

	over, none := make(chan struct{}), make(chan struct{})
	go reap(job, over, none)
	select {
	case <-none:
		// The command ended and left nothing: every ordinary job.
		return nil
	case <-over:
	case <-asked:
	}
	self := os.Getpid()
	return procgroup.End(context.Background(), func() ([]procgroup.Running, error) {
		select {
		case <-none:
			// No child is left, so nothing is below this process to list.
			return nil, nil
		default:
			return procgroup.Under(self)
		}
	}, grace, grace)
}

// reap waits on every child, the command and each orphan handed to this
// process, so none lingers as a zombie: over closes once job has ended, none
// once no child is left. An orphan is handed over before its parent can be
// waited on, so no child left is nothing left.
func reap(job int, over, none chan<- struct{}) {
	for {
		pid, err := syscall.Wait4(-1, nil, 0, nil)
		switch {
		case errors.Is(err, syscall.EINTR):
		case err != nil:
			close(none)
			return
		case pid == job:
			close(over)
		}
	}
}
