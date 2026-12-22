//go:build linux || darwin

package jobsupervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/crewlet/crewlet/internal/procgroup"
)

// Memory is what a supervisor holds of its node's memory for as long as its job
// runs. Measured on linux/amd64 with the release build: 9.2 to 9.5 MiB of
// anonymous memory over three runs, which grows with neither the job nor its
// length. Its program's pages are the engine's own, held once for both. Taken
// as the same on macOS, where it was not measured.
const Memory = 10 << 20

// supervise is [Run] for a parsed command.
func supervise(grace time.Duration, left string, argv []string, stderr io.Writer) error {
	// FIRST, since it may start this process over ([gather]). Refused, the
	// command still runs and ends with its group, and whoever started this hears
	// of it ([Report.Await]).
	var gap string
	if err := gather(); err != nil {
		gap = err.Error()
		fmt.Fprintf(stderr, "crewlet %s: a process this job detaches may outlive it: %s\n", Command, gap)
	}
	report, err := reporter()
	if err != nil {
		return err
	}
	// CAUGHT BEFORE THE COMMAND STARTS, so an end asked for in between is
	// acted on. Caught, never ignored: an ignored signal stays ignored in the
	// command this starts, a caught one does not. Every other signal that would
	// end a process is dropped: one sent to the job's group is for the job.
	asked := make(chan os.Signal, 1)
	signal.Notify(asked, syscall.SIGTERM)
	signal.Notify(make(chan os.Signal, 1), syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT,
		syscall.SIGUSR1, syscall.SIGUSR2, syscall.SIGPIPE, syscall.SIGALRM)

	// NOT os/exec: its Wait and the reaping below would race for the command's
	// exit, and this process must reap children it never started.
	job, err := syscall.ForkExec(argv[0], argv, &syscall.ProcAttr{
		Env: os.Environ(), Files: []uintptr{0, 1, 2}})
	if err != nil {
		err = fmt.Errorf("job-supervisor: starting %s: %w", argv[0], err)
		report(reportFailed, err.Error())
		return err
	}
	report(reportStarted, gap)

	over, none := make(chan struct{}), make(chan struct{})
	go reap(job, over, none)
	select {
	case <-over:
	case <-asked:
	}
	file := &leftFile{path: left}
	return file.close(endLeft(context.Background(), procgroup.Descendants, near, none, grace, stderr, file))
}

// Record is what a supervisor writes, as JSON, of what it cannot end ([Argv]):
// each process, none where no listing named what is there, and why one could not
// be read or be sent a signal, "" for no such reason.
type Record struct {
	Left []procgroup.Left
	Why  string
}

// leftFile is the file at path a supervisor writes a [Record] to, "" for none.
type leftFile struct {
	path string
	file *os.File
}

// write puts r in the file, in place of what this wrote before. A NEW FILE OR
// NONE: a direct job can write beside it, and a named pipe put there would hold
// this process, and so the job, open for ever. So it is opened once, and written
// again through what that opened, whatever stands at path by then.
func (f *leftFile) write(r Record) error {
	if f.path == "" {
		return nil
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if f.file == nil {
		if f.file, err = os.OpenFile(f.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err != nil { //nolint:gosec // its starter's own path
			return err
		}
	}
	if _, err := f.file.WriteAt(raw, 0); err != nil {
		return err
	}
	return f.file.Truncate(int64(len(raw)))
}

// close has the file say what err says was left, and answers err. Where that is
// nothing, what this wrote before is gone.
func (f *leftFile) close(err error) error {
	var failed error
	if unended, ok := errors.AsType[*procgroup.LeftError](err); ok {
		r := Record{Left: unended.Left}
		if unended.Err != nil {
			r.Why = unended.Err.Error()
		}
		failed = f.write(r)
	} else if f.file != nil {
		failed = f.remove()
	}
	if f.file != nil {
		failed = errors.Join(failed, f.file.Close())
	}
	return errors.Join(err, failed)
}

// remove takes the file away, unless another stands at its path.
func (f *leftFile) remove() error {
	wrote, err := f.file.Stat()
	if err != nil {
		return err
	}
	there, err := os.Lstat(f.path)
	if errors.Is(err, fs.ErrNotExist) || err == nil && !os.SameFile(wrote, there) {
		return nil
	} else if err != nil {
		return err
	}
	return os.Remove(f.path)
}

// endUntil is [procgroup.EndUntil], but in a case that needs something left: an
// unprivileged process has none that refuses it SIGKILL.
var endUntil = procgroup.EndUntil

// endLeft ends what list names below this process, and near some of it sooner
// ([procgroup.Word]), given grace, until none closes ([procgroup.EndUntil]): no
// child is left. Where orphans come back ([orphansComeBack]) that is the
// kernel's word that nothing is, which listings only approach; elsewhere the
// listings say the rest.
//
// IT OUTLASTS THE GRACE while it finds something more to end: this process gone,
// what is left of its job is nobody's. Whoever refuses SIGKILL is in file at
// once: the engine kills this process 2 s past the grace, and one that refuses is
// given up on only a grace past it.
func endLeft(ctx context.Context, list, near func() ([]procgroup.Listed, error), none <-chan struct{},
	grace time.Duration, stderr io.Writer, file *leftFile) error {
	say := func(what any) { fmt.Fprintf(stderr, "crewlet %s: %v\n", Command, what) }
	return endUntil(ctx, func() ([]procgroup.Listed, error) {
		select {
		case <-none:
			if orphansComeBack {
				// Nothing is below this process to list: every ordinary job.
				return nil, nil
			}
		default:
		}
		return list()
	}, procgroup.Word{Gone: none, Near: near,
		Still: func(left error) { say(fmt.Sprintf("%v; it goes on while it finds more to end", left)) },
		Refused: func(left []procgroup.Left) {
			if err := file.write(Record{Left: left}); err != nil {
				say(fmt.Errorf("writing down what refuses to end: %w", err))
			}
		},
	}, grace, grace)
}

// reap waits on every child, the command and each orphan handed to this
// process, so none lingers as a zombie: over closes once job has ended, none
// once no child is left. Where orphans come back ([orphansComeBack]) one does
// before its parent can be waited on, so no child left is nothing left.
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

// reportWord names the pipe at fd as [reportVar] says it: [reportFD], where a
// supervisor finds it, then the pipe's device and inode, which a descriptor
// passed on or a program started over in place keeps.
func reportWord(fd int) (string, error) {
	var at syscall.Stat_t
	if err := syscall.Fstat(fd, &at); err != nil {
		return "", err
	}
	if at.Mode&syscall.S_IFMT != syscall.S_IFIFO {
		return "", errors.New("not a pipe")
	}
	return fmt.Sprintf("%d:%d:%d", reportFD, at.Dev, at.Ino), nil
}

// reporter is the supervisor's side: it says one thing, once. Started by hand,
// a supervisor is told of no pipe ([reportVar]), and says nothing: XNU's fstat
// of a kqueue answers S_IFIFO, so a pipe found at [reportFD] may be the Go
// runtime's poller, and closing it there ends this process. Told of one, it
// refuses any other at [reportFD], the runtime's included: a kqueue's inode is
// 0 (kqueue_stat), a pipe's its own.
func reporter() (func(word, what string), error) {
	told, set := os.LookupEnv(reportVar)
	// The job is no part of this: not the word, and not the pipe, which one
	// holding it would keep open.
	if err := os.Unsetenv(reportVar); err != nil {
		return nil, fmt.Errorf("job-supervisor: keeping %s from its job: %w", reportVar, err)
	}
	if !set {
		return func(string, string) {}, nil
	}
	const fix = "start it with jobsupervisor.Listen, or without " + reportVar
	here, err := reportWord(reportFD)
	if err != nil {
		return nil, fmt.Errorf("job-supervisor: %s=%q, but descriptor %d: %w; %s",
			reportVar, told, reportFD, err, fix)
	}
	if here != told {
		return nil, fmt.Errorf("job-supervisor: %s=%q, but the pipe at descriptor %d is %s; %s",
			reportVar, told, reportFD, here, fix)
	}
	syscall.CloseOnExec(reportFD)
	return func(word, what string) {
		_, _ = syscall.Write(reportFD, []byte(word+" "+strings.ReplaceAll(what, "\n", " ")+"\n"))
		_ = syscall.Close(reportFD)
	}, nil
}
