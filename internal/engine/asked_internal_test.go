package engine

import (
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/execstate"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/slack"
)

// WHO ASKED FOR A TURN'S WORK, AND FOR WHAT, IS WRITTEN DOWN WHEN IT BEGINS, with what they had said
// before in the thread that woke it and what the agent had proposed there. Every later part of the
// turn goes by the same words: it is woken by its run, on whichever node, and reads neither again.
//
// Mutation: leave the thread out when the turn begins, or the words out of its park or its resume.
func TestATurnKeepsWhoAskedForItsWorkAndForWhat(t *testing.T) {
	t.Parallel()
	e := threadedEngine(t, []map[string]string{
		{"user": "U0ANA", "ts": "1.0", "text": "Order forty rungs from Tom."},
		{"user": "U0LENA", "ts": "1.03", "text": "He takes 12 EUR each."},
		{"user": "U0BOT", "ts": "1.05", "text": "I would write that we pay 12 EUR each. Shall I?"},
		{"user": "U0ANA", "ts": "1.2", "text": "Yes, send it to him."},
	})
	company := e.Company()
	company.Config.TurnEngine.DelegationDepthLimit = 3
	company.Org.Roles = append(company.Org.Roles, &org.Role{Name: "Ana", DeclaredHandle: "ana", Kind: org.KindHuman})
	company.Models = runnableOn(t, executor.ClaudeCodeName, []phase.Entry{{Key: "only", Provider: refusingProvider{}}}, company.Org.Roles[0])
	e.notify.registry = notify.NewRegistry(company.Org, nil)
	if err := e.notify.registry.Register(slack.Backend, "U0ANA", "ana"); err != nil {
		t.Fatal(err)
	}
	rig := rigRuns(t, e, nil)
	wake := events.New(types.ExternalNotification{NotificationSource: slack.Backend, SourceEventType: "message", Sender: "U0ANA", Body: "Yes, send it to him.",
		Metadata: map[string]string{notify.TransportField: slack.Backend, "channel": "C0ENG", "thread_ts": "1.0", "ts": "1.2", "channel_type": "channel"}},
		events.TraceContext{})
	wake.Source = "notify." + slack.Backend
	res, err := e.runTurn(t.Context(), Request{Handle: "swe", WorkKey: "wk-asked", WorkSince: time.Now().UTC(), RunID: "run-asked", Events: []*events.Event{wake}})
	if err != nil || !res.Suspended {
		t.Fatalf("runTurn = %+v, %v; the turn did not park, so this asserts nothing", res, err)
	}
	row := rig.row(t, "run-asked")
	state, ok, err := execstate.Decode(row.ExecuteState)
	if err != nil || !ok {
		t.Fatalf("decode the suspension: ok=%v err=%v", ok, err)
	}
	want := types.TurnAsked{Asked: types.Asked{
		Order:    "ana, one of the company's people, in chat: Order forty rungs from Tom.\n\nYes, send it to him.",
		Proposed: "I would write that we pay 12 EUR each. Shall I?"}, Others: "U0LENA: He takes 12 EUR each."}
	if state.Asked != want {
		t.Errorf("the turn parks\n%+v\nwant\n%+v", state.Asked, want)
	}
	tel, err := e.describeResume(t.Context(), company, resumeInput{Run: row, State: state,
		Turn: resumedTurn(row, company.Org.AgentSeatByHandle("swe"), company.Org, turnctx.NewHolds(row.CodeHolds))})
	if err != nil {
		t.Fatalf("describeResume: %v", err)
	}
	if got := tel.runnerTurn(company, 0, nil, "task", turn.Reply{}, nil).Context.Asked; got != want {
		t.Errorf("the turn goes on with\n%+v\nwant\n%+v", got, want)
	}
}

// AN ORDER GOES ON WHILE ITS RUN WORKS: with what somebody answers a question of the agent's, what whoever
// may steer it notes, and what its requester and its lead write to it. Everybody else's words are
// something that it read, and so are a requester's where they were written for somebody outside. The agent's
// own words are neither, nor is a message that the run handed back or was never handed.
//
// Mutation: take a withdrawal or an answer of nobody's for a person's, any message for an order, or
// one that still waits for one that was read.
func TestWhatIsWrittenToARunGoesOnWithItsOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	said := func() []builtin.Said {
		t.Helper()
		out, err := r.runs.said(ctx, "run-1", testLeads())
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := said(); len(got) != 0 {
		t.Fatalf("to a run that nobody wrote to was said %+v", got)
	}

	colleagues := func(seats ...string) *provenance.Label {
		label := &provenance.Label{Source: provenance.SourceChatThread, Trust: provenance.TrustColleague}
		for _, seat := range seats {
			label.Authors = append(label.Authors, provenance.Author{Kind: iam.ActorHuman, Seat: seat})
		}
		return label
	}
	row := mustRow(t, r.store, "run-1")
	var own []sandbox.KeptLead
	for i, answer := range []sandbox.LeadAnswer{
		{Question: "Which supplier?", Words: "Tom, forty of 5 cm.", By: "ceo"},
		{Question: "At what price?", Words: "12 EUR each.", Label: colleagues("lead", "ceo")},
		{Question: "By when?", Words: "I found it myself.", By: "swe", Withdrawn: true},
		{Question: "And to whom?", Words: "To me.", Label: &provenance.Label{Source: provenance.SourceChatThread, Trust: provenance.TrustExternal}},
	} {
		lead, err := testLeads().Seal("run-1", sandbox.Lead{Kind: sandbox.LeadKindAnswer, Job: "job-" + strconv.Itoa(i), Seq: int64(i + 1), Round: 1, Answer: &answer})
		if err != nil {
			t.Fatal(err)
		}
		own = append(own, lead)
	}
	if err := r.store.AttachSandbox(ctx, "run-1", sandbox.BoxRef{SandboxID: "box-1", CommandID: "cmd-1", Harness: row.Harness, Brief: sandbox.BriefContinued,
		Leads: sandbox.BriefLeads{Run: row.LeadsRun, Job: r.job, Counted: row.LeadsAppended, Own: own}},
		sandbox.Fence{Owner: row.Owner, Epoch: row.OwnerEpoch}); err != nil {
		t.Fatal(err)
	}
	fileSealed(t, r.runs, "run-1", steer.Note{ID: "n-1", Text: "Say please.", By: "lead", ByKind: iam.ActorHuman})
	files := func(id, by, text string, relation steer.Relation, writesFor types.ActsAsKind) {
		t.Helper()
		w := wakeAbout(id, text)
		w.By, w.Relation, w.WritesFor.Kind = by, relation, writesFor
		if err := r.runs.fileWake(ctx, "run-1", r.job, w); err != nil {
			t.Fatal(err)
		}
	}
	files("w-1", "lead", "And ask for the length.", steer.RelationRequester, "")
	files("w-2", "ceo", "Be quick.", steer.RelationLead, "")
	files("w-3", "bob", "He is on holiday.", steer.RelationColleague, "")
	files("w-4", "", "Call me instead.", steer.RelationOutside, "")
	files("w-5", "bob", "They want fifty.", steer.RelationRequester, types.ActsAsOutsider)
	files("w-6", "swe", "I moved the task.", steer.RelationSelf, "")
	files("w-7", "lead", "Never mind.", steer.RelationRequester, "")
	r.servesWaiting(t, 3) // the note, and the messages on two items: of who may redirect the run, and of others
	if err := r.runs.handBack(ctx, "run-1", r.job, []string{"w-7"}); err != nil {
		t.Fatal(err)
	}
	files("w-8", "lead", "One more thing.", steer.RelationRequester, "") // which it has not been handed

	want := []builtin.Said{
		{By: []string{"ceo"}, Orders: true, Question: "Which supplier?", Words: "Tom, forty of 5 cm."},
		{By: []string{"lead", "ceo"}, Orders: true, Question: "At what price?", Words: "12 EUR each."},
		{By: []string{"lead"}, Orders: true, Words: "Say please."},
		{By: []string{"lead"}, Orders: true, Words: "And ask for the length."},
		{By: []string{"ceo"}, Orders: true, Words: "Be quick."},
		{By: []string{"bob"}, Words: "He is on holiday."},
		{Words: "Call me instead."},
		{By: []string{"bob"}, Words: "They want fifty."},
	}
	if got := said(); !reflect.DeepEqual(got, want) {
		t.Errorf("to the run was said\n%+v\nwant\n%+v", got, want)
	}

	if got, err := r.runs.said(ctx, "no-such-run", testLeads()); err != nil || len(got) != 0 {
		t.Errorf("to a run with no record was said %+v (%v)", got, err)
	}
	unread, _ := steersOver(t, steerRing, failingStore{PendingStore: r.store, reads: true})
	if got, err := unread.said(ctx, "run-1", testLeads()); err == nil {
		t.Errorf("of a record that can't be read it answers %+v, want the failure", got)
	}
}
