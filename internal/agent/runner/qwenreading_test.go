package runner_test

import (
	"strconv"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// A QWEN CODE COUNT THAT MAY MASK ASKS NO READING: a cut-off Qwen Code capture
// whose count is marked masked (its tool answers may reach the size past which
// its first request clears the oldest) has no bound, so its first request
// compacts whatever the brief and no reading is asked; the same capture under
// a bounded count is asked once, each call keyed by its place.
//
// Mutation: ask a reading of a count with no bound, or key Qwen Code's calls by
// anything but their place, and a case goes red.
func TestAQwenCountThatMayMaskAsksNoReading(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		count *sandbox.ResumedCount
		asks  int
	}{
		"a count that may mask": {&sandbox.ResumedCount{Mark: sandbox.CountMasked}, 0},
		"a bounded count":       {far, 1},
	} {
		basis := openCodeKept
		basis.Harness, basis.Release, basis.Count, basis.CountAnchor = executor.QwenCodeName, "0.28.4",
			tc.count, ""
		reads := &reading{byContent: true}
		lostRelaunchWith(t, buildOpts{reads: reads}, basis, nil, runner.Resume{BasisRestart: new(""),
			Bridged: []runner.BridgedCall{
				withArgsText(numbered("slack_post", map[string]any{"channel": "C1", "text": "at the point"}, 1, 1)),
				withArgsText(numbered("slack_post", map[string]any{"channel": "C1", "text": "after it"}, 2, 2)),
			}})
		asks := reads.asked()
		if len(asks) != tc.asks {
			t.Fatalf("%s: a Qwen Code relaunch was read %d times; want %d", name, len(asks), tc.asks)
		}
		for _, ask := range asks {
			for _, c := range ask.Calls {
				if c.Asked && c.ID != strconv.Itoa(c.Appended) || c.Seq == 0 || !c.Args.Whole {
					t.Errorf("%s: a Qwen Code call is asked as %+v; want it keyed by its place, with its "+
						"admission place and its arguments' key", name, c)
				}
			}
		}
	}
}
