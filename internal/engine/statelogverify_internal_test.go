package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
)

// answeredVerification is a runner whose checkpoint verification answers
// established and err.
type answeredVerification struct{ established, err error }

func (a answeredVerification) VerifyCheckpoint(context.Context) (established, err error) {
	return a.established, a.err
}

// A DIVERGENCE WHOSE RECORD FAILED IS STILL NAMED. One verification can
// establish a divergence and fail to record it in the node's database. The
// verdict is held all the same and no later verification establishes it
// again, so a check that names it only on a clean answer never names it:
// boot's did. The failure is its own line, and a clean answer names nothing.
//
// NOT PARALLEL: it swaps the process-wide logger.
//
// Mutation: name the divergence only when the verification answered no
// error, or drop the warning, and a case goes red.
func TestADivergenceWhoseRecordFailedIsStillNamed(t *testing.T) {
	logs := captureLogs(t)
	s := &stateLog{nodeID: "node-a"}
	diverged := fmt.Errorf("%w: this node's checkpoint is at sequence 3", statelog.ErrLogDiverged)
	unrecorded := errors.New("statelog: record that the log diverged: the node's database refused the write")

	s.verifyCheckpoint(t.Context(), "tracker", answeredVerification{established: diverged, err: unrecorded})
	lines := map[string]map[string]any{}
	for _, record := range logs.records(t) {
		if msg, _ := record["msg"].(string); msg != "" {
			lines[msg] = record
		}
	}
	if line := lines["statelog_log_diverged"]; line == nil || line["error"] != diverged.Error() ||
		line["domain"] != "tracker" {
		t.Errorf("a divergence whose record failed logged %v, want statelog_log_diverged "+
			"naming %q on tracker", line, diverged)
	}
	if line := lines["statelog_checkpoint_unverified"]; line == nil || line["error"] != unrecorded.Error() {
		t.Errorf("the failed record logged %v, want statelog_checkpoint_unverified naming %q",
			line, unrecorded)
	}

	before := len(logs.records(t))
	s.verifyCheckpoint(t.Context(), "tracker", answeredVerification{})
	for _, record := range logs.records(t)[before:] {
		if msg := record["msg"]; msg == "statelog_log_diverged" || msg == "statelog_checkpoint_unverified" {
			t.Errorf("a verification that found and failed nothing logged %v", record)
		}
	}
}
