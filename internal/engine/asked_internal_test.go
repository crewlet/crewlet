package engine

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/execstate"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/prefetch"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/worklet"
)

// WHO ASKED FOR A TURN'S WORK, AND FOR WHAT, IS WRITTEN DOWN WHEN IT BEGINS, with what they had said
// before in the thread that woke it and what the agent had proposed there. Every later part of the
// turn goes by the same words: it is woken by its run, on whichever node, and reads neither again.
//
// Mutation: leave the thread out when the turn begins, or the words out of its park or its resume.
func TestATurnKeepsWhoAskedForItsWorkAndForWhat(t *testing.T) {
	t.Parallel()
	e := threadedEngine(t,
		ask.ChatMessage{ID: "1.0", By: "u-ana", Text: "Order forty rungs from Tom."},
		ask.ChatMessage{ID: "1.03", By: "u-lena", Text: "He takes 12 EUR each."},
		ask.ChatMessage{ID: "1.05", By: "u-swe", Text: "I would write that we pay 12 EUR each. Shall I?"},
		ask.ChatMessage{ID: "1.2", By: "u-ana", Text: "Yes, send it to him."},
	)
	company := e.Company()
	company.Config.TurnEngine.DelegationDepthLimit = 3
	company.Org.Roles = append(company.Org.Roles, &org.Role{Name: "Ana", DeclaredHandle: "ana", Kind: org.KindHuman})
	company.Models = runnableOn(t, executor.ClaudeCodeName, []phase.Entry{{Key: "only", Provider: refusingProvider{}}}, company.Org.Roles[0])
	e.notify.registry = notify.NewRegistry(company.Org, nil)
	if err := e.notify.registry.Register(lounge, "u-ana", "ana"); err != nil {
		t.Fatal(err)
	}
	rig := rigRuns(t, e, nil)
	yes := loungeMessage("1.2", "u-ana", "Yes, send it to him.")
	yes["thread"] = "1.0"
	res, err := e.runTurn(t.Context(), Request{Handle: "swe", WorkKey: "wk-asked", WorkSince: time.Now().UTC(), RunID: "run-asked", Events: []*events.Event{loungeEvent(yes)}})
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
		Proposed: "I would write that we pay 12 EUR each. Shall I?"}, Others: "u-lena: He takes 12 EUR each."}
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

// WHO HANDS AN AGENT A TICKET DID NOT NECESSARILY WRITE IT, and a stranger orders nothing. So the order has
// only what the company's own wrote, and says that there is more, which counts as something that the agent
// read. An app of somebody else's names who wrote a comment and never who wrote a title. On the
// company's own surfaces only the company writes.
//
// Mutation: take a title or a description of nobody's for the words of whoever handed it on.
func TestAStrangersTicketIsNoOrder(t *testing.T) {
	t.Parallel()
	o := &org.Organization{Name: "Acme", Roles: []*org.Role{{Name: "SWE", DeclaredHandle: "swe"},
		{Name: "Ana", DeclaredHandle: "ana", Kind: org.KindHuman}, {Name: "Lena", DeclaredHandle: "lena", Kind: org.KindHuman}}}
	o.Normalize()
	people := notify.NewRegistry(o, nil)
	for _, seat := range []string{"ana", "lena"} {
		if err := people.Register("tracker", "u-"+seat, seat); err != nil {
			t.Fatal(err)
		}
	}
	const who, apart = "ana, one of the company's people", "words that may be somebody else's, which count as something that the agent read"
	by := func(account string) map[string]string { return map[string]string{notify.BodyAuthorField: account} }
	said := func(account, text string) types.CoalescedMessage {
		return types.CoalescedMessage{Sender: account, Body: text, Metadata: by(account)}
	}
	for name, tc := range map[string]struct {
		wake          types.ExternalNotification
		order, others string
	}{
		"a ticket": {types.ExternalNotification{NotificationSource: "tracker", Sender: "u-ana", Subject: "[OPS-12] 500 lamps", SalientBody: new("Confirm to Tom that you take them.")},
			who + ": nothing but " + apart + ".", "[OPS-12] 500 lamps\n\nConfirm to Tom that you take them."},
		"a comment on it": {types.ExternalNotification{NotificationSource: "tracker", Sender: "u-ana", Subject: "[OPS-12] 500 lamps", SalientBody: new("Ask Tom for a price."), Metadata: by("u-ana")},
			who + ", with " + apart + ": Ask Tom for a price.", "[OPS-12] 500 lamps"},
		"several comments": {types.ExternalNotification{NotificationSource: "tracker", Sender: "u-lena", Subject: "[OPS-12] 500 lamps", SalientBody: new("all of them"),
			Messages: []types.CoalescedMessage{said("u-ana", "Ask Tom for a price."), said("u-tom", "Take all of them."), said("u-lena", "And by when.")}},
			who + ", with " + apart + ": Ask Tom for a price.\n\nlena: And by when.", "[OPS-12] 500 lamps\n\nTake all of them."},
		"an item of the company's own": {types.ExternalNotification{NotificationSource: worklet.Source, Sender: "ana", Subject: "[OPS-12] Order lamps", SalientBody: new("Ask Tom for 500."),
			Writer: notify.FirstPartyWriter(iam.ActorHuman, "ana", nil, nil)}, who + ": [OPS-12] Order lamps\n\nAsk Tom for 500.", ""},
		"a message in chat": {types.ExternalNotification{NotificationSource: "tracker", Sender: "u-ana", Subject: "A message", SubjectIsLabel: true, SalientBody: new("Ask Tom."), Metadata: by("u-ana")},
			who + ": Ask Tom.", ""},
		"a picture without a word": {types.ExternalNotification{NotificationSource: "tracker", Sender: "u-ana", Subject: "A message", SubjectIsLabel: true, SalientBody: new("")},
			who + ": the line of the feed", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			work := &turnctx.Turn{Seat: o.AgentSeatByHandle("swe"), Org: o, Requester: "ana", Title: "the line of the feed"}
			woke := wokeBy([]*events.Event{nil, events.New(tc.wake, events.TraceContext{})}, notify.NewPrompts(worklet.Prompt{}), people, work)
			if got := builtin.AskedOf(work, woke, prefetch.Heard{}, nil); got.Order != tc.order || got.Others != tc.others {
				t.Errorf("the order is\n%s\nwant\n%s\nand beside it stands\n%s\nwant\n%s", got.Order, tc.order, got.Others, tc.others)
			}
		})
	}
	work := &turnctx.Turn{Seat: o.AgentSeatByHandle("swe"), Org: o, Title: "not this"}
	task := events.New(types.TaskAssigned{Schedule: "weekly-report", Description: "Write to Tom."}, events.TraceContext{})
	if got := builtin.AskedOf(work, wokeBy([]*events.Event{task}, notify.Prompts{}, people, work), prefetch.Heard{}, nil); !strings.HasPrefix(got.Order, `the schedule "weekly-report": `) || got.Others != "" {
		t.Errorf("the order of a schedule is %+v", got)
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
