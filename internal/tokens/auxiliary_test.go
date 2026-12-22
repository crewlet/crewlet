package tokens_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/tokens"
)

// auxRec is an auxiliary record: the `auxiliary` phase, a purpose in the
// worker field, a stage, and the provider calls it coalesced.
func auxRec(stage, purpose, turn, at string, calls, total int) tokens.Record {
	return tokens.Record{
		EventID: at + stage + purpose, Timestamp: at,
		AgentRole: "CEO", AgentID: "id-CEO",
		Phase: tokens.PhaseAuxiliary, Worker: purpose, Stage: stage,
		Model: "haiku", TurnID: turn, Calls: calls,
		InputTokens: total, TotalTokens: total,
	}
}

// ONE "CALLS" UNIT: PROVIDER CALLS, under one label on every row.
//
// A bucket counted RECORDS, so a forty-round executor was "1 call" beside a
// coalesced auxiliary record of seventy rewrites that would have been "1 call"
// too — two units under one word on the same card. A record states its calls,
// and a bucket sums them.
func TestABucketCountsProviderCallsNotRecords(t *testing.T) {
	t.Parallel()
	exec := rec("CEO", "execute", "sonnet", "t1", "2026-06-14T12:00:05Z", 90, 30)
	exec.Calls = 4
	review := rec("CEO", "review", "sonnet", "t1", "2026-06-14T12:00:08Z", 10, 5)
	got := tokens.Aggregate([]tokens.Record{
		exec, review,
		auxRec("background", "advisor_model", "", "2026-06-14T12:00:09Z", 70, 7000),
	}, tokens.Options{Since: since, Until: until})

	if got.Totals.Calls != 4+1+70 {
		t.Errorf("calls = %d, want 75: four rounds, the review's one call and "+
			"seventy coalesced questions", got.Totals.Calls)
	}
	if len(got.ByWorker) != 1 || got.ByWorker[0].Worker != "advisor_model" ||
		got.ByWorker[0].Calls != 70 {
		t.Errorf("by_worker = %+v, want the purpose with its seventy calls", got.ByWorker)
	}
}

// A TURN'S COST IS ITS PHASES AND ITS EXECUTOR'S LAUNCHES, never an auxiliary
// record that names it: that is its stage's cost, not the work's, whatever
// stage a build this one does not know gives it. It is still spend, so every
// other dimension counts it.
//
// Mutation: count a record naming a turn whatever its stage, and this goes red.
func TestATurnsCostHoldsNoAuxiliaryRecord(t *testing.T) {
	t.Parallel()
	got := tokens.Aggregate([]tokens.Record{
		rec("CEO", "execute", "sonnet", "t1", "2026-06-14T12:00:05Z", 90, 30),
		auxRec("operator", "assistant_turn", "t1", "2026-06-14T12:00:01Z", 1, 300),
		auxRec("a_newer_stage", "a_newer_peers_pass", "t1", "2026-06-14T12:00:20Z", 1, 5000),
	}, tokens.Options{Since: since, Until: until})

	if len(got.ByTurn) != 1 {
		t.Fatalf("by_turn = %+v", got.ByTurn)
	}
	if turn := got.ByTurn[0]; turn.TotalTokens != 120 {
		t.Errorf("the turn costs %d, want its phase's 120 alone", turn.TotalTokens)
	}
	if turn := got.ByTurn[0]; turn.EndedAt != "2026-06-14T12:00:05Z" {
		t.Errorf("the turn ends at %s, want its last own record — another stage's "+
			"is not the turn going on", turn.EndedAt)
	}
	if got.Totals.TotalTokens != 120+300+5000 || got.ByAgent[0].TotalTokens != 5420 {
		t.Errorf("totals = %d, seat = %d, want every record counted: another stage's "+
			"is still the seat's spend", got.Totals.TotalTokens, got.ByAgent[0].TotalTokens)
	}
}
