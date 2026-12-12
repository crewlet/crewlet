package engine

import (
	"fmt"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// A NODE'S CAPPED RUNS' COUNTS PAST ITS READINGS' BUDGET ARE ON ITS METRIC
// AND ITS ALARM: each crossing its readings tell the meter of is counted on
// crewlet.executor.readings.counts_over_budget, none on readings.dropped; and
// the alarm reading of a node keeping no box line carries the counts its
// readings keep, what they hold and the budget, raising
// `reading_counts_over_budget`.
//
// Mutations, each red: count a crossing on readings.dropped; read the counts
// only on a node keeping a box line; fill none.
func TestANodesCountsPastItsReadingsBudgetAreOnItsMetricAndAlarm(t *testing.T) {
	t.Parallel()
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	meter := readingMeter{metrics: rec}
	meter.CountsOverBudget()
	meter.CountsOverBudget()
	totals := map[string]uint64{}
	for _, s := range rec.Read() {
		totals[s.Name] += s.Total
	}
	if totals[metrics.ExecutorReadingsCountsOverBudget] != 2 || totals[metrics.ExecutorReadingsDropped] != 0 {
		t.Fatalf("two crossings recorded %v; want two on %s alone", totals,
			metrics.ExecutorReadingsCountsOverBudget)
	}

	provider := sandbox.NewFakeProvider()
	runner := sandbox.NewFakeRunner("claude-code")
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers: map[sandbox.Placement]sandbox.Provider{sandbox.Direct: provider},
		Runners:   map[string]sandbox.Runner{"claude-code": runner},
	})
	if err != nil {
		t.Fatal(err)
	}
	box, err := provider.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	sets := redact.NewStageBuffers(1)
	feeds := sandbox.NewLiveFeeds(t.Context(), sandbox.LiveFeedsOptions{
		Manager: func() *sandbox.Manager { return manager },
		Sets:    func() *redact.StageBuffers { return sets },
		Budget:  func() int64 { return 100 },
	})
	t.Cleanup(feeds.Stop)
	runner.LiveHeld.Store(40)
	runner.CountHeld.Store(60)
	for i := range 3 {
		run := sandbox.PendingRun{TurnID: fmt.Sprintf("t%d", i), LaunchID: fmt.Sprintf("l%d", i),
			SandboxID: box.ID(), Placement: string(sandbox.Direct), Harness: "claude-code"}
		if _, err := feeds.Count(t.Context(), run); err != nil {
			t.Fatalf("Count %s: %v", run.TurnID, err)
		}
	}
	eventually(t, "the three counts to be demoted past the budget", func() bool {
		n, held, _ := feeds.CountsHeld()
		return n == 3 && held == 180
	})
	e := &Engine{sandboxFeeds: feeds}
	var r statelog.Reading
	e.boxReading(time.Now(), &r)
	if r.ReadingCounts != 3 || r.ReadingCountsHeld != 180 || r.ReadingBudget != 100 ||
		!raisedOn(r, statelog.KindReadingCountsOver) {
		t.Fatalf("a node keeping no box line reads %d counts holding %d of %d (raised %v); want three at 180 "+
			"of 100, raised", r.ReadingCounts, r.ReadingCountsHeld, r.ReadingBudget,
			raisedOn(r, statelog.KindReadingCountsOver))
	}
}
