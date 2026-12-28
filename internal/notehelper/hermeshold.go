package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"
	"time"
)

// hermesState is what the runner's plugin says of its run in the file -state
// names, whole each time it changes: whether the session has a turn, one of
// Hermes's own included; whether one Hermes had queued as that ended may open yet;
// whether a shell ran as its last turn ended; the model
// responses the run has had; the shells still running; and the ids of those that
// ended before the agent rested and it was not told of. The plugin holds a
// lock on the file beside it ([hermesStateLock]) for as long as its gateway
// lives.
type hermesState struct {
	Running bool         `json:"running"`
	Opens   bool         `json:"opens"`
	Held    bool         `json:"held"`
	Steps   int          `json:"steps"`
	Work    []hermesWork `json:"work"`
	Ended   []string     `json:"ended"`
}

// hermesWork is one shell as Hermes's registry names it.
type hermesWork struct {
	ID         string   `json:"id"`
	Command    string   `json:"command"`
	TurnOpened openedMS `json:"turn_opened_ms"`
}

// hermesStateLock names the file the plugin locks beside its state.
const hermesStateLock = ".lock"

// runHermesHold is -adapter hermes-hold: run by a run's script each time its
// client is over, it reports the shells the plugin lists (-state) to the hold
// route (-hold-env) through the hold client ([holder.hold]) and prints what
// codex-hold does ([handOver]). It asks as each turn is over, where nothing runs
// too; one whose plugin heard no turn asks nothing: `none 0 0`. Hermes's own word of a shell's end is kept
// from the agent by the plugin, so `tells` is false. A gateway gone took the
// shells with it: the run's work is lost ([exitLost]) where it held some, else
// there is none. -working is codex-hold's, and -once only says by its status
// whether the gateway is gone.
func runHermesHold(ctx context.Context, f flags, _ io.Reader, stdout, stderr io.Writer,
	getenv func(string) string) int {
	fail := func(status int, err error) int {
		fmt.Fprintf(stderr, "notehelper: hermes-hold: %v\n", err)
		return status
	}
	if f.once && f.state != "" {
		if hermesGone(f.state + hermesStateLock) {
			return exitLost
		}
		return exitDone
	}
	if f.holdEnv == "" || f.tries == "" || (!f.working && (f.state == "" || f.say == "")) {
		return fail(exitUsage, errors.New("it takes -hold-env, the variable holding the hold route, and -tries, the "+
			"file keeping its tries; and but for -working -state, the plugin's word of the run, and -say, the file "+
			"for what the engine says"))
	}
	h, err := newHolder(holdConfig{route: getenv(f.holdEnv), tries: f.tries, said: f.said, name: "hermes-hold"}, stderr)
	if err != nil {
		return fail(exitUsage, err)
	}
	if f.working {
		beatWorking(ctx, h, f.said)
		return exitDone
	}
	looks, stop := context.WithCancel(ctx)
	defer stop()
	src := newHoldSource()
	go watchHermes(looks, f, src, h.pace)
	word, err := h.hold(ctx, src, true, nil)
	switch {
	case errors.Is(err, errHoldSourceGone):
		return fail(exitLost, err)
	case err != nil:
		return fail(exitError, err)
	}
	if err := handOver(word, f.say, stdout); err != nil {
		return fail(exitError, err)
	}
	return exitDone
}

// watchHermes says what the plugin's state says of the run to src, looking every
// waitFirst rising to waitMost. A state it cannot read stands as it was last
// read, and one never written is a run whose plugin heard no turn: nothing to
// ask, as where its gateway ended with nothing running. THE LOCK IS READ BEFORE THE STATE, so a gateway seen gone has written
// its last.
func watchHermes(ctx context.Context, f flags, src *holdSource, pace pacing) {
	var look time.Duration
	var state hermesState
	for {
		gone := hermesGone(f.state + hermesStateLock)
		read, err := readHermesState(f.state)
		switch {
		case err == nil:
			state = read
		case errors.Is(err, fs.ErrNotExist):
			src.set(nil)
			return
		}
		switch {
		case gone && (len(state.Work) > 0 || state.Running || state.Held):
			src.fail(fmt.Errorf("%w: Hermes's gateway ended", errHoldSourceGone))
			return
		case gone:
			src.set(nil)
			return
		case state.Opens:
			// Neither at rest nor at work yet, so nothing to say.
		default:
			src.set(state.report(f))
		}
		look = next(look, pace.waitFirst, pace.waitMost)
		if !sleep(ctx, look) {
			return
		}
	}
}

// report is s as the hold route takes it. A run at rest says what it has left
// under its cap (-limit), by the count of its responses.
func (s hermesState) report(f flags) *holdReport {
	r := &holdReport{Work: []heldWork{}, Said: f.said, Working: s.Running}
	for _, w := range s.Work {
		r.Work = append(r.Work, heldWork{ID: w.ID, Kind: "shell", Name: holdName(w.Command), TurnOpened: w.TurnOpened})
	}
	if !s.Running {
		r.Untold = s.Ended
	}
	if f.limit > 0 && !s.Running {
		r.StepsLeft = new(max(f.limit-s.Steps, 0))
	}
	return r
}

// readHermesState reads the plugin's state at path, which it moves into place
// whole.
func readHermesState(path string) (hermesState, error) {
	var s hermesState
	raw, err := os.ReadFile(path) //nolint:gosec // the run's own state, in its work directory
	if err != nil {
		return s, fmt.Errorf("reading the plugin's state -state %s: %w", path, err)
	}
	if err = json.Unmarshal(raw, &s); err != nil {
		return s, fmt.Errorf("the plugin's state -state %s is not its JSON object: %w", path, err)
	}
	return s, nil
}

// hermesGone reports whether no process holds the lock at path: the gateway
// whose plugin took it has ended. A RECORD LOCK, which belongs to the process
// that took it: flock's belongs to the open file, so a shell that inherited the
// descriptor and outlived the gateway would hold it on. One that cannot be read
// says nothing, but for one never made.
func hermesGone(path string) bool {
	lock, err := os.Open(path) //nolint:gosec // as [readHermesState]'s
	if err != nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	defer func() { _ = lock.Close() }()
	held := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: io.SeekStart}
	return syscall.FcntlFlock(lock.Fd(), syscall.F_GETLK, &held) == nil && held.Type == syscall.F_UNLCK
}
