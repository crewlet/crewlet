package sandbox

import (
	"testing"
	"time"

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
	span := time.Duration(kubeTookBudget/kubeTookRetry-1) * kubeTookRetry
	if span < jsprovision.Election || span > kubeTookBudget {
		t.Errorf("the writes span %v of %v, want at least an election's %v", span, kubeTookBudget, jsprovision.Election)
	}
	if kubeTookBudget >= discardGrace/2 {
		t.Errorf("the writes may take %v of a teardown's %v, want less than half", kubeTookBudget, discardGrace)
	}
}
