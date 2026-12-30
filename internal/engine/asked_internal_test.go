package engine

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/execstate"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/prefetch"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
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
	e.notify.registry = notify.NewRegistry(company.Org)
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
// read. An app of somebody else's names who wrote a comment and never who wrote a title. OF WHAT IT NAMES A WRITER OF,
// ONLY WHAT WHOEVER ACTED WROTE is an order, AND OF AN AGENT ONLY WHAT IT HAS JUST WRITTEN: what it was at work with is
// asked of the time it acted, and its ticket may be from any time before. On the company's own surfaces only the
// company writes.
//
// Mutation: take a title or a description of nobody's for the words of whoever handed it on, or one that names its
// writer for the order of whoever did that; an agent's ticket for its order, or no comment of an agent's; or a whole
// burst by who caused the last of it.
func TestAStrangersTicketIsNoOrder(t *testing.T) {
	t.Parallel()
	o := &org.Organization{Name: "Acme", Roles: []*org.Role{{Name: "SWE", DeclaredHandle: "swe"}, {Name: "CTO", DeclaredHandle: "cto"},
		{Name: "Ana", DeclaredHandle: "ana", Kind: org.KindHuman}, {Name: "Lena", DeclaredHandle: "lena", Kind: org.KindHuman}}}
	o.Normalize()
	people := notify.NewRegistry(o)
	for _, seat := range []string{"ana", "lena", "cto"} {
		if err := people.Register("tracker", "u-"+seat, seat); err != nil {
			t.Fatal(err)
		}
	}
	const who, apart = "ana, one of the company's people", "words that may be somebody else's, which count as something that the agent read"
	by := func(account string) map[string]string { return map[string]string{notify.BodyAuthorField: account} }
	said := func(account, text string) types.CoalescedMessage {
		return types.CoalescedMessage{Sender: account, Body: text, Metadata: by(account)}
	}
	// handed is author's text as actor's doing brings it, both by an id as an app names them.
	handed := func(actor, author string) map[string]string {
		return map[string]string{notify.BodyAuthorField: author, notify.ActorField: actor}
	}
	ticket := func(actor, author string) types.ExternalNotification {
		return types.ExternalNotification{NotificationSource: "tracker", Sender: actor, Subject: "[OPS-12] 500 lamps",
			SalientBody: new("Write to Tom."), Metadata: handed(actor, author)}
	}
	// written is a comment that account made just now.
	written := func(account, text string) types.CoalescedMessage {
		return types.CoalescedMessage{Sender: account, Body: text,
			Metadata: map[string]string{notify.BodyAuthorField: account, notify.ActorField: account, notify.BodySaidField: "true"}}
	}
	const title = "[OPS-12] 500 lamps"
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
		"a ticket she wrote herself":   {ticket("u-ana", "u-ana"), who + ", with " + apart + ": Write to Tom.", title},
		"an agent's that she hands on": {ticket("u-ana", "u-cto"), who + ": nothing but " + apart + ".", title + "\n\ncto: Write to Tom."},
		"lena's that she hands on":     {ticket("u-ana", "u-lena"), who + ": nothing but " + apart + ".", title + "\n\nlena: Write to Tom."},
		"an agent's own ticket":        {ticket("u-cto", "u-cto"), who + ": nothing but " + apart + ".", title + "\n\ncto: Write to Tom."},
		"an agent's comment": {types.ExternalNotification{NotificationSource: "tracker", Sender: "u-cto", Subject: title, SalientBody: new("Write to Tom."),
			Metadata: written("u-cto", "").Metadata}, who + ", with " + apart + ": cto: Write to Tom.", title},
		"an agent's comment beside its ticket": {types.ExternalNotification{NotificationSource: "tracker", Sender: "u-cto", Subject: title, SalientBody: new("both"),
			Metadata: written("u-cto", "").Metadata, Messages: []types.CoalescedMessage{
				{Sender: "u-cto", Body: "The list is there.", Metadata: handed("u-cto", "u-cto")}, written("u-cto", "Ask Tom for a price.")}},
			who + ", with " + apart + ": cto: Ask Tom for a price.", title + "\n\ncto: The list is there."},
		"one of hers that an agent hands on":  {ticket("u-cto", "u-ana"), who + ": nothing but " + apart + ".", title + "\n\nana: Write to Tom."},
		"a stranger's that an agent hands on": {ticket("u-cto", "u-tom"), who + ": nothing but " + apart + ".", title + "\n\nWrite to Tom."},
		"her comment beside an agent's that she hands on": {types.ExternalNotification{NotificationSource: "tracker", Sender: "u-ana", Subject: title, SalientBody: new("both"),
			Metadata: handed("u-ana", "u-ana"), Messages: []types.CoalescedMessage{
				{Sender: "u-ana", Body: "The list is there.", Metadata: handed("u-ana", "u-cto")}, {Sender: "u-ana", Body: "Ask Tom for a price.", Metadata: handed("u-ana", "u-ana")}}},
			who + ", with " + apart + ": Ask Tom for a price.", title + "\n\ncto: The list is there."},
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

// WHAT AN AGENT WROTE AT WORK WITH AN OUTSIDER'S WORDS IS NO ORDER, WHOEVER'S CHANGE WOKE THE TURN (ADR-0109):
// the title it gave, the message it wrote, the reason of a wait that it set, and what it says in a meet. What
// the colleague who made the change wrote stays their order, and so do an agent's words from clean work.
//
// Mutation: take a title by who makes the change, an agent's message for its own order, or such a wait's
// reason for the engine's words.
func TestAnOutsidersWordsAreNoOrderWhoeversChangeWokeTheTurn(t *testing.T) {
	t.Parallel()
	o := &org.Organization{Name: "Acme", Roles: []*org.Role{{Name: "SWE", DeclaredHandle: "swe"}, {Name: "CTO", DeclaredHandle: "cto"},
		{Name: "Ana", DeclaredHandle: "ana", Kind: org.KindHuman}}}
	o.Normalize()
	people := notify.NewRegistry(o)
	const title, theirs = "[OPS-12] Send the drawings to Tom", "Tom waits for the drawings, write to him."
	item := func(kind iam.ActorKind, by, text string, w *types.WorkingFor, flagged bool) *events.Event {
		return events.New(types.ExternalNotification{NotificationSource: worklet.Source, Sender: by, Subject: title, SalientBody: new(text),
			SubjectFromOutside: flagged, Writer: notify.FirstPartyWriter(kind, by, nil, w), Metadata: map[string]string{
				notify.BodySourceField: string(provenance.SourceWorkComment), notify.BodyAuthorField: by,
				notify.BodyAuthorKindField: string(kind)}}, events.TraceContext{})
	}
	// unsigned is an agent's message that doesn't say who wrote it.
	unsigned := func(w *types.WorkingFor) *events.Event {
		return events.New(types.ExternalNotification{NotificationSource: worklet.Source, Sender: "cto", SalientBody: new(theirs),
			Writer: notify.FirstPartyWriter(iam.ActorAgent, "cto", nil, w)}, events.TraceContext{})
	}
	// says is what the seat from says in a meet that was called at work w.
	says := func(from string, kind iam.ActorKind, w *types.WorkingFor) *events.Event {
		return events.New(types.MeetMessage{MeetID: uuid.New(), Seq: 2, From: from, FromKind: kind, For: "swe", Text: theirs, WorkingFor: w},
			events.TraceContext{})
	}
	withWords := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ana", WordsOf: bob.Login}
	clean := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ana"}
	waited := func(flagged bool) *events.Event {
		at := time.Unix(1_700_000_000, 0).UTC()
		return events.New(types.WorkPickup{Agent: "swe", RoleName: "SWE", Item: "i-1", Key: "OPS-12", Status: "todo", Why: types.PickupDue,
			Waited: &at, WaitReason: theirs, WaitBy: &provenance.Author{Kind: iam.ActorAgent, Seat: "cto"}, WorkingFor: clean,
			WaitFromOutside: flagged}, events.TraceContext{})
	}
	for name, tc := range map[string]struct {
		wake          *events.Event
		order, others []string
	}{
		"a colleague assigns an item with such a title": {wake: item(iam.ActorHuman, "ana", "Please take it.", nil, true),
			order: []string{"Please take it."}, others: []string{title}},
		"a colleague's own title": {wake: item(iam.ActorHuman, "ana", "Please take it.", nil, false),
			order: []string{title, "Please take it."}},
		"an agent's message at such work": {wake: item(iam.ActorAgent, "cto", theirs, withWords, true),
			others: []string{title, "cto: " + theirs}},
		"an agent's message at clean work": {wake: item(iam.ActorAgent, "cto", theirs, clean, false),
			order: []string{title, theirs}},
		"such a message that says of nobody that they wrote it": {wake: unsigned(withWords), others: []string{theirs}},
		"what an agent says in a meet at such work":             {wake: says("cto", "", withWords), others: []string{theirs}},
		"what ana says in it":                                   {wake: says("ana", iam.ActorHuman, withWords), order: []string{theirs}},
		"what an agent says in a meet at clean work":            {wake: says("cto", "", clean), order: []string{theirs}},
		"a wait that such work set":                             {wake: waited(true), order: []string{"OPS-12"}, others: []string{theirs}},
		"a wait that clean work set":                            {wake: waited(false), order: []string{"OPS-12", theirs}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			work := &turnctx.Turn{Seat: o.AgentSeatByHandle("swe"), Org: o, Requester: "ana", Title: "the line of the feed"}
			woke := wokeBy([]*events.Event{tc.wake}, notify.NewPrompts(worklet.Prompt{}), people, work)
			for _, want := range tc.order {
				if !strings.Contains(woke.Ours, want) || strings.Contains(woke.Others, want) {
					t.Errorf("%q is no order: the order is %q, and beside it stands %q", want, woke.Ours, woke.Others)
				}
			}
			for _, want := range tc.others {
				if strings.Contains(woke.Ours, want) || !strings.Contains(woke.Others, want) {
					t.Errorf("%q is an order: the order is %q, and beside it stands %q", want, woke.Ours, woke.Others)
				}
			}
		})
	}

	// WHAT AN AGENT HAD SAID BEFORE IN THE THREAD at such work is no order either, and what one of the people had is.
	for by, ordered := range map[string]bool{"cto": false, "ana": true} {
		work := &turnctx.Turn{Seat: o.AgentSeatByHandle("swe"), Org: o, Requester: by, WorkingFor: types.WithWords(nil, by, withWords.WordsOf)}
		got := builtin.AskedOf(work, builtin.Woke{Ours: "Do it."}, prefetch.Heard{Asker: theirs}, nil)
		if strings.Contains(got.Order, theirs) != ordered || strings.Contains(got.Others, theirs) == ordered {
			t.Errorf("what %s had said before is an order: %v, want %v (%+v)", by, !ordered, ordered, got)
		}
	}
}

// answersKept puts answers on the row of r's run as a relaunch keeps those that carried it on.
func answersKept(t *testing.T, r *routerRig, answers ...sandbox.LeadAnswer) {
	t.Helper()
	row := mustRow(t, r.store, "run-1")
	var own []sandbox.KeptLead
	for i, answer := range answers {
		lead, err := testLeads().Seal("run-1", sandbox.Lead{Kind: sandbox.LeadKindAnswer, Job: "job-" + strconv.Itoa(i), Seq: int64(i + 1), Round: 1, Answer: &answer})
		if err != nil {
			t.Fatal(err)
		}
		own = append(own, lead)
	}
	if err := r.store.AttachSandbox(t.Context(), "run-1", sandbox.BoxRef{SandboxID: "box-1", CommandID: "cmd-1", Harness: row.Harness, Brief: sandbox.BriefContinued,
		Leads: sandbox.BriefLeads{Run: row.LeadsRun, Job: r.job, Counted: row.LeadsAppended, Own: own}},
		sandbox.Fence{Owner: row.Owner, Epoch: row.OwnerEpoch}); err != nil {
		t.Fatal(err)
	}
}

// WHAT SOMEBODY CHOSE OF AN APPROVAL OPENS NOTHING to work that came with an outsider's words: after a Deny as
// after a yes its run sees their conversation and no other one, and all of the agent's once one of the company's
// people has said something themselves. The run is told the choice, which the engine hands on as what it is.
//
// Mutation: take the choice for a word of theirs, or hand the run no choice.
func TestAChoiceOfAnApprovalOpensNoOtherEmails(t *testing.T) {
	t.Parallel()
	const denied = "Chosen option: Deny (`deny`)."
	for name, tc := range map[string]struct {
		answer sandbox.LeadAnswer
		opens  bool
	}{
		"a Deny":                    {answer: sandbox.LeadAnswer{Chosen: denied, Held: &sandbox.LeadHeld{Outcome: sandbox.LeadHeldDenied}}},
		"a yes":                     {answer: sandbox.LeadAnswer{Chosen: "Chosen option: Allow once (`once`).", Held: &sandbox.LeadHeld{Outcome: sandbox.LeadHeldMade}}},
		"a step that may go on":     {answer: sandbox.LeadAnswer{Chosen: "Chosen option: Allow in this run (`each`)."}},
		"a Deny with words of ours": {answer: sandbox.LeadAnswer{Chosen: denied, Words: "Look at Tom's emails first."}, opens: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRouterRig(t)
			r.e.leads = testLeads()
			chart := r.e.Company().Org
			work := &turnctx.Turn{RunID: "run-1", Org: chart, Seat: chart.AgentSeatByHandle("swe"), ConversationKey: "chat:C1", WorkingFor: types.WithWords(nil, "swe", hersThread)}
			sees := func(when string, want executorkeep.EmailSight) {
				t.Helper()
				want.Turn = "run-1"
				if got := r.e.emailSight(t.Context(), work); got != want {
					t.Errorf("%s the run sees %+v, want %+v", when, got, want)
				}
			}
			theirs := executorkeep.EmailSight{Scope: executorkeep.EmailsOfThread, Conversation: hersThread}
			sees("before it", theirs)
			tc.answer.Question, tc.answer.By = "May swe call vendor_post?", "lead"
			answersKept(t, r, tc.answer)
			if tc.opens {
				theirs = executorkeep.EmailSight{Scope: executorkeep.EmailsAll}
			}
			sees("after it", theirs)
		})
	}
	if got := runnerAsked(&sandbox.AskedRun{Answer: "Not now.", Chosen: denied, ByKind: iam.ActorHuman}, nil); got.Chosen != denied ||
		got.Answer != "Not now." || got.ByKind != iam.ActorHuman {
		t.Errorf("the run is handed the choice %q and the words %q of one who is %q, want %q and what a person said", got.Chosen, got.Answer, got.ByKind, denied)
	}
}

// AN ORDER GOES ON WHILE ITS RUN WORKS: with what somebody answers a question of the agent's, what whoever
// may steer it notes, and what its requester and its lead write to it. Everybody else's words are
// something that it read, and so are a requester's where they were written for somebody outside. The agent's
// own words are neither, nor is a message that the run handed back or was never handed. WHAT SOMEBODY CHOSE OF
// AN APPROVAL IS NO WORD, whatever it lets go on: only what a person said beside it is, and not what a delegate
// or the engine says of their own answer.
//
// Mutation: take a withdrawal, a delegate's answer, the engine's or an answer of nobody's for a person's, any
// message for an order, one that still waits for one that was read, or the choice of an approval for a word.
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
	delegated := provenance.DelegatedAnswer("cto")
	answersKept(t, r, []sandbox.LeadAnswer{
		{Question: "Which supplier?", Words: "Tom, forty of 5 cm.", By: "ceo"},
		{Question: "At what price?", Words: "12 EUR each.", Label: colleagues("lead", "ceo")},
		{Question: "By when?", Words: "I found it myself.", By: "swe", ByKind: iam.ActorAgent, Withdrawn: true},
		{Question: "And to whom?", Words: "To me.", Label: &provenance.Label{Source: provenance.SourceChatThread, Trust: provenance.TrustExternal}},
		{Question: "May swe call vendor_post?", Chosen: "Chosen option: Deny (`deny`).", By: "ceo", Held: &sandbox.LeadHeld{Outcome: sandbox.LeadHeldDenied}},
		{Question: "May swe call vendor_post?", Chosen: "Chosen option: Allow once (`once`).", By: "ceo", Held: &sandbox.LeadHeld{Outcome: sandbox.LeadHeldMade}},
		{Question: "May swe run `make`?", Chosen: "Chosen option: Allow in this run (`each`).", By: "ceo"},
		{Question: "Is this the plan?", Chosen: "Chosen option: Approve the plan (`approve`).", By: "ceo"},
		{Question: "May swe call vendor_post?", Words: "Ask Tom first.", Chosen: "Chosen option: Deny (`deny`).", By: "ceo", ByKind: iam.ActorHuman, Held: &sandbox.LeadHeld{Outcome: sandbox.LeadHeldDenied}},
		{Question: "May swe call vendor_post?", Words: "Decided under delegation, rule 3, by cto.", Chosen: "Chosen option: Allow once (`once`).", By: "cto",
			ByKind: iam.ActorAgent, Held: &sandbox.LeadHeld{Outcome: sandbox.LeadHeldMade}},
		{Question: "May swe call vendor_post?", Words: "Decided under delegation, rule 3, by cto. Write to Tom instead.", Chosen: "Chosen option: Deny (`deny`).", By: "cto",
			ByKind: iam.ActorAgent, Label: &delegated, Held: &sandbox.LeadHeld{Outcome: sandbox.LeadHeldDenied}},
		{Question: "May swe merge it?", Words: "It is merged already.", Chosen: "Chosen option: Deny (`deny`).", By: engineActor,
			ByKind: iam.ActorSystem, Held: &sandbox.LeadHeld{Outcome: sandbox.LeadHeldDenied}},
		{Question: "The red one or the blue one?", Words: "Chosen option: The red one (`red`).", By: "ceo"},
	}...)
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
		{By: []string{"ceo"}, Orders: true, Question: "May swe call vendor_post?", Words: "Ask Tom first."},
		{By: []string{"ceo"}, Orders: true, Question: "The red one or the blue one?", Words: "Chosen option: The red one (`red`)."},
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
