package toolloop_test

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
)

// dayMeter admits every charge and names, for each, the next of days, the last
// standing once they run out: a meter whose day turns over between charges.
type dayMeter struct {
	mu   sync.Mutex
	days []string
}

func (m *dayMeter) Spend(context.Context, int) (toolloop.SpendOutcome, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	day := m.days[0]
	if len(m.days) > 1 {
		m.days = m.days[1:]
	}
	return toolloop.SpendOutcome{OK: true, Day: day}, nil
}

func (m *dayMeter) Refused(context.Context) (toolloop.SpendOutcome, bool) {
	return toolloop.SpendOutcome{}, false
}

func (m *dayMeter) Day() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.days[0]
}

// A PHASE IS COUNTED IN EACH DAY IT WAS CHARGED: a loop whose rounds are
// charged either side of midnight carries each round's tokens in the day its
// charge counted in, so usage counts yesterday's rounds in yesterday, as the
// budget did, and the days sum to the loop's totals.
//
// Mutation: label every charge with the last charge's day, and yesterday's
// round is counted today.
func TestAPhaseIsCountedInEachDayItWasCharged(t *testing.T) {
	t.Parallel()
	m := &dayMeter{days: []string{"2026-03-14", "2026-03-15"}}
	prov := script(runOf(
		llmtest.Response{Calls: []llmtest.Call{{Name: "noop"}}, Usage: llm.Usage{Input: 100, Output: 10, CacheRead: 40}},
		llmtest.Response{Text: "done", Usage: llm.Usage{Input: 200, Output: 20, CacheWrite: 30}},
	))
	res, err := run(t, toolloop.Config{Provider: prov, Surface: newSurface("noop"), MaxRounds: 5, Budget: m})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := []toolloop.DaySpend{
		{Day: "2026-03-14", Usage: llm.Usage{Input: 100, Output: 10, CacheRead: 40}, Charges: 1},
		{Day: "2026-03-15", Usage: llm.Usage{Input: 200, Output: 20, CacheWrite: 30}, Charges: 1},
	}
	if fmt.Sprint(res.Days) != fmt.Sprint(want) {
		t.Fatalf("days = %+v, want each round in the day its charge counted in: %+v", res.Days, want)
	}
	var in, out int
	for _, d := range res.Days {
		in, out = in+d.Usage.Input, out+d.Usage.Output
	}
	if in != res.InputTokens || out != res.OutputTokens {
		t.Errorf("days sum to %d/%d, the loop's totals are %d/%d", in, out, res.InputTokens, res.OutputTokens)
	}
}

// A RECORD OF MORE DAYS THAN THE BOUND FOLDS ITS OLDEST: the bound is one more
// than the longest window's days, the newest days stay exact (the ones a window
// still open counts), and every older day is folded into one entry on the
// newest of them, so no token is lost and none is charged to a day a window
// still open holds that it never spent in.
//
// Mutation: fold the rest into the newest day, and the newest day reads the
// month's spend.
func TestAPhaseOfMoreDaysThanTheBoundFoldsItsOldest(t *testing.T) {
	t.Parallel()
	longest := 0
	for _, p := range period.Periods {
		longest = max(longest, p.MostDays())
	}
	if toolloop.MaxSpendDays != longest+1 {
		t.Fatalf("MaxSpendDays = %d, want the longest window's %d days and one", toolloop.MaxSpendDays, longest)
	}
	at := func(n int) []toolloop.DaySpend {
		var days []toolloop.DaySpend
		for i := range n {
			days = append(days, toolloop.DaySpend{Day: fmt.Sprintf("2026-%03d", i),
				Usage: llm.Usage{Input: i + 1, Output: 1}, Charges: 1})
		}
		return days
	}
	if got, folded := toolloop.FoldDays(at(toolloop.MaxSpendDays)); folded || len(got) != toolloop.MaxSpendDays {
		t.Fatalf("a record at the bound folded=%v into %d days, want it whole", folded, len(got))
	}
	over := at(toolloop.MaxSpendDays + 3)
	got, folded := toolloop.FoldDays(over)
	if !folded || len(got) != toolloop.MaxSpendDays {
		t.Fatalf("a record past the bound folded=%v into %d days, want %d", folded, len(got), toolloop.MaxSpendDays)
	}
	if fmt.Sprint(got[1:]) != fmt.Sprint(over[4:]) {
		t.Errorf("the newest %d days changed in the fold", toolloop.MaxSpendDays-1)
	}
	if f := got[0]; f.Day != over[3].Day || f.Usage.Input != 1+2+3+4 || f.Usage.Output != 4 || f.Charges != 4 {
		t.Errorf("the folded entry = %+v, want the oldest four days' spend on the newest of them, %s", f, over[3].Day)
	}
}
