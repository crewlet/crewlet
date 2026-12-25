package sandbox

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// A SETUP STEP THAT FAILS IN A TAKEN BOX RUNS THERE ONCE MORE, the steps before it not
// again: a failure that passes costs the conversation nothing. Not where the recipe says
// that its own tries ran out (75), where the step used its whole time limit (124), or where
// no box answered.
//
// Mutations: no second try; the steps before it too; a second try of any exit; no rest.
func TestAStepThatFailsInATakenBoxRunsOnceMore(t *testing.T) {
	t.Parallel()
	const first, second, last = "first", "second", "last"
	for name, tc := range map[string]struct {
		answers []ExecResult // the second step's, in turn; the last one stands
		err     error        // the second step's, for no answer
		ran     []string
		fails   bool
		rests   time.Duration
	}{
		"it passes the second time": {answers: []ExecResult{{ExitCode: 1}, {}},
			ran: []string{first, second, second, last}, rests: takenStepRest},
		"it fails again": {answers: []ExecResult{{ExitCode: 1}},
			ran: []string{first, second, second}, fails: true, rests: takenStepRest},
		"its own tries ran out": {answers: []ExecResult{{ExitCode: exitTempFail}},
			ran: []string{first, second}, fails: true},
		"it used its time limit": {answers: []ExecResult{{ExitCode: exitTimedOut}},
			ran: []string{first, second}, fails: true},
		"its box is gone": {err: ErrBoxGone, ran: []string{first, second}, fails: true},
		"no box answered": {err: Because(WhyProviderUnavailable, errors.New("no answer")),
			ran: []string{first, second}, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				var ran []string
				box := &FakeSandbox{ExecFunc: func(_ context.Context, cmd string, _ ExecOptions) (ExecResult, error) {
					ran = append(ran, cmd)
					if cmd != second {
						return ExecResult{}, nil
					}
					if tc.err != nil {
						return ExecResult{}, tc.err
					}
					answer := tc.answers[0]
					tc.answers = tc.answers[min(1, len(tc.answers)-1):]
					return answer, nil
				}}
				var steps []SetupStep
				for _, cmd := range []string{first, second, last} {
					steps = append(steps, SetupStep{Name: cmd, Commands: []string{cmd}})
				}
				began := time.Now()
				err := setUpTaken(t.Context(), box, steps, nil)
				if failed := err != nil; failed != tc.fails {
					t.Fatalf("setUpTaken = %v, want a failure: %v", err, tc.fails)
				}
				if !slices.Equal(ran, tc.ran) {
					t.Errorf("the box ran %v, want %v", ran, tc.ran)
				}
				if took := time.Since(began); took != tc.rests {
					t.Errorf("the steps took %s, want the rest alone, %s", took, tc.rests)
				}
			})
		})
	}
}

// A FAILURE THAT MAY PASS DOES NOT COST THE BOX: where a setup step fails twice or the box
// does not start, the launch ends, and the box waits for the next turn with its work, the
// launch counted; not where the recipe says that the far side is down. Where the records,
// their clock or the setup key do not read, or the take is not written, nothing is taken.
//
// Mutations: delete the box; go on in a new one; count a far side that is down, or a read; go
// on past a take that was not written.
func TestAFailureThatMayPassKeepsTheBox(t *testing.T) {
	t.Parallel()
	exits := func(code int) func(*coordRig, *keepingProvider, *keptStore, string) {
		return func(_ *coordRig, provider *keepingProvider, _ *keptStore, box string) {
			provider.Box(box).ExecFunc = func(_ context.Context, cmd string, _ ExecOptions) (ExecResult, error) {
				if cmd == "fetch-tools" {
					return ExecResult{ExitCode: code}, nil
				}
				return ExecResult{}, nil
			}
		}
	}
	for name, tc := range map[string]struct {
		fails func(*coordRig, *keepingProvider, *keptStore, string)
		cut   int
	}{
		"a step fails twice":     {fails: exits(1), cut: 1},
		"a step ran out of time": {fails: exits(exitTimedOut), cut: 1},
		"the far side is down":   {fails: exits(exitTempFail)},
		"the box does not start": {cut: 1, fails: func(_ *coordRig, p *keepingProvider, _ *keptStore, _ string) {
			p.takeErr = errors.New("its home would not mount")
		}},
		"the setup key does not read": {fails: func(_ *coordRig, p *keepingProvider, _ *keptStore, _ string) {
			p.keyErr = errors.New("the image could not be inspected")
		}},
		"the records do not read": {fails: func(_ *coordRig, _ *keepingProvider, s *keptStore, _ string) {
			s.listErr = errors.New("input/output error")
		}},
		"the take cannot be written": {fails: func(_ *coordRig, _ *keepingProvider, s *keptStore, _ string) {
			s.takeErr = errors.New("no space left on device")
		}},
		"their clock does not read": {fails: func(rig *coordRig, _ *keepingProvider, _ *keptStore, _ string) {
			rig.coordinator.pending = &refusingStore{inner: rig.pending, refuse: []string{"RunsNow"}}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
				kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
				launch := func(turn string) error {
					req := nextTurn(t, rig, logbook, turn, base)
					req.Given = gives(Given{Secrets: []string{thisLaunchs},
						Setup: []SetupStep{{Name: "tools", Commands: []string{"fetch-tools"}}}})
					if turn == "t3" {
						tc.fails(rig, provider, store, kept.Box)
					}
					_, err := rig.coordinator.Launch(t.Context(), m, req)
					return err
				}
				if err := launch("t3"); err == nil {
					t.Fatal("the launch did not fail")
				}
				synctest.Wait()
				rig.coordinator.pending = rig.pending
				provider.Box(kept.Box).ExecFunc = nil
				provider.mu.Lock()
				provider.takeErr, provider.keyErr = nil, nil
				provider.mu.Unlock()
				store.mu.Lock()
				store.listErr, store.takeErr = nil, nil
				store.mu.Unlock()
				if r := returned(t, provider, store, kept); r.Cut != tc.cut {
					t.Errorf("the box waits with %d failed launches counted, want %d", r.Cut, tc.cut)
				}
				if err := launch("t4"); err != nil {
					t.Fatalf("the next turn's launch: %v", err)
				}
				if got := rig.get("t4").SandboxID; got != kept.Box {
					t.Errorf("the next turn went on in %s, want its conversation's box %s", got, kept.Box)
				}
			})
		})
	}
}
