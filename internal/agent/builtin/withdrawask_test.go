package builtin_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/worklet"
)

// resolverFake records the questions resolved through it, and as whom.
type resolverFake struct {
	resolved    []string
	by          []string
	withdrawals []*worklet.Withdrawal
}

func (r *resolverFake) as(actor builtin.Actor) builtin.AskResolver {
	r.by = append(r.by, actor.Handle)
	return r
}

func (r *resolverFake) ResolveComment(_ context.Context, _, _, _, commentID string,
	withdrawal *worklet.Withdrawal, _ *worklet.Notify) (worklet.WriteResult, error) {
	r.resolved = append(r.resolved, commentID)
	r.withdrawals = append(r.withdrawals, withdrawal)
	return worklet.WriteResult{Outcome: statelog.OutcomeApplied, Version: 13}, nil
}

// withdrawRig is withdraw_ask over a tracker whose ENG-1 holds a question the
// CTO asked of legal, and a desk holding runs.
func withdrawRig(t *testing.T, runs map[string]sandbox.PendingRun) (tools.Callable, *fakeTracker,
	*resolverFake, *deskFake) {

	t.Helper()
	return withdrawRigAuthorized(t, runs, nil)
}

// withdrawRigAuthorized is [withdrawRig] whose turns' requesters people resolve,
// nil for none.
func withdrawRigAuthorized(t *testing.T, runs map[string]sandbox.PendingRun,
	people builtin.Requesters) (tools.Callable, *fakeTracker, *resolverFake, *deskFake) {

	t.Helper()
	trk := newFakeTracker()
	detail := trk.tasks["ENG-1"]
	detail.Comments = []worklet.Comment{{ID: "c-ask", Task: "i1", Author: "agent-cto",
		Ask: "legal", Body: "May we restart the database on the production server?",
		Decision: &decision.Decision{Question: "Restart it?"}}}
	trk.tasks["ENG-1"] = detail
	res := &resolverFake{}
	desk := &deskFake{runs: runs}
	tool := registered(t, builtin.Deps{
		Work:       builtin.WorkDeps{Reader: trk, Writer: trk.as},
		Withdraw:   builtin.WithdrawDeps{Clock: fleettime.New(nil, nil), Resolver: res.as, Desk: desk, Chart: ctoChart{}},
		Requesters: people,
	}, builtin.WithdrawAskTool)
	return tool, trk, res, desk
}

// A SEAT WITHDRAWS ITS OWN HELD CALL AS DENY, saying why: the call is never
// made, the run carries on told it withdrew it and why, and the answer, given
// by the seat itself, names the call and the question it withdraws.
//
// Mutation: deliver the withdrawal without the held call's id and the seat
// holding the run records no answer to the call.
func TestASeatWithdrawsItsOwnHeldCallAsDeny(t *testing.T) {
	t.Parallel()
	tool, _, _, desk := withdrawRig(t, map[string]sandbox.PendingRun{"t-1": {
		TurnID: "t-1", AgentID: "a-cto", AgentHandle: "agent-cto", LaunchID: "l-1",
		Status: sandbox.StatusAwaiting, HeldCall: &sandbox.HeldCall{ID: "h-1", Tool: "ssh_operate"},
	}})
	got := callFor(t, tool, turnFor(t, "agent-cto"), map[string]any{"run": "t-1",
		"reason": "My access to the server is read only now, so this call cannot run."})
	if got.Failed || len(desk.delivered) != 1 {
		t.Fatalf("the withdrawal answered %s with %d deliveries", got.Output, len(desk.delivered))
	}
	given := desk.delivered[0]
	if given.TurnID != "t-1" || given.LaunchID != "l-1" || given.Approval != "h-1" ||
		given.Choice != sandbox.HeldDeny || given.AnsweredBy != "agent-cto" ||
		given.AnsweredByKind != string(iam.ActorAgent) || !strings.Contains(given.Answer, "read only") {
		t.Errorf("the withdrawal delivered %+v, want Deny on h-1 by the seat with its reason", given)
	}
}

// A RUN HELD OPEN IS TOLD OF ITS WITHDRAWN QUESTION AS IT WORKS ON: its put
// question's withdrawal reaches it at its box's next report, so the seat is
// never told to wait for itself to be free (ADR-0213).
//
// Mutation: tell a held run's seat it carries on once the seat is free.
func TestAHeldRunsWithdrawalSaysItReachesTheRunAsItWorks(t *testing.T) {
	t.Parallel()
	tool, _, _, desk := withdrawRig(t, map[string]sandbox.PendingRun{"t-2": {
		TurnID: "t-2", AgentID: "a-cto", AgentHandle: "agent-cto", LaunchID: "l-2",
		Status: sandbox.StatusRunning, Question: "Which branch?", Audience: sandbox.AskToRequester,
		Hold: &sandbox.RunHold{Launch: "l-2", Put: true},
	}})
	got := callFor(t, tool, turnFor(t, "agent-cto"), map[string]any{"run": "t-2",
		"reason": "I found the branch named in the work item."})
	if got.Failed || len(desk.delivered) != 1 {
		t.Fatalf("the withdrawal answered %s with %d deliveries", got.Output, len(desk.delivered))
	}
	if !strings.Contains(got.Output, "within about half a minute") || strings.Contains(got.Output, "seat is free") {
		t.Errorf("the withdrawal said %s; want the held run told as it works on", got.Output)
	}
}

// A RUN THAT WITHDRAWS ITS OWN QUESTION ENDS ITS TURN ON IT, as one gone on in a meet does
// that settled what it asked: the withdrawal names the question by the job that asked it,
// and the run is told that its next prompt says so and that it submits its work from there.
//
// Mutations, each red: name the question by the job at work; or tell the caller of a run
// that carries on, as of another's.
func TestARunThatWithdrawsItsOwnQuestionEndsItsTurnOnIt(t *testing.T) {
	t.Parallel()
	turn := turnFor(t, "agent-cto")
	tool, _, _, desk := withdrawRig(t, map[string]sandbox.PendingRun{turn.RunID: {
		TurnID: turn.RunID, AgentID: "a-cto", AgentHandle: "agent-cto", LaunchID: "l-3",
		Status: sandbox.StatusRunning, Question: "Which branch?", Audience: sandbox.AskToRequester,
		Hold: &sandbox.RunHold{Launch: "l-3", AskedIn: "l-1", Put: true},
	}})
	got := callFor(t, tool, turn, map[string]any{"run": turn.RunID, "reason": "We settled it in the meet."})
	if got.Failed || len(desk.delivered) != 1 || desk.delivered[0].LaunchID != "l-1" {
		t.Fatalf("the withdrawal answered %s and delivered %+v; want the question withdrawn by the name it was asked under",
			got.Output, desk.delivered)
	}
	if !strings.Contains(got.Output, "END YOUR TURN NOW") || strings.Contains(got.Output, "carries on") {
		t.Errorf("the withdrawal said %s; want the caller told to end its turn", got.Output)
	}
}

// A SEAT CANNOT WITHDRAW ANOTHER SEAT'S RUN, nor one that waits on nobody: the
// run reads as none, and nothing is delivered.
//
// Mutation: drop the owner check and the CTO denies the CEO's call.
func TestASeatCannotWithdrawAnotherSeatsRun(t *testing.T) {
	t.Parallel()
	tool, _, _, desk := withdrawRig(t, map[string]sandbox.PendingRun{
		"t-ceo": {TurnID: "t-ceo", AgentHandle: "agent-ceo", Status: sandbox.StatusAwaiting,
			HeldCall: &sandbox.HeldCall{ID: "h-2"}},
		"t-running": {TurnID: "t-running", AgentHandle: "agent-cto", Status: sandbox.StatusRunning,
			Question: "Which branch?"},
	})
	for _, run := range []string{"t-ceo", "t-running", "t-none"} {
		got := callFor(t, tool, turnFor(t, "agent-cto"), map[string]any{"run": run, "reason": "No longer needed."})
		if !got.Failed {
			t.Errorf("withdrawing %s answered %s, want a refusal", run, got.Output)
		}
	}
	if len(desk.delivered) != 0 {
		t.Errorf("refused withdrawals delivered %+v", desk.delivered)
	}
}

// A SEAT WITHDRAWS ITS OWN QUESTION ON A WORK ITEM, SAYING WHY: the reason is
// posted in the question's thread, where the person asked reads it, and the
// question is resolved as its author.
//
// Mutation: resolve without posting the reason and the person reads a question
// closed with no word of why.
func TestASeatWithdrawsItsOwnQuestionSayingWhy(t *testing.T) {
	t.Parallel()
	tool, trk, res, _ := withdrawRig(t, nil)
	reason := "Updated after my access changed: I can only read the server now, so I will not restart it."
	got := callFor(t, tool, turnFor(t, "agent-cto"), map[string]any{"item": "ENG-1", "ask": "c-ask",
		"reason": reason})
	if got.Failed {
		t.Fatalf("the withdrawal answered %s", got.Output)
	}
	if len(trk.patched) != 1 || trk.patched[0].Comment == nil || trk.patched[0].Comment.Body != reason ||
		trk.patched[0].Comment.ReplyTo == nil || *trk.patched[0].Comment.ReplyTo != "c-ask" {
		t.Fatalf("the reason was posted as %+v, want a reply to the question", trk.patched)
	}
	if len(res.resolved) != 1 || res.resolved[0] != "c-ask" || res.by[0] != "agent-cto" {
		t.Errorf("resolved %v as %v, want the question as its author", res.resolved, res.by)
	}
}

// A WITHDRAWAL NAMES WHAT NOW COVERS THE QUESTION: the resolve carries the
// reason the seat posted and the link or other item it named, and a link that
// is not one, an item that does not exist, the question's own item, or a run
// with a replacement is refused before anything is written.
//
// Mutation: drop the withdrawal from the resolve and the person's card has no
// reason; drop the same-item check and a question is covered by itself.
func TestAWithdrawalNamesWhatNowCoversTheQuestion(t *testing.T) {
	t.Parallel()
	pr := "https://github.com/acme/web/pull/62"
	for _, c := range []struct {
		name, replaced string
		want           *worklet.Replacement
	}{
		{"nothing named", "", nil},
		{"a pull request", pr, &worklet.Replacement{URL: pr}},
		{"another item", "ENG-2", &worklet.Replacement{Item: "id-2"}},
	} {
		tool, trk, res, _ := withdrawRig(t, nil)
		args := map[string]any{"item": "ENG-1", "ask": "c-ask", "reason": "Covered by a pull request."}
		if c.replaced != "" {
			args["replaced_by"] = c.replaced
		}
		got := callFor(t, tool, turnFor(t, "agent-cto"), args)
		if got.Failed {
			t.Fatalf("%s: the withdrawal answered %s", c.name, got.Output)
		}
		if len(res.withdrawals) != 1 || res.withdrawals[0] == nil {
			t.Fatalf("%s: resolved with %v, want a withdrawal", c.name, res.withdrawals)
		}
		w := res.withdrawals[0]
		if len(trk.patched) != 1 || w.Reason != trk.patched[0].Comment.ID {
			t.Errorf("%s: the withdrawal names reason %q, want the reply posted (%+v)", c.name,
				w.Reason, trk.patched)
		}
		if (w.ReplacedBy == nil) != (c.want == nil) || (c.want != nil && *w.ReplacedBy != *c.want) {
			t.Errorf("%s: replaced by %+v, want %+v", c.name, w.ReplacedBy, c.want)
		}
	}
	for _, c := range []struct{ name, replaced string }{
		{"not a link", "ftp://files.example.com/x"},
		{"no such item", "ENG-99"},
		{"the question's own item", "ENG-1"},
	} {
		tool, trk, res, _ := withdrawRig(t, nil)
		got := callFor(t, tool, turnFor(t, "agent-cto"), map[string]any{"item": "ENG-1",
			"ask": "c-ask", "reason": "Covered.", "replaced_by": c.replaced})
		if !got.Failed || len(trk.patched) != 0 || len(res.resolved) != 0 {
			t.Errorf("%s: answered %s, wrote %+v and resolved %v, want a refusal before any write",
				c.name, got.Output, trk.patched, res.resolved)
		}
	}
	tool, _, _, desk := withdrawRig(t, nil)
	if got := callFor(t, tool, turnFor(t, "agent-cto"), map[string]any{"run": "turn-1",
		"reason": "Covered.", "replaced_by": pr}); !got.Failed || len(desk.delivered) != 0 {
		t.Errorf("a run's withdrawal with a replacement answered %s and delivered %d", got.Output,
			len(desk.delivered))
	}
}

// A SEAT CANNOT WITHDRAW A QUESTION IT DID NOT ASK: another seat's question is
// refused before anything is written, and so is a withdrawal with no reason.
//
// Mutation: drop the author check and the CEO closes the CTO's question.
func TestASeatCannotWithdrawAQuestionItDidNotAsk(t *testing.T) {
	t.Parallel()
	tool, trk, res, _ := withdrawRig(t, nil)
	if got := callFor(t, tool, turnFor(t, "agent-ceo"), map[string]any{"item": "ENG-1",
		"ask": "c-ask", "reason": "Not needed."}); !got.Failed {
		t.Errorf("another seat's withdrawal answered %s", got.Output)
	}
	if got := callFor(t, tool, turnFor(t, "agent-cto"), map[string]any{"item": "ENG-1",
		"ask": "c-ask"}); !got.Failed {
		t.Errorf("a withdrawal with no reason answered %s", got.Output)
	}
	if len(trk.patched) != 0 || len(res.resolved) != 0 {
		t.Errorf("refused withdrawals wrote %+v and resolved %v", trk.patched, res.resolved)
	}
}

// requesterPeople resolves the people a turn can be woken by: mallory uses no
// app, lena uses Worklet, and legal, the person the question asks, uses none.
type requesterPeople map[string]iam.Principal

func (p requesterPeople) Requester(_ context.Context, handle string) (iam.Principal, error) {
	who, ok := p[handle]
	if !ok {
		return iam.Principal{}, fmt.Errorf("no seat %q", handle)
	}
	return who, nil
}

func (p requesterPeople) Credential(context.Context, string) (iam.Principal, bool, error) {
	return iam.Principal{}, false, nil
}

var people = requesterPeople{
	"mallory": {Kind: iam.KindPerson, Seat: "mallory", Stage: iam.StageActive},
	"lena":    {Kind: iam.KindPerson, Seat: "lena", Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantWorklet}},
	"legal":   {Kind: iam.KindPerson, Seat: "legal", Stage: iam.StageActive},
}

// ctoChart is a chart in which lena leads the CTO seat, and nobody else leads
// anybody.
type ctoChart struct{ authz.NoChart }

func (ctoChart) Leads(_ context.Context, actor, subject string) (bool, error) {
	return actor == "lena" && subject == "agent-cto", nil
}

// ctoSeatID is the CTO seat's id, which a run's answer is decided about.
const ctoSeatID = "6f1c2a52-8d0e-4a51-9c39-0d2f6b1e7a10"

// A WITHDRAWAL IS HELD TO WHOEVER WOKE THE TURN (ADR-0109, ADR-0111): a question
// as a comment is, to somebody who uses Worklet or the person it asks; a run
// to somebody who may answer it, the person it asks or whoever leads the seat.
// The access review's turn, which nobody woke, withdraws both; a member who
// may do neither, an unknown sender, a credential nobody can place and a
// stranger handed on by a colleague withdraw nothing.
//
// Mutation: drop either half's gate and the member's or a stranger's turn
// withdraws it.
func TestAWithdrawalIsHeldToWhoeverWokeTheTurn(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name            string
		requester       string
		login           string
		unknownSender   bool
		handedStranger  bool
		question, ofRun bool
	}{
		{name: "the access review, which nobody woke", question: true, ofRun: true},
		{name: "a Worklet user who leads the seat", requester: "lena", question: true, ofRun: true},
		{name: "the person the question and the run ask", requester: "legal", question: true, ofRun: true},
		{name: "a member who may do neither", requester: "mallory"},
		{name: "a sender nobody knows", unknownSender: true},
		{name: "a credential nobody can place", login: "token:ci"},
		{name: "a stranger handed on by a colleague", handedStranger: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			tool, trk, res, desk := withdrawRigAuthorized(t, map[string]sandbox.PendingRun{"t-1": {
				TurnID: "t-1", AgentID: ctoSeatID, AgentHandle: "agent-cto", LaunchID: "l-1",
				Requester: "legal", Status: sandbox.StatusAwaiting,
				HeldCall: &sandbox.HeldCall{ID: "h-1", Tool: "ssh_operate"},
			}}, people)
			turn := turnFor(t, "agent-cto")
			turn.Requester, turn.RequesterLogin = c.requester, c.login
			if c.unknownSender {
				turn.Senders = []types.CanonicalIdentity{{}}
			}
			if c.handedStranger {
				turn.WorkingFor = &types.WorkingFor{Kind: types.WorkingForStranger}
			}
			got := callFor(t, tool, turn, map[string]any{"item": "ENG-1", "ask": "c-ask",
				"reason": "Updated after my access changed: I can only read the server now."})
			if withdrawn := !got.Failed && len(trk.patched) == 1 && len(res.resolved) == 1; withdrawn != c.question {
				t.Errorf("the question was withdrawn %v (%s), want %v", withdrawn, got.Output, c.question)
			}
			run := callFor(t, tool, turn, map[string]any{"run": "t-1", "reason": "Not needed any more."})
			if withdrawn := !run.Failed && len(desk.delivered) == 1; withdrawn != c.ofRun {
				t.Errorf("the held call was withdrawn %v (%s), want %v", withdrawn, run.Output, c.ofRun)
			}
		})
	}
}
