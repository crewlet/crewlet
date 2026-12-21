package builtin_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/tools"
)

// A SEAT'S WRITES REPORT INTO ITS TURN'S SET, through every writer the surface
// derives — which is what lets the completion charge a turn by the one item it
// wrote. And a writer built outside a turn reports into nothing: a nil set in
// the interface would be a log that swallowed every report.
func TestASeatsWritesReportIntoItsTurn(t *testing.T) {
	t.Parallel()
	trk := newFakeTracker()
	reg := workRegistry(t, builtin.WorkDeps{Reader: trk, Writer: trk.as})
	turn := workTurn(t)
	turn.Written = &turnctx.Written{}
	entry, ok := reg.Lookup(builtin.CreateWorkItemTool)
	if !ok {
		t.Fatal("create_work_item is not registered")
	}
	if _, err := entry.Tool.(tools.SeatCallable).CallForTurn(t.Context(), turn,
		map[string]any{"title": "fix the flaky test", "project": "ENG"}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if len(trk.actors) == 0 {
		t.Fatal("no writer was derived, so this case asserts nothing")
	}
	provenance := trk.actors[0].Provenance()
	if provenance.Written != turn.Written {
		t.Fatalf("the writer reports into %v, want the turn's own set", provenance.Written)
	}
	if provenance.TurnID != "run-1" {
		t.Errorf("the writer's provenance names turn %q, want the calling run", provenance.TurnID)
	}

	if (builtin.Actor{Handle: "ops"}).Provenance().Written != nil {
		t.Error("an actor with no set produced a non-nil log")
	}
}
