package sandbox

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// A TEARDOWN OUTLASTS ONE ELECTION OF THE STORE'S LEADER, AND LEAVES THE POD'S
// DELETE THE LONGER PART OF ITS TIME: its writes of a taken home span the
// election, and the whole of them is under half of what a teardown is given.
//
// Mutation: try it as a take does, or bound it by one API call's budget, and
// this goes red.
func TestATeardownOutlastsAnElectionAndKeepsTimeForItsDelete(t *testing.T) {
	t.Parallel()
	span := (kubeTookBudget/kubeTookRetry - 1) * kubeTookRetry
	if span < jsprovision.Election || span > kubeTookBudget {
		t.Errorf("the writes span %v of %v, want at least an election's %v", span, kubeTookBudget, jsprovision.Election)
	}
	if kubeTookBudget >= discardGrace/2 {
		t.Errorf("the writes may take %v of a teardown's %v, want less than half", kubeTookBudget, discardGrace)
	}
}

// awayUses is a fleet's store with no leader: it refuses each read of a kept
// home at once, or answers none until its context ends.
type awayUses struct {
	KubeUses
	silent bool
}

func (u awayUses) KeptHome(ctx context.Context, _ string) (coord.KeptHome, bool, error) {
	if u.silent {
		<-ctx.Done()
		return coord.KeptHome{}, false, ctx.Err()
	}
	return coord.KeptHome{}, false, errors.New("no leader")
}

// A STORE THAT IS AWAY NEVER COSTS A TEARDOWN ITS DELETE: the note of a taken
// home gives back at least half of what the teardown had left, whether the
// store refuses it at once or answers nothing, and with no deadline it goes on
// past an election and no longer than its budget.
//
// Mutation: drop the halving, sleep between tries past the budget, or bound the
// note by one API call's budget, and a case goes red.
func TestANoteOfATakenHomeLeavesTheDeleteHalfTheTeardown(t *testing.T) {
	t.Parallel()
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{kubeAnnotateTook: "t1"}}}
	for name, silent := range map[string]bool{"refusing at once": false, "answering nothing": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				k := &KubeBoxes{uses: awayUses{silent: silent}, homeWaits: kubeHomeWaitsOf}
				for _, given := range []time.Duration{time.Second, 3 * time.Second, discardGrace} {
					ctx, cancel := context.WithTimeout(t.Context(), given)
					k.noteTook(ctx, pod, executorkeep.BoxTaken)
					deadline, _ := ctx.Deadline()
					if left := time.Until(deadline); left < given/2 {
						t.Errorf("of a teardown's %v the note left %v, want at least half", given, left)
					}
					cancel()
				}
				start := time.Now()
				k.noteTook(t.Context(), pod, executorkeep.BoxTaken)
				if took := time.Since(start); took < jsprovision.Election || took > kubeTookBudget {
					t.Errorf("with no deadline the note took %v, want %v to %v", took, jsprovision.Election, kubeTookBudget)
				}
			})
		})
	}
}

// A CLAIM IS SWEPT ONLY PAST EVERY WAIT A LIVE NODE LEAVES IT IN with no owner and
// no waiting record: a keep's, from its disown to its record, is within the age
// that a launch's waits add up to ([kubeClaimOrphanAge]).
//
// Mutation: leave both takes' waits out of the age's sum, and this goes red.
func TestAKeepIsOverBeforeItsClaimIsSwept(t *testing.T) {
	t.Parallel()
	const calls = 13 // its pod's read and delete, and the record's read and five reads and writes
	if keep := calls*kubeCallBudget + kubeCountBudget + kubeTookBudget; keep >= kubeClaimOrphanAge {
		t.Errorf("a keep may leave its claim with no owner for %s, and the sweep deletes one after %s", keep, kubeClaimOrphanAge)
	}
}
