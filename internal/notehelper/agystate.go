package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"time"
)

// WHAT A RUN OF ANTIGRAVITY CLI SAYS OF ITS TURNS, kept by its hooks for its script
// and for each other: the files of one directory (-state), empty as the run begins.
// A run's requests are made by its main agent and by every sub-agent, each in a
// conversation of its own whose hooks fire the same (measured on 1.5.30 and 1.6.4),
// and agy says nowhere what a conversation is doing.

// agyState is that directory.
type agyState string

// launch is each conversation the box's home held as the run began, an earlier run's,
// with its transcript's size: what stands there before it is none of this run's.
func (s agyState) launch() string { return filepath.Join(string(s), "launch") }

// fired is a byte for each request the run sent, any agent's: what its cap is held by.
func (s agyState) fired() string { return filepath.Join(string(s), "fired") }

// stop is why the run is ended ([agyStop]), the first said.
func (s agyState) stop() string { return filepath.Join(string(s), "stop") }

// rest is the input of the main agent's last Stop, while nothing was said since, and
// ending that record once the run's stop took it.
func (s agyState) rest() string   { return filepath.Join(string(s), "rest") }
func (s agyState) ending() string { return filepath.Join(string(s), "ending") }

// left is what the run's stop found left as it ended the run ([agyLeft]).
func (s agyState) left() string { return filepath.Join(string(s), "left") }

// turn is what the conversation id last said of its turn ([agyTurn]).
func (s agyState) turn(id string) string { return filepath.Join(string(s), "turns", id) }

// agyStop is why a run is ended, and its main agent's conversation: a request of that one
// met the cap, or it is done.
type agyStop struct {
	Why  string `json:"why"`
	Main string `json:"main"`
}

const (
	agyStopCap  = "cap"
	agyStopOver = "over"
)

// agyPlainID is a conversation's id as agy writes one, a uuid: never a path.
var agyPlainID = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// ends says the run is to be ended as stop says, unless something said so first.
func (s agyState) ends(stop agyStop) error {
	raw, err := json.Marshal(stop)
	if err == nil {
		err = createOnce(s.stop(), raw)
	}
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	return err
}

// ended is why the run is ended, naming nothing for one that goes on.
func (s agyState) ended() (stop agyStop) {
	readAgyFile(s.stop(), &stop)
	return stop
}

// agyTurn is what a conversation's hooks last said of its turn: Asking a request, its
// turn's Made-th from 0, which its transcript answers at step From or past it, as its
// PreInvocation says (`initialNumSteps`); Refused one by the run's cap, a sub-agent's, whose
// work is not done; or at rest, or kept from asking, with something of its own left or Idle.
type agyTurn struct {
	Asking  bool `json:"asking,omitempty"`
	Made    int  `json:"made,omitempty"`
	From    int  `json:"from,omitempty"`
	Refused bool `json:"refused,omitempty"`
	Idle    bool `json:"idle,omitempty"`
}

// says keeps t for the conversation id, one hook of which runs at a time: renamed into
// place, so no reader sees half of it, and never synced, since a box that stops takes the
// run with it and every request of the run's waits for this.
func (s agyState) says(id string, t agyTurn) error {
	if !agyPlainID.MatchString(id) {
		return fmt.Errorf("the conversation %q is not named as Antigravity CLI names one", id)
	}
	raw, err := json.Marshal(t)
	if err != nil {
		return err
	}
	next := s.turn(id) + ".next"
	if err = os.WriteFile(next, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(next, s.turn(id))
}

// said is what the conversation id last said of its turn in this run and when, the zero
// time for one that said nothing.
func (s agyState) said(id string) (t agyTurn, at time.Time, err error) {
	raw, err := os.ReadFile(s.turn(id)) //nolint:gosec // an id [agyPlainID] holds
	if errors.Is(err, os.ErrNotExist) {
		return t, at, nil
	}
	if err != nil {
		return t, at, err
	}
	written, err := os.Stat(s.turn(id))
	if err != nil {
		return t, at, err
	}
	return t, written.ModTime(), json.Unmarshal(raw, &t)
}

// asks counts the request the conversation id is in turn to make, and reports whether
// limit, the run's cap or 0 for none, lets it be sent, which it then keeps ([agyState.says]).
// ONE COUNT FOR EVERY AGENT, checked and added to under one lock, since a main agent and
// its sub-agents ask side by side; agy's own count of the turn's stands beside it, for a
// record that could not be read or written. Without a lock, as on a file system that takes
// none, two that ask at once may pass a cap by one.
//
// A REQUEST IS COUNTED ONCE HOWEVER OFTEN IT FIRES: a sub-agent of its parent's own kind in
// a branched workspace works in the run directory and in a copy of it, and agy runs the
// hooks of both, one after the other. One it asks again fires nothing: neither a cut-off
// reply's re-ask nor its own retry of a 429 or a 503 does, and a 500 ends the turn
// (measured on 1.5.30 and 1.6.4).
func (s agyState) asks(limit int, id string, turn agyTurn) (sent bool, err error) {
	f, err := os.OpenFile(s.fired(), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		if limit > 0 && turn.Made >= limit {
			return false, err
		}
		return true, errors.Join(err, s.says(id, turn))
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_EX) //nolint:gosec // a descriptor fits an int
	if last, _, lerr := s.said(id); lerr == nil && last == turn {
		return true, nil
	}
	n, err := s.made()
	if limit > 0 && max(turn.Made, n) >= limit {
		return false, err
	}
	_, werr := f.Write([]byte{'\n'})
	return true, errors.Join(err, werr, s.says(id, turn))
}

// made is how many requests the run sent ([agyState.fired]), none for a file no firing
// wrote yet.
func (s agyState) made() (int, error) {
	fired, err := os.Stat(s.fired())
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return int(min(fired.Size(), math.MaxInt32)), nil
}

// newAgySteps is what its cap leaves the run whose hook fired with in: every request its
// agents sent, whoever's, one still being answered until its sub-agent's transcript has
// the reply ([agyBrain.asking]). ASKED AT THE CAP ALONE, where it tells ([capSteps.told]);
// the main agent, whose hook asks, has no request under way.
func newAgySteps(in agyHookInput, f flags) *capSteps {
	state := agyState(f.state)
	brain := sync.OnceValues(func() (*agyBrain, error) { return openAgyBrain(agyBrainOf(in.Transcript), state) })
	return &capSteps{limit: f.stepCap, made: func() (n int, open bool, err error) {
		if n, err = state.made(); err != nil || n != f.stepCap {
			return n, false, err
		}
		b, err := brain()
		if err == nil {
			open, err = b.asking(agyKept(b.dir, in.Root))
		}
		return n, open, err
	}}
}

// agyLaunched is the conversations of [agyState.launch], each with its transcript's
// [agyKeptDir.length].
type agyLaunched map[string]int64

// readAgyLaunched reads what the launch kept.
func readAgyLaunched(s agyState) (agyLaunched, error) {
	raw, err := os.ReadFile(s.launch())
	if err != nil {
		return nil, fmt.Errorf("the conversations the run found could not be read: %w", err)
	}
	var known agyLaunched
	if err = json.Unmarshal(raw, &known); err != nil {
		return nil, fmt.Errorf("the conversations the run found could not be read: %w", err)
	}
	return known, nil
}

// runAgyLaunch empties the run's state directory and keeps the conversations the home
// holds (-dir, agy's `brain`), before agy starts: each with a directory of its own
// there, and each sub-agent a parent's directory names, one stopped before it began
// among them.
func runAgyLaunch(_ context.Context, f flags, _ io.Reader, _, stderr io.Writer, _ func(string) string) int {
	s := agyState(f.state)
	if f.state == "" || f.dir == "" {
		fmt.Fprintln(stderr, "notehelper: agy-launch takes -state, the run's state directory, and -dir, Antigravity CLI's conversations")
		return exitUsage
	}
	if err := s.begin(f.dir); err != nil {
		fmt.Fprintf(stderr, "notehelper: the state of the run's turns could not be kept: %v\n", err)
		return exitError
	}
	return exitDone
}

// begin is [runAgyLaunch]'s work.
func (s agyState) begin(brain string) error {
	if err := os.RemoveAll(string(s)); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(string(s), "turns"), 0o700); err != nil {
		return err
	}
	known := agyLaunched{}
	held, err := os.ReadDir(brain)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, d := range held {
		if !agyPlainID.MatchString(d.Name()) {
			continue
		}
		kept := agyKept(brain, d.Name())
		known[d.Name()] = kept.length()
		// SUB-AGENTS THAT CANNOT BE LISTED STOP NO RUN: they may be any earlier one's, and a
		// run whose own they are says so as it ends ([agyRecords.reads]).
		children, _ := kept.children()
		for _, c := range children {
			if _, ok := known[c.id]; !ok {
				known[c.id] = 0
			}
		}
	}
	raw, err := json.Marshal(known)
	if err != nil {
		return err
	}
	return writeAtomic(s.launch(), raw)
}

// agyHolds is how long a hook of a run that is over keeps its request from being sent,
// for the run's stop to end agy, which ends the hook with it: past the stop's own
// looks, and short of the hook's limit ([internal/sandbox/executor]'s agyHookTimeout),
// past which agy sends the request. A REQUEST REFUSED AT ONCE IS NO END: a sub-agent
// whose first is refused is asked again for ever, six times a second (measured on
// 1.5.30 and 1.6.4).
const agyHolds = 8 * time.Second
