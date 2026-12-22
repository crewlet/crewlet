package executordomain_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// A TAKE'S OPERATION IS EVERYTHING THAT NAMES IT AND NOTHING ELSE: the same
// seat, harness, turn, launch, state and instant are one operation, and any one
// of them another's is another.
//
// Mutation: leave any of them out of the id, or mint it at the moment asked.
func TestATakesOperationIsWhatNamesIt(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
	of := executordomain.HarnessApplyOpID
	seen := map[string]string{}
	for name, id := range map[string]string{
		"the take":        of(at, "swe", "codex", "t1", "l1", executorkeep.TakeFinal),
		"another instant": of(at.Add(time.Second), "swe", "codex", "t1", "l1", executorkeep.TakeFinal),
		"another seat":    of(at, "qa", "codex", "t1", "l1", executorkeep.TakeFinal),
		"another harness": of(at, "swe", "hermes", "t1", "l1", executorkeep.TakeFinal),
		"another turn":    of(at, "swe", "codex", "t2", "l1", executorkeep.TakeFinal),
		"another launch":  of(at, "swe", "codex", "t1", "l2", executorkeep.TakeFinal),
		"another state":   of(at, "swe", "codex", "t1", "l1", executorkeep.TakeUntaken),
	} {
		if other, held := seen[id]; held {
			t.Errorf("%s and %s are one operation, %s", name, other, id)
		}
		seen[id] = name
	}
	if again := of(at, "swe", "codex", "t1", "l1", executorkeep.TakeFinal); seen[again] != "the take" {
		t.Errorf("the same take answers %s, want one id every time", again)
	}
}
