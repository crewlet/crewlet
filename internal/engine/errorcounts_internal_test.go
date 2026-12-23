package engine

import (
	"context"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/errorcount"
	"github.com/crewlet/crewlet/internal/logging"
)

// A NODE'S RECORD SAYS WHAT IT KEEPS FAILING AT, whoever in the process logged it, with
// the newest line's words: the log is the node's own, and nobody else can read it. A node
// that stopped counts no more, or each engine a process ever ran would go on hearing it.
//
// NOT PARALLEL: the log is the process's, so what other cases log is counted here too, and
// a record has room for only so many names.
//
// Mutations: leave the errors out of the record; drop whether one keeps coming back;
// never end the watch.
func TestANodesRecordSaysWhatItKeepsFailingAt(t *testing.T) {
	const event = "a_case_that_keeps_failing"
	log := logging.Get("engine.case")
	e := mixedNode(t)
	named := func(errs []coord.NodeError) *coord.NodeError {
		if i := slices.IndexFunc(errs, func(n coord.NodeError) bool { return n.Name == event }); i >= 0 {
			return &errs[i]
		}
		return nil
	}
	if at := named(e.errorRows()); at != nil {
		t.Fatalf("a node that has not met the error counts %+v", at)
	}
	for range errorcount.Often - 1 {
		log.Error(event, "error", "refused")
	}
	if at := named(e.errorRows()); at == nil || at.Recurring {
		t.Errorf("%d lines count as %+v, want them counted and not yet coming back", errorcount.Often-1, at)
	}
	log.Error(event, "error", "no space left")
	at := named(recordedRows(t, e.statusRecordRows(t.Context())).Errors)
	if at == nil || at.Component != "engine.case" || at.Lines != errorcount.Often || !at.Recurring ||
		at.Said != "no space left" || at.Since.IsZero() || at.Last.IsZero() {
		t.Errorf("the node's record says %+v, want %d lines of it, coming back, with the newest line's words", at,
			errorcount.Often)
	}
	e.Stop(context.Background())
	log.Error(event, "error", "after the end")
	if at := named(e.errorRows()); at == nil || at.Lines != errorcount.Often {
		t.Errorf("a node that stopped counts %+v, want the %d lines of its own time", at, errorcount.Often)
	}
}
