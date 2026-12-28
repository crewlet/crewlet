package queries_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/period"
)

// THE BUDGETS ANSWER STATES WHAT THE CHECKS OF EMAIL SPENT AGAINST THEIR OWN CEILING, and beside
// it what writers nobody has answered yet had of it, against the half they may: that half is
// what has a stranger's email wait while the whole has room. What no ceiling caps has no
// `limit`, and a counter nobody can read has no window at all. Neither has a company with email
// off, whatever it spent before.
//
// Mutation: read the company's counter for either, state the whole ceiling for the half, or leave
// the switch unasked.
func TestBudgetsStateWhatTheChecksOfEmailSpent(t *testing.T) {
	t.Parallel()
	config.RunEmailInTests()
	doc := func(budget string) string {
		return "name: Acme\nproviders:\n  llm:\n    p: {model: m}\n  sandbox: {fake: true}\n" +
			"roles:\n  - {name: CEO, handle: ceo, llm: p}\nemail:\n  checks: {token_budget: " + budget + "}\n"
	}
	clock := fleettime.New(func() time.Time { return budgetsAt }, nil)
	windows := coord.WindowsAt(clock, time.UTC)
	counter := coordmemory.NewFleet()
	for scope, tokens := range map[string]int{coord.EmailChecksScope: 700, coord.EmailChecksNewScope: 501, "agent:somebody": 90} {
		if _, err := counter.PostChargeSeat(t.Context(), scope, tokens, windows); err != nil {
			t.Fatal(err)
		}
	}
	on := true
	asked := func(budget string, budgets queries.Sources) (all, newWriters []types.BudgetWindow) {
		t.Helper()
		company := parsed(t, doc(budget))
		company.Email.Enabled = on
		budgets.FleetTime, budgets.State, budgets.Company = clock, livestate.New(), companySource(t, company)
		budgets.Now = func() time.Time { return budgetsAt }
		_, raw := askBudgets(t, registryOver(t, budgets))
		var answer struct {
			EmailChecks *struct {
				Windows    []types.BudgetWindow `json:"windows"`
				NewWriters []types.BudgetWindow `json:"new_writers"`
			} `json:"email_checks"`
		}
		if err := json.Unmarshal(raw, &answer); err != nil || answer.EmailChecks == nil || answer.EmailChecks.Windows == nil ||
			answer.EmailChecks.NewWriters == nil {
			t.Fatalf("the answer states no checks of email (%v): %s", err, raw)
		}
		return answer.EmailChecks.Windows, answer.EmailChecks.NewWriters
	}
	all, newWriters := asked("{day: 1001}", queries.Sources{Budget: counter})
	if w := window(t, all, period.Day); w.Used != 700 || w.Limit == nil || *w.Limit != 1001 || w.State != types.BudgetOK {
		t.Errorf("the checks' day = %+v, want 700 of 1001", w)
	}
	if w := window(t, newWriters, period.Day); w.Used != 501 || w.Limit == nil || *w.Limit != 501 || w.State != types.BudgetRefusing {
		t.Errorf("the new writers' day = %+v, want 501 of 501, refusing", w)
	}
	for _, w := range []types.BudgetWindow{window(t, all, period.Month), window(t, newWriters, period.Month)} {
		if w.Limit != nil || w.Used < 501 {
			t.Errorf("a month that nothing caps = %+v, want what was spent and no limit", w)
		}
	}
	if all, newWriters := asked("{day: 1001}", queries.Sources{}); len(all) > 0 || len(newWriters) > 0 {
		t.Errorf("off counters nobody can read the checks are said to have spent %+v and %+v", all, newWriters)
	}
	on = false
	if all, newWriters := asked("{day: 1001}", queries.Sources{Budget: counter}); len(all) > 0 || len(newWriters) > 0 {
		t.Errorf("with email off the checks are said to have spent %+v and %+v, want nothing of them", all, newWriters)
	}
}
