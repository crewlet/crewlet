package engine

import (
	"context"
	"errors"
	"slices"

	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email/book"
)

// WHAT THE CHECKS OF EMAIL SPEND. Two budgets hold a question to a checking model: the
// company's own, and the one the company gives its checks (`email.checks.token_budget`). Both
// are asked before the model is, and charged behind it. OF THE SECOND OUTSIDERS HAVE ONLY A PART,
// and writers nobody has answered yet a smaller one, as of every limit on emails ([book.Share]),
// each by a counter of its own: anybody can send an email, and with all of it used up by strangers
// no agent could send one either.

// EmailCheckCaps is what the company document cfg lets the checks of agents' email spend on one of
// the shares, the whole among them. It is empty where it sets nothing. THE ONE READING that the
// checks' meter and the budgets answer have.
func EmailCheckCaps(cfg *config.Company, of book.Share) coord.Caps {
	if cfg == nil {
		return nil
	}
	return of.Caps(coord.Caps(cfg.Email.Checks.TokenBudget.Ceilings()))
}

// checkFor is whom a check is for: where it stands in the line ([checkLine]), and the shares that its
// email counts in. One that goes out counts in them and is held to the whole alone: its writing is paid
// for by then, and whether there is room to send it the book has said.
type checkFor struct {
	rank    checkRank
	shares  []book.Share
	goesOut bool
}

// checkFirstOfAll is a question of the engine's own, or one asked while nobody knows who writes.
var checkFirstOfAll = checkFor{rank: checkFirst}

// checkMeter charges one question and judges it before it is put. It is a [meter] whose
// second scope is the checks' and not a seat's.
type checkMeter struct {
	*meter
	// fleet is the counters whole, for those of the shares, which [meter] doesn't know.
	fleet interface {
		PostChargeSeat(ctx context.Context, seat string, tokens int, windows coord.Windows) (coord.Usage, error)
	}
	shares []checkShare
	// isNews is whether the budget with this scope is to hear now that it turned an email away
	// ([emailChecks.isNews]).
	isNews func(scope string) bool
}

// checkShare is a share that a question counts in, by the scope of its counter, with what may be
// spent of it: empty where the question isn't held to it.
type checkShare struct {
	scope string
	caps  coord.Caps
}

var _ toolloop.BudgetMeter = checkMeter{}

// checksBudget is the scope that a refusal of a [checkMeter] names for the checks' own budget, as
// [meter] calls its second one. That of a share it names by its counter.
const checksBudget = "agent"

// meter is the meter of one question of a check, on the ceilings of company.
func (c emailChecker) meter(company *Company, of checkFor) checkMeter {
	m := checkMeter{fleet: c.e.backends.Fleet,
		meter: &meter{budgets: c.e.budgets(), agentScope: coord.EmailChecksScope, basis: basisOf(company, nil),
			clock: c.e.budgetClock},
		isNews: func(scope string) bool { return c.e.email.checks.isNews(scope, c.e.now()) }}
	m.basis.seat = EmailCheckCaps(company.Config, book.ShareAll)
	for _, share := range book.Parts() {
		if !slices.Contains(of.shares, share) {
			continue
		}
		its := checkShare{scope: share.Named(coord.EmailChecksScope)}
		if !of.goesOut {
			its.caps = EmailCheckCaps(company.Config, share)
		}
		m.shares = append(m.shares, its)
	}
	return m
}

// read reads what is left of each budget, and is the [emailNoWord] of one that can't be told,
// since nobody spends on a ceiling nobody can read. One that is used up is refused by the
// tool loop, which asks [checkMeter.Refused] right before the model.
func (m checkMeter) read(ctx context.Context) error {
	type budget struct {
		name string // that a refusal has
		checkShare
	}
	budgets := []budget{{"org", checkShare{coord.OrgScope, m.basis.org}}, {checksBudget, checkShare{coord.EmailChecksScope, m.basis.seat}}}
	for _, s := range m.shares {
		budgets = append(budgets, budget{s.scope, s})
	}
	windows := m.windows()
	for _, b := range budgets {
		if len(b.caps) == 0 {
			continue
		}
		usage, err := m.budgets.Used(ctx, b.scope, windows)
		if err != nil {
			return &emailNoWord{Why: whyOver(ctx, noWordUncounted), Of: checkBudget(b.name)}
		}
		m.keepFullIn(b.name, usage, b.caps)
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

// Refused is [meter.Refused], where a budget hears of what it turned away ONCE A MINUTE: how many emails
// come is for strangers to say, and each stamp is a write that all nodes share. A refusal past a share is
// recorded here, on the counter of that share, which a [meter] doesn't know.
func (m checkMeter) Refused(ctx context.Context) (toolloop.SpendOutcome, bool) {
	full, found := m.standing()
	if !found || !m.isNews(full.Scope) {
		return full, found
	}
	i := slices.IndexFunc(m.shares, func(s checkShare) bool { return s.scope == full.Scope })
	if i < 0 {
		return m.meter.Refused(ctx)
	}
	m.stamp(ctx, full.Scope, m.shares[i].caps, full.Period, full.Window)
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
	for _, s := range m.shares {
		_, uncounted := m.fleet.PostChargeSeat(kept, s.scope, tokens, windows)
		err = errors.Join(err, uncounted)
	}
	if err != nil {
		log.WarnContext(ctx, "email_check_spend_uncounted", "error", err, "tokens", tokens,
			"detail", "the counters now understate what the checks of email spent; the spend history still records it")
	}
	return toolloop.SpendOutcome{OK: true, Day: windows[0].Label}, nil
}

// checkBudget is the setting of the budget that a refusal of a [checkMeter] names by scope.
func checkBudget(scope string) string {
	const checks = "email.checks.token_budget"
	if scope == checksBudget {
		return checks
	}
	for _, s := range book.Parts() {
		if s.Named(coord.EmailChecksScope) == scope {
			return "the part of " + checks + " for " + s.Whose()
		}
	}
	return "token_budget"
}
