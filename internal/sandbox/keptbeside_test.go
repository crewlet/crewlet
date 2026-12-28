package sandbox

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// stepFails has the setup step of [besideRig]'s launches answer code in box.
func stepFails(box *FakeSandbox, code int) {
	box.ExecFunc = func(_ context.Context, cmd string, _ ExecOptions) (ExecResult, error) {
		if cmd == "fetch-tools" {
			return ExecResult{ExitCode: code}, nil
		}
		return ExecResult{}, nil
	}
}

// besideRig is a node with a box kept for t2's conversation, whose setup step fails there,
// and a launch of the turn after t2 with that step, which may still wait held.
//
//fixedwait:bubble
func besideRig(t *testing.T) (rig *coordRig, provider *keepingProvider, store *keptStore, kept KeptBox,
	launch func(turn string, held *HeldWait, as ...func(*LaunchRequest)) error) {

	t.Helper()
	rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
	kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
	stepFails(provider.Box(kept.Box), 1)
	return rig, provider, store, kept, func(turn string, held *HeldWait, as ...func(*LaunchRequest)) error {
		req := nextTurn(t, rig, logbook, turn, base)
		req.Held = held
		req.Given = gives(Given{Secrets: []string{thisLaunchs},
			Setup: []SetupStep{{Name: "tools", Commands: []string{"fetch-tools"}}}})
		for _, change := range as {
			change(&req)
		}
		_, err := rig.coordinator.Launch(t.Context(), m, req)
		return err
	}
}

// THE COUNT ALONE NEVER DELETES A BOX. The third launch whose setup step fails in it goes on
// in a new box beside it: the kept one goes only once a job runs in that. Where the new one
// fails as well, the fault is not the kept one's, which is tried again next; a launch cut
// short, or out of its turn's time to wait, says nothing of either.
//
// Mutations: delete the kept box as the third launch fails; end that launch; leave the count
// where the new box failed; take it back where the launch was cut or its time ran out; give
// the new box time of its own; leave the step, the kept work or the try out of a launch's error.
func TestTheThirdFailedLaunchMakesANewBoxBesideTheKeptOne(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		made func(rig *coordRig, box *FakeSandbox)
		runs bool // the third launch starts its job
		cut  int
	}{
		"the new box works": {runs: true},
		"the new box fails as well": {cut: maxKeptCuts - 1, made: func(_ *coordRig, box *FakeSandbox) {
			stepFails(box, 1)
		}},
		"the far side is down": {cut: maxKeptCuts - 1, made: func(_ *coordRig, box *FakeSandbox) {
			stepFails(box, exitTempFail)
		}},
		"its harness would not start": {cut: maxKeptCuts - 1, made: func(rig *coordRig, _ *FakeSandbox) {
			rig.runner.StartErr = errJobNotStarted
		}},
		"the turn's time to wait ran out": {cut: maxKeptCuts, made: func(_ *coordRig, box *FakeSandbox) {
			box.ExecFunc = func(ctx context.Context, cmd string, _ ExecOptions) (ExecResult, error) {
				if cmd != "fetch-tools" {
					return ExecResult{}, nil
				}
				<-ctx.Done()
				return ExecResult{}, ctx.Err()
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, provider, store, kept, launch := besideRig(t)
				for i, turn := range []string{"t3", "t4"} {
					err := launch(turn, nil)
					if err == nil {
						t.Fatalf("%s's launch did not fail", turn)
					}
					for _, said := range []string{`setup step "tools"`, "is kept in the conversation's box",
						fmt.Sprintf("failure %d of 3", i+1)} {
						if !strings.Contains(err.Error(), said) {
							t.Errorf("%s's launch failed with %q, which does not say %q", turn, err, said)
						}
					}
					if r := returned(t, provider, store, kept); r.Cut != i+1 {
						t.Fatalf("after %s the box counts %d failed launches, want %d", turn, r.Cut, i+1)
					}
				}
				var waited bool // the kept box, as the new one is made
				provider.Made = func(box *FakeSandbox) {
					r, ok := store.record(kept.Box)
					waited = ok && r.waiting() && r.Cut == maxKeptCuts
					if tc.made != nil {
						tc.made(rig, box)
					}
				}
				began := time.Now()
				held := &HeldWait{}
				held.Waited(began.Add(time.Minute - heldBound)) // A MINUTE LEFT
				err := launch("t5", held)
				if took := time.Since(began); took > time.Minute+takenStepRest {
					t.Errorf("the launch took %s, want it over in the minute its turn may wait yet", took)
				}
				if (err == nil) != tc.runs || !waited {
					t.Fatalf("the third launch = %v, the kept box waiting beside the new one: %v; want a job: %v", err,
						waited, tc.runs)
				}
				synctest.Wait()
				if tc.runs {
					r, _ := store.record(kept.Box)
					if r.Gone != executorkeep.BoxUnstartable || !slices.Contains(provider.KilledIDs(), kept.Box) {
						t.Errorf("a job runs beside the kept box, recorded as %+v; want it gone as unstartable", r)
					}
					return
				}
				if !strings.Contains(err.Error(), "is kept in the conversation's box") {
					t.Errorf("the third launch failed with %q, which does not say the work is kept", err)
				}
				if both := strings.Contains(err.Error(), "a new box failed as well"); both != (tc.cut < maxKeptCuts) {
					t.Errorf("the third launch failed with %q; want it to say the new box failed as well: %v", err, !both)
				}
				if r := returned(t, provider, store, kept); r.Cut != tc.cut {
					t.Errorf("the kept box counts %d failed launches, want %d", r.Cut, tc.cut)
				}
			})
		})
	}
}

// AN ENGINE THAT DIES BETWEEN THE NEW BOX'S JOB AND THE KEPT ONE'S DELETE leaves that one
// waiting, and no later turn goes on in it: tried as often as it is, it is passed over.
//
// Mutation: take a box tried three times.
func TestABoxLeftBesideANewOneIsTakenByNoTurn(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, provider, store, kept, launch := besideRig(t)
		rig.withCap(2)
		_, _ = launch("t3", nil), launch("t4", nil)
		synctest.Wait()
		var release func()
		provider.Made = func(*FakeSandbox) { release, _ = rig.coordinator.boxClaims.try(kept.Box, "a stand-in") }
		if err := launch("t5", nil); err != nil {
			t.Fatalf("the third launch: %v", err)
		}
		if release == nil {
			t.Fatal("the kept box was held as the new one was made, so nothing stood in for the dead engine")
		}
		release()
		if r := returned(t, provider, store, kept); r.Cut != maxKeptCuts {
			t.Fatalf("the kept box counts %d failed launches, want %d", r.Cut, maxKeptCuts)
		}
		provider.Made = nil
		// ANOTHER CONVERSATION'S TURN that goes on from t2, the first's still at work.
		if err := launch("t6", nil, func(req *LaunchRequest) { req.Turn.ConversationKey = "C2" }); err != nil {
			t.Fatalf("the launch after: %v", err)
		}
		if got := rig.get("t6").SandboxID; got == kept.Box || got == rig.get("t5").SandboxID {
			t.Errorf("a later turn went on in %s, want a new box", got)
		}
	})
}

// A THIRD LAUNCH ITS ENGINE DIED IN IS NOT TRIED A FOURTH TIME by its own turn, launched
// again: the box, still that launch's, is given back first, cleared of what it was handed,
// and only then is a new one made beside it, which says whose fault it was as ever.
//
// Mutations: take the box again; go on beside it while it is the dead launch's still.
func TestATurnWhoseThirdLaunchDiedGoesOnBesideItsBox(t *testing.T) {
	t.Parallel()
	for name, code := range map[string]int{"the new box works": 0, "the new box fails as well": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, provider, store, kept, launch := besideRig(t)
				kept.Cut = maxKeptCuts - 1
				if err := store.Keep(t.Context(), kept); err != nil {
					t.Fatal(err)
				}
				takenBefore(t, rig, store, kept, "t3", deadLaunchs)
				var beside KeptBox // the kept box, as the new one is made
				provider.Made = func(box *FakeSandbox) {
					beside, _ = store.record(kept.Box)
					stepFails(box, code)
				}
				if err := launch("t3", nil); (err == nil) != (code == 0) {
					t.Fatalf("the turn's next launch = %v, its new box's step answering %d", err, code)
				}
				if !beside.waiting() || beside.Handed != "" || beside.Cut != maxKeptCuts {
					t.Errorf("the box is %+v as the new one is made; want it cleared, waiting, %d counted", beside,
						maxKeptCuts)
				}
				if got, _ := provider.keptOf(kept.Box); !slices.Contains(got, deadLaunchs) {
					t.Errorf("the box was scrubbed of %q, want what the dead launch handed it", got)
				}
				synctest.Wait()
				if code == 0 {
					if r, _ := store.record(kept.Box); r.Gone != executorkeep.BoxUnstartable {
						t.Errorf("a job runs beside the kept box, recorded as %+v; want it gone as unstartable", r)
					}
					return
				}
				if r := returned(t, provider, store, kept); r.Cut != maxKeptCuts-1 {
					t.Errorf("the kept box counts %d failed launches, want one try back", r.Cut)
				}
			})
		})
	}
}

// ANOTHER CONVERSATION'S RECORD THAT DOES NOT READ COSTS THIS ONE NOTHING: its next turn goes
// on in its box, and gives it back first where a launch died in it.
//
// Mutations: end the launch for any record that does not read; judge the dead launch, or give
// its box back, only from a list that is whole.
func TestAnotherConversationsUnreadRecordEndsNoLaunch(t *testing.T) {
	t.Parallel()
	for name, died := range map[string]bool{"its box waits": false, "a launch died in its box": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, _, store, _, m := keepingNode(t, 32<<30)
				kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
				if died {
					takenBefore(t, rig, store, kept, "t3", deadLaunchs)
				}
				store.mu.Lock()
				store.unread = "box-of-another"
				store.mu.Unlock()
				if _, err := rig.coordinator.Launch(t.Context(), m, nextTurn(t, rig, logbook, "t4", base)); err != nil {
					t.Fatalf("Launch: %v", err)
				}
				if got := rig.get("t4").SandboxID; got != kept.Box {
					t.Errorf("the turn went on in %s, want its conversation's box %s", got, kept.Box)
				}
			})
		})
	}
}
