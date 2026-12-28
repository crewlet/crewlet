package sandbox

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// AN OWED END IS FITTED TO WHAT THE EXECUTOR LOG HOLDS BEFORE IT RIDES THE ROW.
// Its prose (completed work, a failure's text) is unbounded model output, and
// the row's budget counts an owed end at the log's bounds, so each prose field
// is cut to the log's bound as the log would cut it, with the cut said; an
// engine word past its bound, which no cut makes fit, is left out alone.
//
// Mutation: owe the end as handed over, and a reviewer that pastes its diff
// into its completed work puts a megabyte on the row; owe it as Ending.Fit
// leaves it, and a stop's actor of a mebibyte is owed.
func TestAnOwedEndIsFittedToWhatTheExecutorLogHolds(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	owed, err := rig.coordinator.OweEnd(t.Context(), "t1", executorkeep.Ending{
		Outcome: executorkeep.OutcomeCompleted, CompletedWork: strings.Repeat("<", 240_000),
		Failure: strings.Repeat("<", 40_000)}, EndFacts{})
	if err != nil || !owed {
		t.Fatalf("OweEnd = %v, %v; want the end owed", owed, err)
	}
	row := rig.get("t1")
	var ending executorkeep.Ending
	if err := json.Unmarshal(row.OwedEnd, &ending); err != nil {
		t.Fatalf("the owed end does not read back: %v", err)
	}
	if len(ending.CompletedWork) > executorkeep.CompletedWorkMaxBytes ||
		len(ending.Failure) > executorkeep.FailureMaxBytes || !strings.HasPrefix(ending.CompletedWork, "<") {
		t.Errorf("the row owes completed work of %d bytes and a failure of %d, want each its opening within "+
			"the log's %d and %d", len(ending.CompletedWork), len(ending.Failure),
			executorkeep.CompletedWorkMaxBytes, executorkeep.FailureMaxBytes)
	}
	if _, left := ending.Held(); len(left) != 0 {
		t.Errorf("the row owes an end outside the executor log's bounds, which its budget counts it at: %v", left)
	}

	// AND A PART NO CUT MAKES FIT IS LEFT OUT ALONE: refusing the end would leave
	// the run's ending to ask again for ever, with the seat's messages behind it.
	rig.launch("t2")
	if owed, err := rig.coordinator.OweEnd(t.Context(), "t2", executorkeep.Ending{
		Outcome: executorkeep.OutcomeStopped, StoppedBy: strings.Repeat("<", 1<<20),
		StopReason: "enough"}, EndFacts{}); err != nil || !owed {
		t.Fatalf("an end whose actor is a mebibyte: OweEnd = %v, %v; want it owed without the actor", owed, err)
	}
	var stopped executorkeep.Ending
	if err := json.Unmarshal(rig.get("t2").OwedEnd, &stopped); err != nil {
		t.Fatalf("the owed end does not read back: %v", err)
	}
	if want := (executorkeep.Ending{Outcome: executorkeep.OutcomeStopped, StopReason: "enough"}); !reflect.DeepEqual(
		stopped, want) {
		t.Errorf("the row owes %+v, want %+v", stopped, want)
	}
}
