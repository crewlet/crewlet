package sandbox

import (
	"context"
	"reflect"
	"slices"
	"sync"
	"testing"
)

// revertingRunner is a [FakeRunner] that brings a kept box back to its last
// setup ([SetupReverter]), noting how many of the box's commands had run when
// it did.
type revertingRunner struct {
	*FakeRunner
	answer error
	lost   []string

	mu sync.Mutex
	at []int
}

func (r *revertingRunner) RevertSetup(_ context.Context, box Sandbox, _ string) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.at = append(r.at, len(box.(*FakeSandbox).Execs()))
	return r.lost, r.answer
}

// A KEPT BOX IS BROUGHT BACK TO ITS LAST SETUP BEFORE ITS STEPS RUN AGAIN, so
// the steps run over what a new box's would and the job lists what they left
// afresh (Made), naming the scopes the revert lost; a box whose last setup
// listing is unknown is not taken: the turn starts in a new box, counted
// `setup_unknown`, and the kept one is reclaimed with no step run in it.
//
// Mutations, each red: run the steps before the revert; take a box whose last
// listing is unknown.
func TestAKeptBoxIsBroughtBackToItsLastSetupBeforeItsStepsRunAgain(t *testing.T) {
	t.Parallel()
	const step = "echo every-box-step"
	for name, c := range map[string]struct {
		answer error
		kept   bool
		count  string
	}{
		"reverted": {kept: true, count: "in_place/"},
		"unknown":  {answer: ErrSetupUnknown, count: "fresh/setup_unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, _, meter, _ := keepingNode(t, 32<<30)
				reverter := &revertingRunner{FakeRunner: rig.runner, answer: c.answer, lost: []string{"skills"}}
				m, err := NewManager(ManagerOptions{Providers: map[Placement]Provider{Direct: provider},
					Runners: map[string]Runner{"claude-code": reverter}, KeptBoxesMaxBytes: 32 << 30})
				if err != nil {
					t.Fatalf("NewManager: %v", err)
				}
				rig.coordinator.SetManager(m)
				launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
				run0 := rig.get("t2")
				if stamped, err := rig.pending.StampCapture(t.Context(), "t2",
					SessionCapture{LaunchSeq: run0.LaunchSeq, CaptureSeq: 1, Launch: run0.LaunchID,
						State: CaptureLanded, Final: true}); err != nil || !stamped {
					t.Fatalf("StampCapture = %v, %v", stamped, err)
				}
				run := rig.get("t2")
				box := run.SandboxID
				if !rig.coordinator.settleNoted(t.Context(), run, nil) || !rig.gone("t2") {
					t.Fatal("the turn's settled ending did not finish")
				}
				kept := provider.Box(box)
				before := len(kept.Execs())

				req := continuingBase("t3", frozenReadOf(logbook, logbook.endedTurn(t, "t2", "s-t2", "t2's")))
				req.Session = runnerWrote(t, rig, req.Base, nil)
				req.Setup = []SetupStep{{Name: "every-box", Commands: []string{step}}}
				if _, err := rig.coordinator.Launch(t.Context(), m, req); err != nil {
					t.Fatalf("launching t3: %v", err)
				}
				ran := slices.IndexFunc(kept.Execs()[before:], func(e FakeExec) bool { return e.Command == step })
				reverter.mu.Lock()
				at := slices.Clone(reverter.at)
				reverter.mu.Unlock()
				switch {
				case len(at) != 1:
					t.Fatalf("the take reverted the kept box %d times, want once", len(at))
				case c.kept && (ran < 0 || before+ran < at[0]):
					t.Errorf("the step ran at command %d of the kept box, the revert at %d: want the revert first",
						before+ran, at[0])
				case !c.kept && ran >= 0:
					t.Error("a step ran in a kept box whose last setup listing is unknown")
				}
				if got := rig.get("t3").SandboxID; (got == box) != c.kept {
					t.Errorf("t3 ran in %s, the kept box being %s: want it taken %v", got, box, c.kept)
				}
				started := rig.runner.Started()
				want := MemorySetup{Made: true}
				if c.kept {
					want.Lost = []string{"skills"}
				}
				if got := started[len(started)-1].MemorySetup; !reflect.DeepEqual(got, want) {
					t.Errorf("t3's runner was told its listing comes from %+v, want %+v", got, want)
				}
				if said := meter.said(); said[len(said)-1] != c.count {
					t.Errorf("t3's box was counted %v, want %s last", said, c.count)
				}
				if !c.kept && !slices.Contains(provider.KilledIDs(), box) {
					t.Error("the kept box whose last listing is unknown was not reclaimed")
				}
			})
		})
	}
}
