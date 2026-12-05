package screen

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
)

// A hub asks its job's control what each poll's answer carries of a person's
// hold (internal/browser/control), and hands it what the box says of it: these
// cases hold the hub's half of that seam, over a control a case sets and over
// the real one on the memory twin.

// fakeControl is a job's control as a case sets it: what its polls answer, the
// wake its hub handed it, the box's words it was handed, and its closes.
type fakeControl struct {
	mu     sync.Mutex
	poll   control.Poll
	err    error
	wake   func()
	boxes  []*browser.StateHold
	closes []bool
}

func (f *fakeControl) Attach(wake func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wake = wake
}

func (f *fakeControl) Poll() (control.Poll, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.poll, f.err
}

func (f *fakeControl) Box(hold *browser.StateHold) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.boxes = append(f.boxes, hold)
}

func (f *fakeControl) Close(runOver bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closes = append(f.closes, runOver)
}

// moves sets the hold the control's polls answer, then wakes its hub, as a
// control does once a read moved what a poll reads.
func (f *fakeControl) moves(p control.Poll) {
	f.mu.Lock()
	f.poll, f.err = p, nil
	wake := f.wake
	f.mu.Unlock()
	wake()
}

// closed is how the control was closed, each close in order.
func (f *fakeControl) closed() []bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.closes)
}

// handed is the box's words the control was handed, in order.
func (f *fakeControl) handed() []*browser.StateHold {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.boxes)
}

// newHubWith is a serving hub of the case's job asking ctl, closed as t ends
// as one whose seat left.
func newHubWith(t *testing.T, ctl JobControl) *Hub {
	t.Helper()
	h, err := NewHub(HubOptions{Launch: uuid.MustParse(job), Turn: "turn-1", Seat: "dev", Serving: true,
		Limits: NewLimits(nil), Publisher: newPublisher(t, nowhere{}), Control: ctl})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close(false) })
	return h
}

// A HUB ANSWERS NO POLL BEFORE ITS JOB'S CONTROL HAS READ THE LEASE: while the
// control says browser.ErrHoldUnread, every poll is held, even the relay's
// first naming no hub and one below the hub's level, and answered that at its
// hold's end; the control's first read, waking the hub, answers the held poll
// at once with the hold it read, at a level above.
//
// Mutation: answer the first poll at once with no hold, as a hub with no
// control does, and the box would release a hold it carries.
func TestAHubAnswersNoPollBeforeItsJobsControlHasRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctl := &fakeControl{err: browser.ErrHoldUnread}
		h := newHubWith(t, ctl)
		for _, q := range []browser.PollQuery{{}, {Hub: h.ID(), Level: -1}} {
			if _, moved, err := h.Poll(t.Context(), q); err != nil || moved == nil {
				t.Fatalf("a poll %+v before the control's first read: moved %v, %v; want it held", q, moved, err)
			}
		}
		_, moved, err := h.Poll(t.Context(), browser.PollQuery{})
		if err != nil || moved == nil {
			t.Fatalf("the relay's first poll: moved %v, %v; want it held", moved, err)
		}
		if _, err := h.Answer(); !errors.Is(err, browser.ErrHoldUnread) {
			t.Errorf("at its hold's end the unread poll is answered %v, want %v", err, browser.ErrHoldUnread)
		}
		held := &browser.Hold{Job: job, Epoch: 3, TTLMS: 30000, Refusal: "r", Cut: "c", Lost: "l"}
		ctl.moves(control.Poll{Hold: held})
		if !closedNow(moved) {
			t.Fatal("the control's first read left the held poll held")
		}
		if answer, err := h.Answer(); err != nil || answer.Hold == nil || *answer.Hold != *held || answer.Level != 1 {
			t.Errorf("once the control read its lease the hub answers %+v, %v; want its hold at level 1", answer,
				err)
		}
	})
}

// A CONTROL'S WAKE RAISES THE HUB'S LEVEL: a poll held at the hub's level is
// answered at once when its job's control says the hold moved, at a level one
// higher, so a hold or its end reaches the box without waiting out a poll's
// hold, and an answer lost on the way is made good by the next poll; a wake
// once the hub has closed changes nothing.
//
// Mutation: answer the held poll without raising the level, and the relay's
// next poll is held on the answer it never read.
func TestAControlsWakeRaisesTheHubsLevel(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctl := &fakeControl{}
		h := newHubWith(t, ctl)
		_, moved, err := h.Poll(t.Context(), browser.PollQuery{Hub: h.ID(), Level: 0})
		if err != nil || moved == nil {
			t.Fatalf("a poll at the hub's level: moved %v, %v; want it held", moved, err)
		}
		held := &browser.Hold{Job: job, Epoch: 1, TTLMS: 30000}
		ctl.moves(control.Poll{Hold: held})
		if !closedNow(moved) {
			t.Fatal("the control's wake left the held poll held")
		}
		answer, err := h.Answer()
		if err != nil || answer.Level != 1 || answer.Hold == nil || answer.Hold.Epoch != 1 {
			t.Fatalf("after the wake the hub answers %+v, %v; want epoch 1 at level 1", answer, err)
		}
		if _, moved, err := h.Poll(t.Context(), browser.PollQuery{Hub: h.ID(), Level: 0}); err != nil ||
			moved != nil {
			t.Errorf("a poll naming the level before the wake: moved %v, %v; want it answered at once", moved, err)
		}
		h.Close(false)
		ctl.moves(control.Poll{})
		if _, err := h.Answer(); !errors.Is(err, browser.ErrScreenClosed) {
			t.Errorf("a wake after the close: the hub answers %v, want %v", err, browser.ErrScreenClosed)
		}
	})
}

// A HUB'S CLOSE TELLS ITS JOB'S CONTROL WHETHER THE RUN IS OVER: the bridge's
// word on how the opening ended reaches the control once, whichever it is, so
// a run's end can end the person's control and a seat's move leaves it.
//
// Mutation: close the control as a run's end whatever the bridge said, and
// the seat's move reads as the run's end.
func TestAHubsCloseTellsItsJobsControlWhetherTheRunIsOver(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		for _, runOver := range []bool{true, false} {
			ctl := &fakeControl{}
			h := newHubWith(t, ctl)
			h.Close(runOver)
			h.Close(!runOver)
			if got := ctl.closed(); !slices.Equal(got, []bool{runOver}) {
				t.Errorf("a hub closed with runOver %v, then again, closed its control %v; want once, %v",
					runOver, got, runOver)
			}
		}
	})
}

// A HUB HANDS ITS JOB'S CONTROL THE BOX'S WORD ON ITS HOLD: each state it
// takes hands the control the hold that state reports, none for a state that
// reports none, and a state the hub drops as stale hands nothing, so the
// control counts nothing from a post the hub refused or replaced.
//
// Mutation: hand the hold before the boot rule, and the stale state's word
// reaches the control.
func TestAHubHandsItsJobsControlTheBoxsWordOnItsHold(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctl := &fakeControl{}
		h := newHubWith(t, ctl)
		hold := &browser.StateHold{Job: job, Epoch: 2, Phase: browser.HoldHeld}
		post := func(rev int64, hold *browser.StateHold) {
			s := browser.State{V: 1, Boot: bootOf(1), Rev: rev, Running: browser.RunStateRunning,
				Tabs: []browser.Tab{}, Hold: hold}
			raw, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			if err := h.State(t.Context(), readOf(raw)); err != nil {
				t.Fatal(err)
			}
		}
		post(2, hold)
		post(1, &browser.StateHold{Job: job, Epoch: 9, Phase: browser.HoldHeld})
		post(3, nil)
		got := ctl.handed()
		if len(got) != 2 || got[0] == nil || *got[0] != *hold || got[1] != nil {
			t.Errorf("the control was handed %v; want epoch 2's hold, then none, and nothing of the stale state",
				got)
		}
	})
}

// A HUB WITHOUT A CONTROL SERVES ITS SCREEN AND NO CONTROL: built with none,
// as on a node whose store offers no control class, it answers the relay's
// first poll at once with no hold, never browser.ErrHoldUnread, holds a poll
// at its level only for the watch, and closes as before.
//
// Mutations, each red: refuse a hub with no control; hold its polls for a
// read that never comes.
func TestAHubWithoutAControlServesItsScreenAndNoControl(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHub(t, job, NewLimits(nil))
		answer, moved, err := h.Poll(t.Context(), browser.PollQuery{})
		if err != nil || moved != nil || answer.Hold != nil || answer.Hub != h.ID() {
			t.Fatalf("the first poll of a hub with no control: %+v, moved %v, %v; want its answer at once, no hold",
				answer, moved, err)
		}
		if answer, err := h.Answer(); err != nil || answer.Hold != nil {
			t.Errorf("a hub with no control answers %+v, %v; want no hold", answer, err)
		}
		h.Close(true)
		if _, err := h.Answer(); !errors.Is(err, browser.ErrScreenClosed) {
			t.Errorf("a closed hub with no control answers %v, want %v", err, browser.ErrScreenClosed)
		}
	})
}

// A HUB STATES THE HOLD ITS JOB'S CONTROL READS, ITS LEVEL RISING AS IT MOVES:
// over the real control on the memory twin, a person's take reaches a poll
// held at the hub's level with the hold, and the end of their control answers
// the next with none, each by the control's wake through the seam alone.
//
// Mutation: build the hub without handing its control the wake, and the take
// leaves the held poll held.
func TestAHubStatesTheHoldItsJobsControlReadsItsLevelRisingAsItMoves(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		leases := coordmemory.New()
		controls, err := control.NewControls(t.Context(), leases)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { controls.Close(context.WithoutCancel(t.Context())) })
		launch := uuid.MustParse(job)
		ctl, err := controls.Open(control.JobOptions{Launch: launch, Turn: "turn-1", Seat: "dev",
			Boundary: provenance.NewBoundary()})
		if err != nil {
			t.Fatal(err)
		}
		h := newHubWith(t, ctl)
		synctest.Wait()
		answer, err := h.Answer()
		if err != nil || answer.Hold != nil {
			t.Fatalf("once the control read no lease the hub answers %+v, %v; want no hold", answer, err)
		}
		_, moved, err := h.Poll(t.Context(), browser.PollQuery{Hub: h.ID(), Level: answer.Level})
		if err != nil || moved == nil {
			t.Fatalf("a poll at the hub's level: moved %v, %v; want it held", moved, err)
		}
		owner := coord.BrowserControlOwner{Person: uuid.New(), Credential: iam.SessionName(uuid.NewString()),
			Take: uuid.New()}
		taken, _, err := leases.TakeBrowserControl(t.Context(), coord.BrowserControlTake{Launch: launch,
			Turn: uuid.New(), Seat: uuid.New(), Owner: owner, Holder: coord.BrowserControlHolder{Seat: "jane"}},
			coord.BrowserControlTTL)
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if !closedNow(moved) {
			t.Fatal("the take left the held poll held")
		}
		held, err := h.Answer()
		if err != nil || held.Hold == nil || held.Hold.Epoch != taken.Current.Epoch || held.Level <= answer.Level {
			t.Fatalf("after the take the hub answers %+v, %v; want epoch %d above level %d", held, err,
				taken.Current.Epoch, answer.Level)
		}
		_, moved, err = h.Poll(t.Context(), browser.PollQuery{Hub: h.ID(), Level: held.Level})
		if err != nil || moved == nil {
			t.Fatalf("a poll at the new level: moved %v, %v; want it held", moved, err)
		}
		if _, ended, err := leases.EndBrowserControl(t.Context(), launch, owner, taken.Current.Epoch,
			coord.ControlReleased); err != nil || !ended {
			t.Fatalf("release the control: %v, %v", ended, err)
		}
		synctest.Wait()
		if !closedNow(moved) {
			t.Fatal("the release left the held poll held")
		}
		if answer, err := h.Answer(); err != nil || answer.Hold != nil {
			t.Errorf("after the release the hub answers %+v, %v; want no hold", answer, err)
		}
	})
}
