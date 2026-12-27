package queries

import (
	"context"
	"fmt"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
)

// The budgets answer: the CEILINGS the engine enforces against, paired with the
// DURABLE counters it enforces with, window by window.
//
// Every scope states ALL THREE calendar windows (day, ISO week, month on the
// company's clock) with what it has spent in each, capped or not. A capped
// window also carries `limit`, refusal stamp and the engine's `state` (ok,
// near, refusing); an uncapped one has no `limit`, never 0, which would state
// a range of nothing already full. [engine.BudgetWindows] also builds the live
// `budget_meters` frame, so answer and push never state one counter two ways.
//
// `durable: false` means UNREADABLE, never zero: a company drawn at 0% when
// nobody looked is the lie this shape avoids, so every window list is empty.

// budgets answers the whole budget surface.
//
// Registered only beside a company source, so [Sources.Company] is never nil
// here; what can be nil is the epoch it returns.
//
// THE ASSISTANT'S PER-PERSON CEILINGS (`assistant.token_budget`) ride the same
// answer as `assistant`: its three windows carry the ceiling every person is
// held to and `used` is the VIEWER's own spend. `counted` says whether that is
// real: a person's spend is counted only while the company caps it
// ([engine.AssistantBudget]), and a non-person has none, so where `counted` is
// false every `used` is a zero nobody measured and a screen draws no figure.
//
// WHAT THE CHECKS OF AGENTS' EMAIL SPEND rides it as `email_checks`, against
// `email.checks.token_budget`: all of it, and `new_writers`, the part spent on
// writers no agent has answered yet against the half they may
// ([engine.EmailCheckCaps]). It is the ceiling that has their emails wait, so
// whoever finds out why has to see both.
func (s Sources) budgets(ctx context.Context, _ Params) (any, error) {
	// WHO IS ASKING decides the `assistant` block's figures, so a caller this
	// node could not CHECK is refused as the node's condition, never answered
	// as somebody with no assistant spend: read as anonymous, a person
	// refused a question would be shown no figure against the ceiling that
	// refused them, for as long as identity cannot be read.
	principal, how := iam.From(ctx)
	if how == iam.Unknown {
		return nil, unresolved(ctx, "budgets")
	}
	out := map[string]any{
		"timezone":      "",
		"durable":       false,
		"near_fraction": engine.BudgetNearFraction,
		"org":           map[string]any{"windows": []types.BudgetWindow{}},
		"seats":         []any{},
		"assistant":     map[string]any{"counted": false, "windows": []types.BudgetWindow{}},
		"email_checks":  map[string]any{"windows": []types.BudgetWindow{}, "new_writers": []types.BudgetWindow{}},
	}
	company, roster := s.Company()
	if company == nil {
		// No epoch: the ceilings and the clock are unknown, so nothing on
		// this screen can be stated.
		return out, nil
	}
	out["timezone"] = company.Location().String()
	// THE COMPANY'S OWN ORG, the one this node built when it applied the
	// epoch, rather than one re-derived from the document per read: both
	// come from ONE read of the epoch, so they never describe two revisions.
	if roster == nil {
		// A node with no organization has no seats and no ceilings to state;
		// empty windows with durable:false say exactly that.
		return out, nil
	}

	// The windows are cut on the company's own clock at the fleet's time,
	// which is what the gate cuts a charge on.
	windows := coord.WindowsAt(s.FleetTime, company.Location())

	// The durable half. A counter that cannot be read leaves `durable` false
	// and every figure absent.
	read, err := s.spent(ctx, windows)
	if err != nil {
		//nolint:nilerr // Deliberate: see the paragraph above.
		return out, nil
	}
	out["durable"] = true
	out["org"] = map[string]any{
		"windows": engine.BudgetWindows(coord.Caps(roster.TokenBudget), read(coord.OrgScope)),
	}

	seats := []any{}
	for role := range roster.AllRoles() {
		id, ok := roster.AgentIDFor(role)
		if !ok {
			// A human seat spends nothing: it is addressable and never
			// spawned, so a row for it would be a permanent zero a reader
			// has to learn to ignore.
			continue
		}
		seats = append(seats, map[string]any{
			"agent_id": id.String(),
			"role":     role.Name,
			"handle":   role.Handle(),
			"windows":  engine.BudgetWindows(coord.Caps(role.TokenBudget), read(coord.AgentScope(id.String()))),
		})
	}
	out["seats"] = seats

	// THE VIEWER'S OWN counter, where one is kept: a person, under a company
	// that caps a person's assistant spend.
	caps := engine.AssistantCaps(company)
	counted := principal.Kind == iam.KindPerson && len(caps) > 0
	mine := coord.Unspent(coord.PersonScope(principal.ID), windows)
	if counted {
		mine = read(coord.PersonScope(principal.ID))
	}
	out["assistant"] = map[string]any{
		"counted": counted,
		"windows": engine.BudgetWindows(caps, mine),
	}
	checks, newWriters := engine.EmailCheckCaps(company)
	out["email_checks"] = map[string]any{
		"windows":     engine.BudgetWindows(checks, read(coord.EmailChecksScope)),
		"new_writers": engine.BudgetWindows(newWriters, read(coord.EmailChecksNewScope)),
	}
	return out, nil
}

// spent is what each scope has spent in windows by the counters the engine
// enforces with, a scope nobody has charged as [coord.Unspent].
func (s Sources) spent(ctx context.Context, windows coord.Windows) (func(scope string) coord.Usage, error) {
	if s.Budget == nil {
		return nil, fmt.Errorf("%w: this node reads no token counters", ErrUnavailable)
	}
	rows, err := s.Budget.Usage(ctx, windows)
	if err != nil {
		return nil, err
	}
	used := make(map[string]coord.Usage, len(rows))
	for _, u := range rows {
		used[u.Scope] = u
	}
	return func(scope string) coord.Usage {
		if u, found := used[scope]; found {
			return u
		}
		return coord.Unspent(scope, windows)
	}, nil
}
