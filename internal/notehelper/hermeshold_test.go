package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sync"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
)

// hermesGateway is a plugin's state file, and a process that holds the lock
// beside it as the plugin does, until it is told to end.
type hermesGateway struct {
	state string
	end   func()
}

// hermesLocks locks argv[1] as hermes_plugin.py does, leaves a child running
// that inherited the descriptor, says that child's pid and ends with its input.
const hermesLocks = `import fcntl, subprocess, sys
lock = open(sys.argv[1], "a")
fcntl.lockf(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
child = subprocess.Popen(["sleep", "600"], stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, pass_fds=[lock.fileno()])
print(child.pid, flush=True)
sys.stdin.read()
`

func newHermesGateway(t *testing.T) *hermesGateway {
	t.Helper()
	python := prereqtest.OnPath(t, "python3", "Hermes's plugin takes its lock in Python", "install python3")
	g := &hermesGateway{state: filepath.Join(t.TempDir(), "hermes-state")}
	cmd := exec.CommandContext(t.Context(), python, "-I", "-c", hermesLocks, g.state+hermesStateLock) //nolint:gosec // the case's own
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var child int
	if _, err = fmt.Fscan(out, &child); err != nil {
		t.Fatalf("the stand-in gateway took no lock: %v", err)
	}
	g.end = sync.OnceFunc(func() {
		_ = in.Close()
		_ = cmd.Wait()
	})
	t.Cleanup(func() {
		g.end()
		_ = syscall.Kill(child, syscall.SIGKILL)
	})
	return g
}

func (g *hermesGateway) says(t *testing.T, state string) {
	t.Helper()
	if err := os.WriteFile(g.state+".next", []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(g.state+".next", g.state); err != nil {
		t.Fatal(err)
	}
}

// WHAT A HERMES RUN REPORTS IS WHAT ITS PLUGIN LISTS: each shell by its id, its
// command its name, the cap less the responses it has had, never below none; a
// turn under way, Hermes's own included, as the agent at work, no steps said.
//
// Mutations, each red: leave out the shells; say the cap whole; go below none;
// report a turn under way as rest.
func TestAHermesRunReportsWhatItsPluginLists(t *testing.T) {
	t.Parallel()
	work := []heldWork{{ID: "proc_1", Kind: "shell", Name: "make watch"}}
	for name, c := range map[string]struct {
		state string
		limit int
		want  holdReport
	}{
		"at rest": {`{"held":true,"steps":3,"work":[{"id":"proc_1","command":"make watch"}]}`, 0, holdReport{Work: work, Said: 2}},
		"capped":  {`{"held":true,"steps":3,"work":[{"id":"proc_1","command":"make watch"}]}`, 5, holdReport{Work: work, Said: 2, StepsLeft: new(2)}},
		"past it": {`{"held":true,"steps":7,"work":[]}`, 5, holdReport{Work: []heldWork{}, Said: 2, StepsLeft: new(0)}},
		"in turn": {`{"running":true,"steps":3,"work":[{"id":"proc_1","command":"make watch"}]}`, 5, holdReport{Work: work, Said: 2, Working: true}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g, src := newHermesGateway(t), newHoldSource()
			g.says(t, c.state)
			_, _, changed, _ := src.now()
			go watchHermes(t.Context(), flags{state: g.state, said: 2, limit: c.limit}, src, quickPacing)
			changedWithin(t, changed)
			if r, _, _, err := src.now(); err != nil || !reflect.DeepEqual(r, &c.want) {
				t.Errorf("it reports %+v (%v), want %+v", r, err, c.want)
			}
		})
	}
}

// ONLY A RUN THAT HELD SOMETHING ASKS, and one whose gateway went with what it
// held has lost it: nothing left running and no note given is no report, nor is
// a plugin that heard no turn; a shell that ended before the first look, or a
// note given, is still one.
//
// Mutations, each red: ask for a run that left nothing; ask nothing where the
// shell has ended since; ask nothing after a note; take a gateway gone for one
// at rest, or for a loss where nothing ran.
func TestOnlyAHermesRunThatHeldSomethingAsks(t *testing.T) {
	t.Parallel()
	const none, asks, lost = "none", "asks", "lost"
	for name, c := range map[string]struct {
		state string
		said  int
		gone  bool
		want  string
	}{
		"nothing left":         {`{"work":[]}`, 0, false, none},
		"no turn heard":        {"", 0, false, none},
		"ended since the turn": {`{"held":true,"work":[]}`, 0, false, asks},
		"after a note":         {`{"work":[]}`, 1, false, asks},
		"gone with a shell":    {`{"held":true,"work":[{"id":"proc_1","command":"make"}]}`, 0, true, lost},
		"gone with nothing":    {`{"work":[]}`, 1, true, none},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g, src := newHermesGateway(t), newHoldSource()
			if c.state != "" {
				g.says(t, c.state)
			}
			if c.gone {
				g.end()
			}
			_, _, changed, _ := src.now()
			go watchHermes(t.Context(), flags{state: g.state, said: c.said}, src, quickPacing)
			changedWithin(t, changed)
			got := asks
			switch r, _, _, err := src.now(); {
			case errors.Is(err, errHoldSourceGone):
				got = lost
			case r == nil:
				got = none
			}
			if got != c.want {
				t.Errorf("the run's word is %q, want %q", got, c.want)
			}
		})
	}
}

// A GATEWAY THAT ENDS DURING A HOLD ENDS IT AS LOST, though a shell it started
// runs on with the lock's descriptor inherited, and until then a state that
// cannot be read leaves the last one standing.
//
// Mutations, each red: look at the lock once; end on a state that does not
// read; take the lock with flock, on both sides.
func TestAHermesGatewayThatEndsDuringAHoldLosesItsWork(t *testing.T) {
	t.Parallel()
	g, src := newHermesGateway(t), newHoldSource()
	g.says(t, `{"held":true,"work":[{"id":"proc_1","command":"make"}]}`)
	_, _, changed, _ := src.now()
	go watchHermes(t.Context(), flags{state: g.state}, src, quickPacing)
	changedWithin(t, changed)
	g.says(t, `{"held":`)
	_, _, changed, err := src.now()
	if err != nil {
		t.Fatalf("a state that does not read ended the hold: %v", err)
	}
	g.end()
	changedWithin(t, changed)
	if _, _, _, err = src.now(); !errors.Is(err, errHoldSourceGone) {
		t.Errorf("with its gateway gone the hold ends with %v, want errHoldSourceGone", err)
	}
}
