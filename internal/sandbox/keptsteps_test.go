package sandbox

import (
	"context"
	"errors"
	"slices"
	"testing"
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
