package store_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/store"
)

// A TURN'S COST IS ITS PHASES AND ITS EXECUTOR'S LAUNCHES, never an auxiliary
// record that names it, of this build's stages or a newer one's.
//
// Only the first is what the work cost. Summed whole, the list's tokens column
// and its `sort=-tokens` would rank a turn by spend that served no turn, and
// name that record's model as one the turn ran on.
func TestATurnsCostLeavesAuxiliaryRecordsOut(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	base := time.Now().UTC().Add(-time.Hour)
	seedTurn(t, log, "t-1", base, "PM", func(rec *store.EventRecord, _ int) {
		payload, err := json.Marshal(map[string]any{
			"turn_id": "t-1", "model": "claude-opus-5",
			"input_tokens": 100, "output_tokens": 10, "total_tokens": 110,
		})
		if err != nil {
			t.Fatal(err)
		}
		rec.Payload = payload
	})
	for _, aux := range []struct {
		id, model string
		stage     types.AuxStage
		at        time.Duration
		total     int
	}{
		{"newer", "claude-haiku-4-5", "a_newer_stage", 500 * time.Millisecond, 300},
		{"background", "a-background-model", types.AuxStageBackground, 10 * time.Second, 5000},
	} {
		payload, err := json.Marshal(types.AuxiliarySpend{
			RoleName: "PM", Stage: aux.stage, Purpose: types.AuxIntake,
			TurnID: "t-1", Model: aux.model, Calls: 1,
			InputTokens: aux.total, TotalTokens: aux.total,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := log.Append(t.Context(), store.EventRecord{
			ID: aux.id, Type: types.AuxiliarySpend{}.EventType(), Time: base.Add(aux.at),
			Category: "system", Actor: "PM",
			Tags:    map[string]string{"turn_id": "t-1", "agent_role": "PM"},
			Payload: payload,
		}); err != nil {
			t.Fatalf("append %s: %v", aux.id, err)
		}
	}

	got, err := log.Turns(t.Context(), store.TurnQuery{FloorAt: time.Now(), At: time.Now()})
	if err != nil {
		t.Fatalf("Turns: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("turns = %+v, want the one", got)
	}
	one := got[0]
	if one.TotalTokens != 220 || one.InputTokens != 200 {
		t.Errorf("the turn costs %d (%d in), want 220 (200 in): its two phases, without "+
			"the 5300 of the auxiliary records", one.TotalTokens, one.InputTokens)
	}
	named := splitModels(one.Models)
	slices.Sort(named)
	if want := []string{"claude-opus-5"}; !slices.Equal(named, want) {
		t.Errorf("models = %q, want exactly %q — an auxiliary record's model is not one the "+
			"turn ran on", named, want)
	}
	if one.Phases != 2 {
		t.Errorf("phases = %d, want 2: an auxiliary record is no phase", one.Phases)
	}

	// AND THE ORDER BY TOKENS IS THE SAME SUM: a second turn that cost more
	// than this one's phases but less than its phases with the auxiliary records
	// added ranks above it.
	seedTurn(t, log, "t-2", base.Add(time.Minute), "PM", func(rec *store.EventRecord, _ int) {
		payload, err := json.Marshal(map[string]any{
			"turn_id": "t-2", "model": "claude-opus-5",
			"input_tokens": 400, "output_tokens": 10, "total_tokens": 410,
		})
		if err != nil {
			t.Fatal(err)
		}
		rec.Payload = payload
	})
	ranked, err := log.Turns(t.Context(), store.TurnQuery{FloorAt: time.Now(), At: time.Now(), Sort: store.TurnSortTokens})
	if err != nil {
		t.Fatalf("Turns by tokens: %v", err)
	}
	if len(ranked) != 2 || ranked[0].TurnID != "t-2" {
		t.Errorf("by tokens = %v, want t-2 (820) above t-1 (220): the auxiliary records' "+
			"5300 is no part of t-1's cost", turnIDs(ranked))
	}

	// AND THE MODEL FILTER IS THE MODELS COLUMN'S OWN PREDICATE: a turn is
	// listed for a model its row names, and for no model only its
	// background record used — the reader filtered for it would find a row saying
	// it never ran on it.
	for _, tc := range []struct {
		model string
		want  []string
	}{
		{"a-background-model", nil},
		{"claude-haiku-4-5", nil},
		{"claude-opus-5", []string{"t-2", "t-1"}},
	} {
		filtered, err := log.Turns(t.Context(), store.TurnQuery{FloorAt: time.Now(), At: time.Now(), Model: tc.model})
		if err != nil {
			t.Fatalf("Turns model=%s: %v", tc.model, err)
		}
		if got := turnIDs(filtered); !slices.Equal(got, tc.want) {
			t.Errorf("model=%s lists %v, want %v", tc.model, got, tc.want)
		}
	}
}

func turnIDs(turns []store.Turn) []string {
	out := make([]string, 0, len(turns))
	for _, t := range turns {
		out = append(out, t.TurnID)
	}
	return out
}
