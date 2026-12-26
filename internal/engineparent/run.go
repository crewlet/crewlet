package engineparent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/crewlet/crewlet/internal/backoff"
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
// engine asked for that, once somebody has one started that was told to stay down, and,
// once the node has run, after each that failed, until somebody asks the node to stop.
// Where a signal ended the engine it doesn't return: this process ends by the same one.
//
// The first engine's command line is this process's own, with [Command] in the place
// of `run`, and a later one's is what the engine before it asked for. A process that
// wasn't started as a run is refused: what it started would be some other program, or
// itself again.
func Run() error { return run(context.WithDeadline, caretakerGrace) }

// firstWait and longestWait are how long a node waits to start an engine again after one
// that failed, or what stands in for one that was stopped: at first, and at most, doubled
// for each in a row. The kubelet's own, so a node is tried again at one pace whatever starts
// it.
const (
	firstWait   = 10 * time.Second
	longestWait = 5 * time.Minute
)

// caretakerGrace is how long a caretaker has to end once it is let go. It has only its
// listeners to close, and nothing a kill could harm.
const caretakerGrace = 10 * time.Second

// clock is [context.WithDeadline], which a case takes the place of.
type clock func(context.Context, time.Time) (context.Context, context.CancelFunc)

func run(until clock, grace time.Duration) error {
	if len(os.Args) < 2 || os.Args[1] != parentCommand {
		return fmt.Errorf("this process was not started as `crewlet %s`, so it has no engine to start as `crewlet %s`",
			parentCommand, Command)
	}
	installed := Installed()
	n := &node{program: installed, own: own(installed), args: os.Args[2:], until: until, grace: grace,
		asked: make(chan os.Signal, 4)}
	// CAUGHT BEFORE THE FIRST START, so what is asked in between is acted on. An
	// engine starts with a caught signal at its default, and one this process was
	// started ignoring, a hangup under nohup, still ignored.
	signal.Notify(n.asked, syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT)
	defer signal.Stop(n.asked)
	return n.run()
}

// node is one `crewlet run`.
type node struct {
	// program is what an engine is started from, and own what a caretaker is.
	program, own string
	// args are what the next engine is started with.
	args  []string
	until clock
	// grace is how long a caretaker has to end.
	grace time.Duration
	asked chan os.Signal
	// stopping is whether this process has been asked to stop: once it has, no
	// engine is started again.
	stopping bool
	// ran is whether an engine of this node is known to have started, and so whether
	// another follows one that failed.
	ran bool
}

// run starts one engine after another until the node ends, and is how it did.
func (n *node) run() error {
	var waited Waiting
	for {
		end, said, err := n.engine()
		if err != nil {
			said = report{Failed: &Failure{Error: err.Error()}}
		}
		if len(said.Args) > 0 {
			n.args = said.Args
		}
		switch {
		case n.toStop():
		case said.Again:
			n.ran, waited = true, Waiting{}
			continue
		case said.Stopped != nil:
			if n.ran, waited = true, (Waiting{}); n.rest(*said.Stopped) {
				continue
			}
			return nil
		case said.Failed != nil:
			if n.ran = n.ran || said.Failed.Ran; !n.ran {
				break
			}
			waited = waited.after(*said.Failed, time.Now())
			if stopped := n.wait(waited); stopped != nil {
				if waited = (Waiting{}); n.rest(*stopped) {
					continue
				}
				return nil
			}
			if !n.stopping {
				continue
			}
		}
		if err != nil {
			return err
		}
		return endAs(end)
	}
}

// after is w once another engine has failed.
func (w Waiting) after(f Failure, now time.Time) Waiting {
	if w.Tries == 0 || f.Started {
		w = Waiting{Since: now}
	}
	w.Failure = f
	w.Tries++
	w.Next = now.Add(backoff.Doubling(w.Tries, firstWait, longestWait))
	return w
}

// engine runs one engine to its end: how it ended, and what it said it needs.
func (n *node) engine() (syscall.WaitStatus, report, error) {
	alive, letGo := context.WithCancel(context.Background())
	defer letGo()
	cmd := exec.CommandContext(alive, n.program, append([]string{Command}, n.args...)...) //nolint:gosec // this program
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	c, err := start(cmd)
	if err != nil {
		return 0, report{}, fmt.Errorf("starting the engine: %w", err)
	}
	n.beside(c, letGo)
	end, _ := cmd.ProcessState.Sys().(syscall.WaitStatus)
	// Ends with it, the pipe's one holder.
	return end, <-c.said, nil
}

// wait has a caretaker stand in for the engine until the next one is due, this process is
// asked to stop, or somebody has it started now or stopped, which that one was told: who
// stopped it is what it answers. One that can't be started, or ends without a word, leaves the
// wait as long as it is.
func (n *node) wait(w Waiting) *Stopped {
	due, letGo := n.until(context.Background(), w.Next)
	defer letGo()
	said, err := n.standIn(due, letGo, w)
	if err != nil {
		// One of the two lines of this process's own: nobody else is left to say it.
		fmt.Fprintf(os.Stderr, "crewlet: the engine failed (%s) and is started again at %s; starting what answers for it until then: %v\n",
			w.Error, w.Next.Format(time.DateTime), err)
	}
	if !said.Again && said.Stopped == nil {
		n.waitFor(due)
	}
	return said.Stopped
}

// rest has a caretaker stand in for an engine that by had stopped, until somebody has the next
// one started, which that one is told: it reports whether one is, or this process was asked to
// stop. One that ends before that is followed by another ("When the engine is stopped" in the
// package doc), a while later each time it ends without a word.
func (n *node) rest(by Stopped) (starts bool) {
	for tries := 1; !n.toStop(); tries++ {
		always, letGo := context.WithCancel(context.Background())
		said, err := n.standIn(always, letGo, Waiting{Stopped: &by})
		letGo()
		switch {
		case n.stopping:
			return false
		case said.Again:
			return true
		case said.Stopped != nil:
			by, tries = *said.Stopped, 0
			continue
		}
		next := time.Now().Add(backoff.Doubling(tries, firstWait, longestWait))
		if err != nil {
			fmt.Fprintf(os.Stderr, "crewlet: the engine was stopped, and what answers for it can't be started: %v; it is tried again at %s\n",
				err, next.Format(time.DateTime))
		}
		due, over := n.until(context.Background(), next)
		n.waitFor(due)
		over()
	}
	return false
}

// waitFor waits for due, or for this process to be asked to stop.
func (n *node) waitFor(due context.Context) {
	for !n.toStop() {
		select {
		case <-due.Done():
			return
		case s := <-n.asked:
			n.stopping = s != syscall.SIGQUIT
		}
	}
}

// standIn runs a caretaker until due, or its end, and is what it said it needs.
func (n *node) standIn(due context.Context, letGo func(), w Waiting) (report, error) {
	cmd := exec.CommandContext(due, n.own, append([]string{Caretaker}, n.args...)...) //nolint:gosec // this program
	cmd.Args[0], cmd.WaitDelay = n.program, n.grace
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	told, err := cmd.StdinPipe()
	if err != nil {
		return report{}, fmt.Errorf("a pipe to it: %w", err)
	}
	c, err := start(cmd)
	if err != nil {
		return report{}, err
	}
	// Ends with due, however the wait does.
	go tell(due, told, w)
	n.beside(c, letGo)
	return <-c.said, nil
}

// tell tells a caretaker what it stands in for and, once due is over, what it is let go for.
// ONE THAT CAN'T BE TOLD HAS ENDED, which is seen by its end.
func tell(due context.Context, in io.Writer, w Waiting) {
	say := json.NewEncoder(in)
	_ = say.Encode(w)
	<-due.Done()
	_ = say.Encode(lastWord{Starts: errors.Is(context.Cause(due), context.DeadlineExceeded)})
}

// child is a process this one started, which lives for as long as its lifeline is held:
// until the context of its command ends.
type child struct {
	process *os.Process
	over    chan struct{}
	said    chan report
}

// start starts cmd, tied to this process.
func start(cmd *exec.Cmd) (*child, error) {
	theirs, lifeline, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("a pipe to it: %w", err)
	}
	reports, say, err := os.Pipe()
	if err != nil {
		_, _ = theirs.Close(), lifeline.Close()
		return nil, fmt.Errorf("a pipe from it: %w", err)
	}
	cmd.Cancel = lifeline.Close
	err = childpipe.Give(cmd, pipesVar, theirs, say)
	if err == nil {
		err = cmd.Start()
	}
	// It has copies of its own: with one left here the reports would never end.
	_, _ = theirs.Close(), say.Close()
	if err != nil {
		_, _ = lifeline.Close(), reports.Close()
		return nil, err
	}
	c := &child{process: cmd.Process, over: make(chan struct{}), said: make(chan report, 1)}
	go func() {
		c.said <- hear(reports)
		_ = reports.Close()
	}()
	go func() {
		_ = cmd.Wait() // how it ended is on its ProcessState
		_ = lifeline.Close()
		close(c.over)
	}()
	return c, nil
}

// beside stays beside c until it has ended, and does with it what this process is asked:
// letGo has it stop.
func (n *node) beside(c *child, letGo func()) {
	for {
		select {
		case <-c.over:
			return
		case asked := <-n.asked:
			s, _ := asked.(syscall.Signal) // what every one of them is here
			switch {
			case s == syscall.SIGQUIT:
				_ = c.process.Signal(s)
			case !n.stopping:
				n.stopping = true
				letGo()
			default:
				_ = c.process.Kill()
				<-c.over
				endBy(s)
			}
		}
	}
}

// toStop reports whether this process has been asked to stop, by a signal that came
// while nothing ran below it included.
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

// hear reads what a process this one started reports to the end, and is the last thing it said
// it needs.
// A line that is no report this build reads says nothing.
func hear(reports io.Reader) (said report) {
	in := bufio.NewReaderSize(reports, reportMost)
	for {
		line, more, err := in.ReadLine()
		if err != nil {
			return said
		}
		var r report
		switch {
		case more || json.Unmarshal(line, &r) != nil:
		case r.Unsaid:
			said = report{}
		case r.Again || r.Failed != nil || r.Stopped != nil:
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

// own is the path of the program this process runs, whatever is installed where it was
// started from by now. Linux alone has one, and only where /proc is mounted: elsewhere it
// is program, the path an engine is started from.
func own(program string) string {
	const self = "/proc/self/exe"
	if _, err := os.Stat(self); err != nil {
		return program
	}
	return self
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
