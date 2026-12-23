package engine

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/auxspend"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/textcut"
)

// A seat set to `sandbox.concurrency: auto` decides what it takes on while it
// works (ADR-0169). A delivery that would start a turn beside its working runs,
// related to none of them ([Engine.beside]), is put to the seat's `intake`
// chain as one closed decision: start it now, finish first, or keep what is
// left of its usage for the running work. One that waits is set aside under
// [sandbox.AnyRunKey] and weighed again each time a run stops working, until
// every run that worked when it was first weighed has: then it starts. A
// decision that cannot be made goes by the count of the seat's runs, as `fixed`
// does ([undecidedFits]). The engine words what a waiting person is told; the
// model's reason reaches a log line alone. A meet's call is the same question
// (meetintake.go).

// intakeDecision is what a seat decides of new work, the one closed enum its
// submission takes.
type intakeDecision string

const (
	// intakeNow: it starts now, beside what is running.
	intakeNow intakeDecision = "now"
	// intakeFinishFirst: it waits while the seat finishes what it works on.
	intakeFinishFirst intakeDecision = "finish_first"
	// intakeSaveUsage: it waits, so the running work has what is left of the
	// seat's usage.
	intakeSaveUsage intakeDecision = "save_usage"
)

// intakeDecisions is the closed set, in the order the submission offers them.
var intakeDecisions = []intakeDecision{intakeNow, intakeFinishFirst, intakeSaveUsage}

// Valid reports whether d is one of [intakeDecisions].
func (d intakeDecision) Valid() bool { return slices.Contains(intakeDecisions, d) }

// rule is the decision as the router's counter names it.
func (d intakeDecision) rule() routeRule {
	switch d {
	case intakeNow:
		return ruleIntakeNow
	case intakeFinishFirst:
		return ruleIntakeFinishFirst
	case intakeSaveUsage:
		return ruleIntakeSaveUsage
	}
	return ruleIntakeFailed
}

// maxIntakeWork is how many of a delivery's messages the decision is shown, the
// newest: a burst past eight is one conversation whose end says what it asks.
const maxIntakeWork = 8

// maxIntakeWords is how many bytes of one task's words the decision is shown,
// about what a waking message shows of itself ([steer.MaxWakeRunes]): what the
// work is, not how to do it.
const maxIntakeWords = 1000

// finishesFirstLine and savesUsageLine are why a message waits that its seat
// chose not to start yet, as its writer is told it beside the seat's name.
const (
	finishesFirstLine = "is finishing its current work first; this runs after it"
	savesUsageLine    = "is keeping what is left of its usage for its current work; this runs after it"
)

// intake is [Dispatcher.Intake]: whether handle's seat takes evs on now, an
// answer naming no key, or lets them wait for its runs. What it lets start is
// not weighed again, whatever hands it back ([intakeMemo]).
func (e *Engine) intake(ctx context.Context, handle string, evs []*events.Event) besideAnswer {
	at := e.takesOn(ctx, handle, evs)
	if at.Key == "" {
		e.intakes.start(handle, wakeIDsOf(evs))
	}
	return at
}

// takesOn is what handle's seat does with evs as it stands. A RUN THAT STOPS
// WHILE THE SEAT DECIDES hands back what this then sets aside (internal/queue),
// so nothing waits on a run that has gone.
func (e *Engine) takesOn(ctx context.Context, handle string, evs []*events.Event) besideAnswer {
	rt := e.sandbox.Load()
	if rt == nil {
		return besideAnswer{}
	}
	count := rt.coordinator.SeatCount(handle)
	if count.Holding == 0 && count.Waiting == 0 {
		return besideAnswer{}
	}
	// PINNED, so the seat that decides is the one the question is about: a
	// revision may remove it between two reads.
	company := e.Company()
	if count.Holding == 0 || !decidesIntake(company, handle) || calledIntoMeet(evs) {
		return besideAnswer{Rule: ruleNone}
	}
	return e.weighIntake(ctx, company, handle, evs)
}

// decidesIntake reports whether handle's seat of company decides for itself
// what it takes on while it works ([org.RoleSandbox.DecidesIntake]).
func decidesIntake(company *Company, handle string) bool {
	if company == nil || company.Org == nil {
		return false
	}
	seat := company.Org.AgentSeatByHandle(handle)
	return seat != nil && seat.Sandbox.DecidesIntake()
}

// calledIntoMeet reports whether evs hold a meet's wake: its caller was told the
// seat joins, and the meet holds its room, so nothing is left to decide.
func calledIntoMeet(evs []*events.Event) bool {
	return slices.ContainsFunc(evs, func(ev *events.Event) bool {
		return ev != nil && (ev.Type == types.MeetStartType || ev.Type == types.MeetMessageType)
	})
}

// weighIntake is what handle's working seat, of company, does with evs: asked
// only where nothing it decided before settles it.
func (e *Engine) weighIntake(ctx context.Context, company *Company, handle string,
	evs []*events.Event) besideAnswer {

	runs, err := e.workingRuns(ctx, handle)
	ids, partition, working := wakeIDsOf(evs), notify.KeyOf(evs[0]), turnsOf(runs)
	if err != nil {
		e.noteIntake(ctx, handle, slog.Any("wake_ids", ids), working, "", "", err)
		return besideAnswer{Rule: ruleIntakeFailed}
	}
	if len(working) == 0 {
		return besideAnswer{Rule: ruleNone}
	}
	switch e.intakes.next(handle, ids, partition, working) {
	case intakeDue:
		return besideAnswer{Rule: ruleIntakeDue}
	case intakeUnchanged:
		return besideAnswer{Key: sandbox.AnyRunKey, Again: true}
	case intakeRegroup:
		e.handBackIntakes(ctx, handle, "a newer message came behind a waiting one, so both are weighed as one")
		return besideAnswer{Key: sandbox.AnyRunKey, Again: true}
	case intakeSpent:
		return e.putOff(handle, ruleIntakeSpent)
	}
	decision, reason, err := e.askIntake(ctx, handle, e.workIntake(ctx, company, handle, evs, runs))
	e.noteIntake(ctx, handle, slog.Any("wake_ids", ids), working, decision, reason, err)
	at, starts := besideAnswer{Rule: decision.rule()}, decision == intakeNow
	if err != nil {
		starts = undecidedFits(company, handle, len(working))
	}
	if !starts {
		e.intakes.wait(handle, ids, partition, working)
		at = e.putOff(handle, decision.rule())
	}
	at.Asked = true
	return at
}

// undecidedFits reports whether handle's seat of company, at work on working runs,
// takes on what nobody decided about: as one at [org.ConcurrencyFixed] would, up to
// the number it names, else the default. So a model that is down leaves a seat no
// number limits at two runs, never at whatever its node has room for.
func undecidedFits(company *Company, handle string, working int) bool {
	runs, limited := company.Org.AgentSeatByHandle(handle).Sandbox.ConcurrentRuns()
	if !limited {
		runs = org.DefaultMaxConcurrentRuns
	}
	return working < runs
}

// putOff is the answer for work just recorded as waiting by the choice of
// handle's seat, by rule. THE SETTING IS READ AFTER THE RECORD: a revision that
// ends the choice hands back the work it finds recorded ([Engine.releaseIntakes]),
// so one published while the seat decided either finds this or is seen here, and
// the work starts.
func (e *Engine) putOff(handle string, rule routeRule) besideAnswer {
	if !decidesIntake(e.Company(), handle) {
		return besideAnswer{Rule: ruleNone}
	}
	return besideAnswer{Key: sandbox.AnyRunKey, Rule: rule}
}

// workingRuns is every run of handle's seat in [sandbox.Holding], in the order
// they started.
func (e *Engine) workingRuns(ctx context.Context, handle string) ([]sandbox.PendingRun, error) {
	if e.runSteers == nil {
		return nil, nil
	}
	listed, err := e.runSteers.store.ListActiveForSeat(ctx, handle)
	if err != nil {
		return nil, fmt.Errorf("engine: reading %s's runs: %w", handle, err)
	}
	runs := slices.DeleteFunc(slices.Clone(listed), func(run sandbox.PendingRun) bool {
		return !slices.Contains(sandbox.Holding, run.Status)
	})
	slices.SortFunc(runs, func(a, b sandbox.PendingRun) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.TurnID, b.TurnID))
	})
	return runs, nil
}

// turnsOf is the turn ids of runs, sorted.
func turnsOf(runs []sandbox.PendingRun) []string {
	out := make([]string, 0, len(runs))
	for _, run := range runs {
		out = append(out, run.TurnID)
	}
	slices.Sort(out)
	return out
}

// askIntake asks handle's seat what in puts to it, in the seat's own harness
// home. Its spend is recorded as [types.AuxIntake], of no turn: what it weighs
// has none yet, and may wait hours for one.
func (e *Engine) askIntake(ctx context.Context, handle string, in prompts.Intake) (intakeDecision, string, error) {
	deps, err := e.decisionDepsFor(handle, auxspend.Use{Stage: types.AuxStageBackground,
		Purpose: types.AuxIntake})
	if err != nil {
		return "", "", err
	}
	decision, reason, err := decide(llm.WithSeat(ctx, handle), deps, closedDecision[intakeDecision]{
		seat: handle, tool: prompts.IntakeTool, says: "Submit what the seat decides.",
		answers: intakeDecisions, system: in.Contract(),
		user: prompts.BuildIntake(provenance.NewBoundary(), in),
	})
	if err != nil {
		return "", "", fmt.Errorf("engine: the seat's intake: %w", err)
	}
	return decision, reason, nil
}

// intakeOf is what every decision of a working seat of company is made from,
// before what is put to it. EVERY RUNNING TASK'S WORDS are in it, whoever they
// are from: they reach one call whose only answer is a closed decision, so none
// of one requester's words can reach another (ADR-0109).
func (e *Engine) intakeOf(ctx context.Context, company *Company, handle string,
	runs []sandbox.PendingRun) prompts.Intake {

	now, seat := e.now(), company.Org.AgentSeatByHandle(handle)
	atOnce, _ := seat.Sandbox.ConcurrentRuns()
	in := prompts.Intake{Seat: handle, AtOnce: atOnce}
	for _, run := range runs {
		in.Runs = append(in.Runs, prompts.IntakeRun{Task: textcut.Ellipsis(run.TaskDescription, maxIntakeWords),
			Age: spokenAge(run.CreatedAt, now), For: cmp.Or(run.Requester, run.RequesterLogin), Item: itemOf(run)})
	}
	in.Budgets, in.BudgetsUnread = e.intakeBudgets(ctx, company, handle, now)
	in.Plans = intakePlans(chainAgents(company, seat), now)
	return in
}

// workIntake is what the decision on evs is made from.
func (e *Engine) workIntake(ctx context.Context, company *Company, handle string, evs []*events.Event,
	runs []sandbox.PendingRun) prompts.Intake {

	in, now := e.intakeOf(ctx, company, handle, runs), e.now()
	in.Earlier = max(len(evs)-maxIntakeWork, 0)
	for _, ev := range evs[in.Earlier:] {
		in.New = append(in.New, e.intakeWork(ctx, handle, ev, now))
	}
	return in
}

// intakeWork is ev as the decision is shown it: a message with its writer and
// how they stand to the seat, or, for work no message brought, what the turn it
// would start is asked.
func (e *Engine) intakeWork(ctx context.Context, handle string, ev *events.Event, now time.Time) prompts.IntakeWork {
	work := prompts.IntakeWork{Age: spokenAge(ev.Timestamp, now)}
	if n, ok := events.DataAs[*types.ExternalNotification](ev); ok && n != nil {
		o := e.originOf(handle, ev)
		if w, ok := e.wakeFor(handle, ev, o); ok {
			seat := sandbox.PendingRun{AgentHandle: handle}
			w = e.stamped(w, seat, o, func(o wakeOrigin) bool { return e.writesAsLead(ctx, handle, seat, o) })
			if runes := []rune(w.Text); len(runes) > steer.MaxWakeRunes {
				w.Text, w.Cut = string(runes[:steer.MaxWakeRunes]), len(runes)-steer.MaxWakeRunes
			}
			work.Message = &w
			return work
		}
	}
	for _, part := range turnAskFor(e.notifyPrompts(), e.liveParties(), handle, []*events.Event{ev}) {
		work.Lead = textcut.Ellipsis(part.Lead, maxIntakeWords)
		work.Text, work.Label = textcut.Ellipsis(part.Text, maxIntakeWords), part.Label
	}
	return work
}

// intakeBudgets is every capped token window of handle's seat and of the
// company as the fleet's counters stand, and whether any could not be read.
func (e *Engine) intakeBudgets(ctx context.Context, company *Company, handle string,
	now time.Time) (out []prompts.IntakeBudget, unread bool) {

	m := e.meterFor(company, handle)
	if m == nil {
		return nil, false
	}
	windows := m.windows()
	for _, scope := range []struct {
		name    string
		caps    coord.Caps
		company bool
	}{{m.agentScope, m.basis.seat, false}, {coord.OrgScope, m.basis.org, true}} {
		if len(scope.caps) == 0 {
			continue
		}
		usage, err := m.budgets.Used(ctx, scope.name, windows)
		if err != nil {
			log.WarnContext(ctx, "seat_intake_budget_unread", "seat", handle, "scope", scope.name,
				"error", err.Error(), "detail", "the seat decides without this budget's figures")
			unread = true
			continue
		}
		for _, p := range period.Periods {
			if limit, capped := scope.caps[p]; capped {
				w := usage.In(p)
				out = append(out, prompts.IntakeBudget{Company: scope.company, Period: string(p), Used: w.Used,
					Limit: limit, Left: spokenLeft(w.Window.End, now)})
			}
		}
	}
	return out, unread
}

// intakePlans is each sign-in of agents, the chain a seat's runs launch on, in
// its order, with the limits this node last heard of it.
func intakePlans(agents []*harness.Provider, now time.Time) []prompts.IntakePlan {
	var out []prompts.IntakePlan
	at := map[harness.SignInID]int{}
	for _, agent := range agents {
		i, seen := at[agent.SignInID()]
		if !seen {
			i = len(out)
			at[agent.SignInID()] = i
			out = append(out, prompts.IntakePlan{Harness: agent.Harness(),
				Limits: intakeLimits(agent.Plan().State(now), now)})
		}
		if model := agent.ModelArgument(); model != "" && !slices.Contains(out[i].Models, model) {
			out[i].Models = append(out[i].Models, model)
		}
	}
	return out
}

// intakeLimits is every limit window of state as it stands at now: each its
// harness reported, and each the sign-in sits out that no reading names.
func intakeLimits(state harness.PlanState, now time.Time) []prompts.IntakeLimit {
	var out []prompts.IntakeLimit
	for _, l := range state.Limits {
		r := l.At(now)
		out = append(out, prompts.IntakeLimit{Window: string(r.Window), Model: r.Model, Hours: r.Hours,
			Reached: r.State == llm.LimitReached, Used: r.Used, Left: spokenLeft(r.ResetsAt, now),
			Seen: spokenAge(l.Seen, now)})
	}
	for _, s := range state.SittingOut {
		i := slices.IndexFunc(out, func(l prompts.IntakeLimit) bool {
			return llm.LimitReading{Window: llm.LimitWindow(l.Window), Model: l.Model}.SitsOut(s.Window, s.Of, s.Model)
		})
		if i >= 0 {
			out[i].Reached = true
			continue
		}
		ends := s.ResetsAt
		if ends.IsZero() {
			ends = s.Until
		}
		out = append(out, prompts.IntakeLimit{Window: string(s.Window), Model: s.Model, Reached: true,
			Left: spokenLeft(ends, now), Seen: spokenAge(s.Since, now)})
	}
	return out
}

// spokenAge is how long before now at was, in words, "" where at is unknown.
func spokenAge(at, now time.Time) string {
	if at.IsZero() {
		return ""
	}
	return statelog.SpokenSpan(max(now.Sub(at).Round(time.Second), time.Second))
}

// spokenLeft is how long after now ends is, in words, "" where it is unknown or
// past.
func spokenLeft(ends, now time.Time) string {
	if ends.IsZero() || !ends.After(now) {
		return ""
	}
	return statelog.SpokenWait(ends.Sub(now))
}

// noteIntake says one decision of what was put to the seat
// (seat_intake_decided), at WARN for one nobody made ([undecidedFits]).
func (e *Engine) noteIntake(ctx context.Context, handle string, what slog.Attr, working []string,
	decision intakeDecision, reason string, err error) {

	if err != nil {
		log.WarnContext(ctx, "seat_intake_decided", "seat", handle, what, "working", working,
			"decision", "", "error", err.Error(), "detail", "whether the seat takes this on could not be "+
				"decided, so it goes by how many runs it has, as with concurrency fixed")
		return
	}
	log.InfoContext(ctx, "seat_intake_decided", "seat", handle, what, "working", working,
		"decision", string(decision), "reason", reason)
}

// handBackIntakes hands back the mail that waits by the choice of handle's
// seat, to be weighed again.
func (e *Engine) handBackIntakes(ctx context.Context, handle, why string) {
	rt := e.sandbox.Load()
	if rt == nil {
		return
	}
	n, err := rt.coordinator.HandBack(ctx, handle, sandbox.AnyRunKey)
	if err != nil {
		log.WarnContext(ctx, "seat_intake_hand_back_failed", "seat", handle, "error", err.Error(),
			"detail", "it goes on waiting until one of the seat's runs stops working")
		return
	}
	log.DebugContext(ctx, "seat_intake_handed_back", "seat", handle, "deliveries", n, "detail", why)
}

// releaseIntakes hands back what waits by the choice of a seat that the company
// now published no longer lets decide: nothing else would start it before one
// of the seat's runs stops working.
func (e *Engine) releaseIntakes(ctx context.Context) {
	for _, handle := range e.intakes.waiting() {
		if !decidesIntake(e.Company(), handle) {
			e.handBackIntakes(ctx, handle, "the seat's sandbox.concurrency is no longer auto")
		}
	}
}
