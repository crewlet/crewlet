package statelog

import (
	"testing"
	"time"
)

// EVERY FINDING ABOUT THE ROWS REACHES WHO READS WHAT A PROCESS KNOWS, each by itself: a snapshot taken over one that is
// left out would be of rows no log goes on from.
//
// Mutations: leave out any of them.
func TestWhatAProcessKnowsHasEveryFinding(t *testing.T) {
	t.Parallel()
	found := func(h Health) map[string]bool {
		return map[string]bool{"recreated": h.StreamRecreated, "passed": h.GenerationPassed, "diverged": h.LogDiverged,
			"read before": h.ReadBefore, "ahead": h.AheadOfLog()}
	}
	at := Position{Seq: 7}
	for want, r := range map[string]*Runner{
		"nothing":     {cursor: at},
		"recreated":   {cursor: at, foreign: &foreignStream{live: time.Unix(1, 0)}},
		"passed":      {cursor: at, passed: &passedGeneration{}},
		"diverged":    {cursor: at, diverged: &divergedLog{}},
		"read before": {cursor: at, lostRead: &LostRead{}},
		"ahead":       {cursor: at, ahead: &aheadOfLog{at: at, last: 3}},
	} {
		for finding, has := range found(r.KnownHealth()) {
			if has != (finding == want) {
				t.Errorf("rows that are found to be %s: %s is known as %v", want, finding, has)
			}
		}
	}
}
