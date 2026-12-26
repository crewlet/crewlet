package sandbox

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
)

// errLaunchOver is why a case's launch is over.
var errLaunchOver = errors.New("the launch is over")

// overWaits are the ways a wait for a held box ends without the box: how long it may take,
// and the error it ends with.
var overWaits = map[string]struct {
	over   func(fence, draining *func() error)
	want   error
	within time.Duration
}{
	"the seat moved":      {over: func(fence, _ *func() error) { *fence = overSoon() }, want: errLaunchOver, within: time.Minute},
	"the node drains":     {over: func(_, draining *func() error) { *draining = overSoon() }, want: errLaunchOver, within: time.Minute},
	"it is never let go":  {over: func(_, _ *func() error) {}, want: errStillHeld, within: heldBound},
	"let go by its limit": {over: func(_, _ *func() error) {}},
}

// overSoon answers nil for the first ten seconds, and then that the launch is over.
func overSoon() func() error {
	at := time.Now().Add(10 * time.Second)
	return func() error {
		if time.Now().Before(at) { //fixedwait:stated both instants are the case's bubble clock's
			return nil
		}
		return errLaunchOver
	}
}

// A LAUNCH NEVER WAITS FOR A HELD BOX PAST ITS OWN END, nor past a limit: a turn that waited
// on for a box that is stuck would never answer.
//
// Mutations, each red: wait under the turn's context alone; wait with no limit.
func TestALaunchsWaitForAHeldBoxEnds(t *testing.T) {
	t.Parallel()
	for name, tc := range overWaits {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				c, req := newCoordRig(t).coordinator, launchReq("t1")
				release, _ := c.boxClaims.try("box-1", "a case")
				if tc.want == nil {
					time.AfterFunc(heldBound-time.Minute, release)
				}
				tc.over(&req.Fence, &req.Draining)
				holds, began := c.holdsOf(req), time.Now()
				defer holds.end()
				err := holds.wait(t.Context(), "box-1")
				if !errors.Is(err, tc.want) || tc.want != nil && time.Since(began) > tc.within {
					t.Errorf("the wait = %v after %s, want %v within %s", err, time.Since(began), tc.want, tc.within)
				}
			})
		})
	}
}

// A TURN'S OPENING NEVER WAITS FOR A HELD BOX PAST ITS LAUNCH'S END, nor past a limit. Over,
// it starts no job and the box stays as it was, for its message's next turn; past the limit
// the turn starts in a new box.
//
// Mutations, each red: read the box under the turn's context alone; answer the launch's end
// as a box that is lost; wait with no limit.
func TestALeadsWaitForAHeldBoxEnds(t *testing.T) {
	t.Parallel()
	for name, tc := range overWaits {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, _, store, _, m := keepingNode(t, 32<<30)
				kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
				req := nextTurn(t, rig, logbook, "t4", base)
				takenBefore(t, rig, store, kept, "t3", deadLaunchs)
				before := recordedNow(t, store, kept.Box)
				release, _ := rig.coordinator.boxClaims.try(kept.Box, "a case")
				if tc.want == nil {
					time.AfterFunc(heldBound-time.Minute, release)
				}
				reader, began := HomeReader{}, time.Now()
				tc.over(&reader.Fence, &reader.Draining)
				_, _, err := rig.coordinator.KeptBoxOf(t.Context(), "t2", "node-a", reader)
				if !errors.Is(err, tc.want) || tc.want != nil && time.Since(began) > tc.within {
					t.Fatalf("the read = %v after %s, want %v within %s", err, time.Since(began), tc.want, tc.within)
				}
				if tc.want == nil {
					return
				}
				// AS ITS CALLER HANDS IT ON (internal/engine's keptBoxBasis).
				req.Session.Brief, req.Session.HomeUnread = "", nil
				over := errors.As(err, &req.Session.HomeUnread)
				jobs := len(rig.runner.Started())
				_, err = rig.coordinator.Launch(t.Context(), m, req)
				if over != errors.Is(tc.want, errLaunchOver) || over != errors.Is(err, tc.want) || !over && err != nil {
					t.Errorf("the launch = %v, its lead's wait over: %v", err, over)
				}
				if got := len(rig.runner.Started()) - jobs; got != 0 == over {
					t.Errorf("%d jobs started, the launch over: %v", got, over)
				}
				if !over && rig.get("t4").SandboxID == kept.Box {
					t.Error("the turn runs in the box something else holds")
				}
				if r := recordedNow(t, store, kept.Box); r.TakenBy != before.TakenBy || r.Handed != before.Handed {
					t.Errorf("the box's record is %+v, want it as it was, %+v", r, before)
				}
			})
		})
	}
}

// A BOX THAT IS STUCK COSTS A LAUNCH ONE LIMIT, and never its turn: held as the launch takes
// it, or as an earlier launch gives it back, the launch starts in a new box and the turn is
// told; the turn's own box held, the launch ends as one its cell did not answer, for the
// turn to be launched again.
//
// Mutations, each red: end the launch where the box is its last turn's; end it by an error of
// no class where it is its own.
func TestALaunchGoesOnWithoutABoxThatIsStuck(t *testing.T) {
	t.Parallel()
	t.Run("as it takes it", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			rig, logbook, _, _, meter, m := keepingNode(t, 32<<30)
			kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
			req := nextTurn(t, rig, logbook, "t3", base)
			rig.coordinator.boxClaims.try(kept.Box, "a case")
			startsAnew(t, rig, m, req, kept, meter, executorkeep.BoxFailed)
		})
	})
	t.Run("as it is given back", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			rig, logbook, provider, _, meter, m := keepingNode(t, 32<<30)
			kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
			req, stuck := nextTurn(t, rig, logbook, "t4", base), make(chan struct{})
			defer close(stuck)
			provider.onKeep = func(context.Context) error { <-stuck; return errors.New("too late") }
			rig.runner.StartErr = errJobNotStarted
			if _, err := rig.coordinator.Launch(t.Context(), m, nextTurn(t, rig, logbook, "t3", base)); err == nil {
				t.Fatal("the launch did not fail")
			}
			rig.runner.StartErr = nil
			startsAnew(t, rig, m, req, kept, meter, executorkeep.BoxTaken)
		})
	})
	t.Run("its own", func(t *testing.T) {
		t.Parallel()
		l := newLinkedLaunch(t, Direct, linkedLogins["no link"])
		inBubble(t, func(t *testing.T) {
			at := l.ranIn(t, false)
			req, began := l.again(t, at), time.Now()
			at.rig.coordinator.frameBegins(at.turn)
			at.rig.coordinator.boxClaims.try(at.box, "a case")
			_, err := at.rig.coordinator.Launch(t.Context(), at.m, req)
			if why, _ := WhyOf(err); why != WhyProviderUnavailable || !errors.Is(err, errStillHeld) || time.Since(began) > heldBound {
				t.Errorf("the relaunch = %v (%q) after %s, want it ended for the box by its limit", err, why, time.Since(began))
			}
		})
	})
}

// A TURN WAITS ONE ALLOWANCE IN ALL, however many waits follow each other: its opening
// waited nearly all of it, so its launch, which finds the box held again, waits the rest.
//
// Mutation: give every wait an allowance of its own.
func TestATurnsWaitsForAHeldBoxAreOne(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, _, meter, m := keepingNode(t, 32<<30)
		c, began := rig.coordinator, time.Now()
		kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
		req := nextTurn(t, rig, logbook, "t3", base)
		req.Held = &HeldWait{}
		release, _ := c.boxClaims.try(kept.Box, "a case")
		c.kept.returning["t2"] = kept.Box
		time.AfterFunc(heldBound-time.Minute, func() {
			c.kept.mu.Lock()
			defer c.kept.mu.Unlock()
			delete(c.kept.returning, "t2")
			release()
		})
		if r, _, err := c.KeptBoxOf(t.Context(), "t2", "node-a", HomeReader{Held: req.Held}); err != nil || !r.waiting() {
			t.Fatalf("the opening reads %+v, %v; want the box waiting", r, err)
		}
		c.boxClaims.try(kept.Box, "a case")
		startsAnew(t, rig, m, req, kept, meter, executorkeep.BoxFailed)
		if took := time.Since(began); took > heldBound+time.Minute {
			t.Errorf("the turn waited %s, want no more than %s in all", took, heldBound)
		}
	})
}

// A BOX ITS CONVERSATION GAVE UP ON GOES THE ORDINARY WAY: let go at last, it waits for the
// turn that left it alone, never for one that went on from the new box, and the node's pass
// deletes it once its session is released.
//
// Mutation: have the next turn's opening read any waiting box of its seat.
func TestABoxGivenUpOnIsNeverTheConversationsAgain(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, meter, m := keepingNode(t, 32<<30)
		kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
		req, stuck := nextTurn(t, rig, logbook, "t4", base), make(chan struct{})
		provider.onKeep = func(context.Context) error { <-stuck; return errors.New("too late") }
		rig.runner.StartErr = errJobNotStarted
		if _, err := rig.coordinator.Launch(t.Context(), m, nextTurn(t, rig, logbook, "t3", base)); err == nil {
			t.Fatal("the launch did not fail")
		}
		rig.runner.StartErr = nil
		startsAnew(t, rig, m, req, kept, meter, executorkeep.BoxTaken)
		close(stuck)
		synctest.Wait()
		provider.onKeep = nil
		run := settled(rig, "t4")
		if !keeps(t, rig.coordinator, run) {
			t.Fatal("the new box was not kept")
		}
		finish(t, rig, "t4")
		logbook.endedTurn(t, "t4", "s-t4", "t4's")
		if r, found, err := rig.coordinator.KeptBoxOf(t.Context(), "t4", "node-a", HomeReader{}); err != nil || !found ||
			r.Box != run.SandboxID {
			t.Errorf("the next turn's opening reads %+v (%v, %v), want the new box %s", r, found, err, run.SandboxID)
		}
		logbook.mu.Lock()
		row := logbook.rows["t2"]
		row.Object = objstore.Object{}
		logbook.rows["t2"] = row
		logbook.mu.Unlock()
		rig.coordinator.WatchKept(t.Context())
		if r, ok := store.record(kept.Box); ok || !slices.Contains(provider.KilledIDs(), kept.Box) {
			t.Errorf("the box given up on is recorded as %+v, killed %v; want it gone", r, provider.KilledIDs())
		}
	})
}

// A LONG WAIT IS SAID ONCE, naming the box and what holds it.
//
// Not parallel: it captures the process-wide logger ([captureLogs]).
//
// Mutations, each red: say nothing; name no holder.
func TestALongWaitForAHeldBoxIsSaid(t *testing.T) {
	logs := captureLogs(t)
	inBubble(t, func(t *testing.T) {
		var claims boxClaims
		release, _ := claims.try("box-1", "turn t2's failed launch")
		time.AfterFunc(5*time.Minute, release)
		if _, err := claims.wait(t.Context(), "box-1", "turn t3's launch", nil); err != nil {
			t.Fatalf("wait: %v", err)
		}
	})
	said := 0
	for line := range strings.Lines(logs.String()) {
		if strings.Contains(line, "sandbox_box_still_held") && strings.Contains(line, "box-1") &&
			strings.Contains(line, "turn t2's failed launch") {
			said++
		}
	}
	if said != 1 {
		t.Errorf("the long wait was said %d times, want once, naming the box and its holder", said)
	}
}

// startsAnew launches req, whose last box kept is stuck, and wants its job in a new box within
// one limit, counted as why.
func startsAnew(t *testing.T, rig *coordRig, m *Manager, req LaunchRequest, kept KeptBox, meter *keptMeterSpy,
	why executorkeep.BoxLoss) {

	t.Helper()
	began := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 2*heldBound)
	defer cancel()
	if _, err := rig.coordinator.Launch(ctx, m, req); err != nil {
		t.Fatalf("Launch: %v", err)
	}
	took := time.Since(began) //fixedwait:measure the case's bubble clock, which moves only as the launch waits
	if got := rig.get(req.Turn.TurnID).SandboxID; got == kept.Box || took > heldBound {
		t.Errorf("the turn runs in %s after %s, want a new box within %s", got, took, heldBound)
	}
	if got := meter.said(); !slices.Contains(got, "fresh/"+string(why)) {
		t.Errorf("the launches are counted %q, want one fresh/%s", got, why)
	}
}
