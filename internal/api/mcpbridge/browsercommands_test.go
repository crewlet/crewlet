package mcpbridge_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
)

// untraced is a node's hold book that keeps nothing: no case here reads a
// hold's record or trace, which the control package and the engine hold.
type untraced struct{}

func (untraced) Opened(context.Context, control.Held) error    { return nil }
func (untraced) Ended(context.Context, control.Held) error     { return nil }
func (untraced) Published(context.Context, control.Held) error { return nil }

// signalledControl is a job's control that signals each wake it hands its
// hub, so a case waits on the control having moved, never on the time.
type signalledControl struct {
	*control.Job
	woke chan struct{}
}

func (c signalledControl) Attach(wake func()) {
	c.Job.Attach(func() {
		wake()
		c.woke <- struct{}{}
	})
}

// until waits for hub's answer to a poll naming no hub, which passes no
// command, to hold for cond, reading it again at each wake of the control,
// within a minute: a store of memory answers in microseconds, so a minute is
// a hang, and the bound ends the wait rather than deciding anything.
func (c signalledControl) until(t *testing.T, hub mcpbridge.Browser, what string,
	cond func(browser.PollAnswer) bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	for {
		if answer, err := hub.Answer(browser.PollQuery{}); err == nil && cond(answer) {
			return
		}
		select {
		case <-c.woke:
		case <-ctx.Done():
			t.Fatalf("the job's control did not answer %s within a minute", what)
		}
	}
}

// THE POLL PLACES A HOLD FIRST, ITS COMMANDS IN ORDER, AND A RELEASE LAST:
// through the bridge's poll route, over a hub asking the job's control of
// the lease on the memory twin, a person's take is stated as the hold, and
// the end of their control answers the poll with no hold and the end's
// ended in the same answer, the engine's words naming them and how it
// ended; ends no poll's after passed all wait, and a poll naming the cursor
// before them is answered at once with every one, in the order they were
// numbered, each fitting the answer's bound; and a poll naming the cursor
// past them is held, its answer carrying none.
//
// Mutations, each red: carry only the first waiting command; leave the
// commands a poll's after passed.
func TestThePollPlacesAHoldFirstItsCommandsInOrderAndAReleaseLast(t *testing.T) {
	t.Parallel()
	leases := coordmemory.New()
	controls, err := control.NewControls(t.Context(), leases, untraced{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { controls.Close(context.WithoutCancel(t.Context())) })
	launch := uuid.MustParse(browserJob)
	job, err := controls.Open(control.JobOptions{Launch: launch, Turn: "run-1", Seat: "dev",
		Boundary: provenance.NewBoundary()})
	if err != nil {
		t.Fatal(err)
	}
	ctl := signalledControl{Job: job, woke: make(chan struct{}, 64)}
	hub := newControlledHub(t, ctl)
	f := newBrowserFixture(t, hub, nil)
	mcpbridge.HoldPollsFor(f.bridge, time.Minute)
	poll := func(level int, after string) browserAnswer {
		t.Helper()
		call := pollCall(hub.ID(), level)
		call.query += after
		got := call.to(t.Context(), t, f.server.Client(), f.url)
		if got.status != 200 {
			t.Fatalf("a poll at level %d%s was answered %d %s", level, after, got.status, got.raw)
		}
		return got
	}
	owner := func() coord.BrowserControlOwner {
		return coord.BrowserControlOwner{Person: uuid.New(), Credential: iam.SessionName(uuid.NewString()),
			Take: uuid.New()}
	}
	take := func(holder string) (coord.BrowserControlOwner, int64) {
		t.Helper()
		o := owner()
		taken, _, err := leases.TakeBrowserControl(t.Context(), coord.BrowserControlTake{Launch: launch,
			Turn: uuid.New(), Seat: uuid.New(), Owner: o, Holder: coord.BrowserControlHolder{Seat: holder}},
			coord.BrowserControlTTL)
		if err != nil {
			t.Fatal(err)
		}
		epoch := taken.Current.Epoch
		ctl.until(t, hub, "the take", func(a browser.PollAnswer) bool { return a.Hold != nil && a.Hold.Epoch == epoch })
		return o, epoch
	}
	end := func(o coord.BrowserControlOwner, epoch int64, by coord.BrowserControlEnd) {
		t.Helper()
		if _, ended, err := leases.EndBrowserControl(t.Context(), launch, o, epoch, by); err != nil || !ended {
			t.Fatalf("end epoch %d as %s: %v, %v", epoch, by, ended, err)
		}
		ctl.until(t, hub, "the end", func(a browser.PollAnswer) bool {
			return a.Hold == nil && slices.ContainsFunc(a.Commands, func(c browser.Command) bool { return c.Epoch == epoch })
		})
	}

	// The first poll names no hub, as a relay's first does, so it is answered
	// at once even where the job's first read landed before the hub attached.
	first := pollCall("", 0).to(t.Context(), t, f.server.Client(), f.url)
	if first.status != 200 || first.poll.Hold != nil || first.poll.Cursor != 0 ||
		!strings.Contains(first.raw, `"commands":[]`) {
		t.Fatalf("the first poll, naming no hub as a relay's first does, was answered %d %s, want no hold, "+
			"cursor 0 and no commands", first.status, first.raw)
	}
	o, epoch := take("jane")
	held := poll(first.poll.Level, "&after=0")
	if held.poll.Hold == nil || held.poll.Hold.Epoch != epoch || len(held.poll.Commands) != 0 {
		t.Fatalf("after the take the poll was answered %s, want the hold of epoch %d and no commands", held.raw,
			epoch)
	}
	end(o, epoch, coord.ControlReleased)
	released := poll(held.poll.Level, "&after=0")
	if c := released.poll.Commands; released.poll.Hold != nil || len(c) != 1 || c[0].Kind != browser.CommandEnded ||
		c[0].Epoch != epoch || c[0].Seq != 1 || released.poll.Cursor != 1 || !strings.Contains(c[0].Words, "jane") ||
		!strings.HasSuffix(c[0].Words, ", and let it go.") {
		t.Fatalf("after the release the poll was answered %s, want no hold and epoch %d's ended in jane's "+
			"release's words, at cursor 1", released.raw, epoch)
	}
	var epochs []int64
	for _, holder := range []string{"kim", "lee"} {
		o, epoch := take(holder)
		end(o, epoch, coord.ControlRevoked)
		epochs = append(epochs, epoch)
	}
	waiting := poll(released.poll.Level, "&after=0")
	c := waiting.poll.Commands
	if len(c) != 3 || waiting.poll.Cursor != 3 || len(waiting.raw) > browser.MaxPollAnswerBytes {
		t.Fatalf("a poll naming cursor 0 with three ends waiting was answered %s (%d bytes), want all three at "+
			"cursor 3", waiting.raw, len(waiting.raw))
	}
	for i, want := range append([]int64{epoch}, epochs...) {
		if c[i].Seq != int64(i+1) || c[i].Epoch != want {
			t.Errorf("command %d is %+v, want seq %d for epoch %d: in the order they were numbered", i, c[i], i+1,
				want)
		}
	}
	mcpbridge.HoldPollsFor(f.bridge, time.Millisecond)
	if passed := poll(waiting.poll.Level, "&after=3"); len(passed.poll.Commands) != 0 || passed.poll.Cursor != 3 {
		t.Errorf("a poll naming cursor 3 was answered %s, want no commands at cursor 3: after passes them",
			passed.raw)
	}
}
