package engine

import (
	"context"
	"errors"

	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
)

// WHAT THE CHECKS OF EMAIL SPEND. Two budgets hold a question to a checking model: the
// company's own, and the one the company gives its checks (`email.checks.token_budget`). Both
// are asked before the model is, and charged behind it. WRITERS NOBODY HAS ANSWERED YET HAVE
// HALF OF THE SECOND, by a counter of their own: anybody can send an email, and with all of
// it used up by strangers no agent could send one either.

// EmailCheckCaps is what the company document cfg lets the checks of agents' email spend, and
// how much of that new writers may: half, and one of a budget of one. Both are empty where it
// sets nothing. THE ONE READING that the checks' meter and the budgets answer share.
func EmailCheckCaps(cfg *config.Company) (all, newWriters coord.Caps) {
	if cfg == nil {
		return nil, nil
	}
	all, newWriters = coord.Caps(cfg.Email.Checks.TokenBudget.Ceilings()), coord.Caps{}
	for p, ceiling := range all {
		newWriters[p] = (ceiling + 1) / 2
	}
	return all, newWriters
}

// checkMeter charges one question and judges it before it is put. It is a [meter] whose
// second scope is the checks' and not a seat's.
type checkMeter struct {
	*meter
	// fleet is the counters whole, for the one that only a new writer's question moves.
	fleet interface {
		PostChargeSeat(ctx context.Context, seat string, tokens int, windows coord.Windows) (coord.Usage, error)
	}
	// new is whether it is a new writer's, and half what all of those may spend, empty for
	// anybody else's.
	new  bool
	half coord.Caps
}

var _ toolloop.BudgetMeter = checkMeter{}

// The scopes a refusal of a [checkMeter] names, beside the company's "org": the checks' own as
// [meter] calls its second one, and the half of it.
const (
	checksBudget    = "agent"
	checksNewBudget = "new_writers"
)

// meter is the meter of one question of a check with rank, on the ceilings of company.
func (c emailChecker) meter(company *Company, rank checkRank) checkMeter {
	all, half := EmailCheckCaps(company.Config)
	m := checkMeter{fleet: c.e.backends.Fleet, new: rank == checkNew,
		meter: &meter{budgets: c.e.budgets(), agentScope: coord.EmailChecksScope, basis: basisOf(company, nil),
			clock: c.e.budgetClock}}
	m.basis.seat = all
	if m.new {
		m.half = half
	}
	return m
}

// read reads what is left of each budget, and is the [emailNoWord] of one that can't be told,
// since nobody spends on a ceiling nobody can read. One that is used up is refused by the
// tool loop, which asks [checkMeter.Refused] right before the model.
func (m checkMeter) read(ctx context.Context) error {
	windows := m.windows()
	for _, scope := range []struct {
		name, key string
		caps      coord.Caps
	}{
		{"org", coord.OrgScope, m.basis.org},
		{checksBudget, coord.EmailChecksScope, m.basis.seat},
		{checksNewBudget, coord.EmailChecksNewScope, m.half},
	} {
		if len(scope.caps) == 0 {
			continue
		}
		usage, err := m.budgets.Used(ctx, scope.key, windows)
		if err != nil {
			return &emailNoWord{Why: whyOver(ctx, noWordUncounted), Of: checkBudget(scope.name)}
		}
		m.keepFullIn(scope.name, usage, scope.caps)
	}
	return nil
}

// room is [checkMeter.read], and the [emailNoWord] of a question that would find a budget used
// up, for whoever only looks: it records nothing.
func (m checkMeter) room(ctx context.Context) error {
	if err := m.read(ctx); err != nil {
		return err
	}
	if full, found := m.standing(); found {
		return &emailNoWord{Why: noWordSpent, Of: checkBudget(full.Scope), Until: full.ResetsAt}
	}
	return nil
}

// Refused is [meter.Refused]. The refusal of a new writer past the half is recorded here, on
// the counter of that half, which a [meter] doesn't know.
func (m checkMeter) Refused(ctx context.Context) (toolloop.SpendOutcome, bool) {
	full, found := m.standing()
	if !found || full.Scope != checksNewBudget {
		return m.meter.Refused(ctx)
	}
	if m.claim(full) {
		m.stamp(ctx, coord.EmailChecksNewScope, m.half, full.Period, full.Window)
	}
	return full, true
}

// Spend charges what one request of the question has cost, and refuses nothing: the answer is
// paid for, and somebody waits for it. The next question finds the window full. So a counter
// that takes no charge costs no word either, and is said in the log.
func (m checkMeter) Spend(ctx context.Context, tokens int) (toolloop.SpendOutcome, error) {
	at := m.clock().Pinned()
	windows := coord.WindowsAt(at, m.basis.zone)
	kept := context.WithoutCancel(ctx) // it is spent, whoever has gone meanwhile
	err := m.Record(kept, tokens, at)
	if m.new {
		_, half := m.fleet.PostChargeSeat(kept, coord.EmailChecksNewScope, tokens, windows)
		err = errors.Join(err, half)
	}
	if err != nil {
		log.WarnContext(ctx, "email_check_spend_uncounted", "error", err, "tokens", tokens,
			"detail", "the counters now understate what the checks of email spent; the spend history still records it")
	}
	return toolloop.SpendOutcome{OK: true, Day: windows[0].Label}, nil
}

// checkBudget is the setting of the budget that a refusal of a [checkMeter] names by scope.
func checkBudget(scope string) string {
	switch scope {
	case checksBudget:
		return "email.checks.token_budget"
	case checksNewBudget:
		return "the half of email.checks.token_budget for writers nobody has answered yet"
	}
	return "token_budget"
}
