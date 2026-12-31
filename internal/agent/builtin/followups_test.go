package builtin_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
)

// followUpsAt is the instant every follow-up case here is judged at.
var followUpsAt = time.Date(2031, 4, 14, 8, 0, 0, 0, time.UTC)

// followUpLedger is the engine's follow-up book as the cases see it: what each
// call asked of it, answered applied.
type followUpLedger struct {
	mu        sync.Mutex
	set       []executordomain.NewFollowUp
	cancelled []string
	by        []iam.Actor
	pending   map[string][]executordomain.FollowUp
	err       error
}

var _ builtin.FollowUpBook = (*followUpLedger)(nil)

func (l *followUpLedger) SetFollowUp(_ context.Context, _ time.Time, n executordomain.NewFollowUp) (
	executordomain.FollowUpResult, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return executordomain.FollowUpResult{}, l.err
	}
	l.set = append(l.set, n)
	return executordomain.FollowUpResult{Result: statelog.Result{Outcome: statelog.OutcomeApplied}}, nil
}

func (l *followUpLedger) FollowUps(_ context.Context, handle string, _ statelog.Freshness) (
	[]executordomain.FollowUp, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.pending[handle], nil
}

func (l *followUpLedger) CancelFollowUp(_ context.Context, by iam.Actor, handle string, id uuid.UUID) (
	statelog.Result, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cancelled = append(l.cancelled, handle+"/"+id.String())
	l.by = append(l.by, by)
	return statelog.Result{Outcome: statelog.OutcomeApplied}, nil
}

// written is every follow-up the ledger was asked to record.
func (l *followUpLedger) written() []executordomain.NewFollowUp {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]executordomain.NewFollowUp(nil), l.set...)
}

func (l *followUpLedger) deps() builtin.FollowUpDeps {
	return builtin.FollowUpDeps{Book: l, Now: func() time.Time { return followUpsAt }}
}

// followUpTurn is a turn of handle on a conversation, its run id minted as
// the engine mints one.
func followUpTurn(t *testing.T, handle string) *turnctx.Turn {
	t.Helper()
	turn := turnFor(t, handle)
	turn.RunID = uuid.NewString()
	turn.ConversationKey = "chat:room/thread-1"
	return turn
}

// callAsTurn calls tool as the turn's own seat, through its gate, as the
// executor's bridge does.
func callAsTurn(t *testing.T, tool tools.Callable, turn *turnctx.Turn, args map[string]any) tools.Result {
	t.Helper()
	res, err := tool.(tools.SeatCallable).CallForTurn(t.Context(), turn, args)
	if err != nil {
		t.Fatalf("%s: %v", tool.Name(), err)
	}
	return res
}

// A SEAT SCHEDULES ITS OWN FOLLOW-UP, AND NOBODY ELSE'S, WHATEVER IT ASKS.
//
// The seat is the turn's (ADR-0113): a call naming another seat or another
// turn is refused before anything is written, and the follow-up recorded
// names the scheduling turn's seat, run and conversation.
//
// Mutation: take the handle from an argument and this goes red.
func TestASeatSchedulesAFollowUpOfItsOwnSeatAlone(t *testing.T) {
	t.Parallel()
	ledger := &followUpLedger{}
	tool := registered(t, builtin.Deps{FollowUps: ledger.deps()}, builtin.ScheduleFollowUpTool)
	turn := followUpTurn(t, "agent-cto")
	for _, other := range []map[string]any{
		{"task": "check the deploy", "after": "2h", "handle": "agent-ceo"},
		{"task": "check the deploy", "after": "2h", "seat": "agent-ceo"},
		{"task": "check the deploy", "after": "2h", "turn_id": uuid.NewString()},
		{"task": "check the deploy", "after": "2h", "conversation_key": "chat:other"},
	} {
		if got := callAsTurn(t, tool, turn, other); !got.Failed {
			t.Errorf("a call naming %v was answered %q, want refused", other, got.Output)
		}
	}
	if w := ledger.written(); len(w) != 0 {
		t.Fatalf("calls naming somebody else wrote %+v, want nothing", w)
	}
	got := callAsTurn(t, tool, turn, map[string]any{"task": "check the deploy", "after": "2h"})
	if got.Failed {
		t.Fatalf("schedule_followup refused: %s", got.Output)
	}
	w := ledger.written()
	if len(w) != 1 {
		t.Fatalf("wrote %d follow-ups, want 1", len(w))
	}
	n := w[0]
	if n.Handle != "agent-cto" || n.Turn != turn.RunID || n.ConversationKey != turn.ConversationKey ||
		!n.At.Equal(followUpsAt.Add(2*time.Hour)) {
		t.Errorf("recorded %+v, want agent-cto's, of run %s on %s, at %s", n, turn.RunID,
			turn.ConversationKey, followUpsAt.Add(2*time.Hour))
	}
	var answer map[string]any
	if err := json.Unmarshal([]byte(got.Output), &answer); err != nil {
		t.Fatalf("answer: %v", err)
	}
	if answer["followup_id"] != n.ID.String() || answer["conversation"] != turn.ConversationKey {
		t.Errorf("answered %v, want the recorded id %s on %s", answer, n.ID, turn.ConversationKey)
	}
	// THE SAME CALL AGAIN NAMES THE SAME FOLLOW-UP, so a retried call
	// schedules it at most once (the writer's operation is keyed on it).
	callAsTurn(t, tool, turn, map[string]any{"task": "check the deploy", "after": "2h"})
	if again := ledger.written(); len(again) != 2 || again[1].ID != n.ID {
		t.Errorf("the same call again recorded %+v, want the same id %s", again, n.ID)
	}
}

// A FOLLOW-UP IS ON THE WORK ITEM ITS SCHEDULING TURN IS ON, and on none where
// that turn is on none: the engine's own charge for the turn, never an argument,
// since a seat that names what its later turns are charged to could charge
// anybody's work.
//
// Mutation: leave the turn's item out, and what each fire spends is charged to
// nothing.
func TestAFollowUpIsOnTheSchedulingTurnsWorkItem(t *testing.T) {
	t.Parallel()
	for name, item := range map[string]*types.WorkItem{
		"on a task": {Backend: types.WorkWorklet, ID: "t-1", Key: "ENG-1", Project: "ENG"},
		"on none":   nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ledger := &followUpLedger{}
			tool := registered(t, builtin.Deps{FollowUps: ledger.deps()}, builtin.ScheduleFollowUpTool)
			turn := followUpTurn(t, "agent-cto")
			turn.WorkItem = item
			if got := callAsTurn(t, tool, turn, map[string]any{"task": "check the deploy", "after": "2h",
				"work_item": "ENG-9"}); !got.Failed {
				t.Errorf("a call naming a work item was answered %q, want refused", got.Output)
			}
			if got := callAsTurn(t, tool, turn, map[string]any{"task": "check the deploy",
				"after": "2h"}); got.Failed {
				t.Fatalf("schedule_followup refused: %s", got.Output)
			}
			if w := ledger.written(); len(w) != 1 || !reflect.DeepEqual(w[0].WorkItem, item) {
				t.Errorf("recorded %+v, want one follow-up on %+v", w, item)
			}
		})
	}
}

// A FOLLOW-UP TAKES ALONG WHO ASKED FOR THE WORK OF ITS SCHEDULING TURN, AS THE ENGINE HAS IT. An
// email that it writes is checked against that, and its task is the agent's own word. What others
// said stays behind, and so does what is longer than the check is shown.
//
// Mutation: leave the order out, take the task for it, or take along all of a long one, which the
// record refuses.
func TestAFollowUpTakesTheOrderOfItsSchedulingTurnAlong(t *testing.T) {
	t.Parallel()
	ledger := &followUpLedger{}
	turn := followUpTurn(t, "agent-cto")
	run := turn.RunID
	since := func(_ context.Context, turn string) ([]builtin.Said, error) {
		if turn != run {
			return nil, errors.New("the store is away")
		}
		return []builtin.Said{{By: []string{"founder"}, Orders: true, Question: "And if he is away?", Words: "Then Eva."}}, nil
	}
	tool := registered(t, builtin.Deps{FollowUps: ledger.deps(), SaidSince: since}, builtin.ScheduleFollowUpTool)
	want := types.Asked{Order: "jane: Yes, on Monday.", Proposed: "Shall I ask Tom on Monday?"}
	turn.Asked = types.TurnAsked{Asked: want, Others: "bo: Never.", Planned: followUpsAt, Note: "I ask Tom."}
	long := turn.Asked
	long.Order, long.Proposed = strings.Repeat("jane: Ask Tom. ", 1000), strings.Repeat("Shall I ask Tom? ", 1000)
	for _, asked := range []types.TurnAsked{turn.Asked, long} {
		turn.Asked = asked
		if got := callAsTurn(t, tool, turn, map[string]any{"task": "ask Tom for " + strconv.Itoa(len(asked.Order)),
			"after": "2h"}); got.Failed {
			t.Fatalf("schedule_followup refused: %s", got.Output)
		}
	}
	want.Order += "\n\nWhile the agent worked on it, founder, one of the company's people, answered its question: Then Eva."
	want.Proposed += "\n\nAnd if he is away?"
	w := ledger.written()
	if len(w) != 2 || w[0].Asked != want {
		t.Fatalf("recorded %+v, want two that take along %+v", w, want)
	}
	if a := w[1].Asked; !strings.HasPrefix(a.Order, "jane: Ask Tom. jane: ") || !strings.HasPrefix(a.Proposed, "Shall I ask Tom? Shall") {
		t.Errorf("of a long order it takes along %+v", a)
	}
	// Of a turn that an email started it takes along what was written to its run, and nothing else: the
	// book of emails has the rest.
	turn.Asked, turn.ConversationKey = types.TurnAsked{}, types.EmailConversation(uuid.New())
	if got := callAsTurn(t, tool, turn, map[string]any{"task": "answer Ben", "after": "2h"}); got.Failed {
		t.Fatalf("schedule_followup refused: %s", got.Output)
	}
	want = types.Asked{Order: "While the agent worked on it, founder, one of the company's people, answered its question: Then Eva.", Proposed: "And if he is away?"}
	if w = ledger.written(); len(w) != 3 || w[2].Asked != want {
		t.Errorf("of a turn that an email started it takes along %+v, want %+v", w[len(w)-1].Asked, want)
	}
	turn.RunID = uuid.NewString()
	if got := callAsTurn(t, tool, turn, map[string]any{"task": "ask Tom", "after": "2h"}); !got.Failed || len(ledger.written()) != 3 {
		t.Errorf("a follow-up was scheduled though nobody can tell who asked for it: %s", got.Output)
	}
}

// A FOLLOW-UP WORKS FOR WHOEVER ITS SCHEDULING TURN DID, AND NOBODY WIDER.
//
// The carrier is the call's bound ceiling (ADR-0109), never an argument: a
// call naming one is refused, and a follow-up always names whom it works for.
// A turn somebody woke records them, a seat requester with every grant the
// turn held for them, expanded; a credential with the apps it was held to; a
// turn nobody woke the nobody kind; a stranger's turn a stranger. A ceiling
// that cannot be composed schedules nothing.
//
// Mutation: record nil, a seat from the arguments, or a seat without its
// grants, and this goes red.
func TestAFollowUpWorksForTheSchedulingTurnsCeiling(t *testing.T) {
	t.Parallel()
	people := requesters{"founder": founderPrincipal(iam.GrantWorklet),
		"admin": {Kind: iam.KindPerson, Login: "admin@example.com", Seat: "admin", Stage: iam.StageActive,
			Grants: []iam.Grant{iam.GrantAdmin}},
		"login:token:ci": {Kind: iam.KindMachine, Login: "token:ci", Stage: iam.StageActive,
			Grants: []iam.Grant{iam.GrantWorklet, iam.GrantChatlet}}}
	for _, c := range []struct {
		name      string
		requester string
		login     string
		carried   *types.WorkingFor
		want      *types.WorkingFor
		refused   bool
	}{
		{"woken by the founder", "founder", "", nil, &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "founder",
			Grants: &[]iam.Grant{iam.GrantWorklet}}, false},
		{"woken by an administrator", "admin", "", nil, &types.WorkingFor{Kind: types.WorkingForSeat,
			Seat: "admin", Grants: new(iam.Expand([]iam.Grant{iam.GrantAdmin}))}, false},
		{"woken by a credential", "", "token:ci", nil, &types.WorkingFor{Kind: types.WorkingForCredential,
			Login: "token:ci", Apps: []iam.Grant{iam.GrantWorklet}}, false},
		{"woken by nobody", "", "", nil, &types.WorkingFor{Kind: types.WorkingForNobody}, false},
		{"handed on for a stranger", "", "", &types.WorkingFor{Kind: types.WorkingForStranger},
			&types.WorkingFor{Kind: types.WorkingForStranger}, false},
		{"woken by a seat nobody can compose", "ghost", "", nil, nil, true},
	} {
		ledger := &followUpLedger{}
		tool := registered(t, builtin.Deps{FollowUps: ledger.deps(), Requesters: people},
			builtin.ScheduleFollowUpTool)
		turn := followUpTurn(t, "agent-cto")
		turn.Requester, turn.WorkingFor = c.requester, c.carried
		if c.login != "" {
			turn.RequesterLogin, turn.RequesterApps = c.login, []iam.Grant{iam.GrantWorklet}
		}
		widened := callAsTurn(t, tool, turn, map[string]any{"task": "report back", "after": "1h",
			"working_for": map[string]any{"kind": "seat", "seat": "agent-ceo"}})
		if !widened.Failed {
			t.Errorf("%s: a call naming whom it works for was answered %q", c.name, widened.Output)
		}
		got := callAsTurn(t, tool, turn, map[string]any{"task": "report back", "after": "1h"})
		w := ledger.written()
		switch {
		case c.refused:
			if !got.Failed || len(w) != 0 {
				t.Errorf("%s: answered %q and wrote %+v, want refused writing nothing", c.name, got.Output, w)
			}
		case got.Failed || len(w) != 1:
			t.Errorf("%s: answered %q and wrote %d, want one follow-up", c.name, got.Output, len(w))
		case !reflect.DeepEqual(w[0].WorkingFor, c.want):
			t.Errorf("%s: recorded working for %s, want %s", c.name, jsonOf(t, w[0].WorkingFor), jsonOf(t, c.want))
		case executordomain.FollowUpCarrierFault(w[0].WorkingFor) != nil:
			t.Errorf("%s: recorded a carrier the writer refuses: %v", c.name,
				executordomain.FollowUpCarrierFault(w[0].WorkingFor))
		}
	}
}

// EVERY FAULT OF A FOLLOW-UP COMES BACK AT ONCE, AND A REFUSED ONE WRITES
// NOTHING (ADR-0059).
//
// Mutation: return at the first fault, or call the book before checking, and
// this goes red.
func TestEveryFaultOfAFollowUpComesBackAtOnce(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		args map[string]any
		want []string
	}{
		{"unreadable arguments", map[string]any{"task": " ", "at": "someday", "after": "2h"},
			[]string{"task is blank", "names 2", "`at`"}},
		{"no time at all", map[string]any{"task": "x", "timezone": "Europe/Berlin", "until": "+2d"},
			[]string{"name when", "`timezone`", "`until`"}},
		{"past the bounds", map[string]any{"task": strings.Repeat("x", executordomain.FollowUpTaskMaxBytes+1),
			"after": "100d"}, []string{"task is", "more than 90 days out"}},
		{"a recurrence past the bounds", map[string]any{"task": "x", "cron": "* * * * *", "until": "+200d"},
			[]string{"until", "fires 1m0s apart"}},
		{"an unknown zone", map[string]any{"task": "x", "cron": "0 9 * * 1", "timezone": "Mars/Base"},
			[]string{"timezone"}},
	} {
		ledger := &followUpLedger{}
		tool := registered(t, builtin.Deps{FollowUps: ledger.deps()}, builtin.ScheduleFollowUpTool)
		got := callAsTurn(t, tool, followUpTurn(t, "agent-cto"), c.args)
		if !got.Failed || !errors.Is(got.Cause, tools.RefusalInvalid) {
			t.Errorf("%s: answered %q (%v), want refused invalid", c.name, got.Output, got.Cause)
		}
		for _, w := range c.want {
			if !strings.Contains(got.Output, w) {
				t.Errorf("%s: refusal %q does not name %q", c.name, got.Output, w)
			}
		}
		if w := ledger.written(); len(w) != 0 {
			t.Errorf("%s: a refused call wrote %+v", c.name, w)
		}
	}
	// THE SEAT'S CAP is the writer's, decided in its snapshot: refused as a
	// conflict a cancel clears, naming the list and that it can leave one out,
	// or an agent would look there for ten that it is not shown.
	ledger := &followUpLedger{err: fmt.Errorf("%w: agent-cto holds 10 pending", executordomain.ErrFollowUpCap)}
	tool := registered(t, builtin.Deps{FollowUps: ledger.deps()}, builtin.ScheduleFollowUpTool)
	got := callAsTurn(t, tool, followUpTurn(t, "agent-cto"), map[string]any{"task": "x", "after": "2h"})
	if !got.Failed || !errors.Is(got.Cause, tools.RefusalConflict) ||
		!strings.Contains(got.Output, builtin.ListFollowUpsTool) || !strings.Contains(got.Output, "may not see: that counts too") {
		t.Errorf("a seat at its cap was answered %q (%v), want a conflict naming %s and what that leaves out", got.Output,
			got.Cause, builtin.ListFollowUpsTool)
	}
}

// A SEAT CANCELS ITS OWN FOLLOW-UP AND NO OTHER SEAT'S, through the very tool
// a person cancels with: a call naming no seat is its own, and one naming a
// seat it leads is refused before anything is cancelled.
//
// Mutation: drop the own-seat arm of cancel_followup's row, or default the
// handle to nobody, and this goes red.
func TestASeatCancelsItsOwnFollowUpAndNoOtherSeats(t *testing.T) {
	t.Parallel()
	ledger := &followUpLedger{}
	ceoLeadsCTO := leadPairs{{"agent-ceo", "agent-cto"}: true}
	tool := registered(t, builtin.Deps{FollowUps: ledger.deps(),
		Authorize: builtin.Decide(ceoLeadsCTO, fleettime.New(nil, nil))}, builtin.CancelFollowUpTool)
	turn := followUpTurn(t, "agent-ceo")
	id := uuid.New()
	other := callAsTurn(t, tool, turn, map[string]any{"handle": "agent-cto", "followup_id": id.String()})
	var refused *builtin.DecisionRefused
	if !other.Failed || !errors.As(other.Cause, &refused) {
		t.Errorf("a seat cancelling a seat it leads was answered %q (%v), want refused by the table",
			other.Output, other.Cause)
	}
	if len(ledger.cancelled) != 0 {
		t.Fatalf("a refused cancel cancelled %v", ledger.cancelled)
	}
	own := callAsTurn(t, tool, turn, map[string]any{"followup_id": id.String()})
	if own.Failed {
		t.Fatalf("a seat cancelling its own follow-up was refused: %s", own.Output)
	}
	want := iam.Actor{Name: "agent-ceo", Kind: iam.ActorAgent}
	if len(ledger.cancelled) != 1 || ledger.cancelled[0] != "agent-ceo/"+id.String() || ledger.by[0] != want {
		t.Errorf("cancelled %v by %v, want agent-ceo's %s by %+v", ledger.cancelled, ledger.by, id, want)
	}
}

// jsonOf is v as the log writes it, for a failure that names a carrier.
func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %T: %v", v, err)
	}
	return string(b)
}
