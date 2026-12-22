package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/structured"
	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/auxspend"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/chain"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/toolsession"
	"github.com/crewlet/crewlet/internal/workkey"
)

// A busy seat's triage (ADR-0168): a wake the router's fixed rule leaves on
// the inbox ([routeOf]) that is about the run's work or from a lead of the
// seat is described by one cheap model call ([runTriage]) as input, steer,
// request or noise, and the ENGINE decides what follows ([gateOf]): who leads
// the seat from the chart, what a wake owes from its delivery, never from the
// model's words. The package doc's "A busy seat's wake router" holds the rest.

// triageDecision is what the triage says a wake is, the one closed enum its
// submission takes.
type triageDecision string

const (
	// triageInput: information the running work needs.
	triageInput triageDecision = "input"
	// triageSteer: its writer redirects the running work.
	triageSteer triageDecision = "steer"
	// triageRequest: it asks for work of its own.
	triageRequest triageDecision = "request"
	// triageNoise: it asks nothing and adds nothing the running work needs.
	triageNoise triageDecision = "noise"
)

// triageDecisions is the closed set, in the order the submission offers them.
var triageDecisions = []triageDecision{triageInput, triageSteer, triageRequest, triageNoise}

// Valid reports whether d is one of [triageDecisions].
func (d triageDecision) Valid() bool { return slices.Contains(triageDecisions, d) }

// triageVerdict is one triage's answer: a decision and its reason, or why
// there is none (failure), which leaves the wake on the inbox.
type triageVerdict struct {
	decision triageDecision
	reason   string
	failure  string
}

// failed reports a triage that decided nothing.
func (v triageVerdict) failed() bool { return !v.decision.Valid() }

// rule is the verdict as the router's counter names it.
func (v triageVerdict) rule() routeRule {
	switch v.decision {
	case triageInput:
		return ruleTriageInput
	case triageSteer:
		return ruleTriageSteer
	case triageRequest:
		return ruleTriageRequest
	case triageNoise:
		return ruleTriageNoise
	}
	return ruleTriageFailed
}

// triageRounds bounds one triage's model requests: the decision, and one more
// after the engine refused an invalid one. A model that twice ignores a closed
// four-value enum will not take a third telling, and the wake stays.
const triageRounds = 2

// triageTimeout bounds one triage: a harness's cold start and one short
// completion are seconds, so ninety leaves room for a slow vendor and still
// ends inside the router's two-minute backstop ([routeBackstop]).
const triageTimeout = 90 * time.Second

// maxJobTriages is the most wakes one job's triage weighs. Past sixteen other
// messages about one run's work in one job, the work is a conversation that
// belongs in a turn of its own, and every further call would be spent on it.
const maxJobTriages = 16

// triagesPerRead is the most triages one read of the held inbox makes, so a
// read lasts at most four [triageTimeout]s; the rest are weighed next read.
// Four is [sandbox.MaxJobWakes]: a burst no job could hold more of.
const triagesPerRead = sandbox.MaxJobWakes

// maxTriageReasonRunes bounds the reason a triage gives, which only a log
// line carries: a sentence.
const maxTriageReasonRunes = 300

// errTriageUndecided is a triage whose model submitted no decision.
var errTriageUndecided = errors.New("engine: the triage submitted no decision")

// triageDeps is what one triage runs on.
type triageDeps struct {
	provider llm.Provider
	key      string
	host     *toolsession.Host
	fence    func() error
	now      func() time.Time
}

// runTriage is one triage of in on d: one tool, [prompts.TriageTool], under a
// fence minted for the call, within [triageRounds] and [triageTimeout].
func runTriage(ctx context.Context, d triageDeps, in prompts.WakeTriage) (triageVerdict, error) {
	ctx, cancel := context.WithTimeout(ctx, triageTimeout)
	defer cancel()
	if runes := []rune(in.Wake.Text); len(runes) > steer.MaxWakeRunes {
		in.Wake.Cut, in.Wake.Text = in.Wake.Cut+len(runes)-steer.MaxWakeRunes, string(runes[:steer.MaxWakeRunes])
	}
	surf := &triageSurface{}
	_, err := toolloop.Run(ctx, toolloop.Config{
		Provider: d.provider, ProviderKey: d.key, Surface: surf, Host: d.host,
		ServerTitle: in.Seat, MaxRounds: triageRounds, OwnPrompt: true,
		Messages: []llm.Message{{Role: llm.RoleSystem, Content: prompts.WakeTriageSystem},
			{Role: llm.RoleUser, Content: prompts.BuildWakeTriage(provenance.NewBoundary(), in)}},
		TerminateAfter: []string{prompts.TriageTool}, Fence: d.fence, Now: d.now,
	})
	if err != nil {
		return triageVerdict{}, fmt.Errorf("engine: the wake's triage: %w", err)
	}
	v, ok := surf.result()
	if !ok {
		return triageVerdict{}, errTriageUndecided
	}
	return v, nil
}

// triageSurface takes the decision and offers nothing to read.
type triageSurface struct {
	mu      sync.Mutex
	verdict triageVerdict
	got     bool
}

var _ toolloop.Surface = (*triageSurface)(nil)

func (*triageSurface) ToolDefs() []llm.ToolDef {
	enum := make([]string, 0, len(triageDecisions))
	for _, d := range triageDecisions {
		enum = append(enum, string(d))
	}
	return []llm.ToolDef{{Name: prompts.TriageTool, Description: "Submit what kind of message this is.",
		Parameters: map[string]any{"type": "object", "additionalProperties": false,
			"required": []string{"decision", "reason"},
			"properties": map[string]any{
				"decision": map[string]any{"type": "string", "enum": enum},
				"reason":   map[string]any{"type": "string", "maxLength": maxTriageReasonRunes},
			}}}}
}

func (*triageSurface) AnnotationsOf(string) mcp.Annotations { return mcp.Annotations{} }
func (*triageSurface) Phase() string                        { return string(phase.Triage) }

func (s *triageSurface) Admit(name string, _ map[string]any) toolloop.Admitted {
	return func(_ context.Context, call llm.ToolCall) (toolloop.ToolResult, error) {
		var got struct {
			Decision triageDecision `json:"decision"`
			Reason   string         `json:"reason"`
		}
		err := structured.Remarshal(call.Arguments, &got)
		if name != prompts.TriageTool || err != nil || !got.Decision.Valid() {
			return toolloop.ToolResult{Failed: true, Cause: mcp.RefusalInvalid,
				Output: "call " + prompts.TriageTool + " with {\"decision\": one of input, steer, request, " +
					"noise, \"reason\": \"one sentence\"}"}, nil
		}
		reason := strings.TrimSpace(got.Reason)
		if runes := []rune(reason); len(runes) > maxTriageReasonRunes {
			reason = string(runes[:maxTriageReasonRunes])
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.verdict, s.got = triageVerdict{decision: got.Decision, reason: reason}, true
		return toolloop.ToolResult{Output: "received"}, nil
	}
}

func (s *triageSurface) result() (triageVerdict, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.verdict, s.got
}

// triageDepsFor is what handle's triage for run runs on: the role's `triage`
// chain ([phase.Triage]), each member recorded in the auxiliary ledger as the
// running turn's [types.AuxWakeTriage] and charged to the seat's meter, asked
// before each call; this process's tool host; the seat's lease fence.
func (e *Engine) triageDepsFor(ctx context.Context, handle string, run sandbox.PendingRun) (triageDeps, error) {
	company := e.Company()
	if company == nil || company.Org == nil || company.Models == nil || e.sessions == nil {
		return triageDeps{}, errors.New("engine: this node runs no company with models and a tool host")
	}
	role := company.Org.Role(handle)
	if role == nil {
		return triageDeps{}, fmt.Errorf("engine: the chart holds no seat %q", handle)
	}
	walk, err := company.Models.Walk(role, phase.Triage)
	if err != nil {
		return triageDeps{}, err
	}
	members := walk.Members
	seam, _ := e.seamFor(company)
	// ITS SPEND IS THE LEDGER'S ALONE, filed under the parked run's turn and
	// unit of work: it runs while no segment of the turn is open, so no
	// segment's charge to its work item holds it (ADR-0022).
	use := auxspend.Use{Stage: types.AuxStageTurn, Purpose: types.AuxWakeTriage, TurnID: run.TurnID,
		WorkKey: run.WorkKey}
	// THE SEAT'S METER ON THE WRAPPER ALONE: the loop is handed no Budget, or
	// every call would be charged twice.
	if m := e.meterFor(company, handle); m != nil {
		m.observe(ctx)
		use.Budget = m
	}
	if members, err = seam.recordedMembers(role, members, use); err != nil {
		return triageDeps{}, err
	}
	provider, err := chain.New(members, chain.Options{Fleet: walk.Picks,
		Begin: func(key string) func() { return company.Models.Begin(role, phase.Triage, key) }})
	if err != nil {
		return triageDeps{}, err
	}
	return triageDeps{provider: provider, key: members[0].Key, host: e.sessions, fence: e.seatFence(handle),
		now: e.now}, nil
}

// triage is handle's triage of w for run, weighed for rel: a failure is a
// verdict of none, which leaves the wake on the inbox.
func (e *Engine) triage(ctx context.Context, handle string, run sandbox.PendingRun, w steer.Wake,
	rel wakeRelations) triageVerdict {

	deps, err := e.triageDepsFor(ctx, handle, run)
	if err != nil {
		return triageVerdict{failure: err.Error()}
	}
	requester := cmp.Or(run.Requester, run.RequesterLogin)
	v, err := runTriage(ctx, deps, prompts.WakeTriage{Seat: handle, Task: run.TaskDescription,
		Requester: requester, Wake: w, Place: rel.place(), AboutItem: rel.item, AboutWritten: rel.wrote,
		ByLead: rel.lead})
	if err != nil {
		return triageVerdict{failure: err.Error()}
	}
	return v
}

// wakeRelations is why a wake is weighed for a run at all: written in its
// conversation, about its work item, about a record it created or wrote, or by
// somebody who leads the seat; and room, written elsewhere in the chat room
// the run's conversation is in.
type wakeRelations struct{ conversation, item, wrote, lead, room bool }

// place is where the wake was written against the run's conversation, as the
// triage is told it.
func (r wakeRelations) place() prompts.WakePlace {
	switch {
	case r.conversation:
		return prompts.PlaceHere
	case r.room:
		return prompts.PlaceRoom
	}
	return prompts.PlaceElsewhere
}

// relationsOf is o's relations to run on seat handle, wrote whether it is about
// a record the run wrote ([wroteAbout]), the lead [Engine.writesAsLead]'s.
func (e *Engine) relationsOf(ctx context.Context, handle string, run sandbox.PendingRun, o wakeOrigin,
	wrote bool) wakeRelations {

	return wakeRelations{
		conversation: run.ConversationKey != "" && o.conversation == run.ConversationKey,
		item:         sameItem(run.WorkItem, o.item),
		wrote:        wrote,
		lead:         e.writesAsLead(ctx, handle, run, o),
		room: o.room != "" && (run.ConversationKey == o.room ||
			strings.HasPrefix(run.ConversationKey, o.room+":")),
	}
}

// writesAsLead reports whether o writes as a lead of seat handle for run: the
// chart's answer ([ChartAuthority.Leads]), as `steer_turn` decides it, for
// whom o writes as ([wakeOrigin.as]) where that is a seat and o carries no
// login. A chart that cannot tell, a writer that is nobody or a stranger, and
// a write for the run's requester under another pin ([pinApart]) is no.
func (e *Engine) writesAsLead(ctx context.Context, handle string, run sandbox.PendingRun, o wakeOrigin) bool {
	writes := o.as(handle)
	if o.login != "" || writes.Kind != types.ActsAsSeat || pinApart(run, o) {
		return false
	}
	leads, err := ChartAuthorityOf(e).Leads(ctx, writes.Seat, handle)
	return err == nil && leads
}

// sameItem reports whether a and b name one work item, neither empty.
func sameItem(a, b *types.WorkItem) bool {
	return a != nil && b != nil && a.ID != "" && a.Backend == b.Backend && a.ID == b.ID
}

// candidate reports whether a wake [routeOf] left on the inbox for why is one
// the triage weighs, given its relations. ONLY A WAKE THE FIXED RULE LEFT FOR
// ITS WRITER OR ITS WORK: a type the ledger does not key, a schedule's fire,
// one already worked and one with no words stay as they are, with no call.
func candidate(why string, rel wakeRelations) bool {
	switch why {
	case stayNoRequester, stayWriter, stayOtherWork:
		return rel.conversation || rel.item || rel.wrote || rel.lead
	}
	return false
}

// weighed reports whether the triage weighs a [candidate]: the requester's own
// wake about other work, or a lead's (ADR-0168), a turn nobody woke's
// included. A REQUEST RUNS WITH ITS OWN WRITER'S AUTHORITY (ADR-0109), so any
// other writer's is a turn of its own, decided before any model call.
func weighed(why string, rel wakeRelations) bool { return why == stayOtherWork || rel.lead }

// gateAction is what the engine does with a triaged wake.
type gateAction int

const (
	// gateStay: it waits for a turn of its own.
	gateStay gateAction = iota
	// gateJoin: filed on the run's record as a wake item.
	gateJoin
	// gateSteer: filed as its writer's steer note.
	gateSteer
	// gateAbsorb: recorded worked by the running turn, as asking nothing.
	gateAbsorb
)

// wakeFacts is what the engine knows of a wake, never from the triage: whether
// its writer is the run's requester, a lead of the seat (the chart) and a
// person; whether it owes anything; whether it was written in the run's own
// conversation (here); whether it is a person's message to the seat
// ([addressesSeat]); and whether its message can say a running turn took it
// ([receiptOf]).
type wakeFacts struct{ requester, lead, person, owes, here, addresses, marked bool }

// gateOf is the engine's decision on v for a wake of facts (ADR-0168). Only
// the requester's and a lead's are triaged ([weighed]), and any other writer's
// waits whatever v says. Input joins; a steer joins as a note only from a
// person who leads the seat, and is a request otherwise; a request waits;
// noise is absorbed only where [absorbable]; a failure waits.
func gateOf(v triageVerdict, f wakeFacts) gateAction {
	switch {
	case v.failed(), !f.requester && !f.lead:
		return gateStay
	case v.decision == triageInput:
		return gateJoin
	case v.decision == triageSteer && f.lead && f.person:
		return gateSteer
	case v.decision == triageNoise && absorbable(f):
		return gateAbsorb
	}
	return gateStay
}

// absorbable reports noise the running work may absorb: owing nothing, written
// in the run's own conversation, and, a person's message to the seat, one
// whose message says so. NEVER FROM ANOTHER CONVERSATION: the run answers
// nothing there, so the message would be dropped unseen.
func absorbable(f wakeFacts) bool { return !f.owes && f.here && (!f.addresses || f.marked) }

// addressesSeat reports a person's message that addresses the seat: one it
// owes an answer ([owesAnything]: a mention, a direct message, a question put
// to it) or a reply in a thread it follows ([notify.FollowingField]).
func addressesSeat(ev *events.Event, person bool) bool {
	if !person {
		return false
	}
	if owesAnything(ev) {
		return true
	}
	n, ok := events.DataAs[*types.ExternalNotification](ev)
	return ok && n != nil && n.Metadata[notify.FollowingField] != ""
}

// owesAnything reports whether ev asks the seat for anything: an answer its
// delivery would oblige a turn to ([ReplyFor]), an address, or a question put
// to it ([obliges]). Such a wake is never absorbed (ADR-0120).
func owesAnything(ev *events.Event) bool {
	return obliges(ev) || ReplyFor([]*events.Event{ev}).Awaited()
}

// writesAsPerson reports whether o writes as a person toward seat's runs,
// read from whom it writes as ([wakeOrigin.as]): a human seat writing for
// nobody else, carrying no login.
func (e *Engine) writesAsPerson(o wakeOrigin, seat string) bool {
	writes := o.as(seat)
	return o.login == "" && o.workingFor == nil && writes.Kind == types.ActsAsSeat && e.seatIsHuman(writes.Seat)
}

// isRequester reports whether o writes as run's requester, both read in one
// order ([types.ActingAs]), under the run's pin ([pinApart]); never where
// either is nobody or a stranger.
func isRequester(run sandbox.PendingRun, o wakeOrigin) bool {
	writes := o.as(run.AgentHandle)
	return somebody(writes) && writes.Same(runAs(run)) && !pinApart(run, o)
}

// pinApart reports whether o is a write for the seat run works for under
// another pin than the run's ([types.SamePin]), whatever login either carried.
// ONE PIN, ONE TURN (ADR-0109): it is another writer's, never the requester's
// nor a lead's ([Engine.relationsOf]), so it is never triaged into the run. A
// person's own message carries no carrier, and at most what they hold now, so
// it is never apart.
func pinApart(run sandbox.PendingRun, o wakeOrigin) bool {
	writes, runs := o.as(run.AgentHandle), runAs(run)
	return o.workingFor != nil && writes.Kind == types.ActsAsSeat && runs.Kind == types.ActsAsSeat &&
		writes.Seat == runs.Seat && !types.SamePin(writes.Within, runs.Within)
}

// routeMemo is what a router remembers across reads, by job: the wakes
// decided, each wake's triage verdict and how many triages each job made; and,
// by turn and lead, a steer note's wakes whose filing the store did not
// answer, filed as exactly that note again.
type routeMemo struct {
	decided    map[string]map[string]bool
	verdicts   map[string]map[string]triageVerdict
	triaged    map[string]int
	unanswered map[string][]string
}

func newRouteMemo() *routeMemo {
	return &routeMemo{decided: map[string]map[string]bool{}, verdicts: map[string]map[string]triageVerdict{},
		triaged: map[string]int{}, unanswered: map[string][]string{}}
}

func (m *routeMemo) done(job, id string) bool { return m.decided[job][id] }

func (m *routeMemo) mark(job, id string) {
	if m.decided[job] == nil {
		m.decided[job] = map[string]bool{}
	}
	m.decided[job][id] = true
}

func (m *routeMemo) verdict(job, id string) (triageVerdict, bool) {
	v, ok := m.verdicts[job][id]
	return v, ok
}

func (m *routeMemo) keep(job, id string, v triageVerdict) {
	if m.verdicts[job] == nil {
		m.verdicts[job] = map[string]triageVerdict{}
	}
	m.verdicts[job][id] = v
	m.triaged[job]++
}

// prune forgets every job and turn runs no longer holds.
func (m *routeMemo) prune(runs []sandbox.PendingRun) {
	held := func(job string) bool {
		return slices.ContainsFunc(runs, func(run sandbox.PendingRun) bool { return run.LaunchID == job })
	}
	for job := range m.decided {
		if !held(job) {
			delete(m.decided, job)
		}
	}
	for job := range m.verdicts {
		if !held(job) {
			delete(m.verdicts, job)
			delete(m.triaged, job)
		}
	}
	for key := range m.unanswered {
		if !slices.ContainsFunc(runs, func(run sandbox.PendingRun) bool {
			return strings.HasPrefix(key, run.TurnID+"/")
		}) {
			delete(m.unanswered, key)
		}
	}
}

// routeRead is one read's own state: the triages it made and the steers it
// gathered, each run's lead's filed as one note once every wake is weighed,
// and what each run created or wrote, by turn ([Engine.writtenOf]).
type routeRead struct {
	triages int
	steers  []*steerBurst
	wrote   map[string][]types.WrittenRecord
}

// steerBurst is one lead's steer wakes for one run in one read.
type steerBurst struct {
	run   sandbox.PendingRun
	lead  string
	wakes []steer.Wake
}

func (r *routeRead) addSteer(run sandbox.PendingRun, lead string, w steer.Wake) {
	for _, b := range r.steers {
		if b.run.TurnID == run.TurnID && b.lead == lead {
			b.wakes = append(b.wakes, w)
			return
		}
	}
	r.steers = append(r.steers, &steerBurst{run: run, lead: lead, wakes: []steer.Wake{w}})
}

// Why a triaged wake stays, beside [routeOf]'s, as seat_wake_left_queued says.
const (
	stayTriageSpent = "triage_spent"  // the job weighed [maxJobTriages] already
	stayNotLead     = "not_lead"      // a steer from somebody who does not lead the seat
	stayOwes        = "owes"          // noise that owes an answer, so never absorbed
	stayElsewhere   = "elsewhere"     // noise from another conversation, so never absorbed
	stayUnmarked    = "unmarked"      // a person's noise whose message cannot say it was absorbed
	stayRequest     = "request"       // asks for work of its own
	stayNotesSpent  = "notes_spent"   // the turn took every note it takes
	stayNoLedger    = "no_ledger"     // no completion ledger to record it worked in
	stayUndecided   = "triage_failed" // the triage decided nothing
)

// triageRun weighs ev, which [routeOf] left on the inbox for run and which is a
// [candidate] for rel it [weighed], and acts on the gate's decision: a verdict
// asked once per wake and job, within the job's and the read's bounds, kept for
// every later read. A steer is gathered into read, filed after it ([Engine.fileSteers]).
func (e *Engine) triageRun(ctx context.Context, handle string, run sandbox.PendingRun, ev *events.Event,
	o wakeOrigin, rel wakeRelations, memo *routeMemo, read *routeRead) {

	id, job := ev.ID.String(), run.LaunchID
	w, ok := e.wakeFor(handle, ev, o)
	if !ok {
		memo.mark(job, id)
		e.noteRouted(ctx, handle, run, id, routeLeftQueued, ruleNone, stayNoWords, nil)
		return
	}
	var err error
	if w.Earlier, err = e.runSteers.earlierRuns(ctx, handle, id); err != nil {
		log.WarnContext(ctx, "seat_wake_not_filed", "seat", handle, "turn_id", run.TurnID, "wake_id", id,
			"error", err.Error(), "detail", "the completion ledger could not be read for an earlier run of the "+
				"message; the next read weighs the wake again")
		return
	}
	w = e.stamped(w, run, o, func(wakeOrigin) bool { return rel.lead })
	writes, person := o.as(handle), e.writesAsPerson(o, handle)
	requester := isRequester(run, o)
	v, known := memo.verdict(job, id)
	if !known {
		switch {
		case memo.triaged[job] >= maxJobTriages:
			memo.mark(job, id)
			e.noteRouted(ctx, handle, run, id, routeLeftQueued, ruleNone, stayTriageSpent, nil)
			return
		case read.triages >= triagesPerRead:
			return
		}
		read.triages++
		v = e.triage(ctx, handle, run, w, rel)
		memo.keep(job, id, v)
		e.noteTriaged(ctx, handle, run, id, v)
	}
	_, marked := receiptOf(ev)
	facts := wakeFacts{requester: requester, lead: rel.lead, person: person, owes: owesAnything(ev),
		here: rel.conversation, addresses: addressesSeat(ev, person), marked: marked}
	switch gateOf(v, facts) {
	case gateJoin:
		e.fileJoin(ctx, handle, run, w, memo)
	case gateSteer:
		read.addSteer(run, writes.Seat, w)
	case gateAbsorb:
		e.absorbWake(ctx, handle, run, w, ev, facts.addresses, memo)
	default:
		why := stayRequest
		switch {
		case v.failed():
			why = stayUndecided
		case v.decision == triageSteer:
			why = stayNotLead
		case v.decision == triageNoise && !facts.here:
			why = stayElsewhere
		case v.decision == triageNoise && facts.owes:
			why = stayOwes
		case v.decision == triageNoise:
			why = stayUnmarked
		}
		memo.mark(job, id)
		e.noteRouted(ctx, handle, run, id, routeLeftQueued, v.rule(), why, nil)
		e.tellWaiting(ctx, handle, ev, id, facts.person)
	}
}

// fileJoin files input w on run's record for its job, as the fixed rule's
// joins are: decided on an answer, refused for the job on a refusal, asked
// again on none.
func (e *Engine) fileJoin(ctx context.Context, handle string, run sandbox.PendingRun, w steer.Wake,
	memo *routeMemo) {

	const rule = ruleTriageInput

	err := e.runSteers.fileWake(ctx, run.TurnID, run.LaunchID, w)
	switch {
	case err == nil:
		memo.mark(run.LaunchID, w.ID)
		e.noteRouted(ctx, handle, run, w.ID, routeJoined, rule, "", nil)
	case errors.Is(err, sandbox.ErrWakeClosed), errors.Is(err, sandbox.ErrWakesSpent),
		errors.Is(err, sandbox.ErrWakeTooLarge):
		// NEVER AGAIN FOR THIS JOB: the record said no, and its delivery
		// runs as a turn of its own after the run.
		memo.mark(run.LaunchID, w.ID)
		e.noteRouted(ctx, handle, run, w.ID, routeRefused, rule, stayRefused, err)
	default:
		// THE STORE DID NOT ANSWER: undecided, so the next read asks again.
		log.WarnContext(ctx, "seat_wake_not_filed", "seat", handle, "turn_id", run.TurnID,
			"wake_id", w.ID, "error", err.Error(),
			"detail", "the run's record could not be reached; the next read files the wake again")
	}
}

// absorbWake records noise owing nothing worked by run's turn ([runSteers.took],
// under [absorbedKey]), so its delivery is skipped `absorbed` naming the turn;
// mark says it is a person's message to the seat, whose receipt says so first.
// A ledger or receipt that did not take it leaves it undecided, asked again
// next read.
func (e *Engine) absorbWake(ctx context.Context, handle string, run sandbox.PendingRun, w steer.Wake,
	ev *events.Event, mark bool, memo *routeMemo) {

	if e.runSteers.completions == nil {
		memo.mark(run.LaunchID, w.ID)
		e.noteRouted(ctx, handle, run, w.ID, routeLeftQueued, ruleTriageNoise, stayNoLedger, nil)
		return
	}
	// A PERSON'S MESSAGE TO THE SEAT, ITS RECEIPT FIRST: one that cannot say
	// it was absorbed (gone, or keeping the seat none) waits for its own turn.
	if mark {
		switch err := e.markTaken(ctx, handle, run.TurnID, chatlet.TakenAbsorbed, w); {
		case errors.Is(err, chatlet.ErrNotFound):
			memo.mark(run.LaunchID, w.ID)
			e.noteRouted(ctx, handle, run, w.ID, routeLeftQueued, ruleTriageNoise, stayUnmarked, nil)
			e.tellWaiting(ctx, handle, ev, w.ID, true)
			return
		case err != nil:
			log.WarnContext(ctx, "seat_wake_not_absorbed", "seat", handle, "turn_id", run.TurnID,
				"wake_id", w.ID, "error", err.Error(),
				"detail", "its message's receipt could not say so; the next read asks again")
			return
		}
	}
	if err := e.runSteers.took(ctx, handle, run.TurnID, absorbedKey, w); err != nil {
		log.WarnContext(ctx, "seat_wake_not_absorbed", "seat", handle, "turn_id", run.TurnID, "wake_id", w.ID,
			"error", err.Error(), "detail", "the completion ledger did not record it; the next read asks again")
		return
	}
	memo.mark(run.LaunchID, w.ID)
	e.runSteers.handOver(ctx, handle, run.TurnID, chatlet.TakenAbsorbed, w)
	e.noteRouted(ctx, handle, run, w.ID, routeAbsorbed, ruleTriageNoise, "", nil)
}

// steerNoteNamespace derives a lead's steer note's id from its turn and the
// wakes it was filed from, so a filing made again is the same note.
var steerNoteNamespace = uuid.MustParse("3c9e1f4a-7b2d-5c8e-9a1f-4e6d2b8c0a73")

// fileSteers files each lead's steer burst gathered in read ([Engine.fileSteer]).
func (e *Engine) fileSteers(ctx context.Context, handle string, read *routeRead, memo *routeMemo) {
	for _, b := range read.steers {
		e.fileSteer(ctx, handle, b, memo)
	}
}

// fileSteer files b as ONE note of its lead's (ADR-0067's seal and bounds): its
// wakes oldest first, as many as fit [steer.MaxNoteRunes], the rest left for
// the next. NOT WHILE A NOTE OF THE LEAD'S WAITS UNREAD on the record: a sealed
// note is never rewritten, and one a harness may already hold cannot be, so a
// burst arriving then waits and becomes the next note. A note full of the
// turn's waiting notes waits too; past the turn's note cap the wakes stay. An
// accepted note claims its wakes there ([runSteers.took], [steeredKey]): a
// note on a running turn's record is read by its run or its review.
func (e *Engine) fileSteer(ctx context.Context, handle string, b *steerBurst, memo *routeMemo) {
	run := b.run
	if e.runSteers.completions == nil {
		// NO NOTE IT COULD NOT CLAIM: its message would run again after it.
		for _, w := range b.wakes {
			memo.mark(run.LaunchID, w.ID)
			e.noteRouted(ctx, handle, run, w.ID, routeLeftQueued, ruleTriageSteer, stayNoLedger, nil)
		}
		return
	}
	if e.runSteers.leadNoteWaits(run, b.lead) {
		log.DebugContext(ctx, "seat_wake_steer_held", "seat", handle, "turn_id", run.TurnID, "lead", b.lead,
			"detail", "a note of the lead's waits unread; these join the next")
		return
	}
	wakes := slices.Clone(b.wakes)
	slices.SortStableFunc(wakes, func(x, y steer.Wake) int { return x.At.Compare(y.At) })
	key := run.TurnID + "/" + b.lead
	if ids := memo.unanswered[key]; ids != nil {
		again := slices.DeleteFunc(slices.Clone(wakes), func(w steer.Wake) bool { return !slices.Contains(ids, w.ID) })
		if len(again) == len(ids) {
			wakes = again
		}
		delete(memo.unanswered, key)
	}
	text, took := steerText(wakes[:oneAnswer(wakes)])
	wakes = wakes[:took]
	if strings.TrimSpace(text) == "" {
		for _, w := range wakes {
			memo.mark(run.LaunchID, w.ID)
			e.noteRouted(ctx, handle, run, w.ID, routeLeftQueued, ruleTriageSteer, stayNoWords, nil)
		}
		return
	}
	ids := make([]string, 0, len(wakes))
	for _, w := range wakes {
		ids = append(ids, w.ID)
	}
	note := steer.Note{ID: uuid.NewSHA1(steerNoteNamespace, []byte(run.TurnID+"/"+strings.Join(ids, "/"))).String(),
		Text: text, By: b.lead, ByKind: iam.ActorHuman, At: wakes[len(wakes)-1].At}
	note.Owes = burstOwes(wakes)
	filed, err := e.runSteers.File(ctx, run.TurnID, note)
	if err != nil {
		memo.unanswered[key] = ids
		log.WarnContext(ctx, "seat_wake_not_filed", "seat", handle, "turn_id", run.TurnID, "note_id", note.ID,
			"error", err.Error(), "detail", "the run's record could not be reached; the next read files the "+
				"lead's note again")
		return
	}
	switch filed.Status {
	case steer.StatusAccepted:
		for _, w := range wakes {
			if err := e.runSteers.took(ctx, handle, run.TurnID, steeredKey, w); err != nil {
				log.WarnContext(ctx, "steer_wake_unclaimed", "turn_id", run.TurnID, "wake_id", w.ID,
					"error", err.Error(), "detail", "the lead's note was filed, and the completion ledger did "+
						"not record its message worked: that message also runs as a turn of its own")
			}
			e.runSteers.seeThrough(ctx, handle, w)
			e.runSteers.handOver(ctx, handle, run.TurnID, chatlet.TakenJoined, w)
			memo.mark(run.LaunchID, w.ID)
			e.noteRouted(ctx, handle, run, w.ID, routeJoined, ruleTriageSteer, "", nil)
		}
	case steer.StatusFull:
		log.DebugContext(ctx, "seat_wake_steer_held", "seat", handle, "turn_id", run.TurnID, "lead", b.lead,
			"detail", "the turn holds as many unread notes as it takes; the lead's waits for the next read")
	default:
		why := stayNotesSpent
		if filed.Status == steer.StatusClosed {
			why = stayRefused
		}
		for _, w := range wakes {
			memo.mark(run.LaunchID, w.ID)
			e.noteRouted(ctx, handle, run, w.ID, routeRefused, ruleTriageSteer, why,
				fmt.Errorf("the run's record answered %s", filed.Status))
		}
	}
}

// steerText is wakes' words joined as one note, oldest first, and how many of
// wakes it holds: whole wakes while they fit [steer.MaxNoteRunes], and the
// first alone, cut and saying how much more is where it was written, where it
// does not fit even alone.
func steerText(wakes []steer.Wake) (string, int) {
	const sep = "\n\n"
	var parts []string
	runes := 0
	for _, w := range wakes {
		text := strings.TrimSpace(w.Text)
		n := utf8.RuneCountInString(text)
		if len(parts) > 0 {
			n += len(sep)
		}
		if runes+n <= steer.MaxNoteRunes {
			parts, runes = append(parts, text), runes+n
			continue
		}
		if len(parts) == 0 {
			whole := []rune(text)
			tail := func(left int) string {
				return sep + "(" + strconv.Itoa(left) + " more characters of this message are where it was written.)"
			}
			keep := steer.MaxNoteRunes - utf8.RuneCountInString(tail(len(whole)))
			return string(whole[:keep]) + tail(len(whole)-keep), 1
		}
		break
	}
	return strings.Join(parts, sep), len(parts)
}

// leadNoteWaits reports whether a note lead filed waits on run's record for a
// step to read it: every person's note unread, but one a hook's live serve
// handed to run's job, as the record counts what waits.
func (s *runSteers) leadNoteWaits(run sandbox.PendingRun, lead string) bool {
	for _, n := range run.Steer.Notes {
		if n.IsWake() || n.For != "" || n.LateCall != nil || !n.Waiting() {
			continue
		}
		if live, ok := n.LiveServe(); ok && live.Launch == run.LaunchID {
			continue
		}
		if note, ok := s.open(run.TurnID, n); ok && note.By == lead {
			return true
		}
	}
	return false
}

// took records w worked by turnID's turn in the completion ledger: mark of each
// of its triggers first, then every key its delivery is dropped by, as a claim
// records a read wake ([runSteers.claim]). Record is a create, so a repeat
// changes nothing; the first key not taken is the error.
func (s *runSteers) took(ctx context.Context, handle, turnID string, mark func(string) string, w steer.Wake) error {
	at := s.now().UTC()
	keys := make([]string, 0, len(w.Triggers)+len(w.Keys))
	for _, trigger := range w.Triggers {
		keys = append(keys, mark(trigger))
	}
	for _, key := range append(keys, w.Keys...) {
		if err := s.completions.Record(ctx, handle, key, turnID, at); err != nil {
			return err
		}
	}
	return nil
}

// handOver tells the queued line w's deliveries went to turnID's running work,
// taken as as ([runSteers.handedOver]).
func (s *runSteers) handOver(ctx context.Context, handle, turnID string, as chatlet.Taken, w steer.Wake) {
	if s.handedOver != nil {
		s.handedOver(context.WithoutCancel(ctx), handle, tookWakes{turn: turnID, as: as, wakes: []steer.Wake{w}})
	}
}

// steeredKey is the completion-ledger mark of a delivery filed as its lead's
// steer note on a running turn ([skipSteered]).
func steeredKey(trigger string) string { return workkey.Derive([]string{"wake-steered", trigger}) }

// absorbedKey is the completion-ledger mark of a delivery a running turn's
// triage absorbed ([skipTriaged]).
func absorbedKey(trigger string) string { return workkey.Derive([]string{"wake-absorbed", trigger}) }

// steeredReason is a steered skip's reason, naming the turn where the ledger does.
func steeredReason(turnID string) string {
	return "its writer leads the seat, and it was filed as their steer note on " + runningTurn(turnID) +
		": the turn's agent_turn_steered record says what became of it"
}

// triagedReason is a triaged skip's reason, naming the turn where the ledger does.
func triagedReason(turnID string) string {
	return "the triage of " + runningTurn(turnID) + " found it asks nothing and adds nothing that work needs"
}

// runningTurn names turnID as a skip's reason does.
func runningTurn(turnID string) string {
	if turnID == "" {
		return "a running turn"
	}
	return "running turn " + turnID
}

// noteTriaged says one triage's verdict (seat_wake_triaged), at WARN for one
// that decided nothing, once per wake and job since the verdict is kept.
func (e *Engine) noteTriaged(ctx context.Context, handle string, run sandbox.PendingRun, wakeID string,
	v triageVerdict) {

	if v.failed() {
		log.WarnContext(ctx, "seat_wake_triaged", "seat", handle, "turn_id", run.TurnID, "job", run.LaunchID,
			"wake_id", wakeID, "decision", "", "error", v.failure,
			"detail", "the triage decided nothing, so the wake waits for a turn of its own")
		return
	}
	log.InfoContext(ctx, "seat_wake_triaged", "seat", handle, "turn_id", run.TurnID, "job", run.LaunchID,
		"wake_id", wakeID, "decision", string(v.decision), "reason", v.reason)
}

// burstOwes is what a note filed from wakes owes, as [steer.Note.Owes] holds
// it: the answer they owe ([oneAnswer] holds them to one), "" for none.
func burstOwes(wakes []steer.Wake) string {
	if reply := owedBy(wakes); reply.Awaited() {
		return reply.String()
	}
	return ""
}

// oneAnswer is how many of wakes, oldest first, one note holds owing at most
// [steer.MaxNoteAnswers]: up to the first wake that would owe another surface
// or item, which waits for the next note. Never none: one wake owes one answer.
func oneAnswer(wakes []steer.Wake) int {
	for n := 1; n < len(wakes); n++ {
		if len(owedBy(wakes[:n+1]).Owed()) > steer.MaxNoteAnswers {
			return n
		}
	}
	return len(wakes)
}

// owedBy is every answer wakes owe, one per surface or item ([turn.Reply.With]).
func owedBy(wakes []steer.Wake) turn.Reply {
	reply := turn.NoReply()
	for _, w := range wakes {
		if owed := turn.ParseReply(w.Owes); w.Owes != "" && owed.Valid() {
			reply = reply.With(owed)
		}
	}
	return reply
}
