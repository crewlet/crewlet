package engineparent

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/crewlet/crewlet/internal/childpipe"
)

// Memory is what a parent holds of its node's memory for as long as the node runs.
// Measured on linux/amd64 with the release build: 8.4 to 8.7 MiB of anonymous memory
// over three runs, which nothing the engine does moves. Its program's pages are the
// engine's own, held once for both. Taken as the same on macOS, where it was not
// measured.
const Memory = 10 << 20

// Ended is an engine that ended with a status other than 0, for the caller to end
// with too. The engine has said why itself.
type Ended struct{ Status int }

func (e *Ended) Error() string { return fmt.Sprintf("the engine ended with status %d", e.Status) }

// Run starts the engine, stays beside it and answers how the node ended: nil as an
// engine that ended well, or an [Ended]. It starts the engine again each time the
// engine asked for that and nobody has asked the node to stop. Where a signal ended
// the engine it doesn't return: this process ends by the same one.
//
// The first engine's command line is this process's own, with [Command] in the place
// of `run`, and a later one's is what the engine before it asked for. A process that
// wasn't started as a run is refused: what it started would be some other program, or
// itself again.
func Run() error {
	if len(os.Args) < 2 || os.Args[1] != parentCommand {
		return fmt.Errorf("this process was not started as `crewlet %s`, so it has no engine to start as `crewlet %s`",
			parentCommand, Command)
	}
	n := &node{program: program(os.Args[0]), args: append([]string{Command}, os.Args[2:]...),
		asked: make(chan os.Signal, 4)}
	// CAUGHT BEFORE THE FIRST START, so what is asked in between is acted on. An
	// engine starts with a caught signal at its default, and one this process was
	// started ignoring, a hangup under nohup, still ignored.
	signal.Notify(n.asked, syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT)
	defer signal.Stop(n.asked)
	for {
		end, said, err := n.once()
		if err != nil {
			return err
		}
		if said.Again && !n.toStop() {
			if len(said.Args) > 0 {
				n.args = append([]string{Command}, said.Args...)
			}
			continue
		}
		return endAs(end)
	}
}

// node is one `crewlet run`.
type node struct {
	program string
	args    []string
	asked   chan os.Signal
	// stopping is whether this process has been asked to stop: once it has, no
	// engine is started again.
	stopping bool
}

// once runs one engine to its end: how it ended, and what it said it needs.
func (n *node) once() (end syscall.WaitStatus, said report, err error) {
	lifeline, hold, err := os.Pipe()
	if err != nil {
		return 0, report{}, fmt.Errorf("a pipe to the engine: %w", err)
	}
	defer func() { _ = hold.Close() }()
	reports, say, err := os.Pipe()
	if err != nil {
		_ = lifeline.Close()
		return 0, report{}, fmt.Errorf("a pipe from the engine: %w", err)
	}
	defer func() { _ = reports.Close() }()

	cmd := exec.Command(n.program, n.args...) //nolint:gosec,noctx // this program; the lifeline ends it, not a context
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = childpipe.Give(cmd, pipesVar, lifeline, say)
	if err == nil {
		err = cmd.Start()
	}
	// The engine has copies of its own: with one left here the reports would
	// never end.
	_, _ = lifeline.Close(), say.Close()
	if err != nil {
		return 0, report{}, fmt.Errorf("starting the engine: %w", err)
	}

	heard := make(chan report, 1)
	go func() { heard <- hear(reports) }()
	over := make(chan struct{})
	go func() {
		_ = cmd.Wait() // how it ended is on its ProcessState
		close(over)
	}()
	for {
		select {
		case <-over:
			end, _ = cmd.ProcessState.Sys().(syscall.WaitStatus)
			// Ends with the engine, the pipe's one holder.
			return end, <-heard, nil
		case asked := <-n.asked:
			s, _ := asked.(syscall.Signal) // what every one of them is here
			switch {
			case s == syscall.SIGQUIT:
				_ = cmd.Process.Signal(s)
			case !n.stopping:
				n.stopping = true
				_ = hold.Close()
			default:
				_ = cmd.Process.Kill()
				<-over
				endBy(s)
			}
		}
	}
}

// toStop reports whether this process has been asked to stop, by a signal that came
// while no engine ran included.
func (n *node) toStop() bool {
	for !n.stopping {
		select {
		case s := <-n.asked:
			n.stopping = s != syscall.SIGQUIT
		default:
			return false
		}
	}
	return true
}

// reportMost bounds a report's line. Past it a line says nothing, and is read all
// the same, or the engine would be held writing it.
const reportMost = 64 << 10

// hear reads what the engine reports to the end, and is the last thing it said it
// needs. A line that is no report this build reads says nothing.
func hear(reports io.Reader) (said report) {
	in := bufio.NewReaderSize(reports, reportMost)
	for {
		line, more, err := in.ReadLine()
		if err != nil {
			return said
		}
		var r report
		if !more && json.Unmarshal(line, &r) == nil && r.Again {
			said = r
		}
		for more && err == nil {
			_, more, err = in.ReadLine()
		}
	}
}

// endAs ends this process as an engine ended: by its signal, or with its status for
// the caller. A signal whose default is to dump core is a status instead, the one a
// shell gives it: raised here, it would dump this process and not the engine.
func endAs(end syscall.WaitStatus) error {
	if end.Signaled() {
		switch s := end.Signal(); s {
		case syscall.SIGHUP, syscall.SIGINT, syscall.SIGKILL, syscall.SIGTERM:
			endBy(s)
		default:
			return &Ended{Status: 128 + int(s)}
		}
	}
	if status := end.ExitStatus(); status != 0 {
		return &Ended{Status: status}
	}
	return nil
}

// noEffect is how long a process waits for a signal it sent itself to end it before
// it exits instead. The kernel delivers it at once where it does at all.
const noEffect = time.Second

// endBy ends this process by s, for good. NOT EVERY PROCESS CAN END SO: the first of
// a container takes no signal from inside it, and one that was started ignoring a
// signal has no default to go back to. It exits with the status a shell gives it.
func endBy(s syscall.Signal) {
	signal.Reset(s)
	_ = syscall.Kill(syscall.Getpid(), s)
	time.Sleep(noEffect)
	os.Exit(128 + int(s))
}

// program is the path the engine is started from: the one this process was started
// by, with its links left to be followed at each start, so that a restart runs the
// release installed by then. Where arg0 is not this program's, a name its starter
// chose, it is the path the system knows it by.
func program(arg0 string) string {
	self, err := os.Executable()
	if err != nil {
		return arg0
	}
	path, err := exec.LookPath(arg0)
	if err != nil {
		return self
	}
	if path, err = filepath.Abs(path); err != nil {
		return self
	}
	running, err := os.Stat(self)
	if err != nil {
		return self
	}
	if there, err := os.Stat(path); err != nil || !os.SameFile(there, running) {
		return self
	}
	return path
}
