package engineparent_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/iam"
)

// A PARENT AND ITS ENGINE ARE PROCESSES, and what is said of them here (who a signal
// reaches, how one ends, who outlives whom) can only be seen from a third. So a case
// starts this binary again as `run`, a parent, which starts it as `engine`, a
// stand-in that plays the part its arguments name, and as `caretaker`, one that says
// what it was told.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "run":
			playParent()
		case engineparent.Command:
			if len(os.Args) > 3 && os.Args[2] == "-"+engineparent.CheckFlag {
				playCheck(os.Args[3:])
			}
			playEngine(os.Args[2:])
		case engineparent.Caretaker:
			playCaretaker(os.Args[2:])
		}
	}
	os.Exit(m.Run())
}

// playParent ends as `crewlet run` does, by the case's clock: what it waits for is due
// once the case says so ([parent.due]), and it says when it waits after a caretaker that "ends",
// which the case can't see by itself. A caretaker that stays has a second to end in, where another
// has longer than its case lasts. It never returns.
func playParent() {
	due := make(chan os.Signal, 1)
	signal.Notify(due, syscall.SIGUSR1)
	grace := within
	if slices.Contains(os.Args, "stays") {
		grace = time.Second
	}
	err := engineparent.RunBy(func(ctx context.Context, _ time.Time) (context.Context, context.CancelFunc) {
		if slices.Contains(os.Args, "ends") {
			say("waits")
		}
		ctx, end := context.WithCancelCause(ctx)
		go func() {
			select {
			case <-due:
				end(context.DeadlineExceeded)
			case <-ctx.Done():
			}
		}()
		return ctx, func() { end(nil) }
	}, grace)
	if ended, ok := errors.AsType[*engineparent.Ended](err); ok {
		os.Exit(ended.Status)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(noEngine)
	}
	os.Exit(0)
}

// What a stand-in exits with where it could not play its part, or its case went
// away and left it.
const (
	noEngine  = 90
	noPart    = 91
	abandoned = 92
	second    = 93
)

// startedVar names the file every engine of a node adds a byte to, by which each knows
// how many there were before it.
const startedVar = "CREWLET_ENGINEPARENT_TEST_STARTED"

// engine is a stand-in's one part. The case talks to it: what it prints is a line
// the case waits for, and a line on its stdin is the case's word to go on.
type engine struct {
	parent engineparent.Parent
	in     *bufio.Reader
	args   []string
	// nth is which engine of its node this is, from 1.
	nth int
}

// say prints one line for the case to read.
func say(format string, args ...any) { fmt.Printf(format+"\n", args...) }

// goOn waits for the case's word. A case that is gone ends the process: nothing
// else would end one that plays an engine which doesn't stop.
func (e *engine) goOn() {
	if _, err := e.in.ReadString('\n'); err != nil {
		os.Exit(abandoned)
	}
}

// playCheck answers whether it would start as args have it. It never returns.
func playCheck(args []string) {
	parent, err := engineparent.Of()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(noEngine)
	}
	time.AfterFunc(2*within, func() { os.Exit(abandoned) }) //fixedwait:liveness
	switch args[0] {
	case "starts":
		os.Exit(0)
	case "fails":
		os.Exit((&engine{parent: parent}).failed(engineparent.Failure{Error: strings.Join(args, " "), Version: "v2"}))
	case "breaks":
		fmt.Fprintln(os.Stderr, "\nno such library"+strings.Repeat("\ngoroutine", 1<<14))
		os.Exit(failing)
	case "killed":
		_ = syscall.Kill(syscall.Getpid(), syscall.SIGKILL)
	case "leaves", "stays":
		if err := os.WriteFile(args[1], nil, 0o600); err != nil {
			os.Exit(noPart)
		}
		if <-parent.Stopped(); args[0] == "leaves" {
			os.Exit(failing)
		}
	}
	select {}
}

// playEngine plays the part args name. It never returns.
func playEngine(args []string) {
	parent, err := engineparent.Of()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(noEngine)
	}
	// One that a failing case left waits for a stop nobody will send.
	time.AfterFunc(2*within, func() { os.Exit(abandoned) }) //fixedwait:liveness
	e := &engine{parent: parent, in: bufio.NewReader(os.Stdin), args: args[1:], nth: nth()}
	parts := map[string]func(*engine) int{
		"status": (*engine).status, "die": (*engine).die, "drain": (*engine).drain,
		"stuck": (*engine).stuck, "again": (*engine).again, "asks": (*engine).asks,
		"leave": (*engine).leave, "look": (*engine).look, "fails": (*engine).fails,
		"ran": (*engine).ran, "stopped": (*engine).stopped, "proves": (*engine).proves,
	}
	play, ok := parts[args[0]]
	if !ok {
		fmt.Fprintf(os.Stderr, "no part is called %q\n", args[0])
		os.Exit(noPart)
	}
	if e.nth > 1 && !slices.Contains([]string{"again", "asks", "fails", "ran", "stopped", "proves"}, args[0]) {
		os.Exit(unasked())
	}
	os.Exit(play(e))
}

// unasked is an engine that the one before it hadn't asked for. IT ENDS THE NODE, or a parent that starts every engine
// again would go on until the case is over and killed, as an engine may be that the case waits for.
func unasked() int {
	fmt.Fprintln(os.Stderr, "an engine that hadn't asked for it was started again")
	_ = syscall.Kill(os.Getppid(), syscall.SIGTERM)
	return second
}

// nth is which engine of its node this process is, from 1.
func nth() int {
	name := os.Getenv(startedVar)
	if name == "" {
		return 1 // an engine on its own
	}
	before, err := os.ReadFile(name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(noPart)
	}
	if err := os.WriteFile(name, append(before, '.'), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(noPart)
	}
	return len(before) + 1
}

// status ends with the status it was given.
func (e *engine) status() int {
	n, err := strconv.Atoi(e.args[0])
	if err != nil {
		return noPart
	}
	return n
}

// die ends by the signal it was given.
func (e *engine) die() int {
	n := e.status()
	if err := syscall.Kill(syscall.Getpid(), syscall.Signal(n)); err != nil {
		return noPart
	}
	e.goOn()
	return noPart
}

// drain stops as an engine does: told to, it goes on with what it has begun until
// the case lets it end, and says how many signals reached it meanwhile.
func (e *engine) drain() int {
	signals := make(chan os.Signal, 8)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	say("up %d below %d", os.Getpid(), os.Getppid())
	<-e.parent.Stopped()
	say("stopping")
	e.goOn()
	say("signals %d", len(signals))
	return 0
}

// stuck hears that it is to stop, and doesn't.
func (e *engine) stuck() int {
	signal.Ignore(syscall.SIGINT, syscall.SIGTERM)
	say("up %d below %d", os.Getpid(), os.Getppid())
	<-e.parent.Stopped()
	say("stopping")
	e.goOn()
	return 0
}

// again asks to be started again, and ends with the status it is given once the case
// lets it. Started again, it plays drain.
func (e *engine) again() int {
	if e.nth > 1 {
		return e.drain()
	}
	if err := e.parent.Again(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return noPart
	}
	say("again %d below %d", os.Getpid(), os.Getppid())
	go func() {
		<-e.parent.Stopped()
		say("stopping")
	}()
	e.goOn()
	return e.status()
}

// proves asks to be started again and is killed, as one may be by what it tries. The one after it asks as well,
// and takes that back once it knows that it runs, before it ends as badly.
func (e *engine) proves() int {
	if e.nth > 2 {
		return unasked()
	}
	if err := e.parent.Again(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return noPart
	}
	if e.nth > 1 {
		if err := e.parent.Unsay(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return noPart
		}
	}
	say("engine %d", e.nth)
	return e.die()
}

// stoppedBy is somebody who had the node stopped.
func stoppedBy(who string) engineparent.Stopped {
	return engineparent.Stopped{By: who, ByKind: iam.ActorHuman, OperatorID: "session:1",
		Since: time.Date(2026, 12, 25, 16, 0, 0, 0, time.UTC), Process: "node-a:" + who}
}

// stopped was told to stay down, and ends with the status it is given once the case lets it,
// leaving out the last of its arguments for the next. Started again, it plays drain.
func (e *engine) stopped() int {
	if e.nth > 1 {
		return e.drain()
	}
	next := append([]string{"stopped"}, e.args[:len(e.args)-1]...)
	if err := e.parent.StayDown(stoppedBy("ada"), next...); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return noPart
	}
	say("stays down %d below %d", os.Getpid(), os.Getppid())
	go func() {
		<-e.parent.Stopped()
		say("stopping")
	}()
	e.goOn()
	return e.status()
}

// asks says what it was started with. The first asks for an engine started with less,
// the second for one without a word of what with, and the third for none.
func (e *engine) asks() int {
	say("engine %d: %s.", e.nth, strings.Join(e.args, ","))
	var err error
	switch e.nth {
	case 1:
		err = e.parent.Again("asks", "always")
	case 2:
		err = e.parent.Again()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return noPart
	}
	return 0
}

// failing is what a stand-in that failed ends with.
const failing = 3

// fails couldn't start, twice, and says so with whether its node has run before, as its
// first argument has it. The first leaves out the last of its arguments for the next.
// The third plays drain.
func (e *engine) fails() int {
	next := append([]string{"fails"}, e.args...)
	switch e.nth {
	case 1:
		next = next[:len(next)-1]
	case 2:
		next = nil
	default:
		return e.drain()
	}
	return e.failed(engineparent.Failure{Error: fmt.Sprintf("broker %d is away", e.nth),
		Version: fmt.Sprintf("v%d", e.nth), Ran: e.args[0] == "old"}, next...)
}

// ran is an engine that ran and asked for another, which couldn't start and didn't know
// that its node had run. The third ran too, until it couldn't go on. The fourth plays
// drain.
func (e *engine) ran() int {
	switch e.nth {
	case 1:
		if err := e.parent.Again(); err != nil {
			return noPart
		}
		return 0
	case 2:
		return e.failed(engineparent.Failure{Error: "no such file"})
	case 3:
		return e.failed(engineparent.Failure{Error: "broker lost", Started: true, Ran: true})
	}
	return e.drain()
}

// failed ends as an engine that couldn't start or go on.
func (e *engine) failed(why engineparent.Failure, next ...string) int {
	if err := e.parent.Failed(why, next...); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return noPart
	}
	return failing
}

// playCaretaker says what it was told and stands in until it is let go, and for what. Its
// engine's arguments name what else it does: stay for good; have the engine started, as one
// does that its node was told to restart, at once or once the node is stopped; have it stopped,
// as one does that its node was told that; say what the next engine is started from; end without a
// word; or, once, ask to be followed by another. It never returns.
func playCaretaker(args []string) {
	parent, err := engineparent.Of()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(noEngine)
	}
	time.AfterFunc(2*within, func() { os.Exit(abandoned) }) //fixedwait:liveness
	w, starts, err := engineparent.Told(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(noPart)
	}
	say("caretaker %d below %d", os.Getpid(), os.Getppid())
	if by := w.Stopped; by != nil {
		say("%s: stopped by %s, a %s with %s, at %s, after %s.", strings.Join(args, ","), by.By, by.ByKind, by.OperatorID,
			by.Since.Format(time.RFC3339), by.Process)
	} else {
		say("%s: %s [%s], tried %d.", strings.Join(args, ","), w.Error, w.Version, w.Tries)
		say("since %d next %d", w.Since.UnixNano(), w.Next.UnixNano())
	}
	if slices.Contains(args, "names") {
		say("the next engine is started from %s", engineparent.NextProgram())
	}
	if slices.Contains(args, "ends") {
		os.Exit(failing)
	}
	if follow := slices.Contains(args, "follow") && w.Stopped.By == "ada"; follow ||
		slices.Contains(args, "stops") && w.Stopped == nil {
		if err := parent.StayDown(stoppedBy("bob")); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(noPart)
		}
		os.Exit(0)
	}
	restarts := slices.Contains(args, "restarts")
	if restarts || slices.Contains(args, "restarts-late") {
		if err := parent.Again(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(noPart)
		}
	}
	if restarts {
		os.Exit(0)
	}
	<-parent.Stopped()
	if slices.Contains(args, "stays") {
		select {}
	}
	say("let go, and the engine starts: %t", starts())
	os.Exit(0)
}

// leave ends with a process it started still there, which says what it was told of
// the engine's parent and stays until the case is over.
func (e *engine) leave() int {
	cmd := exec.Command("/bin/sh", "-c", `echo "told $(env | grep -c '^CREWLET_ENGINE_PARENT=')"; cat > /dev/null`)
	cmd.Stdin, cmd.Stdout = os.Stdin, os.Stdout
	if err := cmd.Start(); err != nil {
		return noPart
	}
	return 0
}

// look says how it was started.
func (e *engine) look() int {
	say("hangup ignored %t, beside a parent %t, arguments %s", signal.Ignored(syscall.SIGHUP),
		e.parent.Beside(), strings.Join(e.args, " "))
	return 0
}
