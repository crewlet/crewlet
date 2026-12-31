package integration_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/integration"
)

// A ROW WITHOUT A PHASE IS NOT A REPORT.
//
// The setup write stamps an address that a person pasted before any pass ran,
// which leaves a row carrying that one fact. Read as a report it renders an empty
// phase as the integration's status, which is a dashboard card with no state
// on it at all.
func TestAnAddressOnlyRowHasNotBeenObserved(t *testing.T) {
	stamped := integration.State{
		Kind:     "lounge",
		Endpoint: "https://example.com",
	}
	if stamped.Observed() {
		t.Error("a row carrying only an address reported itself as observed")
	}
	reported := stamped
	reported.Report = integration.Report{Phase: integration.PhaseReady}
	if !reported.Observed() {
		t.Error("a row carrying a phase reported itself as unobserved")
	}
	// A DISCONNECT IS AN OBSERVATION TOO: the phase is derived rather than
	// stored for the first pass, and a card must not go blank between the
	// press and that pass.
	going := stamped
	going.Disconnecting = true
	if !going.Observed() {
		t.Error("a surface being torn down reported itself as unobserved")
	}
}
