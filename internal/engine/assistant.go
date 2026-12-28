package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/auxspend"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/toolsession"
)

// THE DASHBOARD ASSISTANT'S ORCHESTRATOR, wired: the seams internal/assistant
// declares, satisfied by what this engine runs. Its state log and two sides are
// assistantregister.go's; here are a turn's model chain, meter and records.

// AssistantToolSessions is where a turn serves its tools to the harness its model
// runs in: this process's one [toolsession.Host], the seats' own (ADR-0049).
func AssistantToolSessions(e *Engine) *toolsession.Host { return e.sessions }

// AssistantInstructions reads a person's own Ask Crewlet instructions from the
// coordination store, under the seat `save_assistant_instructions` keeps them
// under; nil on a node with no coordination store, which keeps none.
func AssistantInstructions(e *Engine) assistant.Instructions {
	if e == nil || e.backends == nil || e.backends.Fleet == nil {
		return nil
	}
	fleet := e.backends.Fleet
	return func(ctx context.Context, p iam.Principal) (config.AssistantInstructions, error) {
		actor := iam.ActorFor(p)
		if actor.Kind != iam.ActorHuman {
			return config.AssistantInstructions{}, nil
		}
		held, _, found, err := fleet.SeatInstructions(ctx, actor.Name)
		if err != nil || !found {
			return config.AssistantInstructions{}, err
		}
		return config.ReadAssistantInstructions(held.Instructions), nil
	}
}

// RunsAskCrewlet reports whether the company this node runs now assigns Ask
// Crewlet a model, so a tool may send a person to it
// ([builtin.WorkDeps.AskCrewlet]).
func (e *Engine) RunsAskCrewlet() bool {
	c := e.Company()
	return c != nil && c.Config.Assistant.On()
}

// AssistantModels is the assistant's model off the company this node runs
// NOW, per turn.
func AssistantModels(e *Engine) assistant.Models { return assistantModels{e: e} }

type assistantModels struct{ e *Engine }

// Model resolves `assistant.model` through its ONE accessor
// ([config.Company.AssistantModel], which refuses a model no helper can run
// on) to the helper's run of that entry this node built ([buildHelpers]), and
// wraps it so each completion is RECORDED on the auxiliary-spend ledger under
// use, as the person's spend on the operator stage. A round is charged by the
// turn's own meter ([AssistantBudget]), so it is counted once; a call beside
// the rounds carries that meter on use, charged here.
//
// box is what the turn brings to the box that its runs go into, nil for a call that needs
// none: each member of the model has its own, or answers without (assistantbox.go).
func (m assistantModels) Model(_ context.Context, person iam.Principal, use auxspend.Use,
	box *assistant.Box) (llm.Provider, string, error) {

	if err := use.Validate(); err != nil {
		return nil, "", err
	}
	c, picked, err := m.entry(true)
	if err != nil {
		return nil, "", err
	}
	seat := auxspend.Seat{Person: person.Seat}
	if c.Org != nil {
		if role := c.Org.SeatByHandle(person.Seat); role != nil {
			seat.PersonRole = role.Name
		}
	}
	// A CALL THE TURN MAKES BESIDE ITS ROUNDS carries the turn's meter
	// (use.Budget), charged here at the instant its record names; a round
	// carries none, its loop charging it ([assistant.Models]).
	var meter spendRecorder
	if use.Budget != nil {
		meter = use.Budget
	}
	provider, err := picked.called(func(key string, inner llm.Provider) llm.Provider {
		if box != nil {
			inner = questionRun{e: m.e, c: c, key: key, plain: inner, box: box, boxed: entryInBox}
		}
		return recordedProvider{inner: inner, key: key, use: use, seat: seat, meter: meter,
			ledger: m.e.auxSpend, zone: basisOf(c, nil).zone, now: m.e.now, clock: m.e.budgetClock,
			fleet: picked.fleet, begin: picked.inFlight(m.e.ledger, key)}
	})
	if err != nil {
		return nil, "", err
	}
	return provider, picked.key, nil
}

// Unready is the failure the assistant's model would meet as far as it knows
// without a call ([chain.Unready] over every member a call may reach), or nil
// when any may answer or the model does not resolve ([helperRun.unready]).
func (m assistantModels) Unready(ctx context.Context) error {
	_, picked, err := m.entry(false)
	if err != nil {
		// An unresolved model is the turn's own refusal
		// ([assistantModels.Model]) and `/viewer`'s reason, not a model's state.
		return nil //nolint:nilerr // see above: not a model's state
	}
	return picked.unready(ctx)
}

// ReadsImages is whether the helper's run of `assistant.model` takes images
// ([llm.ImageReader]), false where the model does not resolve.
func (m assistantModels) ReadsImages() bool {
	_, picked, err := m.entry(false)
	provider := picked.provider
	if err != nil {
		return false
	}
	r, ok := provider.(llm.ImageReader)
	return ok && r.ReadsImages()
}

// Expect has a box in the cluster made for the question that is on its way, where the model's
// runs are given theirs there (questionpods.go). Nothing else that a run needs takes as long.
func (m assistantModels) Expect() { m.e.questionPods.expect() }

// Searches reports whether `assistant.model` has a search run on this node.
func (m assistantModels) Searches() bool { return m.e.CanResearchSearch() }

// entry resolves `assistant.model` to the helper's run of it this node built:
// the entry, or an LLM fleet's pick, taken where take is (a turn) and only read
// otherwise ([helperPick]).
func (m assistantModels) entry(take bool) (*Company, helperRun, error) {
	c := m.e.Company()
	if c == nil || c.Config == nil {
		return nil, helperRun{}, errors.New("engine: this node runs no company yet, so it has " +
			"no assistant to run")
	}
	ref, err := c.Config.AssistantModel()
	if err != nil {
		return nil, helperRun{}, err
	}
	run, err := helperPick(c, c.Helpers, "assistant.model", ref, "assistant", take)
	return c, run, err
}

// AssistantHold is the company's hold as the assistant reads it
// ([assistant.Hold]): this node's watched copy (companyhold.go), nil on a node
// with no coordination store, which watches none.
func AssistantHold(e *Engine) assistant.Hold {
	if e.backends == nil || e.backends.Fleet == nil {
		return nil
	}
	return assistantHold{e: e}
}

type assistantHold struct{ e *Engine }

// Held is the hold now; errHoldUnread before this node has read it.
func (h assistantHold) Held() (string, bool, error) {
	hold, known := h.e.companyHeld()
	switch {
	case !known:
		return "", false, errHoldUnread
	case hold == nil:
		return "", false, nil
	}
	return string(hold.Reason), true, nil
}

// Lifted is closed once the company is not held.
func (h assistantHold) Lifted() <-chan struct{} { return h.e.holdLifted() }

// LiftedAt is when this node last saw the hold lifted.
func (h assistantHold) LiftedAt() time.Time { return h.e.holdLiftedAt() }

// AssistantBudget is the meter an assistant turn charges its rounds through.
func AssistantBudget(e *Engine) assistant.Budget { return assistantBudget{e: e} }

type assistantBudget struct{ e *Engine }

// orgCharger is the fleet counter's company-only post-charge.
type orgCharger interface {
	PostChargeOrg(ctx context.Context, tokens int, windows coord.Windows) (coord.Usage, error)
}

// Meter is a meter on the COMPANY's windows and, where the company caps a person
// (`assistant.token_budget`), on that PERSON's own ([coord.PersonScope]), pinned
// to the ceilings and clock as the turn starts and having read the counter once,
// so a window already full refuses the turn before its first round. Nil on a
// node with no coordination store to count on.
//
// A CAPPED PERSON IS A SEAT'S METER on the person's scope: each round is one
// judged charge to company and person, company first, exactly as a seat's
// round (one gate, not a second for people).
// An uncapped person is charged to the company alone ([companyMeter]), so the
// listing holds no row no ceiling can judge.
func (b assistantBudget) Meter(ctx context.Context, person iam.Principal) (assistant.Meter, error) {
	if b.e.backends == nil || b.e.backends.Fleet == nil {
		return nil, nil
	}
	c := b.e.Company()
	m := &meter{budgets: b.e.budgets(), basis: basisOf(c, nil), clock: b.e.budgetClock}
	if caps := personCaps(c); len(caps) > 0 {
		m.agentScope, m.basis.seat = coord.PersonScope(person.ID), caps
		m.observe(ctx)
		return personMeter{meter: m}, nil
	}
	m.observe(ctx)
	return companyMeter{meter: m, org: b.e.backends.Fleet}, nil
}

// personCaps is the ceilings a company sets each person's assistant spend to,
// empty where it sets none.
func personCaps(c *Company) coord.Caps {
	if c == nil {
		return nil
	}
	return AssistantCaps(c.Config)
}

// AssistantCaps is the ceilings the company document cfg holds every person's
// assistant spend to (`assistant.token_budget`), empty where it sets none: the
// ONE reading the turn's meter and the budgets answer share, so the ceiling a
// person is refused by is the ceiling the Budgets screen draws.
func AssistantCaps(cfg *config.Company) coord.Caps {
	if cfg == nil {
		return nil
	}
	return coord.Caps(cfg.Assistant.TokenBudget.Ceilings())
}

// personMeter is a [meter] whose seat scope is a person's: what it answers
// names that scope [assistant.PersonBudgetScope], so the person is told it is
// their own day (or week, or month) that is spent, not a seat's.
type personMeter struct{ *meter }

var _ assistant.Meter = personMeter{}

// Spend is [meter.Spend], with the person's scope named as theirs.
func (m personMeter) Spend(ctx context.Context, tokens int) (toolloop.SpendOutcome, error) {
	out, err := m.meter.Spend(ctx, tokens)
	return asPerson(out), err
}

// Refused is [meter.Refused], with the person's scope named as theirs.
func (m personMeter) Refused(ctx context.Context) (toolloop.SpendOutcome, bool) {
	out, refused := m.meter.Refused(ctx)
	return asPerson(out), refused
}

// Held is [meter.Held] on the renamed answer.
func (m personMeter) Held(ctx context.Context) error { return toolloop.Refusal(ctx, m) }

// asPerson names a seat-scope answer the person's.
func asPerson(o toolloop.SpendOutcome) toolloop.SpendOutcome {
	if o.Scope == "agent" {
		o.Scope = assistant.PersonBudgetScope
	}
	return o
}

// companyMeter is a [meter] with no seat scope: every round and every
// auxiliary call is post-charged to the company's counter and judged against
// its ceilings, and every full window is kept so the turn's next call is held.
type companyMeter struct {
	*meter
	org orgCharger
}

var _ assistant.Meter = companyMeter{}

// Spend records a round already spent on the company's counter and judges
// whether it fitted: a round that took a capped window past its ceiling is
// refused, counted, so the turn's tools do not run and its next round is held
// ([meter.Refused]). On a context that outlives the caller's, for
// [meter.Spend]'s reason.
func (m companyMeter) Spend(ctx context.Context, tokens int) (toolloop.SpendOutcome, error) {
	windows := m.windows()
	day := windows[0].Label
	usage, err := m.org.PostChargeOrg(context.WithoutCancel(ctx), tokens, windows)
	if err != nil {
		return toolloop.SpendOutcome{Day: day}, fmt.Errorf("engine: budget: %w", err)
	}
	outcome := toolloop.SpendOutcome{OK: true, Day: day}
	for p, ceiling := range m.basis.org {
		slot := usage.In(p)
		if slot.Used <= ceiling {
			continue
		}
		refused := toolloop.SpendOutcome{Scope: "org", Used: slot.Used, Limit: ceiling,
			Period: p, Window: slot.Window.Label, ResetsAt: slot.Window.End, Day: day}
		if outcome.OK || namesBefore(refused, outcome) {
			outcome = refused
		}
	}
	m.keepFullIn("org", usage, m.basis.org)
	if cause := context.Cause(ctx); cause != nil {
		return toolloop.SpendOutcome{Day: day}, fmt.Errorf("engine: budget: the round is "+
			"recorded and the turn has ended: %w", cause)
	}
	return outcome, nil
}

// Record post-charges a call the turn made beside its rounds (a title, a
// summary, a web search) on the company's counter alone, refusing nothing.
func (m companyMeter) Record(ctx context.Context, tokens int, at fleettime.Clock) error {
	usage, err := m.org.PostChargeOrg(ctx, tokens, coord.WindowsAt(at, m.basis.zone))
	if err != nil {
		return fmt.Errorf("engine: record assistant spend on the company: %w", err)
	}
	m.keepFullIn("org", usage, m.basis.org)
	return nil
}

// AssistantRecords is the assistant's write side as the orchestrator writes
// it, over this node's assistant writer, or nil on an engine with no core
// runtime.
func AssistantRecords(e *Engine) assistant.Records {
	w := e.AssistantWriter()
	if w == nil {
		return nil
	}
	return assistantRecords{w: w}
}

// assistantRecords adapts the domain's writer: the operation a record is
// published under is derived here from the gesture's key and the record's
// place in it, and a write whose outcome nobody can confirm answers
// [assistant.ErrOutcomeUnknown] naming the operation a retry reuses.
type assistantRecords struct{ w *assistantdomain.Writer }

// call is the domain's caller for one record.
func (a assistantRecords) call(w assistant.Write) (assistantdomain.Call, error) {
	return assistantCall(w)
}

// assistantCall is the domain's caller for one record of a gesture: the
// operation derived from the gesture's key and the record's place in it. ONE
// DERIVATION for every adapter of the domain's writer (the records and the
// files), so a retry of a gesture is the same operation whichever records it.
func assistantCall(w assistant.Write) (assistantdomain.Call, error) {
	op := w.Key
	if w.Derived != nil {
		op = statelog.DeriveOpID(w.Derived.At, w.Derived.Name, w.Derived.Identity...)
	}
	if op == "" {
		return assistantdomain.Call{}, errors.New("engine: an assistant record names no " +
			"operation")
	}
	return assistantdomain.Call{Owner: w.Owner, By: w.By,
		OpID: statelog.StepOpID(op, w.Steps...)}, nil
}

// settled is a write's answer as the orchestrator reads it.
func settled(res statelog.Result, err error) error {
	switch {
	case err != nil:
		return err
	case res.Outcome == statelog.OutcomeUnknown:
		return fmt.Errorf("%w: operation %s", assistant.ErrOutcomeUnknown, res.OpID)
	}
	return nil
}

func (a assistantRecords) CreateConversation(ctx context.Context, w assistant.Write,
	id uuid.UUID, title string) error {
	c, err := a.call(w)
	if err != nil {
		return err
	}
	return settled(a.w.CreateConversation(ctx, c, id, title))
}

func (a assistantRecords) TitleConversation(ctx context.Context, w assistant.Write,
	id uuid.UUID, title string, by wire.TitleSource) error {
	c, err := a.call(w)
	if err != nil {
		return err
	}
	return settled(a.w.TitleConversation(ctx, c, id, title, by))
}

func (a assistantRecords) SummarizeConversation(ctx context.Context, w assistant.Write,
	id uuid.UUID, summary string, through int) error {
	c, err := a.call(w)
	if err != nil {
		return err
	}
	return settled(a.w.SummarizeConversation(ctx, c, id, summary, through))
}

func (a assistantRecords) MovePlan(ctx context.Context, w assistant.Write, conversation, plan uuid.UUID,
	move func(*assistantdomain.PlanState) error) error {
	c, err := a.call(w)
	if err != nil {
		return err
	}
	return settled(a.w.MovePlan(ctx, c, conversation, plan, move))
}

func (a assistantRecords) ClearConversation(ctx context.Context, w assistant.Write,
	id uuid.UUID) (assistant.Written, error) {
	c, err := a.call(w)
	if err != nil {
		return assistant.Written{}, err
	}
	res, err := a.w.ClearConversation(ctx, c, id)
	if err = settled(res, err); err != nil {
		return assistant.Written{}, err
	}
	out := assistant.Written{Outcome: string(res.Outcome)}
	if !res.Position.IsZero() {
		out.Position = res.Position.String()
	}
	return out, nil
}

func (a assistantRecords) OpenTurn(ctx context.Context, w assistant.Write,
	t assistantdomain.NewTurn) (int, error) {
	c, err := a.call(w)
	if err != nil {
		return 0, err
	}
	seq, res, err := a.w.OpenTurn(ctx, c, t)
	if err == nil && res.Collapsed {
		// A RETRY THE LEDGER ANSWERED: the first opening's runner has
		// the turn, wherever it runs.
		return seq, fmt.Errorf("%w: turn %s", assistantdomain.ErrTurnOpen, t.Turn)
	}
	return seq, settled(res, err)
}

func (a assistantRecords) RecordMessage(ctx context.Context, w assistant.Write,
	turn uuid.UUID, m assistantdomain.NewMessage) error {
	c, err := a.call(w)
	if err != nil {
		return err
	}
	return settled(a.w.RecordMessage(ctx, c, turn, m))
}

func (a assistantRecords) RecordStep(ctx context.Context, w assistant.Write,
	turn uuid.UUID, s wire.StepEvent) error {
	c, err := a.call(w)
	if err != nil {
		return err
	}
	return settled(a.w.RecordStep(ctx, c, turn, s))
}

func (a assistantRecords) RecordCard(ctx context.Context, w assistant.Write,
	turn uuid.UUID, card wire.CardEvent, apps []string) error {
	c, err := a.call(w)
	if err != nil {
		return err
	}
	return settled(a.w.RecordCard(ctx, c, turn, card, apps))
}

func (a assistantRecords) ParkTurn(ctx context.Context, w assistant.Write,
	turn uuid.UUID, parked []byte, steps int) error {
	c, err := a.call(w)
	if err != nil {
		return err
	}
	return settled(a.w.ParkTurn(ctx, c, turn, parked, steps))
}

func (a assistantRecords) ResumeTurn(ctx context.Context, w assistant.Write,
	turn uuid.UUID, node, incarnation string) error {
	c, err := a.call(w)
	if err != nil {
		return err
	}
	return settled(a.w.ResumeTurn(ctx, c, turn, node, incarnation))
}

func (a assistantRecords) CloseTurn(ctx context.Context, w assistant.Write,
	turn uuid.UUID, end assistantdomain.TurnEnd) error {
	c, err := a.call(w)
	if err != nil {
		return err
	}
	return settled(a.w.CloseTurn(ctx, c, turn, end))
}

func (a assistantRecords) CreateProposal(ctx context.Context, w assistant.Write,
	p assistantdomain.NewProposal) error {
	c, err := a.call(w)
	if err != nil {
		return err
	}
	return settled(a.w.CreateProposal(ctx, c, p))
}

func (a assistantRecords) ApproveProposal(ctx context.Context, w assistant.Write,
	proposal uuid.UUID) error {
	c, err := a.call(w)
	if err != nil {
		return err
	}
	return settled(a.w.MoveProposal(ctx, c, proposal, assistantdomain.ProposalMove{
		From: wire.ProposalProposed, To: wire.ProposalApproved}))
}

func (a assistantRecords) WithdrawProposal(ctx context.Context, w assistant.Write,
	proposal uuid.UUID) error {
	c, err := a.call(w)
	if err != nil {
		return err
	}
	return settled(a.w.Decline(ctx, c, proposal))
}
