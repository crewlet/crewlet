package jobsupervisor

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/procgroup"
)

// The words a report opens with: the job runs, what the supervisor cannot do
// for it after the word; or it does not, and why.
const (
	reportStarted = "started"
	reportFailed  = "failed"
)

// reportFD is the descriptor a supervisor says how its job started on, once,
// where whoever started it left a pipe there and named it in reportVar
// ([Listen]).
const reportFD = 3

// reportVar names the variable that names the pipe at [reportFD]: the
// descriptor, then the pipe's device and inode ([reportWord]). SAID, NOT
// GUESSED, and by identity, not kind: a descriptor a supervisor was handed
// nothing at is the runtime's next, and on macOS its kqueue reads as a pipe.
const reportVar = "CREWLET_JOB_SUPERVISOR_REPORT"

// reportMost bounds a report: a word and a kernel's error.
const reportMost = 4 << 10

// Report is the starting side of a supervisor's report. The zero value is for
// a job started under no supervisor: nothing is said, and nothing is waited for.
type Report struct{ read, write *os.File }

// Listen has cmd, a supervisor's command ([Argv]) not started yet and its
// environment set, report how its job starts. The caller closes the report.
func Listen(cmd *exec.Cmd) (*Report, error) {
	read, write, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("job-supervisor: a pipe for its report: %w", err)
	}
	word, err := reportWord(int(write.Fd()))
	if err != nil {
		_, _ = read.Close(), write.Close()
		return nil, fmt.Errorf("job-supervisor: naming the pipe for its report: %w", err)
	}
	// The first of these is descriptor 3 in the child, where it looks, told so.
	cmd.ExtraFiles = []*os.File{write}
	env := cmd.Env
	if env == nil {
		env = cmd.Environ()
	}
	// Appended to a set environment, not rebuilt: Environ drops an entry
	// holding a NUL byte, which Start refuses.
	cmd.Env = append(slices.Clip(env), reportVar+"="+word)
	return &Report{read: read, write: write}, nil
}

// Await is what the supervisor said once cmd was started: gap is what it
// cannot do for its job, "" where it can do it all. An error is a job that is
// not running under it, and the caller ends whatever cmd is.
//
// A BINARY THAT DISPATCHES NO SUPERVISOR IS FOUND HERE: it runs something else
// and says nothing, and unheard its job would only be lost, with no reason.
func (r *Report) Await(bound time.Duration) (gap string, err error) {
	if r.read == nil {
		return "", nil
	}
	// This process's own end, so a supervisor that exits ends the read.
	_ = r.write.Close()
	if err = r.read.SetReadDeadline(time.Now().Add(bound)); err != nil {
		return "", fmt.Errorf("job-supervisor: bounding the wait for its report: %w", err)
	}
	line, err := bufio.NewReader(io.LimitReader(r.read, reportMost)).ReadString('\n')
	const undispatched = "a binary that starts a direct job dispatches its supervisor: a test binary calls " +
		"jobsupervisor.DispatchIfSupervisor first in its TestMain"
	switch {
	case errors.Is(err, os.ErrDeadlineExceeded):
		return "", fmt.Errorf("job-supervisor: it said nothing within %v, on a host too busy to start it or from "+
			"a binary that runs something else (%s)", bound, undispatched)
	case errors.Is(err, io.EOF):
		return "", fmt.Errorf("job-supervisor: it exited and started no job (%s)", undispatched)
	case err != nil:
		return "", fmt.Errorf("job-supervisor: reading its report: %w", err)
	}
	word, said, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
	switch word {
	case reportStarted:
		return said, nil
	case reportFailed:
		return "", errors.New(said)
	}
	return "", fmt.Errorf("job-supervisor: it said %q, which is no report", line)
}

// Close lets go of the report, read or not.
func (r *Report) Close() {
	if r.read != nil {
		_ = r.read.Close()
		_ = r.write.Close()
	}
}

// Probe starts a supervisor from exe over a command that does nothing, and
// answers as [Report.Await] does: the very calls a job's supervisor makes, in
// a process of its own, since the one that matters changes who the caller's
// orphans go to.
func Probe(exe string, bound time.Duration) (gap string, err error) {
	argv := Argv(exe, time.Second, "", []string{"/bin/sh", "-c", ":"})
	cmd := exec.Command(argv[0], argv[1:]...) //nolint:noctx // bounded by its report, and killed past it
	procgroup.Set(cmd)
	report, err := Listen(cmd)
	if err != nil {
		return "", err
	}
	defer report.Close()
	if err = cmd.Start(); err != nil {
		return "", fmt.Errorf("job-supervisor: starting it: %w", err)
	}
	gap, err = report.Await(bound)
	if err != nil {
		_ = procgroup.Kill(cmd.Process.Pid)
	}
	_ = cmd.Wait()
	return gap, err
}
