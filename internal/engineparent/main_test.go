package engineparent_test

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/engineparent"
)

// A PARENT AND ITS ENGINE ARE PROCESSES, and what is said of them here (who a signal
// reaches, how one ends, who outlives whom) can only be seen from a third. So a case
// starts this binary again as `run`, a parent, which starts it as `engine`, a
// stand-in that plays the part its arguments name.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "run":
			playParent()
		case engineparent.Command:
			playEngine(os.Args[2:])
		}
	}
	os.Exit(m.Run())
}

// playParent ends as `crewlet run` does. It never returns.
func playParent() {
	err := engineparent.Run()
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

// startedVar names the file a node's first engine makes, by which another knows that
// it isn't the first.
const startedVar = "CREWLET_ENGINEPARENT_TEST_STARTED"

// engine is a stand-in's one part. The case talks to it: what it prints is a line
// the case waits for, and a line on its stdin is the case's word to go on.
type engine struct {
	parent engineparent.Parent
	in     *bufio.Reader
	args   []string
	first  bool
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

// playEngine plays the part args name. It never returns.
func playEngine(args []string) {
	parent, err := engineparent.Of()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(noEngine)
	}
	// One that a failing case left waits for a stop nobody will send.
	time.AfterFunc(2*within, func() { os.Exit(abandoned) }) //fixedwait:liveness
	e := &engine{parent: parent, in: bufio.NewReader(os.Stdin), args: args[1:], first: isFirst()}
	parts := map[string]func(*engine) int{
		"status": (*engine).status, "die": (*engine).die, "drain": (*engine).drain,
		"stuck": (*engine).stuck, "again": (*engine).again, "leave": (*engine).leave,
		"look": (*engine).look,
	}
	play, ok := parts[args[0]]
	if !ok {
		fmt.Fprintf(os.Stderr, "no part is called %q\n", args[0])
		os.Exit(noPart)
	}
	if !e.first && args[0] != "again" {
		fmt.Fprintln(os.Stderr, "an engine that hadn't asked for it was started again")
		// Or a parent that starts every engine again would go on until the case's end.
		_ = syscall.Kill(os.Getppid(), syscall.SIGTERM)
		os.Exit(second)
	}
	os.Exit(play(e))
}

// isFirst is whether no engine of this node was started before this one.
func isFirst() bool {
	name := os.Getenv(startedVar)
	if name == "" {
		return true // an engine on its own
	}
	made, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil && !errors.Is(err, os.ErrExist) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(noPart)
	}
	_ = made.Close()
	return err == nil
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
	if !e.first {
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
