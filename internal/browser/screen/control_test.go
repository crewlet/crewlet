package screen

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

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
// wake its hub handed it, each after and room its polls were handed, the
// box's words, check-ins, reports, batches' outcomes and frames' tags it was
// handed, and its closes.
type fakeControl struct {
	mu       sync.Mutex
	poll     control.Poll
	err      error
	wake     func()
	asked    []asked
	boxes    []*browser.StateHold
	checkins []browser.Checkin
	reports  []browser.HoldReport
	outcomes []browser.Outcome
	tags     []browser.BatchTag
	view     *control.View
	heard    []bool
	closes   []bool
}

// sameCommands reports whether a and b carry the same commands in order: a
// batch's events make a command no == compares.
func sameCommands(a, b []browser.Command) bool {
	return slices.EqualFunc(a, b, func(x, y browser.Command) bool { return reflect.DeepEqual(x, y) })
}

// asked is what a hub handed its control for one poll's answer.
type asked struct {
	after int64
	room  int
}

func (f *fakeControl) Attach(wake func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wake = wake
}

func (f *fakeControl) Poll(after int64, room int) (control.Poll, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, asked{after: after, room: room})
	p := f.poll
	if p.Commands == nil {
		p.Commands = []browser.Command{}
	}
	return p, f.err
}

// lastAsked is what the control was handed for the last poll's answer.
func (f *fakeControl) lastAsked() asked {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked[len(f.asked)-1]
}

func (f *fakeControl) Box(hold *browser.StateHold) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.boxes = append(f.boxes, hold)
}

func (f *fakeControl) Checkin(c browser.Checkin) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checkins = append(f.checkins, c)
	return false
}

func (f *fakeControl) View(heard bool) *control.View {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.heard = append(f.heard, heard)
	if f.view == nil {
		return nil
	}
	v := *f.view
	return &v
}

func (f *fakeControl) Report(r browser.HoldReport) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reports = append(f.reports, r)
}

func (f *fakeControl) Outcome(o browser.Outcome) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.outcomes = append(f.outcomes, o)
}

func (f *fakeControl) Frame(tag *browser.BatchTag) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tags = append(f.tags, *tag)
}

// tagged is the frames' tags the control was handed, in order.
func (f *fakeControl) tagged() []browser.BatchTag {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.tags)
}

// answered is the batches' outcomes the control was handed, in order.
func (f *fakeControl) answered() []browser.Outcome {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.outcomes)
}

// reported is the reports the control was handed, in order.
func (f *fakeControl) reported() []browser.HoldReport {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reports)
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

// heldBook is a node's hold book that keeps nothing: these cases record and
// trace no hold, which the control package and the across-the-wire case hold.
type heldBook struct{}

func (*heldBook) Opened(context.Context, control.Held) error    { return nil }
func (*heldBook) Ended(context.Context, control.Held) error     { return nil }
func (*heldBook) Published(context.Context, control.Held) error { return nil }

// newHubWith is a serving hub of the case's job asking ctl, closed as t ends
// as one whose seat left.
func newHubWith(t *testing.T, ctl JobControl) *Hub {
	t.Helper()
	return newHubOfWith(t, uuid.MustParse(job), ctl)
}

// newHubOfWith is newHubWith for launch's job.
func newHubOfWith(t *testing.T, launch uuid.UUID, ctl JobControl) *Hub {
	t.Helper()
	h, err := NewHub(HubOptions{Launch: launch, Turn: "turn-1", Seat: "dev", Serving: true,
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
		if _, err := h.Answer(browser.PollQuery{}); !errors.Is(err, browser.ErrHoldUnread) {
			t.Errorf("at its hold's end the unread poll is answered %v, want %v", err, browser.ErrHoldUnread)
		}
		held := &browser.Hold{Job: job, Epoch: 3, TTLMS: 30000, Refusal: "r", Cut: "c", Lost: "l"}
		ctl.moves(control.Poll{Hold: held})
		if !closedNow(moved) {
			t.Fatal("the control's first read left the held poll held")
		}
		if answer, err := h.Answer(browser.PollQuery{}); err != nil || answer.Hold == nil || *answer.Hold != *held || answer.Level != 1 {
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
		answer, err := h.Answer(browser.PollQuery{})
		if err != nil || answer.Level != 1 || answer.Hold == nil || answer.Hold.Epoch != 1 {
			t.Fatalf("after the wake the hub answers %+v, %v; want epoch 1 at level 1", answer, err)
		}
		if _, moved, err := h.Poll(t.Context(), browser.PollQuery{Hub: h.ID(), Level: 0}); err != nil ||
			moved != nil {
			t.Errorf("a poll naming the level before the wake: moved %v, %v; want it answered at once", moved, err)
		}
		h.Close(false)
		ctl.moves(control.Poll{})
		if _, err := h.Answer(browser.PollQuery{}); !errors.Is(err, browser.ErrScreenClosed) {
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
// at its level only for the watch, shows no control and says it serves none,
// and closes as before.
//
// Mutations, each red: refuse a hub with no control; hold its polls for a
// read that never comes; say it serves control.
func TestAHubWithoutAControlServesItsScreenAndNoControl(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHub(t, job, NewLimits(nil))
		if v := viewOf(h); v.Control != nil || v.ControlServed {
			t.Errorf("a hub with no control shows %+v, serving %v; want none, served by none", v.Control,
				v.ControlServed)
		}
		answer, moved, err := h.Poll(t.Context(), browser.PollQuery{})
		if err != nil || moved != nil || answer.Hold != nil || answer.Hub != h.ID() {
			t.Fatalf("the first poll of a hub with no control: %+v, moved %v, %v; want its answer at once, no hold",
				answer, moved, err)
		}
		if answer, err := h.Answer(browser.PollQuery{}); err != nil || answer.Hold != nil {
			t.Errorf("a hub with no control answers %+v, %v; want no hold", answer, err)
		}
		h.Close(true)
		if _, err := h.Answer(browser.PollQuery{}); !errors.Is(err, browser.ErrScreenClosed) {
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
		controls, err := control.NewControls(t.Context(), leases, &heldBook{})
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
		answer, err := h.Answer(browser.PollQuery{})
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
		held, err := h.Answer(browser.PollQuery{})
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
		if answer, err := h.Answer(browser.PollQuery{}); err != nil || answer.Hold != nil {
			t.Errorf("after the release the hub answers %+v, %v; want no hold", answer, err)
		}
	})
}

// A CONTROLLED BOX IS ASKED FOR FRAMES AT THE CONTROL RATE: over the real
// control on the memory twin, a poll's answer paces the box at
// browser.ControlFPS only while a person's hold is live, the box's helper has
// checked in playing batch and its relay has named that rate, and at
// browser.WatchFPS before a take, under a take before that check-in, for a
// relay that names no rate, as an older one, and once the hold ends; the level
// rises as the rate moves, the check-in that moves it answering the held poll,
// while one that moves nothing raises nothing.
//
// Mutations, each red: pace at the watch rate always; pace at the control
// rate whatever the hold, whatever the box plays, or whatever its relay names;
// raise no level on the check-in that moves the rate.
func TestAControlledBoxIsAskedForFramesAtTheControlRate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		leases := coordmemory.New()
		controls, err := control.NewControls(t.Context(), leases, &heldBook{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { controls.Close(context.WithoutCancel(t.Context())) })
		helper := `"connected":true,"since_ms":2,"supervisor":"answering","plays":["hold","batch"],"rates":[2,10]`
		older := `"connected":true,"since_ms":2,"supervisor":"answering","plays":["hold","batch"]`
		own := `"connected":false,"since_ms":1,"supervisor":"absent","rates":[2,10]`
		for _, tc := range []struct {
			first, helper string
			fps           int
		}{
			{"its helper's", helper, browser.ControlFPS},
			{"its relay's own", helper, browser.ControlFPS},
			{"an older relay's", older, browser.WatchFPS},
		} {
			launch := uuid.New()
			ctl, err := controls.Open(control.JobOptions{Launch: launch, Turn: "turn-1", Seat: "dev",
				Boundary: provenance.NewBoundary()})
			if err != nil {
				t.Fatal(err)
			}
			h := newHubOfWith(t, launch, ctl)
			synctest.Wait()
			checkin := func(body string) {
				t.Helper()
				if err := h.Checkin(t.Context(), readOf([]byte(`{"v":1,"job":"`+launch.String()+`",`+body+
					`}`))); err != nil {
					t.Fatal(err)
				}
			}
			paced := func(step string, fps int) browser.PollAnswer {
				t.Helper()
				answer, err := h.Answer(browser.PollQuery{})
				if err != nil || answer.Watch.FPS != fps {
					t.Fatalf("%s check-in first, %s: the hub answers %+v, %v; want %d frames a second", tc.first, step,
						answer.Watch, err, fps)
				}
				return answer
			}
			held := func(level int) <-chan struct{} {
				t.Helper()
				_, moved, err := h.Poll(t.Context(), browser.PollQuery{Hub: h.ID(), Level: level})
				if err != nil || moved == nil {
					t.Fatalf("a poll at level %d: moved %v, %v; want it held", level, moved, err)
				}
				return moved
			}
			moved := held(paced("before any take", browser.WatchFPS).Level)
			if tc.first == "its relay's own" {
				checkin(own)
			} else {
				checkin(tc.helper)
			}
			if closedNow(moved) {
				t.Errorf("%s check-in first, with no hold, raised the level", tc.first)
			}
			paced("its check-in, no take", browser.WatchFPS)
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
				t.Fatalf("%s check-in first: the take left the held poll held", tc.first)
			}
			if tc.first == "its relay's own" {
				answer := paced("a take before its helper's check-in", browser.WatchFPS)
				moved = held(answer.Level)
				checkin(tc.helper)
				if !closedNow(moved) {
					t.Fatal("the helper's check-in that moved the rate left the held poll held")
				}
			}
			rate := paced("its helper's check-in and the take", tc.fps)
			moved = held(rate.Level)
			checkin(tc.helper)
			if closedNow(moved) {
				t.Errorf("%s check-in first: a check-in that moved nothing raised the level", tc.first)
			}
			if _, ended, err := leases.EndBrowserControl(t.Context(), launch, owner, taken.Current.Epoch,
				coord.ControlReleased); err != nil || !ended {
				t.Fatalf("release the control: %v, %v", ended, err)
			}
			synctest.Wait()
			if !closedNow(moved) {
				t.Fatalf("%s check-in first: the release left the held poll held", tc.first)
			}
			paced("once the hold ended", browser.WatchFPS)
		}
	})
}

// otherHubID is a hub id no case's hub draws.
const otherHubID = "0123456789abcdef0123456789abcdef"

// A HUB HANDS ITS CONTROL A POLL'S AFTER ONLY FOR ITS OWN CURSOR: a poll
// naming the hub hands its after to the job's control, which passes the
// commands up to it; one naming another hub, or none, hands 0, so a relay
// that met this hub after another, still naming that hub's cursor, passes
// none of this hub's commands; and Answer reads the poll it is handed as Poll
// does.
//
// Mutation: hand the control the after whatever hub the poll names.
func TestAHubHandsItsControlAPollsAfterOnlyForItsOwnCursor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctl := &fakeControl{}
		h := newHubWith(t, ctl)
		for _, c := range []struct {
			what string
			q    browser.PollQuery
			want int64
		}{
			{"a poll naming the hub", browser.PollQuery{Hub: h.ID(), After: 7, NamesAfter: true}, 7},
			{"a poll naming another hub", browser.PollQuery{Hub: otherHubID, After: 7, NamesAfter: true}, 0},
			{"a poll naming none", browser.PollQuery{After: 7, NamesAfter: true}, 0},
		} {
			if _, _, err := h.Poll(t.Context(), c.q); err != nil {
				t.Fatal(err)
			}
			if got := ctl.lastAsked().after; got != c.want {
				t.Errorf("%s with after 7 handed its control after %d, want %d", c.what, got, c.want)
			}
			if _, err := h.Answer(c.q); err != nil {
				t.Fatal(err)
			}
			if got := ctl.lastAsked().after; got != c.want {
				t.Errorf("%s's answer at its hold handed its control after %d, want %d", c.what, got, c.want)
			}
		}
	})
}

// A HUB LEAVES ITS CONTROL THE ROOM ITS OWN FIELDS LEAVE: the room each
// poll's answer hands the job's control is browser.MaxPollAnswerBytes less
// the answer as encoding/json writes it with no hold, a cursor of 0 and no
// commands at the control rate, the wider, whatever its own fields hold, a
// watch and a level of more digits among them, so whatever the control adds
// within that room keeps the whole answer within the bound a relay reads of
// it at either rate, the control's answer to the room saying which.
//
// Mutations, each red: hand the control the whole bound, the hub's own fields
// uncounted; measure them at the watch rate.
func TestAHubLeavesItsControlTheRoomItsOwnFieldsLeave(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctl := &fakeControl{}
		h := newHubWith(t, ctl)
		measure := func(what string) {
			t.Helper()
			for _, fast := range []bool{false, true} {
				ctl.mu.Lock()
				ctl.poll.Fast = fast
				ctl.mu.Unlock()
				answer, err := h.Answer(browser.PollQuery{Hub: h.ID(), Level: 99})
				if err != nil {
					t.Fatal(err)
				}
				raw, err := json.Marshal(answer)
				if err != nil {
					t.Fatal(err)
				}
				switch room := ctl.lastAsked().room; {
				case len(raw)+room > browser.MaxPollAnswerBytes:
					t.Errorf("%s's answer at %d frames a second takes %d bytes and left its control %d: %d in "+
						"all, past the bound, %d", what, answer.Watch.FPS, len(raw), room, len(raw)+room,
						browser.MaxPollAnswerBytes)
				case fast && len(raw)+room != browser.MaxPollAnswerBytes:
					t.Errorf("%s's answer at the control rate takes %d bytes and left its control %d: %d in all, "+
						"want the bound, %d", what, len(raw), room, len(raw)+room, browser.MaxPollAnswerBytes)
				}
			}
		}
		measure("an unwatched hub at level 0")
		for order := int64(1); order <= 11; order++ {
			var err error
			if order%2 == 1 {
				err = h.Watch("node-a", order, nil, 0)
			} else {
				err = h.Unwatch("node-a", order)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		measure("a watched hub at level 11")
	})
}

// A POLL WITH COMMANDS WAITING PAST ITS AFTER IS ANSWERED AT ONCE: a poll
// naming the hub at its level is held while its job's control has nothing
// for it, and answered at once, with the commands and their cursor, while it
// has, so a relay whose cursor did not move, no supervisor having taken
// them, is handed them again without waiting out a poll's hold. A poll naming
// no after is still held while commands wait, since a relay of a build that
// reads none, answered at once, would ask again at once for as long as one
// waits.
//
// Mutations, each red: hold a poll at the hub's level whatever its control
// queued; answer one naming no after at once while commands wait.
func TestAPollWithCommandsWaitingPastItsAfterIsAnsweredAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctl := &fakeControl{}
		h := newHubWith(t, ctl)
		q := browser.PollQuery{Hub: h.ID(), Level: 0, After: 3, NamesAfter: true}
		if _, moved, err := h.Poll(t.Context(), q); err != nil || moved == nil {
			t.Fatalf("a poll at the hub's level with nothing past its after: moved %v, %v; want it held", moved, err)
		}
		ended := browser.Command{Seq: 4, Kind: browser.CommandEnded, Epoch: 2, Words: "jane let it go."}
		ctl.mu.Lock()
		ctl.poll = control.Poll{Cursor: 4, Commands: []browser.Command{ended}}
		ctl.mu.Unlock()
		answer, moved, err := h.Poll(t.Context(), q)
		if err != nil || moved != nil || answer.Cursor != 4 || !sameCommands(answer.Commands, []browser.Command{ended}) {
			t.Errorf("a poll at the hub's level with a command past its after: %+v, moved %v, %v; want it answered "+
				"at once with the command at cursor 4", answer, moved, err)
		}
		if _, moved, err := h.Poll(t.Context(), browser.PollQuery{Hub: h.ID(), Level: 0}); err != nil || moved == nil {
			t.Errorf("a poll at the hub's level naming no after, a command waiting: moved %v, %v; want it held",
				moved, err)
		}
	})
}

// AN ANSWER'S COMMANDS ARE ITS OWN WHILE ITS CONTROL MOVES ITS QUEUE: over the
// real control on the memory twin, an answer encoded as the bridge encodes
// one, outside the hub's lock, while a newer poll passes the first command it
// carried, writes the commands it was given and reads nothing of the
// control's queue, which -race holds.
//
// Mutation: hand the hub a slice of the control's own queue.
func TestAnAnswersCommandsAreItsOwnWhileItsControlMovesItsQueue(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		leases := coordmemory.New()
		controls, err := control.NewControls(t.Context(), leases, &heldBook{})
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
		for range 2 {
			owner := coord.BrowserControlOwner{Person: uuid.New(), Credential: iam.SessionName(uuid.NewString()),
				Take: uuid.New()}
			taken, _, err := leases.TakeBrowserControl(t.Context(), coord.BrowserControlTake{Launch: launch,
				Turn: uuid.New(), Seat: uuid.New(), Owner: owner, Holder: coord.BrowserControlHolder{Seat: "jane"}},
				coord.BrowserControlTTL)
			if err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			if _, ended, err := leases.EndBrowserControl(t.Context(), launch, owner, taken.Current.Epoch,
				coord.ControlReleased); err != nil || !ended {
				t.Fatalf("release the control: %v, %v", ended, err)
			}
			synctest.Wait()
		}
		q := browser.PollQuery{Hub: h.ID()}
		first, err := h.Answer(q)
		if err != nil || len(first.Commands) != 2 {
			t.Fatalf("after two ends the hub answers %+v, %v; want both ends' commands", first, err)
		}
		want, err := json.Marshal(first)
		if err != nil {
			t.Fatal(err)
		}
		given := make(chan struct{})
		encoded := make(chan []byte, 1)
		go func() {
			answer, err := h.Answer(q)
			close(given)
			raw, merr := json.Marshal(answer)
			if err != nil || merr != nil {
				raw = nil
			}
			encoded <- raw
		}()
		<-given
		if _, err := h.Answer(browser.PollQuery{Hub: h.ID(), After: 1}); err != nil {
			t.Fatal(err)
		}
		if got := <-encoded; !bytes.Equal(got, want) {
			t.Errorf("an answer encoded while a newer poll passed its first command wrote %s, want what it was "+
				"given, %s", got, want)
		}
	})
}

// A HUB HANDS ITS CONTROL EACH CHECK-IN, HOLD REPORT AND BATCH OUTCOME IT
// TAKES: a check-in, a hold's report and a batch's outcome its relay posts
// reach the job's control whole, each as what its t names, once the post is
// charged and read; one the hub refuses, of a kind neither is or a batch's
// past its bounds, reaches nothing.
//
// Mutations, each red: hand the control no check-in; hand it a report the hub
// refused; read a batch's outcome as a report.
func TestAHubHandsItsControlEachCheckinHoldReportAndBatchOutcomeItTakes(t *testing.T) {
	t.Parallel()
	ctl := &fakeControl{}
	h := newHubWith(t, ctl)
	body := func(s string) func() ([]byte, error) { return func() ([]byte, error) { return []byte(s), nil } }
	checkin := `{"v":1,"job":"` + job + `","connected":true,"since_ms":1,"supervisor":"answering"}`
	if err := h.Checkin(t.Context(), body(checkin)); err != nil {
		t.Fatal(err)
	}
	report := `{"v":1,"t":"hold_report","epoch":2,"id":"0123456789abcdef","origins":[],"tabs_opened":[],` +
		`"tabs_closed":[],"more":0,"model_refused":1,"cut":false,"hubs":1}`
	if err := h.Outcome(t.Context(), body(report)); err != nil {
		t.Fatal(err)
	}
	outcome := `{"v":1,"t":"outcome","epoch":2,"seq":5,"result":"refused","applied":1,"index":1,` +
		`"reason":"sensitive_field"}`
	if err := h.Outcome(t.Context(), body(outcome)); err != nil {
		t.Fatal(err)
	}
	for _, refused := range []string{`{"v":1,"t":"told","epoch":2}`, `{"v":1,"t":"outcome","epoch":2}`} {
		if err := h.Outcome(t.Context(), body(refused)); err == nil {
			t.Errorf("the outcome %s was taken", refused)
		}
	}
	ctl.mu.Lock()
	checkins := slices.Clone(ctl.checkins)
	ctl.mu.Unlock()
	if len(checkins) != 1 || !checkins[0].Connected || checkins[0].Job != job {
		t.Errorf("the control was handed the check-ins %+v, want the one taken", checkins)
	}
	if got := ctl.reported(); len(got) != 1 || got[0].Epoch != 2 || got[0].ModelRefused != 1 {
		t.Errorf("the control was handed the reports %+v, want the one taken, epoch 2", got)
	}
	if got := ctl.answered(); len(got) != 1 || got[0].Seq != 5 || got[0].Result != browser.BatchRefused ||
		got[0].Index == nil || *got[0].Index != 1 || got[0].Reason != browser.RefusedSensitiveField {
		t.Errorf("the control was handed the batches' outcomes %+v, want batch 5's, refused at event 1", got)
	}
}

// A HUB HANDS ITS CONTROL THE TAG OF EACH FRAME IT TAKES AS THE NEWEST: a
// frame tagged with the batches it shows hands the job's control its tag as
// the hub takes it, whether or not anybody watches; one dropped as stale, one
// refused, its tag past browser.MaxLatencyMS, and an untagged one hand none.
//
// Mutations, each red: hand on the tag of a frame dropped as stale; hand on
// only a watched frame's.
func TestAHubHandsItsControlTheTagOfEachFrameItTakesAsTheNewest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctl := &fakeControl{}
		h := newHubWith(t, ctl)
		boot := bootOf(1)
		post := func(seq int64, tag *browser.BatchTag) error {
			t.Helper()
			// THE LIMITS ARE NOT THIS CASE'S: each frame waits out the job's
			// rate.
			time.Sleep(time.Second)
			body := shot()
			meta, err := json.Marshal(browser.FrameMeta{V: 1, Boot: boot, Seq: seq, Tab: "t1",
				Capture: browser.CaptureScreenshot, AtMS: 1, Width: 8, Height: 8, DeviceWidth: 8, DeviceHeight: 8,
				PageScale: 1, Bytes: len(body), Batch: tag})
			if err != nil {
				t.Fatal(err)
			}
			return h.Frame(t.Context(), string(meta), readOf(body))
		}
		unwatched := browser.BatchTag{Epoch: 2, Seqs: []int64{3, 4}, BoxMS: 120}
		watched := browser.BatchTag{Epoch: 2, Seqs: []int64{5}, BoxMS: 60}
		for _, f := range []struct {
			what  string
			seq   int64
			tag   *browser.BatchTag
			watch bool
			taken bool
		}{
			{"a tagged frame nobody watches", 2, &unwatched, false, true},
			{"a stale tagged frame", 1, &browser.BatchTag{Epoch: 2, Seqs: []int64{3}, BoxMS: 90}, false, true},
			{"an untagged frame", 3, nil, false, true},
			{"a frame tagged past the bound", 4, &browser.BatchTag{Epoch: 2, Seqs: []int64{6},
				BoxMS: browser.MaxLatencyMS + 1}, false, false},
			{"a tagged frame somebody watches", 5, &watched, true, true},
		} {
			if f.watch {
				if err := h.Watch("node-a", nextOrder(), nil, 0); err != nil {
					t.Fatal(err)
				}
			}
			if err := post(f.seq, f.tag); (err == nil) != f.taken {
				t.Errorf("%s was answered %v, want taken %v", f.what, err, f.taken)
			}
		}
		if got := ctl.tagged(); !reflect.DeepEqual(got, []browser.BatchTag{unwatched, watched}) {
			t.Errorf("the control was handed the tags %+v, want the two frames' taken as the newest", got)
		}
	})
}

// A HUB WHOSE BOX PLAYS NO HOLD OFFERS NO CONTROL: over the real control on
// the memory twin, a hub serves control from the first, but shows none before
// a check-in names the hold among what its box plays, and none for one naming
// nothing; once one does it shows the control for its life, a later check-in
// naming nothing, the relay's own with its supervisor absent, withdrawing
// nothing.
//
// Mutations, each red: offer control on any relay; read what the box plays
// from the newest check-in alone.
func TestAHubWhoseBoxPlaysNoHoldOffersNoControl(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		leases := coordmemory.New()
		controls, err := control.NewControls(t.Context(), leases, &heldBook{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { controls.Close(context.WithoutCancel(t.Context())) })
		ctl, err := controls.Open(control.JobOptions{Launch: uuid.MustParse(job), Turn: "turn-1", Seat: "dev",
			Boundary: provenance.NewBoundary()})
		if err != nil {
			t.Fatal(err)
		}
		h := newHubWith(t, ctl)
		synctest.Wait()
		checkin := func(body string) {
			t.Helper()
			if err := h.Checkin(t.Context(), readOf([]byte(`{"v":1,"job":"`+job+`",`+body+`}`))); err != nil {
				t.Fatal(err)
			}
		}
		if v := viewOf(h); v.Control != nil || !v.ControlServed {
			t.Errorf("before any check-in the hub shows %+v, serving %v; want none, served", v.Control,
				v.ControlServed)
		}
		checkin(`"connected":true,"since_ms":1,"supervisor":"answering"`)
		if v := viewOf(h); v.Control != nil {
			t.Errorf("after a check-in naming no play the hub shows %+v, want none", v.Control)
		}
		checkin(`"connected":true,"since_ms":1,"supervisor":"answering","plays":["hold"]`)
		checkin(`"connected":false,"since_ms":2,"supervisor":"absent"`)
		if v := viewOf(h); v.Control == nil || *v.Control != (control.View{Phase: control.PhaseFree}) {
			t.Errorf("after a check-in naming the hold, then the relay's own, the hub shows %+v, want free",
				v.Control)
		}
	})
}

// A QUERY AND A STREAM MARK THE HOLDER YOU AND CARRY NO PERSON ID: a holder's
// view of a person's control is told a reader as its phase, epoch, holder's
// seat handle and since when, marked you for the person holding it alone,
// alike on the query and a stream; neither carries the holder's id, nor
// whether the holder serves control, which only the node asking reads.
//
// Mutations, each red: pass the owner to the client; mark every reader you.
func TestAQueryAndAStreamMarkTheHolderYouAndCarryNoPersonID(t *testing.T) {
	t.Parallel()
	jane, ben := uuid.New(), uuid.New()
	since := time.Date(2026, 12, 5, 14, 5, 0, 0, time.UTC)
	view := View{Outcome: OutcomeReady, Watchers: []Watcher{}, ControlServed: true,
		Control: &control.View{Phase: control.PhaseHeld, Epoch: 3, Owner: jane, Holder: "jane-founder", Since: since}}
	j := &follower{turnID: "turn-1", launch: uuid.MustParse(job)}
	for viewer, you := range map[uuid.UUID]bool{jane: true, ben: false} {
		want := StatusControl{Phase: control.PhaseHeld, Epoch: 3, Holder: "jane-founder", You: you, Since: &since}
		var query Status
		query.withView(view, viewer)
		stream := j.viewFor(shownState{told: tell(verdict{relays: true}, word{outcome: OutcomeReady, own: true},
			&view), page: &view}, &Stream{person: viewer})
		for what, st := range map[string]Status{"the query": query, "a stream": stream.Status} {
			if st.Control == nil || !reflect.DeepEqual(*st.Control, want) || !st.ControlServed {
				t.Errorf("%s of %s shows %+v (served %v), want %+v", what, viewer, st.Control, st.ControlServed, want)
			}
		}
		for what, v := range map[string]any{"the query": query, "a stream": stream} {
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(raw, []byte(jane.String())) || bytes.Contains(raw, []byte("control_served")) ||
				!bytes.Contains(raw, []byte(`"holder":"jane-founder"`)) {
				t.Errorf("%s is sent as %s: want the holder's handle, and no person id or control_served", what, raw)
			}
		}
	}
}

// A VIEW OF ANOTHER CONTROL IS ANOTHER VIEW: a watched hub sends its view
// again where only who controls the browser moved, its phase, its epoch, its
// holder, its owner or since when, or whether the hub serves control at all;
// the same control at another address is the same view.
//
// Mutations, each red: compare views with their control aside; compare their
// controls by phase alone.
func TestAViewOfAnotherControlIsAnotherView(t *testing.T) {
	t.Parallel()
	base := View{Outcome: OutcomeReady, Watchers: []Watcher{}, ControlServed: true}
	with := func(c control.View) View {
		v := base
		v.Control = &c
		return v
	}
	unserved := base
	unserved.ControlServed = false
	jane, since := uuid.New(), time.Date(2026, 12, 5, 14, 5, 0, 0, time.UTC)
	byJane := control.View{Phase: control.PhaseHeld, Epoch: 2, Owner: jane, Holder: "jane", Since: since}
	moved := func(move func(c *control.View)) View {
		c := byJane
		move(&c)
		return with(c)
	}
	free, held := with(control.View{Phase: control.PhaseFree}), with(byJane)
	for what, pair := range map[string][2]View{
		"a control appearing": {base, free},
		"its phase moving":    {free, held},
		"its epoch moving":    {held, moved(func(c *control.View) { c.Epoch = 3 })},
		"its holder moving":   {held, moved(func(c *control.View) { c.Holder = "ben" })},
		"its owner moving":    {held, moved(func(c *control.View) { c.Owner = uuid.New() })},
		"its since moving":    {held, moved(func(c *control.View) { c.Since = since.Add(time.Minute) })},
		"control unserved":    {base, unserved},
	} {
		if sameView(pair[0], pair[1]) {
			t.Errorf("%s left the view the same: %+v and %+v", what, pair[0].Control, pair[1].Control)
		}
	}
	if again := with(*held.Control); !sameView(held, again) {
		t.Error("the same control at another address is another view")
	}
}

// A HUB TELLS ITS CONTROL WHETHER IT HEARS ITS RELAY: each view it makes asks
// its job's control what to show of a person's control, with whether the hub
// heard its relay within RelaySilent, so a hold the box says it keeps reads
// held only while its relay is heard, and taking once the relay has been
// silent that long, a hold it may have let lapse since; the view carries what
// the control answers.
//
// Mutation: tell the control the relay is heard whatever the hub heard.
func TestAHubTellsItsControlWhetherItHearsItsRelay(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		held := control.View{Phase: control.PhaseHeld, Epoch: 2, Holder: "jane"}
		ctl := &fakeControl{view: &held}
		h := newHubWith(t, ctl)
		heard := func() bool {
			ctl.mu.Lock()
			defer ctl.mu.Unlock()
			return ctl.heard[len(ctl.heard)-1]
		}
		poll := func() {
			t.Helper()
			if _, _, err := h.Poll(t.Context(), browser.PollQuery{}); err != nil {
				t.Fatal(err)
			}
		}
		poll()
		if v := viewOf(h); !heard() || v.Control == nil || *v.Control != held {
			t.Errorf("a hub that just heard its relay told its control heard %v and showed %+v, want heard and %+v",
				heard(), v.Control, held)
		}
		time.Sleep(RelaySilent - time.Second)
		_ = viewOf(h)
		if !heard() {
			t.Errorf("a hub that heard its relay %s ago told its control it did not", RelaySilent-time.Second)
		}
		time.Sleep(time.Second)
		if v := viewOf(h); heard() || v.Outcome != OutcomeHelperSilent {
			t.Errorf("a hub whose relay was silent for %s told its control heard %v, its view %s; want unheard, "+
				"helper_silent", RelaySilent, heard(), v.Outcome)
		}
		poll()
		_ = viewOf(h)
		if !heard() {
			t.Error("a hub that heard its relay again told its control it did not")
		}
	})
}
