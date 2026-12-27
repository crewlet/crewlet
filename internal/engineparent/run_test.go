package engineparent_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/procgroup/procgrouptest"
	"github.com/crewlet/crewlet/internal/programtest"
)

// within bounds a whole case: past it the parent is killed, and nothing more is read.
const within = time.Minute

// parent is a parent process a case started, as the case sees it.
type parent struct {
	t     *testing.T
	cmd   *exec.Cmd
	say   io.WriteCloser
	lines *bufio.Reader
	// stderr is a file, not a buffer: Wait would wait for every process that
	// holds a buffer's pipe, those that outlive the parent included.
	stderr string
	// started is the file its engines count themselves in ([startedVar]).
	started string
}

// said is what the parent and its engine have written to stderr.
func (p *parent) said() string {
	raw, err := os.ReadFile(p.stderr)
	if err != nil {
		p.t.Error(err)
	}
	return string(raw)
}

// started starts argv, a parent's command.
func started(t *testing.T, argv ...string) *parent {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), within)
	dir := t.TempDir()
	p := &parent{t: t, cmd: exec.CommandContext(ctx, argv[0], argv[1:]...), stderr: filepath.Join(dir, "stderr"),
		started: filepath.Join(dir, "started")}
	p.cmd.Env = append(os.Environ(), procgrouptest.GORACE+"="+procgrouptest.StandInRaceOptions(),
		startedVar+"="+p.started)
	stderr, err := os.Create(p.stderr)
	if err != nil {
		t.Fatal(err)
	}
	p.cmd.Stderr = stderr
	in, err := p.cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	// NOT StdoutPipe, which Wait closes: a case reads what a process that
	// outlives the parent says.
	out, theirs, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := out.SetReadDeadline(time.Now().Add(within)); err != nil {
		t.Fatal(err)
	}
	p.say, p.lines, p.cmd.Stdout = in, bufio.NewReader(out), theirs
	err = p.cmd.Start()
	_, _ = theirs.Close(), stderr.Close()
	if err != nil {
		t.Fatal(err)
	}
	// The end of its stdin ends every stand-in, and whatever one left.
	t.Cleanup(func() { _ = in.Close(); cancel(); _ = out.Close() })
	return p
}

// run is a parent whose engine plays part.
func run(t *testing.T, part ...string) *parent {
	t.Helper()
	return started(t, append([]string{os.Args[0], "run"}, part...)...)
}

// line is the next line a process of the parent's says, read into want.
func (p *parent) line(format string, want ...any) {
	p.t.Helper()
	got, err := p.lines.ReadString('\n')
	if err != nil {
		p.t.Fatalf("nothing more was said (%v), want %q; stderr:\n%s", err, format, p.said())
	}
	if n, err := fmt.Sscanf(got, format+"\n", want...); err != nil || n != len(want) {
		p.t.Fatalf("heard %q, want %q", got, format)
	}
}

// goOn lets the stand-in go on.
func (p *parent) goOn() {
	p.t.Helper()
	if _, err := io.WriteString(p.say, "\n"); err != nil {
		p.t.Fatal(err)
	}
}

// signal sends the parent process s, and nobody else.
func (p *parent) signal(s syscall.Signal) {
	p.t.Helper()
	if err := p.cmd.Process.Signal(s); err != nil {
		p.t.Fatal(err)
	}
}

// rests waits until the process pid does nothing: every thread of it sleeps, and none has
// run since the look before. It returns at once where there is no /proc to read that from.
func (p *parent) rests(pid int) {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(p.t.Context(), within)
	defer cancel()
	for was := ""; ; {
		now, err := asleep(pid)
		if err != nil {
			p.t.Fatalf("reading the threads of %d: %v; stderr:\n%s", pid, err, p.said())
		}
		if runtime.GOOS != "linux" || now != "" && now == was {
			return
		}
		if was = now; ctx.Err() != nil {
			p.t.Fatalf("%d is still at work", pid)
		}
		time.Sleep(time.Millisecond) //fixedwait:liveness
	}
}

// asleep is how often each thread of pid was switched out, "" where one doesn't sleep.
func asleep(pid int) (string, error) {
	threads, err := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/status", pid))
	var switches strings.Builder
	for _, thread := range threads {
		raw, err := os.ReadFile(thread)
		if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ESRCH) {
			return "", err
		}
		_, counts, _ := strings.Cut(string(raw), "voluntary_ctxt_switches")
		if !strings.Contains(string(raw), "State:\tS") {
			return "", nil
		}
		switches.WriteString(thread + counts)
	}
	return switches.String(), err
}

// due ends the parent's wait before the next engine, the one it is in or its next.
func (p *parent) due() {
	p.t.Helper()
	p.signal(syscall.SIGUSR1)
}

// ended waits for the parent process to end, and is how it did.
func (p *parent) ended() syscall.WaitStatus {
	p.t.Helper()
	err := p.cmd.Wait()
	if exit, ok := errors.AsType[*exec.ExitError](err); err != nil && !ok {
		p.t.Fatalf("waiting for the parent process: %v", err)
	} else if ok {
		return exit.Sys().(syscall.WaitStatus)
	}
	return p.cmd.ProcessState.Sys().(syscall.WaitStatus)
}

// endedWith fails the case unless the parent process exits with status.
func (p *parent) endedWith(status int) {
	p.t.Helper()
	if end := p.ended(); !end.Exited() || end.ExitStatus() != status {
		p.t.Errorf("the parent process ended by %v, want status %d; stderr:\n%s", describe(end), status, p.said())
	}
}

// endedBy fails the case unless the parent process is ended by s.
func (p *parent) endedBy(s syscall.Signal) {
	p.t.Helper()
	if end := p.ended(); !end.Signaled() || end.Signal() != s {
		p.t.Errorf("the parent process ended by %v, want %v; stderr:\n%s", describe(end), s, p.said())
	}
}

// startedOnce fails the case if the parent has started another engine than its first. Its own
// end wouldn't show one: an engine that fails ends as the one before it did.
func (p *parent) startedOnce() {
	p.t.Helper()
	if engines, err := os.ReadFile(p.started); err != nil || len(engines) != 1 {
		p.t.Errorf("%d engines were started (%v), want one", len(engines), err)
	}
}

func describe(end syscall.WaitStatus) string {
	if end.Signaled() {
		return end.Signal().String()
	}
	return "status " + strconv.Itoa(end.ExitStatus())
}

// A NODE ENDS AS ITS ENGINE DID, so whatever runs it reads what it always read: the
// watchdog's 75 and a dead broker's 69 send an operator to opposite places, systemd
// restarts on a failure alone, and a container's 137 is the kernel's out-of-memory
// killer. And it starts no second engine, for that one's end would be the node's.
//
// Mutation: exit 1 for every engine that failed, 128 and the number for one a signal
// ended, or start a crashed one again.
func TestANodeEndsAsItsEngineDid(t *testing.T) {
	t.Parallel()
	for _, status := range []int{0, 1, 69, 75} {
		t.Run("status "+strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()
			run(t, "status", strconv.Itoa(status)).endedWith(status)
		})
	}
	for _, s := range []syscall.Signal{syscall.SIGKILL, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(s.String(), func(t *testing.T) {
			t.Parallel()
			run(t, "die", strconv.Itoa(int(s))).endedBy(s)
		})
	}
}

// ONE STOP REACHES THE ENGINE, AND NO SIGNAL. The engine takes a second signal as
// "end now", and under systemd it has had the unit's own already: one passed on by
// its parent would be that second. And the parent stays until the engine is done,
// however long that is, or whatever runs the node would take it for gone and end what
// is left.
//
// Mutation: pass the signal on to the engine, or end with the first signal.
func TestAStopReachesTheEngineOnceAndIsWaitedFor(t *testing.T) {
	t.Parallel()
	for _, s := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		t.Run(s.String(), func(t *testing.T) {
			t.Parallel()
			var signals, pid, ppid int
			p := run(t, "drain")
			p.line("up %d below %d", &pid, &ppid)
			p.signal(s)
			p.line("stopping")
			p.goOn()
			p.line("signals %d", &signals)
			if signals != 0 {
				t.Errorf("%d signals reached the engine beside its parent's word, want none", signals)
			}
			p.endedWith(0)
		})
	}
}

// A SECOND STOP ENDS BOTH AT ONCE: it is all an operator has against a drain that
// doesn't end, and an engine left running behind it would hold the store and the
// ports of the next one.
//
// Mutation: take the second for the first again, or end without the engine.
func TestASecondStopEndsAnEngineThatDoesNotStop(t *testing.T) {
	t.Parallel()
	var pid, ppid int
	p := run(t, "stuck")
	p.line("up %d below %d", &pid, &ppid)
	p.signal(syscall.SIGTERM)
	p.line("stopping")
	p.signal(syscall.SIGTERM)
	p.endedBy(syscall.SIGTERM)
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("the engine is still there once its node has ended (%v)", err)
	}
}

// A NODE STARTED IGNORING AN INTERRUPT ENDS BY ITS STATUS: a background job of a
// non-interactive shell starts so, and a signal ignored at the start has no default
// that could end it. The same way ends the first process of a container, which takes
// no signal from inside it.
//
// Mutation: wait for the signal to end the process, with no way past it.
func TestANodeNoSignalCanEndExitsInstead(t *testing.T) {
	t.Parallel()
	var pid, ppid int
	p := started(t, "/bin/sh", "-c", `trap "" INT; exec "$0" "$@"`, os.Args[0], "run", "stuck")
	p.line("up %d below %d", &pid, &ppid)
	p.signal(syscall.SIGINT)
	p.line("stopping")
	p.signal(syscall.SIGINT)
	p.endedWith(128 + int(syscall.SIGINT))
}

// AN ENGINE WHOSE PARENT DIES STOPS, however the parent died: nothing is left that
// could stop it, start it again or say how it ended, and the node's next parent would
// find its store held.
//
// Mutation: say the stop with a line on the pipe, not by closing it.
func TestAnEngineWhoseParentDiesStops(t *testing.T) {
	t.Parallel()
	var pid, ppid int
	p := run(t, "drain")
	p.line("up %d below %d", &pid, &ppid)
	p.signal(syscall.SIGKILL)
	p.endedBy(syscall.SIGKILL)
	p.line("stopping")
}

// AN ENGINE THAT ASKED IS STARTED AGAIN, below the same parent, and whatever runs the
// node sees nothing of it. However it ended: the person who asked for a restart is owed
// it when the drain fails, too.
//
// Mutation: start it again only after status 0, or never.
func TestAnEngineThatAskedIsStartedAgain(t *testing.T) {
	t.Parallel()
	for _, status := range []int{0, 1} {
		t.Run("status "+strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()
			var first, second, below, belowAgain, signals int
			p := run(t, "again", strconv.Itoa(status))
			p.line("again %d below %d", &first, &below)
			p.goOn()
			p.line("up %d below %d", &second, &belowAgain)
			if first == second || below != belowAgain || below != p.cmd.Process.Pid {
				t.Errorf("engine %d below %d, then %d below %d; want another below the same parent, %d",
					first, below, second, belowAgain, p.cmd.Process.Pid)
			}
			p.signal(syscall.SIGTERM)
			p.line("stopping")
			p.goOn()
			p.line("signals %d", &signals)
			p.endedWith(0)
		})
	}
}

// AN ENGINE MAY TAKE BACK THAT IT IS TO BE STARTED AGAIN: until then another follows it even where it is killed, and
// from then on its end is the node's, as it is for an engine that never said so.
//
// Mutations: pass over what takes it back; count what was said once for every engine after it.
func TestAnEngineTakesBackThatItIsStartedAgain(t *testing.T) {
	t.Parallel()
	p := run(t, "proves", strconv.Itoa(int(syscall.SIGKILL)))
	p.line("engine 1")
	p.line("engine 2")
	p.endedBy(syscall.SIGKILL)
}

// AN ENGINE SAYS WHAT THE NEXT IS STARTED WITH, and every one after it: a flag meant for
// one start isn't said again by a restart, nor by the one after that.
//
// Mutation: start each engine as the first was, or with what was asked for once alone.
func TestAnEngineSaysWhatTheNextIsStartedWith(t *testing.T) {
	t.Parallel()
	p := run(t, "asks", "always", "once")
	p.line("engine 1: always,once.")
	p.line("engine 2: always.")
	p.line("engine 3: always.")
	p.endedWith(0)
}

// caretaker reads what the caretaker standing in for the engine of part was told once
// tries engines in a row had failed, and is its process and the two instants it was given.
func (p *parent) caretaker(part, failure string, tries int) (pid int, since, next time.Time) {
	p.t.Helper()
	var ppid int
	var first, due int64
	p.line("caretaker %d below %d", &pid, &ppid)
	if ppid != p.cmd.Process.Pid {
		p.t.Errorf("the caretaker is below %d, want the engine's parent, %d", ppid, p.cmd.Process.Pid)
	}
	p.line(fmt.Sprintf("%s: %s, tried %d.", part, failure, tries))
	p.line("since %d next %d", &first, &due)
	return pid, time.Unix(0, first), time.Unix(0, due)
}

// AN ENGINE THAT FAILED IS FOLLOWED BY ANOTHER, until one runs, and a caretaker stands in
// meanwhile: it is told what is wrong and since when, and is gone before the next engine
// starts, which needs the addresses it answers at. Each is started with what the engine
// before it asked for.
//
// Mutation: end with the first failure, say of each that it is the first, or start every
// engine as the first was.
func TestAnEngineThatFailedIsFollowedByAnother(t *testing.T) {
	t.Parallel()
	var up, below, signals int
	p := run(t, "fails", "old", "once")
	_, since, next := p.caretaker("fails,old", "broker 1 is away [v1]", 1)
	if want := since.Add(10 * time.Second); !next.Equal(want) {
		t.Errorf("the next engine is started at %v, want 10 seconds after the failure, %v", next, want)
	}
	p.due()
	p.line("let go, and the engine starts: true")
	_, still, _ := p.caretaker("fails,old", "broker 2 is away [v2]", 2)
	if !still.Equal(since) {
		t.Errorf("after the second failure no engine has run since %v, want since the first, %v", still, since)
	}
	p.due()
	p.line("let go, and the engine starts: true")
	p.line("up %d below %d", &up, &below)
	p.signal(syscall.SIGTERM)
	p.line("stopping")
	p.goOn()
	p.line("signals %d", &signals)
	p.endedWith(0)
}

// A NODE THAT NEVER RAN ENDS WITH ITS ERROR: somebody is setting it up, at a terminal or
// from a script that reads the status, and a node that waited would hide it from both.
//
// Mutation: follow every engine that failed by another.
func TestANewNodeWhoseEngineFailsEnds(t *testing.T) {
	t.Parallel()
	p := run(t, "fails", "new", "once")
	p.endedWith(failing)
	if more, _ := p.lines.ReadString('\n'); more != "" {
		t.Errorf("something was started after it, and said %q", more)
	}
}

// AN ENGINE THAT RAN IS ALL A PARENT HAS TO KNOW of its node: the next may fail before it
// has read the file that says where the node keeps what it knows of itself, because
// somebody is editing that very file. And one that ran before it failed is the first of a
// new row, or a node that has run for a month would be started again as late as one that
// hasn't for an hour.
//
// Mutation: ask the engine that failed alone, or count on over one that ran.
func TestANodeThatRanIsStartedAgain(t *testing.T) {
	t.Parallel()
	var up, below int
	p := run(t, "ran")
	_, first, _ := p.caretaker("ran", "no such file []", 1)
	p.due()
	p.line("let go, and the engine starts: true")
	_, second, _ := p.caretaker("ran", "broker lost []", 1)
	if second.Equal(first) {
		t.Errorf("no engine has run since %v, though one ran after that", first)
	}
	p.due()
	p.line("let go, and the engine starts: true")
	p.line("up %d below %d", &up, &below)
}

// A STOP ENDS A NODE THAT WAITS, at once and as its engine ended: nothing runs that it
// would have to wait for, and whatever stops the node reads that it had failed. Its caretaker
// is told that no engine starts now, and takes the same from a parent that dies.
//
// Mutation: wait for the next engine first, start it, answer that all is well, or say of every
// end that the engine starts.
func TestAStopEndsANodeThatWaits(t *testing.T) {
	t.Parallel()
	p := run(t, "fails", "old", "once")
	p.caretaker("fails,old", "broker 1 is away [v1]", 1)
	p.signal(syscall.SIGTERM)
	p.line("let go, and the engine starts: false")
	p.endedWith(failing)
	p.startedOnce()

	p = run(t, "fails", "old", "once")
	p.caretaker("fails,old", "broker 1 is away [v1]", 1)
	p.signal(syscall.SIGKILL)
	p.line("let go, and the engine starts: false")
	p.endedBy(syscall.SIGKILL)
}

// A NODE THAT IS TOLD TO RESTART WHILE IT WAITS DOESN'T WAIT ANY LONGER: its caretaker says so
// as it ends, the way an engine does that is to come back. The failures go on being counted,
// since no engine has run. Told to stop as well, the node stops.
//
// Mutation: wait until the next one is due, start a new row, or start one on a node that was
// told to stop.
func TestANodeToldToRestartWhileItWaitsDoesAtOnce(t *testing.T) {
	t.Parallel()
	var up, below int
	p := run(t, "fails", "old", "restarts", "once")
	_, since, _ := p.caretaker("fails,old,restarts", "broker 1 is away [v1]", 1)
	// Nothing here says that the next is due ([parent.due]).
	if _, still, _ := p.caretaker("fails,old,restarts", "broker 2 is away [v2]", 2); !still.Equal(since) {
		t.Errorf("no engine has run since %v, want since the first failure, %v", still, since)
	}
	p.line("up %d below %d", &up, &below)

	p = run(t, "fails", "old", "restarts-late", "once")
	p.caretaker("fails,old,restarts-late", "broker 1 is away [v1]", 1)
	p.signal(syscall.SIGTERM)
	p.line("let go, and the engine starts: false")
	p.endedWith(failing)
	p.startedOnce()
}

// down reads what the caretaker standing in for a node that was stopped was told: who said so.
func (p *parent) down(part, by string) (pid int) {
	p.t.Helper()
	var ppid int
	p.line("caretaker %d below %d", &pid, &ppid)
	if ppid != p.cmd.Process.Pid {
		p.t.Errorf("the caretaker is below %d, want the engine's parent, %d", ppid, p.cmd.Process.Pid)
	}
	p.line(part + ": stopped by " + by + ", a human with session:1, at 2026-12-25T16:00:00Z, after node-a:" + by + ".")
	return pid
}

// staysDown is a parent whose engine was told to stay down, and has ended, on an error: no more is
// asked of it.
func staysDown(t *testing.T, part ...string) *parent {
	t.Helper()
	var pid, ppid int
	p := run(t, append([]string{"stopped", strconv.Itoa(failing)}, part...)...)
	p.line("stays down %d below %d", &pid, &ppid)
	p.goOn()
	return p
}

// A NODE THAT WAS TOLD TO STAY DOWN DOES, for as long as nobody has its engine started, and a
// caretaker answers for it meanwhile and is told who said so. The one that has it started is
// that one, and the engine starts as the one before it asked. A node that is told to end while
// it is down ends well, whatever its engine ended on: it was wanted down.
//
// Mutation: end with the engine, start the next one by itself, as this one was, or end the node
// as its engine did.
func TestANodeThatWasStoppedStaysDownUntilSomebodyHasItStarted(t *testing.T) {
	t.Parallel()
	p := staysDown(t, "once")
	p.down("stopped,3", "ada")
	p.signal(syscall.SIGTERM)
	p.line("let go, and the engine starts: false")
	p.endedWith(0)
	p.startedOnce()

	var up, below int
	p = staysDown(t, "restarts", "once")
	p.down("stopped,3,restarts", "ada")
	p.line("up %d below %d", &up, &below)
}

// THERE IS ALWAYS SOMEBODY TO HAVE A STOPPED NODE STARTED: a caretaker that asks to be followed, as
// one does whose node's file has changed, is so at once and by one that is told what it said,
// and one that ends without a word is after a while. A node that ends between two of them ends
// well as well, and starts no more.
//
// Mutation: wait before every one, start one that ended without a word again at once, or one more
// as the node ends, start the engine then, or say of each what the engine said.
func TestAStoppedNodeAlwaysHasACaretaker(t *testing.T) {
	t.Parallel()
	p := staysDown(t, "follow", "once")
	p.down("stopped,3,follow", "ada")
	p.down("stopped,3,follow", "bob") // Nothing here says that it is due.
	p.signal(syscall.SIGTERM)
	p.line("let go, and the engine starts: false")
	p.endedWith(0)
	p.startedOnce()

	p = staysDown(t, "ends", "once")
	p.down("stopped,3,ends", "ada")
	p.line("waits")
	p.due()
	p.down("stopped,3,ends", "ada")
	p.line("waits")
	p.signal(syscall.SIGTERM)
	p.endedWith(0)
	p.startedOnce()
	if more, _ := p.lines.ReadString('\n'); more != "" {
		t.Errorf("another was started of a node told to end, and said %q", more)
	}
}

// A NODE WHOSE ENGINE CAN'T START CAN BE STOPPED AS WELL: its caretaker is told to, and from then
// on no engine is tried.
//
// Mutation: go on trying it.
func TestANodeWhoseEngineFailedCanBeStopped(t *testing.T) {
	t.Parallel()
	p := run(t, "fails", "old", "stops", "once")
	p.caretaker("fails,old,stops", "broker 1 is away [v1]", 1)
	p.down("fails,old,stops", "bob")
	p.signal(syscall.SIGTERM)
	p.line("let go, and the engine starts: false")
	p.endedWith(0)
	p.startedOnce()
}

// A CARETAKER THAT DOESN'T LET GO IS ENDED, and the next engine starts only then: it would
// hold the addresses that one answers at, and the node would wait for good on the one
// process that is there only for while it waits.
//
// Mutation: wait for its end as for an engine's, or start the next engine at once, which is
// up well within the second this one has to end in.
func TestACaretakerThatDoesNotEndIsEnded(t *testing.T) {
	t.Parallel()
	p := run(t, "fails", "old", "stays", "once")
	first, _, _ := p.caretaker("fails,old,stays", "broker 1 is away [v1]", 1)
	p.due()
	p.caretaker("fails,old,stays", "broker 2 is away [v2]", 2)
	if err := syscall.Kill(first, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("the first caretaker is still there beside the next (%v)", err)
	}
}

// AN ENGINE WHOSE PROGRAM IS MISSING HAS FAILED TOO: an upgrade takes the program away
// before it puts the next one there. The caretaker is the parent's own program, there
// whatever became of the file, on Linux, and knows where the next engine is started from all
// the same. Elsewhere a process knows its program by its path alone, so nothing stands in, and
// the parent says so.
//
// Mutation: end the node, start the caretaker from the same path, say nothing, or have the
// caretaker take its own program for the next engine's.
func TestAnEngineWhoseProgramIsMissingIsFollowedByAnother(t *testing.T) {
	t.Parallel()
	installed := filepath.Join(t.TempDir(), "crewlet")
	if err := os.Symlink(os.Args[0], installed); err != nil {
		t.Fatal(err)
	}
	var pid, ppid int
	p := started(t, installed, "run", "again", "0", "names")
	p.line("again %d below %d", &pid, &ppid)
	if err := os.Remove(installed); err != nil {
		t.Fatal(err)
	}
	p.goOn()
	missing := "starting the engine: fork/exec " + installed + ": no such file or directory"
	if runtime.GOOS == "linux" {
		p.caretaker("again,0,names", missing+" []", 1)
		p.line("the next engine is started from " + installed)
	} else {
		ctx, cancel := context.WithTimeout(t.Context(), within)
		defer cancel()
		for !strings.Contains(p.said(), "crewlet: the engine failed ("+missing+") and is started again at ") {
			if ctx.Err() != nil {
				t.Fatalf("the parent didn't say that nothing stands in for its engine; stderr:\n%s", p.said())
			}
		}
	}
	if err := os.Symlink(os.Args[0], installed); err != nil {
		t.Fatal(err)
	}
	p.due()
	if runtime.GOOS == "linux" {
		p.line("let go, and the engine starts: true")
	}
	p.line("up %d below %d", &pid, &ppid)
}

// WHAT RUNS A NODE OUTRANKS WHAT ITS ENGINE ASKED FOR: one told to end while its engine is on
// the way down, for a restart or to stay there, ends with it.
//
// Mutation: start the engine again whenever it asked, or a caretaker whenever it is to stay down.
func TestANodeToldToEndIsFollowedByNothing(t *testing.T) {
	t.Parallel()
	for part, says := range map[string]string{"again": "again %d below %d", "stopped": "stays down %d below %d"} {
		t.Run(part, func(t *testing.T) {
			t.Parallel()
			var pid, ppid int
			p := run(t, part, "0", "once")
			p.line(says, &pid, &ppid)
			p.signal(syscall.SIGTERM)
			p.line("stopping") // so the parent has its signal before its engine ends
			p.goOn()
			p.endedWith(0)
			if more, _ := p.lines.ReadString('\n'); more != "" {
				t.Errorf("something was started after it, and said %q", more)
			}
		})
	}
}

// A RESTART RUNS THE RELEASE INSTALLED BY THEN, as starting the service again does: an
// upgrade puts another program at the path the node was started by, mostly by moving
// a link there.
//
// Mutation: follow the link once, as the node starts.
func TestARestartRunsTheProgramInstalledByThen(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	installed := filepath.Join(dir, "crewlet")
	if err := os.Symlink(os.Args[0], installed); err != nil {
		t.Fatal(err)
	}
	var pid, ppid int
	p := started(t, installed, "run", "again", "0")
	p.line("again %d below %d", &pid, &ppid)

	next := filepath.Join(dir, "next")
	if err := errors.Join(
		programtest.WriteFile(next, []byte("#!/bin/sh\necho \"the next release runs $1 $2\"\n"), 0o755),
		os.Symlink(next, installed+".new"), os.Rename(installed+".new", installed)); err != nil {
		t.Fatal(err)
	}
	p.goOn()
	p.line("the next release runs engine again")
	p.endedWith(0)
}

// WHAT AN ENGINE STARTS HOLDS NOTHING OF ITS PARENT'S. A run in a direct box outlives
// the engine, and one holding the engine's pipe would have the parent wait for the
// box's end before the node could end or start again.
//
// Mutation: leave the pipes open to what the engine starts, or the word of them in
// its environment.
func TestAProcessTheEngineLeavesHoldsNoPipeOfItsParents(t *testing.T) {
	t.Parallel()
	var told int
	p := run(t, "leave")
	p.line("told %d", &told)
	if told != 0 {
		t.Error("a process of the engine's was told of the pipes to its parent")
	}
	p.endedWith(0)
}

// WHOEVER ASKS A NODE FOR ITS GOROUTINES GETS THE ENGINE'S. SIGQUIT is how one looks
// into a node that hangs, by the process id they know, and the parent has nothing to
// show. The engine is asked at rest: the Go runtime crashes as it prints where the signal
// meets the race detector's own code, which a test binary runs.
//
// Mutation: leave SIGQUIT to the runtime, which prints the parent's own.
func TestAskedForItsGoroutinesANodeShowsTheEngines(t *testing.T) {
	t.Parallel()
	var pid, ppid int
	p := run(t, "stuck")
	p.line("up %d below %d", &pid, &ppid)
	p.rests(pid)
	p.signal(syscall.SIGQUIT)
	p.endedWith(2) // the Go runtime's own, once it has printed them
	if dump := p.said(); !strings.Contains(dump, "(*engine).stuck") || strings.Contains(dump, "engineparent.(*node)") {
		t.Errorf("SIGQUIT printed\n%s\nwant the engine's goroutines, and not its parent's", dump)
	}
}

// AN ENGINE STARTS AS ITS NODE WAS STARTED: with the arguments it was given, and
// ignoring a hangup where the node was started so (nohup), which a terminal closing
// would otherwise end it by.
//
// Mutation: catch SIGHUP in the parent, or drop an argument.
func TestAnEngineStartsAsItsNodeWasStarted(t *testing.T) {
	t.Parallel()
	p := started(t, "/bin/sh", "-c", `trap "" HUP; exec "$0" "$@"`, os.Args[0], "run", "look", "-config", "a.yaml")
	p.line("hangup ignored true, beside a parent true, arguments -config a.yaml")
	p.endedWith(0)
}

// AN ENGINE TOLD OF PIPES THAT ARE NOT THERE DOESN'T START, and names what told it:
// one that went on would believe itself watched, and never hear a stop.
//
// Mutation: run on without a parent.
func TestAnEngineToldOfPipesThatAreNotThereDoesNotStart(t *testing.T) {
	t.Parallel()
	cmd := exec.CommandContext(t.Context(), os.Args[0], engineparent.Command, "look")
	cmd.Env = append(os.Environ(), "CREWLET_ENGINE_PARENT=3:1:1,4:1:2")
	out, err := cmd.CombinedOutput()
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != noEngine {
		t.Errorf("the engine ended with %v, want it refused; it said %q", err, out)
	}
	if !strings.Contains(string(out), "CREWLET_ENGINE_PARENT") {
		t.Errorf("the refusal %q doesn't name what told the engine", out)
	}
}

// ONLY A RUN HAS AN ENGINE BELOW IT. The engine is this process's own program over
// again, so for any other process it would be some other program: a test's own suite,
// each of whose copies starts the next.
//
// Mutation: start the engine whatever this process was started as.
func TestOnlyARunStartsAnEngine(t *testing.T) {
	t.Parallel()
	err := engineparent.Run()
	if ended, ok := errors.AsType[*engineparent.Ended](err); ok || err == nil {
		t.Fatalf("a process that is no run started an engine, which ended with %+v", ended)
	}
	if !strings.Contains(err.Error(), "`crewlet run`") {
		t.Errorf("the refusal %q doesn't say what has an engine", err)
	}
}

// AN ENGINE ON ITS OWN HAS NOBODY TO ASK AND NOTHING BUT A SIGNAL TO STOP IT, which
// is how a deployment that starts it again itself runs it.
//
// Mutation: answer that a parent is there, or refuse to be asked for a restart.
func TestAnEngineOnItsOwnHasNoParent(t *testing.T) {
	t.Parallel()
	alone, err := engineparent.Of()
	if err != nil || alone.Beside() {
		t.Fatalf("Of() = a parent %t, %v; want none", alone.Beside(), err)
	}
	if err := errors.Join(alone.Again(), alone.StayDown(stoppedBy("ada"))); err != nil {
		t.Errorf("saying what is to follow it = %v, want nothing to say", err)
	}
	select {
	case <-alone.Stopped():
		t.Error("an engine with no parent was told to stop")
	default:
	}
}
