package builtin_test

import (
	"context"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// A NOTE CARRIES WHERE ITS TURN WAS TOLD THROUGH, settling the turn's told
// record first where the note is the turn's first: the harness can keep a
// note before the launch's own write lands, and a note ordered by what the
// dispatch read would be ordered before the turn's own access change. The
// record is written once for the turn's notes; one whose write failed is kept,
// unordered, and the next note writes the record.
//
// Mutation: take the turn's settled position without settling, or settle a
// failed write, and a row goes red.
func TestANoteCarriesWhereItsTurnWasToldThrough(t *testing.T) {
	t.Parallel()
	landed := types.ToldPosition{Stream: "access", Packed: 77, KeyedTo: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	writes := 0
	turn := turnFor(t, "agent-ceo")
	turn.Told = turnctx.NewTold(func(context.Context) (types.ToldPosition, bool) {
		writes++
		return landed, writes > 1
	})
	d := &diaryStore{}
	tool := registered(t, builtin.Deps{Fleet: fleettime.New(nil, nil), Diary: d}, builtin.ReflectAndPersistTool)
	for _, content := range []string{"Before the record landed.", "The record lands.", "After it landed."} {
		if res := callFor(t, tool, turn, map[string]any{"content": content, "about": "capability"}); res.Failed {
			t.Fatalf("%q was not kept: %s", content, res.Output)
		}
	}
	want := []types.ToldPosition{{}, landed, landed}
	for i, note := range d.wrote {
		if note.ToldThrough != want[i] {
			t.Errorf("note %d told through %+v, want %+v", i, note.ToldThrough, want[i])
		}
	}
	if len(d.wrote) != 3 || writes != 2 {
		t.Errorf("kept %d notes over %d told writes, want 3 over 2", len(d.wrote), writes)
	}
}
