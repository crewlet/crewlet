package runner

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// dayOnlyMeter names a day and charges nothing: the reading a record takes for
// spend no charge carried.
type dayOnlyMeter struct{ day string }

func (m dayOnlyMeter) Spend(context.Context, int) (toolloop.SpendOutcome, error) {
	return toolloop.SpendOutcome{OK: true, Day: m.day}, nil
}

func (dayOnlyMeter) Refused(context.Context) (toolloop.SpendOutcome, bool) {
	return toolloop.SpendOutcome{}, false
}

func (m dayOnlyMeter) Day() string { return m.day }

// recordedDays is the spend days of the one phase record pub holds.
func recordedDays(t *testing.T, pub *collector) []types.SpendDay {
	t.Helper()
	if len(pub.events) != 1 {
		t.Fatalf("published %d events, want the phase's record", len(pub.events))
	}
	rec, ok := pub.events[0].Data.(*types.AgentPhaseCompleted)
	if !ok {
		t.Fatalf("published %T, want a phase's record", pub.events[0].Data)
	}
	return rec.SpendDays
}

// A PHASE'S RECORD CARRIES ITS SPEND PER DAY IT WAS CHARGED, each day's tokens
// as the loop's charges counted them, and a phase no charge carried names the
// day its meter would charge now, so its calls are counted in a day rather
// than in none. Past the bound it folds its oldest days and counts the fold.
//
// Mutation: publish the record without its days, or name no day for a phase
// that charged nothing, and usage counts neither.
func TestAPhaseRecordCarriesItsSpendPerDay(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	charged := []toolloop.DaySpend{
		{Day: "2026-03-14", Usage: llm.Usage{Input: 100, Output: 10, CacheRead: 40}, Charges: 2},
		{Day: "2026-03-15", Usage: llm.Usage{Input: 200, Output: 20}, Charges: 1},
	}
	pub := &collector{}
	e := quietEmitter(pub, &mu)
	e.budget = dayOnlyMeter{day: "2026-03-16"}
	e.completed(context.Background(), phaseRecord{Phase: phase.Review, Iteration: 1,
		Result: toolloop.Result{InputTokens: 300, OutputTokens: 30, CacheRead: 40, Days: charged}})
	want := []types.SpendDay{
		{Day: "2026-03-14", InputTokens: 100, OutputTokens: 10, CacheReadTokens: 40, TotalTokens: 110, Calls: 2},
		{Day: "2026-03-15", InputTokens: 200, OutputTokens: 20, TotalTokens: 220, Calls: 1},
	}
	if got := recordedDays(t, pub); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("a charged phase's days = %+v, want %+v", got, want)
	}

	pub = &collector{}
	e = quietEmitter(pub, &mu)
	e.budget = dayOnlyMeter{day: "2026-03-16"}
	e.completed(context.Background(), phaseRecord{Phase: phase.Review, Iteration: 1})
	if got := recordedDays(t, pub); fmt.Sprint(got) != fmt.Sprint([]types.SpendDay{{Day: "2026-03-16"}}) {
		t.Errorf("a phase no charge carried names %+v, want its meter's day 2026-03-16", got)
	}

	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	var long []toolloop.DaySpend
	for i := range toolloop.MaxSpendDays + 1 {
		long = append(long, toolloop.DaySpend{Day: fmt.Sprintf("2026-%03d", i), Usage: llm.Usage{Input: 1}, Charges: 1})
	}
	pub = &collector{}
	e = quietEmitter(pub, &mu)
	e.metrics = rec
	e.completed(context.Background(), phaseRecord{Phase: phase.Review, Iteration: 1,
		Result: toolloop.Result{InputTokens: len(long), Days: long}})
	if got := recordedDays(t, pub); len(got) != toolloop.MaxSpendDays {
		t.Errorf("a record of %d days carries %d, want the bound %d", len(long), len(got), toolloop.MaxSpendDays)
	}
	var folds uint64
	for _, s := range rec.Read() {
		if s.Name == metrics.UsageSpendDaysFolded {
			folds = s.Total
		}
	}
	if folds != 1 {
		t.Errorf("the node counted %d folds, want the one", folds)
	}
}
