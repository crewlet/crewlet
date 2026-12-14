package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/auxspend"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/chain"
	"github.com/crewlet/crewlet/internal/tracing"
)

// THE AUXILIARY SEAM: every completion made for a seat outside a turn's phases
// (a busy seat's wake triage, the provider park's probe, a retried model call)
// is wrapped by [auxiliarySeam.recordedMembers] on the chain its caller
// resolved, which CHARGES it to the fleet's counters after the call (an agent
// seat's to the seat and the company, anything else to the company alone) and
// RECORDS it in the auxiliary-spend ledger (internal/auxspend) under the
// attribution its caller must state, so every spend figure read from events
// holds what the counters hold. The Dashboard Assistant's and the Advisor's
// models wrap [recordedProvider] on their own pick. Charged elsewhere: the turn
// loop's rounds, the round-cap judge and delegated workers through meterFor's
// meter, and an executor's launch when its spend is collected.

// spendRecorder records tokens a completion has ALREADY spent, refusing
// nothing, in the windows the fleet's time at, pinned when it returned, cuts
// (see [coord.Budgets.PostCharge]).
type spendRecorder interface {
	Record(ctx context.Context, tokens int, at fleettime.Clock) error
}

// auxiliarySeam is one epoch's auxiliary seam: its org — for the derived agent
// ids a record is filed under — and its clock, with this node's ledger and the
// fleet's counters behind it.
type auxiliarySeam struct {
	org    *org.Organization
	zone   *time.Location
	ledger *auxspend.Ledger
	// charge is the counter one call is recorded in, or nil where there is
	// none — no coordination store.
	charge func(role *org.Role, stage types.AuxStage) spendRecorder
	now    func() time.Time
	// clock is the fleet's time a call's windows are cut on,
	// [Engine.budgetClock].
	clock func() fleettime.Clock
}

// recordedMembers wraps members of a chain the caller resolved so every
// completion made through them is charged and recorded under use: the provider
// park's probe, which asks the very members that refused (providerpark.go),
// the wake triage and a retried call.
//
// An attribution the record cannot be filed under (no stage or no purpose) is
// refused before any call: every breakdown would show its spend as nothing in
// particular.
func (s auxiliarySeam) recordedMembers(role *org.Role, members []chain.Member, use auxspend.Use) ([]chain.Member, error) {
	if err := use.Validate(); err != nil {
		return nil, err
	}
	out := make([]chain.Member, 0, len(members))
	for _, m := range members {
		out = append(out, s.recorded(role, m, use))
	}
	return out, nil
}

// recorded is member with its provider wrapped to charge and record under use.
func (s auxiliarySeam) recorded(role *org.Role, member chain.Member, use auxspend.Use) chain.Member {
	var meter spendRecorder
	switch {
	case use.Budget != nil:
		// THE TURN'S OWN METER, for a call the turn makes: the same
		// counters, through the one frame that remembers what their answer
		// said, which the turn's next call asks ([auxspend.Budget]).
		meter = use.Budget
	case s.charge != nil:
		meter = s.charge(role, use.Stage)
	}
	member.Provider = recordedProvider{
		inner: member.Provider, key: member.Key, use: use, seat: s.seatOf(role, use.Stage),
		meter: meter, ledger: s.ledger, zone: s.zone, now: s.now, clock: s.clock,
	}
	return member
}

// seatOf is whose spend a call is, as its record names it: an agent seat's by
// its derived id, except on the operator stage; anything else is a PERSON's
// (the human seat a credential is bound to), named on `actor_seat` and `actor_role`,
// because the record's `role` fills the store's `agent_role` column, which every
// per-seat read prints as an agent's name.
func (s auxiliarySeam) seatOf(role *org.Role, stage types.AuxStage) auxspend.Seat {
	if role == nil {
		return auxspend.Seat{}
	}
	if stage != types.AuxStageOperator && s.org != nil {
		if id, ok := s.org.AgentIDFor(role); ok {
			return auxspend.Seat{AgentID: id.String(), Handle: role.Handle(), Role: role.Name}
		}
	}
	return auxspend.Seat{Person: role.Handle(), PersonRole: role.Name}
}

// recordedProvider charges and records every completion AFTER it returns, since
// its size is known only from its answer, as a RECORD, NEVER A VERDICT: spent
// tokens are recorded whole, past a ceiling included, so every gate then reads
// "no room". The gate is asked BEFORE the call, by its caller (the Advisor's
// own, the answer's own for a person's question), except for a call a turn
// makes: the turn's meter ([auxspend.Use.Budget]) is asked here, the one frame every
// in-turn call passes. That meter holds every window the turn has seen full, so
// a call it holds is a rewrite for a round that would be refused: it is not
// made, nothing is charged or recorded, and the caller takes the error.
type recordedProvider struct {
	inner  llm.Provider
	key    string
	use    auxspend.Use
	seat   auxspend.Seat
	meter  spendRecorder
	ledger *auxspend.Ledger
	zone   *time.Location
	// now stamps the record's start and end, shown and never judged
	// (//fleettime:local); clock is the fleet's time its windows are cut on.
	now   func() time.Time
	clock func() fleettime.Clock
	// fleet is the LLM fleet's decision record where one picked inner.
	fleet types.FleetDecision
	// begin records each call in flight on key ([fleet.Ledger.Begin]), nil
	// for none.
	begin func() (end func())
}

func (p recordedProvider) Model() string { return p.inner.Model() }

// FleetDecision is why the provider serves, where an LLM fleet picked it.
func (p recordedProvider) FleetDecision() types.FleetDecision { return p.fleet }

func (p recordedProvider) Complete(ctx context.Context, req llm.Request) (*llm.Completion, error) {
	if p.use.Budget != nil {
		if held := p.use.Budget.Held(ctx); held != nil {
			return nil, fmt.Errorf("engine: auxiliary %s call not made: %w", p.use.Purpose, held)
		}
	}
	started := p.now()
	end := func() {}
	if p.begin != nil {
		end = p.begin()
	}
	var charging *chargingHost
	if p.meter == nil && req.Tools != nil {
		charging = &chargingHost{ToolHost: req.Tools}
		req.Tools = charging
	}
	completion, err := p.inner.Complete(ctx, req)
	end()
	charging.chargeUnreported(completion)
	ended, endedOn := p.now(), p.clock().Pinned()

	// What the answer BILLED. A failed call is recorded too, with whatever
	// tokens it reported: a vendor bills a timed-out request. The fleet's time
	// is PINNED once, so the counter's windows and the record's company day
	// agree across midnight. The caller gets exactly what the provider returned.
	spent := auxspend.Spent{Calls: 1}
	model := p.inner.Model()
	if completion != nil {
		spent.Input, spent.Output = completion.InputTokens, completion.OutputTokens
		spent.CacheRead, spent.CacheWrite = completion.CacheRead, completion.CacheWrite
		if completion.Model != "" {
			model = completion.Model
		}
	}
	if tokens := spent.Tokens(); tokens > 0 && p.meter != nil {
		// context.WithoutCancel: the tokens are already spent at the vendor,
		// and a caller's deadline expiring before the write must not hide them.
		if spendErr := p.meter.Record(context.WithoutCancel(ctx), tokens, endedOn); spendErr != nil {
			// Logged, never propagated: the completion succeeded, failing it
			// turns a coordination blip into an outage of whatever asked,
			// the pre-flight gates are what stop spending, and the ledger below
			// records the call regardless. The detail names WHICH counter is
			// short: a coord.SeatUncountedError leaves the company exact and
			// only the seat's own ceiling understating.
			detail := "the fleet counter now understates this company's spend; "
			var partial *coord.SeatUncountedError
			if errors.As(spendErr, &partial) {
				detail = "the company's counter holds this call and the seat's does not, so " +
					"only the seat's own ceiling understates its spend; "
			}
			log.WarnContext(ctx, "auxiliary_spend_uncounted", "error", spendErr,
				"tokens", tokens, "model", model, "purpose", string(p.use.Purpose),
				"detail", detail+
					"the spend history still records it")
		}
	}
	p.use.Tally.Add(spent)
	day := coord.WindowsAt(endedOn, p.zone)[0].Label // period.Periods leads with the day
	p.ledger.Add(auxspend.Call{
		Seat: p.seat, Use: p.use, Model: model, ProviderKey: p.key,
		Days:    auxspend.ChargedDays(charging.charged(), spent, day),
		Started: started, Ended: ended, Failed: err != nil, Spent: spent,
		Trace: tracing.TraceOf(ctx),
	})
	return completion, err
}

// chargingHost is a call's tool host that keeps the day each of its charges
// counted in: a run whose requests the turn's own meter charges one by one (the
// assistant's), so its record names the days they counted in, not the day it
// returned on. A call this seam charges itself counts on that day alone.
type chargingHost struct {
	llm.ToolHost
	mu       sync.Mutex
	days     []auxspend.DaySpent
	reported bool
}

// Spent is the host's own charge, its day kept.
func (h *chargingHost) Spent(u llm.Usage) string {
	day := h.ToolHost.Spent(u)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reported = h.reported || u != (llm.Usage{})
	h.days = auxspend.AddDay(h.days, day, auxspend.Spent{Input: u.Input, Output: u.Output,
		CacheRead: u.CacheRead, CacheWrite: u.CacheWrite})
	return day
}

// chargeUnreported charges, through the host, what a run's answer says it cost
// when its harness reported none of it as it went: the turn's loop would charge
// it once the call returned, after its record named a day, so the seam charges
// it first and the record names the day that charge counted in. The loop then
// finds the run reported and charges nothing more (the loop's own rule:
// nothing reported, the answer's whole cost).
func (h *chargingHost) chargeUnreported(c *llm.Completion) {
	if h == nil || c == nil {
		return
	}
	u := llm.Usage{Input: c.InputTokens, Output: c.OutputTokens,
		CacheRead: c.CacheRead, CacheWrite: c.CacheWrite}
	h.mu.Lock()
	reported := h.reported
	h.mu.Unlock()
	if reported || u.Total() <= 0 {
		return
	}
	h.Spent(u)
}

// charged is every day the host's charges named; none on a nil host.
func (h *chargingHost) charged() []auxspend.DaySpent {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.days)
}

// seatSpend records one agent seat's auxiliary spend in the seat's counter and
// the company's.
type seatSpend struct {
	budgets interface {
		PostCharge(ctx context.Context, seat string, tokens int, windows coord.Windows) (coord.Spend, error)
	}
	agentScope string
	zone       *time.Location
}

func (s seatSpend) Record(ctx context.Context, tokens int, at fleettime.Clock) error {
	if _, err := s.budgets.PostCharge(ctx, s.agentScope, tokens, coord.WindowsAt(at, s.zone)); err != nil {
		return fmt.Errorf("engine: record auxiliary spend: %w", err)
	}
	return nil
}

// orgSpend records auxiliary spend no seat budget can name — a person's
// question — in the company's counter alone.
type orgSpend struct {
	budgets interface {
		PostChargeOrg(ctx context.Context, tokens int, windows coord.Windows) (coord.Usage, error)
	}
	zone *time.Location
}

func (s orgSpend) Record(ctx context.Context, tokens int, at fleettime.Clock) error {
	if _, err := s.budgets.PostChargeOrg(ctx, tokens, coord.WindowsAt(at, s.zone)); err != nil {
		return fmt.Errorf("engine: record auxiliary spend on the company: %w", err)
	}
	return nil
}

// spendFor is the recorder for one agent seat's auxiliary spend, or nil where
// [Engine.meterFor] would build no meter. It takes the meter's scope and clock,
// so a pass and a round are counted in one window.
func (e *Engine) spendFor(c *Company, handle string) spendRecorder {
	m := e.meterFor(c, handle)
	if m == nil {
		return nil
	}
	return seatSpend{budgets: e.backends.Fleet, agentScope: m.agentScope, zone: m.basis.zone}
}

// auxiliaryCharge is which counter one auxiliary call is recorded in, or nil
// where there is no coordination store. It is the company's alone where no seat
// budget names the call: a person's question (the operator stage), or a call on
// a seat the epoch does not run as an agent, since a human seat has no meter.
func (e *Engine) auxiliaryCharge(c *Company) func(*org.Role, types.AuxStage) spendRecorder {
	if e.backends == nil || e.backends.Fleet == nil {
		return nil
	}
	company := orgSpend{budgets: e.backends.Fleet, zone: basisOf(c, nil).zone}
	return func(role *org.Role, stage types.AuxStage) spendRecorder {
		if stage != types.AuxStageOperator {
			if seat := e.spendFor(c, seatHandle(role)); seat != nil {
				return seat
			}
		}
		return company
	}
}

// seamFor is the epoch's auxiliary seam as its concrete type, and false for a
// company with no models.
func (e *Engine) seamFor(c *Company) (auxiliarySeam, bool) {
	if c == nil || c.Models == nil {
		return auxiliarySeam{}, false
	}
	return auxiliarySeam{
		org: c.Org, zone: basisOf(c, nil).zone, ledger: e.auxSpend,
		charge: e.auxiliaryCharge(c), now: e.now, clock: e.budgetClock,
	}, true
}

// seatHandle is a seat's handle, tolerating the nil a caller may be handed.
func seatHandle(seat *org.Role) string {
	if seat == nil {
		return ""
	}
	return seat.Handle()
}
