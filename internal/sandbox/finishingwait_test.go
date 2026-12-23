package sandbox

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// looksOn is a store that runs look once, as a relaunch's frame first reads the
// clock it judges its job's passes by.
type looksOn struct {
	PendingStore
	look func()
}

func (s *looksOn) RunsNow(ctx context.Context) (coord.StoreNow[coord.InRuns], error) {
	if look := s.look; look != nil {
		s.look = nil
		look()
	}
	return s.PendingStore.RunsNow(ctx)
}

// A MESSAGE SHORTENS THE PASSES A RELAUNCH WAITS ON TOO (ADR-2865). As the frame
// starts to wait, the mail set aside on the run is handed back to be judged
// against it, the run is named as one whose passes keep its conversation busy, and
// a message hastens them as it does a finishing run's; the relaunch goes on once
// that time has passed, long before the passes' own bound.
//
// Mutation: hand no mail back as the wait begins, name only finishing runs, or
// refuse to hasten a resumed run's passes, and it goes red.
func TestAMessageShortensThePassesARelaunchWaitsOn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newCoordRig(t)
	holds := rig.withHold()
	c := rig.coordinator
	made, err := c.Launch(ctx, rig.manager, launchReq("t1"))
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	rig.suspend("t1")
	if _, won, err := rig.pending.MarkFinishing(ctx, "t1", made.LaunchID, []HarnessPass{PassMemory},
		time.Hour); err != nil || !won {
		t.Fatalf("MarkFinishing = %v, %v", won, err)
	}
	if _, won, err := rig.pending.ClaimForResume(ctx, "t1", CompletionTail(made.LaunchID), rigLease); err != nil || !won {
		t.Fatalf("ClaimForResume = %v, %v", won, err)
	}
	c.syncSeat(ctx, "swe")
	holds.readmitted()
	rig.runner.Finish(Result{Success: true, Text: "fixed it", InputTokens: 40, OutputTokens: 2})
	run := rig.get("t1")
	finds := func() bool {
		_, found := c.FinishingOn("swe", run.ConversationKey, []PendingRun{rig.get("t1")})
		return found
	}
	if finds() {
		t.Fatal("a run whose turn works on was named as waiting on its passes")
	}
	spy := &passesSpy{PendingStore: rig.pending}
	c.pending = &looksOn{PendingStore: spy, look: func() {
		if got := holds.readmitted(); !slices.Contains(got, "swe/"+RunKey("t1")) {
			t.Errorf("as the relaunch started to wait %v was handed back, want the run's own mail", got)
		}
		if !finds() {
			t.Error("the run was not named as waiting on its passes")
		}
		if won, err := rig.pending.HastenPasses(ctx, "t1", made.LaunchID, HasteForMail, PassesMailWait); err != nil || !won {
			t.Errorf("HastenPasses = %v, %v, want the message to shorten them", won, err)
		}
		rig.now = rig.now.Add(PassesMailWait + time.Second)
	}}

	// A LIVENESS BOUND: a frame that waits the passes' own bound out fails here.
	bounded, stop := context.WithTimeout(ctx, 30*time.Second)
	defer stop()
	c.frameBegins("t1")
	again, err := c.Launch(bounded, rig.manager, launchReq("t1"))
	c.frameEnds("t1")
	if err != nil || again.LaunchID == made.LaunchID {
		t.Fatalf("the relaunch = %+v, %v; want a new job once the passes were cut for the message", again, err)
	}
	if got := spy.collectedAs(); len(got) != 1 || got[0] != PassCut {
		t.Fatalf("the passes were collected as %v, want cut once", got)
	}
	if finds() {
		t.Fatal("the relaunched run is still named as waiting on its last job's passes")
	}
}

// PASSES STOPPED OR CUT WHILE THEIR JOB RUNS HAVE IT ASKED TO END, ONCE, by the
// node that launched it (ADR-2865): the run's turn has resumed and its collection
// may be long, and its harness would go on spending until then. A job that ended
// its passes by itself is asked nothing.
//
// Mutation: ask nothing of a job whose passes were stopped, ask at every poll, or
// ask one whose passes are done, and a case goes red.
func TestAJobWhosePassesWereEndedIsAskedToEndOnce(t *testing.T) {
	t.Parallel()
	for over, want := range map[PassOutcome]int{PassStopped: 1, PassCut: 1, PassDone: 0, PassLost: 0} {
		t.Run(string(over), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newWaiterRig(t)
			run := rig.launch("t1")
			if _, won, err := rig.pending.MarkFinishing(ctx, "t1", run.LaunchID, []HarnessPass{PassMemory},
				time.Hour); err != nil || !won {
				t.Fatalf("MarkFinishing = %v, %v", won, err)
			}
			if _, won, err := rig.pending.ClaimForResume(ctx, "t1", CompletionTail(run.LaunchID), rigLease); err != nil ||
				!won {
				t.Fatalf("ClaimForResume = %v, %v", won, err)
			}
			state := JobRunning
			rig.polls(&state)
			rig.tick()
			if got := rig.runner.Asks(); got != 0 {
				t.Fatalf("a job whose passes run was asked to end %d times", got)
			}
			if won, err := rig.pending.EndPasses(ctx, "t1", run.LaunchID, over, "ended"); err != nil || !won {
				t.Fatalf("EndPasses = %v, %v", won, err)
			}
			rig.tick()
			rig.tick()
			if got := rig.runner.Asks(); got != want {
				t.Fatalf("passes over as %s had their job asked to end %d times, want %d", over, got, want)
			}
		})
	}
}
