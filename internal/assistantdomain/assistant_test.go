package assistantdomain_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/proposal"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/store"
)

// ANOTHER PERSON'S CONVERSATION IS NOT FOUND, at the store, on every read.
//
// Never forbidden (ADR-0053): every read is keyed on the owner, so a
// conversation, its transcript, turn, card and proposal are each not found to
// anybody else, and a listing shows them nothing. Mutation: drop the owner
// clause from any one read and its case here goes red.
func TestAnotherPersonsConversationIsNotFound(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	ada, bob := uuid.New(), uuid.New()
	adaCall := person(ada, "ada")
	conversation := n.conversation(adaCall, "Payroll")
	turn := n.openTurn(adaCall, conversation)
	message := n.say(adaCall, turn, 1, wire.RoleUser, "What did we spend?")
	card := assistantdomain.CardID(turn, 1)
	if _, err := n.writer.RecordCard(t.Context(), fresh(adaCall), turn, wire.CardEvent{
		CardID: card, MessageID: message,
		Card: wire.Card{Type: wire.CardNotice, Notice: &wire.NoticeCard{
			Tone: wire.NoticeTones[0], Text: "Spend is up"}},
	}, []string{"worklet"}); err != nil {
		t.Fatalf("record a card: %v", err)
	}
	proposal := n.propose(adaCall, turn)

	ctx := t.Context()
	for name, read := range map[string]func(owner uuid.UUID) error{
		"the conversation": func(o uuid.UUID) error { _, err := n.reader.Conversation(ctx, o, conversation); return err },
		"the transcript":   func(o uuid.UUID) error { _, err := n.reader.Transcript(ctx, o, conversation); return err },
		"the turn":         func(o uuid.UUID) error { _, err := n.reader.Turn(ctx, o, turn); return err },
		"the card":         func(o uuid.UUID) error { _, err := n.reader.Card(ctx, o, card); return err },
		"the proposal":     func(o uuid.UUID) error { _, err := n.reader.Proposal(ctx, o, proposal); return err },
	} {
		if err := read(ada); err != nil {
			t.Errorf("%s does not read for its owner: %v", name, err)
		}
		if err := read(bob); !errors.Is(err, assistantdomain.ErrNotFound) {
			t.Errorf("%s reads for another person as %v, want not found", name, err)
		}
	}
	list, err := n.reader.Conversations(ctx, bob, "", 0, "")
	if err != nil {
		t.Fatalf("list bob's conversations: %v", err)
	}
	if len(list.Conversations) != 0 {
		t.Errorf("bob's listing shows %d of ada's conversations", len(list.Conversations))
	}
	// AND NOBODY WRITES INTO IT: a turn opened, a message recorded or a
	// proposal decided with another owner is refused as not found.
	bobCall := person(bob, "bob")
	if _, _, err := n.writer.OpenTurn(ctx, bobCall, assistantdomain.NewTurn{
		Conversation: conversation, Turn: uuid.New(), Node: n.id, Incarnation: n.boot(),
	}); !errors.Is(err, assistantdomain.ErrNotFound) {
		t.Errorf("bob opening a turn in ada's conversation answers %v, want not found", err)
	}
	if _, err := n.writer.RecordMessage(ctx, fresh(bobCall), turn, assistantdomain.NewMessage{
		ID: assistantdomain.MessageID(turn, 9), Role: wire.RoleUser, Text: "mine now",
	}); !errors.Is(err, assistantdomain.ErrNotFound) {
		t.Errorf("bob recording into ada's turn answers %v, want not found", err)
	}
	if _, err := n.writer.Approve(ctx, fresh(bobCall), proposal); !errors.Is(err, assistantdomain.ErrNotFound) {
		t.Errorf("bob approving ada's proposal answers %v, want not found", err)
	}
}

// A TRANSCRIPT IS WHAT ITS OWNER SAW, opened, in order: the messages with their
// page chips, the steps, the cards and the proposal at its state now.
func TestATranscriptReadsBackWhatWasRecorded(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	ada := uuid.New()
	c := person(ada, "ada")
	conversation := n.conversation(c, "Payroll")
	turn := n.openTurn(c, conversation)
	n.say(c, turn, 1, wire.RoleUser, "What did we spend?")
	n.say(c, turn, 2, wire.RoleAssistant, "About 12 000 this week.")
	step := wire.StepEvent{StepID: assistantdomain.StepID(turn, 1), Index: 1, Tool: "get_spend",
		Label: "Read this week's spend", State: wire.StepDone, StartedAt: monday,
		Request: &wire.StepRequest{Method: "GET", Route: "/query/spend"}, Summary: "6 rows"}
	if _, err := n.writer.RecordStep(t.Context(), fresh(c), turn, step); err != nil {
		t.Fatalf("record a step: %v", err)
	}
	proposal := n.propose(c, turn)

	got, err := n.reader.Transcript(t.Context(), ada, conversation)
	if err != nil {
		t.Fatalf("read the transcript: %v", err)
	}
	switch {
	case got.Conversation.Title != "Payroll":
		t.Errorf("the title reads %q", got.Conversation.Title)
	case len(got.Messages) != 2 || got.Messages[0].Text != "What did we spend?" ||
		got.Messages[1].Text != "About 12 000 this week.":
		t.Errorf("the messages read %+v", got.Messages)
	case len(got.Steps) != 1 || got.Steps[0].Label != step.Label || got.Steps[0].Summary != "6 rows":
		t.Errorf("the steps read %+v", got.Steps)
	case len(got.Proposals) != 1 || got.Proposals[0].ID != proposal ||
		got.Proposals[0].State != wire.ProposalProposed ||
		string(got.Proposals[0].Body) != `{"title":"Payroll review"}`:
		t.Errorf("the proposals read %+v", got.Proposals)
	case len(got.Turns) != 1 || got.Turns[0].Page == nil || got.Turns[0].Page.Title != "Worklet › Tasks":
		t.Errorf("the turn reads %+v", got.Turns)
	case got.Conversation.OpenTurn != turn:
		t.Errorf("the open turn reads %s, want %s", got.Conversation.OpenTurn, turn)
	}
}

// A LISTING IS ORDERED BY ITS LAST ACTIVITY AND SAYS IT, so the time a client
// shows beside each conversation reads down the list in order. A retitle moves
// updated_at, not activity: a conversation used first and retitled last stays
// below the one used after it, and its last_activity_at is what the order was
// decided by. Mutation: leave LastActivityAt out of Summary, or order by
// updated_at, and this fails.
func TestAListingIsOrderedByTheActivityItShows(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	ada := uuid.New()
	c := person(ada, "ada")
	ctx := t.Context()
	first := n.conversation(c, "Payroll")
	n.openTurn(c, first)
	second := n.conversation(c, "Hiring plan")
	n.openTurn(c, second)
	if _, err := n.writer.TitleConversation(ctx, fresh(c), first, "Payroll, October", wire.TitleByModel); err != nil {
		t.Fatalf("retitle the first conversation: %v", err)
	}
	list, err := n.reader.Conversations(ctx, ada, "", 0, "")
	if err != nil {
		t.Fatalf("list ada's conversations: %v", err)
	}
	if len(list.Conversations) != 2 {
		t.Fatalf("ada's listing holds %d conversations, want 2", len(list.Conversations))
	}
	top, below := list.Conversations[0], list.Conversations[1]
	if top.ID != second || below.ID != first {
		t.Fatalf("the listing reads %s then %s, want the one used last (%s) first",
			top.ID, below.ID, second)
	}
	// THE CASE DISCRIMINATES only if the retitle put the first one's
	// updated_at past the second one's activity.
	if !below.UpdatedAt.After(top.LastActivityAt) {
		t.Fatalf("the retitle left updated_at at %s, not past the other's activity at %s",
			below.UpdatedAt, top.LastActivityAt)
	}
	for _, summary := range list.Conversations {
		stored, err := n.reader.Conversation(ctx, ada, summary.ID)
		if err != nil {
			t.Fatalf("read conversation %s: %v", summary.ID, err)
		}
		if summary.LastActivityAt.IsZero() || !summary.LastActivityAt.Equal(stored.LastActivityAt) {
			t.Errorf("conversation %s lists its activity as %s, and it is %s", summary.ID,
				summary.LastActivityAt, stored.LastActivityAt)
		}
	}
	if top.LastActivityAt.Before(below.LastActivityAt) {
		t.Errorf("the listing's activity reads %s above %s, out of order",
			top.LastActivityAt, below.LastActivityAt)
	}
}

// A PAGE TITLE THE WIRE TAKES IS ONE A TURN AND ITS MESSAGE STORE.
//
// The page chip is the page context's title, which the wire takes at
// wire.PageTitleMaxRunes characters (three bytes each in Japanese, four in
// emoji), well past a conversation title's TitleMaxBytes. Each title here
// validates, opens its turn, records its message and reads back whole, and one
// byte past the wire's bound is refused. Mutation: hold the chip's title to
// TitleMaxBytes, and the Japanese title's turn is refused.
func TestAPageTitleTheWireTakesIsOneATurnStores(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	c := person(uuid.New(), "ada")
	for _, title := range []string{
		"Knowledge › " + strings.Repeat("設", wire.PageTitleMaxRunes-len([]rune("Knowledge › "))),
		strings.Repeat("😀", wire.PageTitleMaxRunes),
	} {
		page := wire.PageContext{Screen: "knowledge-page", Title: title}
		if err := page.Validate(); err != nil {
			t.Fatalf("the wire refuses a title of %d bytes: %v", len(title), err)
		}
		if len(title) <= assistantdomain.TitleMaxBytes {
			t.Fatalf("a title of %d bytes is within a conversation title's bound, so it "+
				"proves nothing", len(title))
		}
		chip := &wire.PageChip{Title: title, Screen: page.Screen}
		conversation := n.conversation(c, "")
		turn := uuid.New()
		if _, _, err := n.writer.OpenTurn(t.Context(), fresh(c), assistantdomain.NewTurn{
			Conversation: conversation, Turn: turn, Node: n.id, Incarnation: n.boot(), Model: "claude", Page: chip,
		}); err != nil {
			t.Errorf("a question asked on a page titled in %d bytes opens no turn: %v",
				len(title), err)
			continue
		}
		if _, err := n.writer.RecordMessage(t.Context(), fresh(c), turn, assistantdomain.NewMessage{
			ID: assistantdomain.MessageID(turn, 0), Role: wire.RoleUser, Text: "What is this?",
			Page: chip,
		}); err != nil {
			t.Errorf("its question is not recorded with its page chip: %v", err)
		}
		if row, err := n.reader.Turn(t.Context(), c.Owner, turn); err != nil || row.Page == nil ||
			row.Page.Title != title {
			t.Errorf("the turn reads back %+v, %v; want its whole title", row.Page, err)
		}
	}
	over := &wire.PageChip{Title: strings.Repeat("x", wire.PageTitleMaxBytes+1), Screen: "x"}
	if _, _, err := n.writer.OpenTurn(t.Context(), fresh(c), assistantdomain.NewTurn{
		Conversation: n.conversation(c, ""), Turn: uuid.New(), Node: n.id, Incarnation: n.boot(), Page: over,
	}); !errors.Is(err, assistantdomain.ErrInvalid) {
		t.Errorf("a chip title past the wire's bound opens a turn: %v", err)
	}
}

// AN ANSWER NAMES THE OUTSIDE TEXT IT WAS WRITTEN AFTER (ADR-0186): the
// source is applied with the message and read back with it, so a later turn
// whose history carries the answer is told of it; an answer written after
// none names none, and a person's message or an undeclared source is refused.
// Mutation: drop the column from the applier or the reader, and this fails.
func TestAnAnswerNamesTheOutsideTextItWasWrittenAfter(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	c := person(uuid.New(), "ada")
	conversation := n.conversation(c, "")
	turn := n.openTurn(c, conversation)
	after, clean := assistantdomain.MessageID(turn, 1), assistantdomain.MessageID(turn, 2)
	for id, outside := range map[uuid.UUID]provenance.Source{after: provenance.SourceAPIAnswer, clean: ""} {
		if _, err := n.writer.RecordMessage(t.Context(), fresh(c), turn, assistantdomain.NewMessage{
			ID: id, Role: wire.RoleAssistant, Text: "An answer.", Outside: outside,
		}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := n.reader.Transcript(t.Context(), c.Owner, conversation)
	if err != nil {
		t.Fatal(err)
	}
	read := map[uuid.UUID]provenance.Source{}
	for _, m := range got.Messages {
		read[m.ID] = m.Outside
	}
	if read[after] != provenance.SourceAPIAnswer || read[clean] != "" {
		t.Errorf("the answers read back %v, want %s on the one written after outside text", read,
			provenance.SourceAPIAnswer)
	}
	for name, m := range map[string]assistantdomain.NewMessage{
		"the person's message": {Role: wire.RoleUser, Text: "Hi", Outside: provenance.SourceWebPage},
		"an undeclared source": {Role: wire.RoleAssistant, Text: "Hi", Outside: "a_rumour"},
	} {
		m.ID = uuid.New()
		if _, err := n.writer.RecordMessage(t.Context(), fresh(c), turn, m); !errors.Is(err,
			assistantdomain.ErrInvalid) {
			t.Errorf("%s naming an outside source is recorded: %v", name, err)
		}
	}
}

// A TURN NAMES THE PLAN STEP IT WORKED IN A BROWSER, AND ONLY THAT TURN
// (ADR-0186): the binding is applied with the turn's open and read back with
// its row, so a reload draws the turn inside its step; an ordinary turn names
// none, and a binding with no step is refused. Mutation: drop the columns from
// the applier or the reader, and this fails.
func TestATurnNamesThePlanStepItWorkedInABrowser(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	c := person(uuid.New(), "ada")
	conversation := n.conversation(c, "")
	bound, plan := uuid.New(), uuid.New()
	if _, _, err := n.writer.OpenTurn(t.Context(), fresh(c), assistantdomain.NewTurn{
		Conversation: conversation, Turn: bound, Node: n.id, Incarnation: n.boot(),
		Browser: &wire.TurnBrowser{PlanID: plan, Step: "make-key"},
	}); err != nil {
		t.Fatal(err)
	}
	if row, err := n.reader.Turn(t.Context(), c.Owner, bound); err != nil || row.Browser == nil ||
		*row.Browser != (wire.TurnBrowser{PlanID: plan, Step: "make-key"}) {
		t.Errorf("the bound turn reads back %+v, %v; want its plan step", row.Browser, err)
	}
	plain := n.openTurn(c, n.conversation(c, ""))
	if row, err := n.reader.Turn(t.Context(), c.Owner, plain); err != nil || row.Browser != nil {
		t.Errorf("an ordinary turn reads back %+v, %v; want no plan step", row.Browser, err)
	}
	if _, _, err := n.writer.OpenTurn(t.Context(), fresh(c), assistantdomain.NewTurn{
		Conversation: n.conversation(c, ""), Turn: uuid.New(), Node: n.id, Incarnation: n.boot(),
		Browser: &wire.TurnBrowser{PlanID: plan},
	}); !errors.Is(err, assistantdomain.ErrInvalid) {
		t.Errorf("a binding with no step opens a turn: %v", err)
	}
}

// A LISTING READS A BROWSER RUN AS ONE STATE until it ends (ADR-0186): its
// newest turn bound to a plan step and running or parked on a browser call is
// browsing, never the approval wait its parks are recorded as; a change of its
// own waiting on the person, an ended run and an ordinary parked turn are not.
// Mutation: read the flag off the binding alone, or off the state alone, and
// a case fails.
func TestAListingReadsABrowserRunAsOneStateUntilItEnds(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	c := person(uuid.New(), "ada")
	browsing := func(conversation uuid.UUID) bool {
		t.Helper()
		row, err := n.reader.Conversation(t.Context(), c.Owner, conversation)
		if err != nil {
			t.Fatalf("read the conversation: %v", err)
		}
		if row.Summary().LastTurnBrowsing != row.LastTurnBrowsing {
			t.Fatalf("the summary says %v and the row %v", row.Summary().LastTurnBrowsing, row.LastTurnBrowsing)
		}
		return row.LastTurnBrowsing
	}
	bind := func() (uuid.UUID, uuid.UUID) {
		t.Helper()
		conversation, run := n.conversation(c, ""), uuid.New()
		if _, _, err := n.writer.OpenTurn(t.Context(), fresh(c), assistantdomain.NewTurn{
			Conversation: conversation, Turn: run, Node: n.id, Incarnation: n.boot(),
			Browser: &wire.TurnBrowser{PlanID: uuid.New(), Step: "make-key"},
		}); err != nil {
			t.Fatal(err)
		}
		return conversation, run
	}
	park := func(turn uuid.UUID) {
		t.Helper()
		if _, err := n.writer.ParkTurn(t.Context(), fresh(c), turn, []byte(`[{"role":"user"}]`), 1); err != nil {
			t.Fatalf("park the turn: %v", err)
		}
	}
	conversation, run := bind()
	if !browsing(conversation) {
		t.Error("a running browser run is not browsing")
	}
	park(run)
	if !browsing(conversation) {
		t.Error("a browser run parked on a browser call is not browsing")
	}
	if _, err := n.writer.CloseTurn(t.Context(), fresh(c), run,
		assistantdomain.TurnEnd{State: wire.TurnCompleted}); err != nil {
		t.Fatalf("close the run: %v", err)
	}
	if browsing(conversation) {
		t.Error("an ended browser run still reads browsing")
	}
	asking, change := bind()
	n.propose(c, change)
	park(change)
	if browsing(asking) {
		t.Error("a browser run waiting on a change of its own still reads browsing")
	}
	// A SITE'S RUN OUTSIDE A PLAN (ADR-0187) is a browser run from its first call.
	site := n.conversation(c, "")
	opened := n.openTurn(c, site)
	if _, err := n.writer.CreateProposal(t.Context(), fresh(c), assistantdomain.NewProposal{
		Turn: opened, Proposal: uuid.New(), Tool: "browser_open", Scope: wire.ScopeBrowser,
		Method: wire.BrowserMethod, Path: wire.BrowserActionPath + string(wire.BrowserOpen),
		Body: []byte(`{"url":"https://google.com"}`), RequestDigest: hex64("b"),
		Digest: "sha256:" + hex64("e"), OpKey: op("open"), Card: proposalCard(uuid.New()),
		SourceRevision: uuid.NewString(), ExpiresAt: fleettime.StoredLapse(monday.Add(15 * time.Minute)),
	}); err != nil {
		t.Fatalf("record the site's call: %v", err)
	}
	park(opened)
	if !browsing(site) {
		t.Error("a turn parked on its browser_open is not browsing")
	}
	plain := n.conversation(c, "")
	park(n.openTurn(c, plain))
	if browsing(plain) {
		t.Error("an ordinary parked turn reads browsing")
	}
}

// A LISTING SAYS A BROWSER RUN NEEDS THE PERSON exactly while its newest
// browser call waits on them: a page handed to them, or the desktop app's own
// question about a site or the page in front, once the call is on its way to
// the tab; a read or a step in flight is the run working. Mutation: read every
// browser call as waiting on the person, or none, and a case fails.
func TestAListingSaysABrowserRunNeedsThePersonOnlyWhileItAsksThem(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	c := person(uuid.New(), "ada")
	needs := func(conversation uuid.UUID) bool {
		t.Helper()
		row, err := n.reader.Conversation(t.Context(), c.Owner, conversation)
		if err != nil {
			t.Fatalf("read the conversation: %v", err)
		}
		if row.Summary().LastTurnNeedsInput != row.LastTurnNeedsInput {
			t.Fatalf("the summary says %v and the row %v", row.Summary().LastTurnNeedsInput, row.LastTurnNeedsInput)
		}
		return row.LastTurnNeedsInput
	}
	for _, tc := range []struct {
		call  wire.BrowserCall
		state wire.ProposalState
		want  bool
	}{
		{wire.BrowserOpen, wire.ProposalApproved, true},
		{wire.BrowserUseTab, wire.ProposalApproved, true},
		{wire.BrowserHandoff, wire.ProposalApproved, true},
		{wire.BrowserOpen, wire.ProposalProposed, false},
		{wire.BrowserRead, wire.ProposalApproved, false},
		{wire.BrowserAct, wire.ProposalApproved, false},
	} {
		conversation := n.conversation(c, "")
		turn := n.openTurn(c, conversation)
		call := uuid.New()
		if _, err := n.writer.CreateProposal(t.Context(), fresh(c), assistantdomain.NewProposal{
			Turn: turn, Proposal: call, Tool: "browser", Scope: wire.ScopeBrowser,
			Method: wire.BrowserMethod, Path: wire.BrowserActionPath + string(tc.call),
			Body: []byte(`{}`), RequestDigest: hex64("b"), Digest: "sha256:" + hex64("e"),
			OpKey: op(string(tc.call) + string(tc.state)), Card: proposalCard(uuid.New()),
			SourceRevision: uuid.NewString(), ExpiresAt: fleettime.StoredLapse(monday.Add(15 * time.Minute)),
		}); err != nil {
			t.Fatalf("record the %s call: %v", tc.call, err)
		}
		if tc.state == wire.ProposalApproved {
			if _, err := n.writer.Approve(t.Context(), fresh(c), call); err != nil {
				t.Fatalf("send the %s call: %v", tc.call, err)
			}
		}
		if _, err := n.writer.ParkTurn(t.Context(), fresh(c), turn, []byte(`[{"role":"user"}]`), 1); err != nil {
			t.Fatalf("park the turn: %v", err)
		}
		if got := needs(conversation); got != tc.want {
			t.Errorf("a run parked on %s %s needs the person %v, want %v", tc.call, tc.state, got, tc.want)
		}
	}
}

// A TURN NAMES THE PLAN STEP ITS QUESTION ASKED ABOUT, AND ONLY A TURN THE
// PLAN ASKED (ADR-0186): the plan's own question is applied with the turn's
// open and read back with its row, so the drawer and a later turn read it as
// the plan's and never as the person's; a question the person wrote names
// none, and a turn naming both a browser step and an asked one is refused.
// Mutation: drop the columns from the applier or the reader, and this fails.
func TestATurnNamesThePlanStepItsQuestionAskedAbout(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	c := person(uuid.New(), "ada")
	asked, plan := uuid.New(), uuid.New()
	want := wire.TurnAsked{PlanID: plan, Step: "invite", Act: wire.PlanActMissing}
	if _, _, err := n.writer.OpenTurn(t.Context(), fresh(c), assistantdomain.NewTurn{
		Conversation: n.conversation(c, ""), Turn: asked, Node: n.id, Incarnation: n.boot(), Asked: &want,
	}); err != nil {
		t.Fatal(err)
	}
	if row, err := n.reader.Turn(t.Context(), c.Owner, asked); err != nil || row.Asked == nil ||
		*row.Asked != want || row.Browser != nil {
		t.Errorf("the plan's question reads back %+v, %v; want its plan step", row.Asked, err)
	}
	plain := n.openTurn(c, n.conversation(c, ""))
	if row, err := n.reader.Turn(t.Context(), c.Owner, plain); err != nil || row.Asked != nil {
		t.Errorf("the person's question reads back %+v, %v; want no plan step", row.Asked, err)
	}
	for name, bad := range map[string]assistantdomain.NewTurn{
		"no step":  {Asked: &wire.TurnAsked{PlanID: plan, Act: wire.PlanActMissing}},
		"no asker": {Asked: &wire.TurnAsked{PlanID: plan, Step: "invite", Act: wire.PlanActBrowser}},
		"both":     {Asked: &want, Browser: &wire.TurnBrowser{PlanID: plan, Step: "invite"}},
	} {
		bad.Conversation, bad.Turn, bad.Node, bad.Incarnation = n.conversation(c, ""), uuid.New(), n.id, n.boot()
		if _, _, err := n.writer.OpenTurn(t.Context(), fresh(c), bad); !errors.Is(err, assistantdomain.ErrInvalid) {
			t.Errorf("%s: a turn opens: %v", name, err)
		}
	}
}

// ONE TURN AT A TIME IN A CONVERSATION, decided by the broker: a second turn
// opened while one is running or parked is refused, and closing the first
// frees the conversation for the next. A turn closes once.
func TestASecondTurnIsRefusedWhileOneIsOpen(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	c := person(uuid.New(), "ada")
	conversation := n.conversation(c, "")
	first := n.openTurn(c, conversation)
	if _, _, err := n.writer.OpenTurn(t.Context(), fresh(c), assistantdomain.NewTurn{
		Conversation: conversation, Turn: uuid.New(), Node: n.id, Incarnation: n.boot(),
	}); !errors.Is(err, assistantdomain.ErrTurnRunning) {
		t.Fatalf("a second turn opened beside a running one answers %v", err)
	}
	if _, err := n.writer.ParkTurn(t.Context(), fresh(c), first, []byte(`[{"role":"user"}]`), 3); err != nil {
		t.Fatalf("park the turn: %v", err)
	}
	// A PARKED TURN COUNTS ITS STEPS: a stream told from the record says how
	// many it took, never zero.
	if row, err := n.reader.Turn(t.Context(), c.Owner, first); err != nil || row.Steps != 3 ||
		row.State != wire.TurnWaitingForApproval {
		t.Fatalf("the parked turn reads %+v, %v; want waiting with 3 steps", row, err)
	}
	if _, _, err := n.writer.OpenTurn(t.Context(), fresh(c), assistantdomain.NewTurn{
		Conversation: conversation, Turn: uuid.New(), Node: n.id, Incarnation: n.boot(),
	}); !errors.Is(err, assistantdomain.ErrTurnRunning) {
		t.Fatalf("a second turn opened beside a parked one answers %v", err)
	}
	if _, _, err := n.writer.OpenTurn(t.Context(), fresh(c), assistantdomain.NewTurn{
		Conversation: conversation, Turn: first, Node: n.id, Incarnation: n.boot(),
	}); !errors.Is(err, assistantdomain.ErrTurnOpen) {
		t.Fatalf("opening the open turn again answers %v, want ErrTurnOpen: a retry "+
			"never starts a second runner", err)
	}
	parked, err := n.reader.Parked(t.Context(), c.Owner, first)
	if err != nil || string(parked) != `[{"role":"user"}]` {
		t.Fatalf("the parked loop reads %q, %v", parked, err)
	}
	if _, err := n.writer.CloseTurn(t.Context(), fresh(c), first,
		assistantdomain.TurnEnd{State: wire.TurnStopped}); err != nil {
		t.Fatalf("close the turn: %v", err)
	}
	var moved *assistantdomain.TurnMoved
	if _, err := n.writer.CloseTurn(t.Context(), fresh(c), first,
		assistantdomain.TurnEnd{State: wire.TurnInterrupted}); !errors.As(err, &moved) ||
		moved.State != wire.TurnStopped {
		t.Errorf("a second close answers %v, want the turn moved naming %s", err, wire.TurnStopped)
	}
	if _, err := n.reader.Parked(t.Context(), c.Owner, first); !errors.Is(err, assistantdomain.ErrNotFound) {
		t.Errorf("a closed turn still keeps its parked loop: %v", err)
	}
	seq, _, err := n.writer.OpenTurn(t.Context(), fresh(c), assistantdomain.NewTurn{
		Conversation: conversation, Turn: uuid.New(), Node: n.id, Incarnation: n.boot(),
	})
	if err != nil || seq != 2 {
		t.Errorf("the next turn opens as number %d, %v; want 2", seq, err)
	}
}

// A PARKED TURN EXPIRES, A RUNNING ONE NEVER DOES: expired is refused for a
// turn that is running (an approval resumed it a moment before), and the
// expiry backstop nominates a parked turn only once every proposal of it is
// past its expiry.
func TestOnlyAParkedTurnExpiresAndTheBackstopNominatesItPastItsProposals(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	c := person(uuid.New(), "ada")
	conversation := n.conversation(c, "")
	turn := n.openTurn(c, conversation)
	var moved *assistantdomain.TurnMoved
	if _, err := n.writer.CloseTurn(t.Context(), fresh(c), turn,
		assistantdomain.TurnEnd{State: wire.TurnExpired}); !errors.As(err, &moved) ||
		moved.State != wire.TurnRunning {
		t.Fatalf("a running turn closed expired answers %v, want the turn moved naming running", err)
	}
	n.propose(c, turn)
	if _, err := n.writer.ParkTurn(t.Context(), fresh(c), turn, []byte(`[{"role":"user"}]`), 0); err != nil {
		t.Fatalf("park the turn: %v", err)
	}
	due, err := n.reader.ParkedPast(t.Context(), monday, cutoffs(monday), 10)
	if err != nil || len(due) != 0 {
		t.Fatalf("a turn whose proposal is inside its lifetime is nominated: %v, %v", due, err)
	}
	due, err = n.reader.ParkedPast(t.Context(), monday.Add(15*time.Minute), cutoffs(monday.Add(15*time.Minute)), 10)
	want := assistantdomain.TurnRef{Owner: c.Owner, Conversation: conversation, Turn: turn}
	if err != nil || len(due) != 1 || due[0] != want {
		t.Fatalf("past its proposal's expiry the backstop nominates %v, %v; want %v", due, err, want)
	}
	if _, err := n.writer.CloseTurn(t.Context(), fresh(c), turn,
		assistantdomain.TurnEnd{State: wire.TurnExpired}); err != nil {
		t.Fatalf("close the parked turn expired: %v", err)
	}
	if due, err = n.reader.ParkedPast(t.Context(), monday.Add(time.Hour), cutoffs(monday.Add(time.Hour)), 10); err != nil || len(due) != 0 {
		t.Errorf("a closed turn is still nominated: %v, %v", due, err)
	}
}

// cutoffs are browser cutoffs a minute before at, which hold no ordinary proposal.
func cutoffs(at time.Time) assistantdomain.BrowserCutoffs {
	before := at.Add(-time.Minute)
	return assistantdomain.BrowserCutoffs{Unclaimed: before, Step: before, Handoff: before,
		HandoffPath: "/browser-actions/browser.handoff"}
}

// A BROWSER CALL HOLDS ITS TURN ONLY THROUGH ITS CLAIM WINDOW, THEN ITS REPORT
// WINDOW (ADR-0186): the backstop nominates the parked turn once the call was
// made before the claim cutoff, or claimed before the report cutoff whatever
// its expiry, so a turn with no tab to answer is closed within a reaper pass.
// Mutation: nominate by expiry alone and both cases fail.
func TestTheBackstopNominatesATurnWhoseBrowserCallNoTabClaimed(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	c := person(uuid.New(), "ada")
	conversation := n.conversation(c, "")
	turn := n.openTurn(c, conversation)
	id := uuid.New()
	if _, err := n.writer.CreateProposal(t.Context(), fresh(c), assistantdomain.NewProposal{
		Turn: turn, Proposal: id, Tool: "browser_read", Scope: wire.ScopeBrowser,
		Method: "BROWSER", Path: "/browser-actions/browser.read", Body: []byte(`{"outline":true}`),
		RequestDigest: hex64("b"), Digest: "sha256:" + hex64("e"), OpKey: op("browser"),
		SourceRevision: "scope-1", Card: proposalCard(id), ExpiresAt: fleettime.StoredLapse(monday.Add(15 * time.Minute)),
	}); err != nil {
		t.Fatalf("create the browser call: %v", err)
	}
	if _, err := n.writer.Approve(t.Context(), fresh(c), id); err != nil {
		t.Fatalf("approve the browser call: %v", err)
	}
	if _, err := n.writer.ParkTurn(t.Context(), fresh(c), turn, []byte(`[{"role":"user"}]`), 0); err != nil {
		t.Fatalf("park the turn: %v", err)
	}
	made, err := n.reader.Proposal(t.Context(), c.Owner, id)
	if err != nil {
		t.Fatal(err)
	}
	at := made.CreatedAt
	inside := assistantdomain.BrowserCutoffs{Unclaimed: at.Add(-time.Second), HandoffPath: "/browser-actions/browser.handoff"}
	if due, err := n.reader.ParkedPast(t.Context(), at.Add(time.Minute), inside, 10); err != nil || len(due) != 0 {
		t.Fatalf("a turn whose browser call is still in its window was nominated: %v, %v", due, err)
	}
	past := assistantdomain.BrowserCutoffs{Unclaimed: at.Add(time.Second), HandoffPath: "/browser-actions/browser.handoff"}
	due, err := n.reader.ParkedPast(t.Context(), at.Add(time.Minute), past, 10)
	want := assistantdomain.TurnRef{Owner: c.Owner, Conversation: conversation, Turn: turn}
	if err != nil || len(due) != 1 || due[0] != want {
		t.Fatalf("past its claim window the backstop nominates %v, %v; want %v", due, err, want)
	}
	// CLAIMED, it holds through its report window instead, past its expiry too.
	if _, err := n.writer.MoveProposal(t.Context(), fresh(c), id, assistantdomain.ProposalMove{
		From: wire.ProposalApproved, To: wire.ProposalApplying}); err != nil {
		t.Fatalf("claim the browser call: %v", err)
	}
	claimed, err := n.reader.Proposal(t.Context(), c.Owner, id)
	if err != nil {
		t.Fatal(err)
	}
	later := claimed.DecidedAt.Add(time.Hour)
	inWindow := assistantdomain.BrowserCutoffs{Unclaimed: later, Step: claimed.DecidedAt.Add(-time.Second),
		Handoff: later, HandoffPath: "/browser-actions/browser.handoff"}
	if due, err := n.reader.ParkedPast(t.Context(), later, inWindow, 10); err != nil || len(due) != 0 {
		t.Fatalf("a claimed browser call inside its report window was nominated: %v, %v", due, err)
	}
	pastWindow := inWindow
	pastWindow.Step = claimed.DecidedAt.Add(time.Second)
	if due, err := n.reader.ParkedPast(t.Context(), later, pastWindow, 10); err != nil || len(due) != 1 {
		t.Fatalf("past its report window the backstop nominates %v, %v; want the turn", due, err)
	}
}

// THE BACKSTOP NEVER NOMINATES A BROWSER CALL EARLY ON THE BROKER'S
// NANOSECONDS (ADR-0210): its stamp is stored floored to the microsecond, so
// the call may have been made or claimed up to a microsecond after the stored
// value. An unclaimed call, a claimed step and a claimed hand-off each hold
// their turn at a cutoff on their stamp and anywhere in its microsecond, and
// are nominated at the next. Mutation: `<=` on any of the three columns and
// its call is nominated early.
func TestTheBackstopNeverNominatesABrowserCallEarlyOnTheBrokersNanoseconds(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	c := person(uuid.New(), "ada")
	for _, call := range []struct {
		name, path string
		state      wire.ProposalState
		cutoffs    func(at time.Time) assistantdomain.BrowserCutoffs
	}{
		{"an unclaimed call", "/browser-actions/browser.read", wire.ProposalApproved,
			func(at time.Time) assistantdomain.BrowserCutoffs {
				return assistantdomain.BrowserCutoffs{Unclaimed: at, HandoffPath: "/browser-actions/browser.handoff"}
			}},
		{"a claimed step", "/browser-actions/browser.act", wire.ProposalApplying,
			func(at time.Time) assistantdomain.BrowserCutoffs {
				return assistantdomain.BrowserCutoffs{Step: at, HandoffPath: "/browser-actions/browser.handoff"}
			}},
		{"a claimed hand-off", "/browser-actions/browser.handoff", wire.ProposalApplying,
			func(at time.Time) assistantdomain.BrowserCutoffs {
				return assistantdomain.BrowserCutoffs{Handoff: at, HandoffPath: "/browser-actions/browser.handoff"}
			}},
	} {
		turn := n.openTurn(c, n.conversation(c, ""))
		p := n.shaped(c, turn, wire.ScopeBrowser, call.path, call.state)
		n.park(c, turn)
		stamp := p.CreatedAt
		if call.state == wire.ProposalApplying {
			stamp = p.DecidedAt
		}
		nominated := func(cut time.Time) bool {
			t.Helper()
			due, err := n.reader.ParkedPast(t.Context(), stamp, call.cutoffs(cut), 100)
			if err != nil {
				t.Fatal(err)
			}
			return slices.ContainsFunc(due, func(r assistantdomain.TurnRef) bool { return r.Turn == turn })
		}
		for _, inside := range []time.Duration{0, time.Microsecond - time.Nanosecond} {
			if nominated(stamp.Add(inside)) {
				t.Errorf("%s was nominated at a cutoff %s past its stored stamp, inside its microsecond",
					call.name, inside)
			}
		}
		if !nominated(stamp.Add(time.Microsecond)) {
			t.Errorf("%s was not nominated at a cutoff a microsecond past its stored stamp", call.name)
		}
	}
}

// AN ANSWERED BROWSER CALL NEVER HOLDS ITS TURN (ADR-0186): a read the tab
// already applied, its expiry fifteen minutes out, beside a step no tab
// claimed past its claim window, leaves the turn to the backstop, so a closed
// desktop app ends the turn within a reaper pass rather than at the read's
// expiry. Mutation: let any unexpired proposal hold its turn and the turn is
// not nominated.
func TestAnAnsweredBrowserCallNeverHoldsItsTurn(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	c := person(uuid.New(), "ada")
	conversation := n.conversation(c, "")
	turn := n.openTurn(c, conversation)
	n.shaped(c, turn, wire.ScopeBrowser, "/browser-actions/browser.read", wire.ProposalApplied)
	act := n.shaped(c, turn, wire.ScopeBrowser, "/browser-actions/browser.act", wire.ProposalApproved)
	n.park(c, turn)
	// A MINUTE IN: both calls are fourteen minutes inside their expiry.
	now := act.CreatedAt.Add(time.Minute)
	due, err := n.reader.ParkedPast(t.Context(), now, proposal.BrowserCutoffs(coord.LogAt(now)), 10)
	want := assistantdomain.TurnRef{Owner: c.Owner, Conversation: conversation, Turn: turn}
	if err != nil || len(due) != 1 || due[0] != want {
		t.Fatalf("an applied read beside an unclaimed step past its window: the backstop "+
			"nominates %v, %v; want %v", due, err, want)
	}
}

// THE BACKSTOP NOMINATES EXACTLY THE TURNS PROPOSAL.LAPSED CLOSES, for every
// scope and state at every instant, on ONE pinned reading of a clock
// unmeasured, measured within fleettime.WindowClockErr, or measured between it and
// objstore.AssumedClockSkew (which the cap reads as the raw clock), and ONE
// reading of the assistant log's clock, or none (ADR-0210): the SQL is
// Lapsed's rule, so a turn the rule would close is never left parked
// unnominated, and a turn it would keep is never nominated on every pass.
// Mutation: drop any clause of the SQL, the cap from proposal.ExpiredBy or
// from Lapsed's expiry alone, or let an unread log pass a browser window in
// either, and a row goes red.
func TestTheBackstopNominatesExactlyTheTurnsLapsedCloses(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	c := person(uuid.New(), "ada")
	type parked struct {
		turn uuid.UUID
		p    assistantdomain.Proposal
	}
	var all []parked
	for _, scope := range []wire.ProposalScope{wire.ScopeServer, wire.ScopePage, wire.ScopeBrowser} {
		for _, path := range []string{"/browser-actions/browser.read", "/browser-actions/browser.handoff"} {
			for _, state := range wire.ProposalStates {
				if state == wire.ProposalUnknown && scope != wire.ScopeServer {
					continue
				}
				turn := n.openTurn(c, n.conversation(c, ""))
				p := n.shaped(c, turn, scope, path, state)
				n.park(c, turn)
				all = append(all, parked{turn: turn, p: p})
			}
		}
	}
	first := all[0].p.CreatedAt
	for _, within := range []time.Duration{0, fleettime.WindowClockErr, 3 * fleettime.WindowClockErr} {
		for _, after := range []time.Duration{time.Second, 44 * time.Second, 50 * time.Second,
			3 * time.Minute, 4 * time.Minute, 15*time.Minute - within, 15 * time.Minute,
			16 * time.Minute, time.Hour} {
			now := first.Add(after)
			fleet := measuredAhead(now, within).Pinned()
			for _, onLog := range []coord.LogReading{coord.LogAt(now), {}} {
				due, err := n.reader.ParkedPast(t.Context(), proposal.ExpiredBy(fleet),
					proposal.BrowserCutoffs(onLog), len(all)+1)
				if err != nil {
					t.Fatal(err)
				}
				nominated := map[uuid.UUID]bool{}
				for _, ref := range due {
					nominated[ref.Turn] = true
				}
				for _, k := range all {
					want := proposal.Lapsed([]assistantdomain.Proposal{k.p}, fleet, onLog)
					if nominated[k.turn] != want {
						t.Errorf("a %s %s proposal on %s, %s in, measured within %s, log read %v: "+
							"nominated %v, Lapsed says %v", k.p.Scope, k.p.State, k.p.Path, after, within,
							onLog.Read(), nominated[k.turn], want)
					}
				}
			}
		}
	}
}

// measuredAhead is a clock reading at now whose measure puts the fleet's time
// within ahead of it, known within as much, so its latest edge is 2·within
// ahead where the measure is counted; zero is unmeasured.
func measuredAhead(now time.Time, within time.Duration) fleettime.Clock {
	if within == 0 {
		return fleettime.New(func() time.Time { return now }, nil)
	}
	return fleettime.New(func() time.Time { return now },
		func() (time.Duration, time.Duration, bool) { return -within, within, true })
}

// A PROPOSAL'S EXPIRY KEEPS ITS BYTES AS A LAPSE: the record payload encodes it
// as its time did, and the row stores the same microseconds, so a record or a
// row an earlier build wrote reads alike. Golden: the bytes and the column are
// literals, not recomputed from the instant.
func TestAProposalsExpiryKeepsItsRecordAndRowBytes(t *testing.T) {
	t.Parallel()
	expires := fleettime.StoredLapse(monday.Add(15 * time.Minute))
	payload, err := json.Marshal(assistantdomain.ProposalCreated{V: 1, Turn: "t", Owner: "o",
		Tool: "create_task", Scope: wire.ScopeServer, Method: "POST", Path: "/operator/act/create_task",
		RequestDigest: "r", Digest: "d", OpKey: "k", CardSealed: "c", ExpiresAt: expires})
	if err != nil {
		t.Fatal(err)
	}
	const golden = `{"v":1,"turn":"t","owner":"o","tool":"create_task","scope":"server",` +
		`"method":"POST","path":"/operator/act/create_task","request_digest":"r","digest":"d",` +
		`"op_key":"k","card_sealed":"c","expires_at":"2031-04-07T09:15:00Z"}`
	if string(payload) != golden {
		t.Errorf("the record payload is\n%s\nwant\n%s", payload, golden)
	}
	var back assistantdomain.ProposalCreated
	if err := json.Unmarshal([]byte(golden), &back); err != nil || !back.ExpiresAt.Equal(expires) {
		t.Errorf("the golden payload decodes to %v, %v; want %v", back.ExpiresAt.Shown(), err, expires.Shown())
	}
	n := newHarness(t)
	c := person(uuid.New(), "ada")
	turn := n.openTurn(c, n.conversation(c, ""))
	id := n.propose(c, turn)
	var column int64
	if err := n.db.Read(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(), `SELECT expires_at FROM assistant_proposals WHERE id = ?`,
			id.String()).Scan(&column)
	}); err != nil {
		t.Fatal(err)
	}
	if column != 1_933_319_700_000_000 {
		t.Errorf("the row stores expires_at %d, want 1933319700000000 (2031-04-07T09:15:00Z)", column)
	}
	got, err := n.reader.Proposal(t.Context(), c.Owner, id)
	if err != nil || !got.ExpiresAt.Equal(expires) {
		t.Errorf("the row reads back expiring %v, %v; want %v", got.ExpiresAt.Shown(), err, expires.Shown())
	}
}

// shaped records one proposal of turn in scope on path, moved from proposed to
// state, and answers it as the store reads it.
func (n *node) shaped(c assistantdomain.Call, turn uuid.UUID, scope wire.ProposalScope, path string,
	state wire.ProposalState) assistantdomain.Proposal {
	n.t.Helper()
	id := uuid.New()
	method := map[wire.ProposalScope]string{wire.ScopeServer: "POST", wire.ScopePage: "PAGE",
		wire.ScopeBrowser: "BROWSER"}[scope]
	if _, err := n.writer.CreateProposal(n.t.Context(), fresh(c), assistantdomain.NewProposal{
		Turn: turn, Proposal: id, Tool: "browser_read", Scope: scope, Method: method, Path: path,
		Body: []byte(`{}`), RequestDigest: hex64("b"), Digest: "sha256:" + hex64("e"),
		OpKey: op("shaped"), SourceRevision: "scope-1", Card: proposalCard(id),
		ExpiresAt: fleettime.StoredLapse(time.Now().Add(proposal.TTL).UTC().Truncate(time.Second)),
	}); err != nil {
		n.t.Fatalf("create a %s proposal: %v", scope, err)
	}
	if state != wire.ProposalProposed {
		if _, err := n.writer.MoveProposal(n.t.Context(), fresh(c), id, assistantdomain.ProposalMove{
			From: wire.ProposalProposed, To: state}); err != nil {
			n.t.Fatalf("move a %s proposal to %s: %v", scope, state, err)
		}
	}
	p, err := n.reader.Proposal(n.t.Context(), c.Owner, id)
	if err != nil {
		n.t.Fatal(err)
	}
	return p
}

// park parks turn on what it proposed.
func (n *node) park(c assistantdomain.Call, turn uuid.UUID) {
	n.t.Helper()
	if _, err := n.writer.ParkTurn(n.t.Context(), fresh(c), turn, []byte(`[{"role":"user"}]`), 0); err != nil {
		n.t.Fatalf("park the turn: %v", err)
	}
}

// TWO APPROVALS OF ONE PROPOSAL ARBITRATE TO ONE.
//
// Two nodes each decide an approval from `proposed`. The second node decides
// from a snapshot that has not seen the first approval, so its record goes to
// the broker at a stale expectation and is refused there; deciding again from
// its own rows once they hold the first approval, it is told the proposal was
// already decided, and no second approval is ever recorded. Mutation: publish
// the move additively (no expectation) and the second approval lands.
func TestTwoApprovalsOfOneProposalArbitrateToOne(t *testing.T) {
	t.Parallel()
	log := openLog(t)
	a := newNode(t, log, openStore(t, "a.db"), "node-a")
	b := newNode(t, log, openStore(t, "b.db"), "node-b")
	c := person(uuid.New(), "ada")
	conversation := a.conversation(c, "")
	turn := a.openTurn(c, conversation)
	proposal := a.propose(c, turn)
	b.drain()

	if _, err := a.writer.Approve(t.Context(), fresh(c), proposal); err != nil {
		t.Fatalf("the first approval: %v", err)
	}
	_, err := b.writer.Approve(t.Context(), fresh(c), proposal)
	var decided *assistantdomain.AlreadyDecided
	if !errors.As(err, &decided) || decided.State != wire.ProposalApproved {
		t.Fatalf("the second approval answers %v, want already decided as approved", err)
	}
	if got := a.table("assistant_ops"); strings.Count(got, "op_id=") != 4 {
		t.Errorf("node a's ledger holds %d records, want 4 (the create, the turn, "+
			"the proposal and ONE approval):\n%s", strings.Count(got, "op_id="), got)
	}
	b.drain()
	if a.table("assistant_proposals") != b.table("assistant_proposals") {
		t.Errorf("the two nodes hold different proposals:\n%s\n%s",
			a.table("assistant_proposals"), b.table("assistant_proposals"))
	}
}

// A DUPLICATE PUBLISH WRITES ONE ROW: the same operation retried is answered
// from the ledger, and a message recorded twice under its derived id (a
// retry under a fresh operation) is still one message.
func TestADuplicatePublishWritesOneRow(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	c := person(uuid.New(), "ada")
	conversation := n.conversation(c, "")
	turn := n.openTurn(c, conversation)
	retry := fresh(c)
	id := assistantdomain.MessageID(turn, 1)
	for range 2 {
		if _, err := n.writer.RecordMessage(t.Context(), retry, turn, assistantdomain.NewMessage{
			ID: id, Role: wire.RoleUser, Text: "hello"}); err != nil {
			t.Fatalf("record the message: %v", err)
		}
	}
	if _, err := n.writer.RecordMessage(t.Context(), fresh(c), turn, assistantdomain.NewMessage{
		ID: id, Role: wire.RoleUser, Text: "hello"}); err != nil {
		t.Fatalf("record the message again: %v", err)
	}
	if got := n.count("assistant_messages", "id", id.String()); got != 1 {
		t.Errorf("the message is %d rows, want one", got)
	}
	create, again := fresh(c), uuid.New()
	for range 2 {
		res, err := n.writer.CreateConversation(t.Context(), create, again, "")
		if err != nil || res.Outcome != statelog.OutcomeApplied {
			t.Errorf("a create retried under its own operation answers %+v, %v", res, err)
		}
	}
	if got := n.count("assistant_conversations", "id", again.String()); got != 1 {
		t.Errorf("the conversation is %d rows, want one", got)
	}
	if _, err := n.writer.CreateConversation(t.Context(), fresh(c), again, ""); !errors.Is(err, statelog.ErrExists) {
		t.Errorf("a second create of one conversation answers %v, want exists", err)
	}
}

// A PURGED CONVERSATION IS NEVER RECREATED.
//
// The Clear gesture removes everything in a conversation and leaves its
// deletion marker: the conversation reads as not found, a create of the same
// id is refused, and a record about it from a turn that was still running
// writes no row. Mutation: drop the marker from the purge and the create
// lands again.
func TestAPurgedConversationIsNeverRecreated(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	c := person(uuid.New(), "ada")
	conversation := n.conversation(c, "Payroll")
	turn := n.openTurn(c, conversation)
	n.say(c, turn, 1, wire.RoleUser, "hello")
	if _, err := n.writer.ClearConversation(t.Context(), fresh(c), conversation); err != nil {
		t.Fatalf("clear the conversation: %v", err)
	}
	if _, err := n.reader.Transcript(t.Context(), c.Owner, conversation); !errors.Is(err, assistantdomain.ErrNotFound) {
		t.Errorf("a cleared conversation reads as %v", err)
	}
	for _, table := range []string{"assistant_turns", "assistant_messages"} {
		if got := n.count(table, "conversation_id", conversation.String()); got != 0 {
			t.Errorf("%s keeps %d rows of the cleared conversation", table, got)
		}
	}
	if _, err := n.writer.CreateConversation(t.Context(), fresh(c), conversation, "Again"); !errors.Is(err, assistantdomain.ErrPurged) {
		t.Errorf("recreating a cleared conversation answers %v, want purged", err)
	}
	if got := n.count("assistant_conversations", "id", conversation.String()); got != 0 {
		t.Errorf("the cleared conversation is back: %d rows", got)
	}
}

// THE APPLY GATE DROPS A LATE RECORD ABOUT A PURGED CONVERSATION on every node:
// a message recorded by a node that had not yet applied the purge, applied
// after it, writes no row.
func TestALateRecordAboutAPurgedConversationWritesNothing(t *testing.T) {
	t.Parallel()
	log := openLog(t)
	a := newNode(t, log, openStore(t, "a.db"), "node-a")
	b := newNode(t, log, openStore(t, "b.db"), "node-b")
	c := person(uuid.New(), "ada")
	conversation := a.conversation(c, "")
	turn := a.openTurn(c, conversation)
	b.drain()
	// The message's record is formed on b before the purge reaches it, and
	// lands after the purge: the additive record carries no expectation, so
	// only the gate stands between it and a row.
	if _, err := a.writer.ClearConversation(t.Context(), fresh(c), conversation); err != nil {
		t.Fatalf("clear the conversation: %v", err)
	}
	_, err := b.writer.RecordMessage(t.Context(), fresh(c), turn, assistantdomain.NewMessage{
		ID: assistantdomain.MessageID(turn, 1), Role: wire.RoleUser, Text: "too late"})
	if !errors.Is(err, assistantdomain.ErrPurged) {
		t.Errorf("a record that landed after the purge answers %v, want purged", err)
	}
	a.drain()
	b.drain()
	for _, n := range []*node{a, b} {
		if got := n.count("assistant_messages", "conversation_id", conversation.String()); got != 0 {
			t.Errorf("%s wrote the late message: %d rows", n.id, got)
		}
	}
}

// A CONVERSATION PAST ITS RETENTION IS REAPED, and one used since it was listed
// is not: the purge is decided again in the conversation's snapshot and once
// more at the apply. Mutation: drop the apply's recheck and a conversation in
// use is purged.
func TestAConversationPastItsRetentionIsReaped(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	c := person(uuid.New(), "ada")
	idle := n.conversation(c, "Old")
	busy := n.conversation(c, "New")
	engine := iam.Actor{Name: "trash-reaper", Kind: iam.ActorSystem}

	// Nothing is past a cutoff in the past.
	due, err := n.reader.InactiveBefore(t.Context(), time.Unix(0, 0), 10)
	if err != nil || len(due) != 0 {
		t.Fatalf("the reaper nominates %v, %v before anything is due", due, err)
	}
	cutoff := time.Now().Add(time.Hour)
	due, err = n.reader.InactiveBefore(t.Context(), cutoff, 10)
	if err != nil || len(due) != 2 {
		t.Fatalf("the reaper nominates %v, %v; want both", due, err)
	}
	if _, err := n.writer.PurgeInactive(t.Context(), engine, op("reap"), idle, cutoff); err != nil {
		t.Fatalf("reap the idle conversation: %v", err)
	}
	if _, err := n.reader.Conversation(t.Context(), c.Owner, idle); !errors.Is(err, assistantdomain.ErrNotFound) {
		t.Errorf("the reaped conversation reads as %v", err)
	}
	// A conversation used after the cutoff is not due.
	if _, err := n.writer.PurgeInactive(t.Context(), engine, op("reap"), busy,
		time.Unix(0, 0)); !errors.Is(err, assistantdomain.ErrNotDue) {
		t.Errorf("reaping a conversation used since the cutoff answers %v", err)
	}
	if _, err := n.reader.Conversation(t.Context(), c.Owner, busy); err != nil {
		t.Errorf("the conversation in use is gone: %v", err)
	}
}

// A RETENTION PURGE THAT RACED A MESSAGE KEEPS THE CONVERSATION.
//
// The message moves the conversation's activity on its turn's subject, which
// the conversation's own arbitration does not see, so a reaper deciding on a
// node that has not applied the message publishes a purge the broker accepts.
// The apply decides it again against the activity it finds, writes nothing,
// and the reaper is told the conversation is not due. Mutation: drop the
// apply's recheck and the conversation in use is purged on every node.
func TestARetentionPurgeIsDecidedAgainAtTheApply(t *testing.T) {
	t.Parallel()
	log := openLog(t)
	a := newNode(t, log, openStore(t, "a.db"), "node-a")
	b := newNode(t, log, openStore(t, "b.db"), "node-b")
	c := person(uuid.New(), "ada")
	conversation := a.conversation(c, "")
	turn := a.openTurn(c, conversation)
	b.drain()
	a.say(c, turn, 1, wire.RoleUser, "still here")
	var lastActive int64
	if err := a.db.Read(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(), `SELECT last_activity_at FROM
			assistant_conversations WHERE id = ?`, conversation.String()).Scan(&lastActive)
	}); err != nil {
		t.Fatalf("read the activity: %v", err)
	}
	// b's rows show the activity of the turn's opening, before the cutoff;
	// the message's activity is at the cutoff, which is not before it.
	cutoff := store.DecodeTime(lastActive)
	_, err := b.writer.PurgeInactive(t.Context(), iam.Actor{Name: "trash-reaper",
		Kind: iam.ActorSystem}, op("reap"), conversation, cutoff)
	if !errors.Is(err, assistantdomain.ErrNotDue) {
		t.Errorf("a purge that raced a message answers %v, want not due", err)
	}
	a.drain()
	for _, n := range []*node{a, b} {
		if _, err := n.reader.Conversation(t.Context(), c.Owner, conversation); err != nil {
			t.Errorf("%s purged a conversation used after the cutoff: %v", n.id, err)
		}
	}
}

// AN ERASED PERSON'S CONVERSATIONS GO IN ONE PASS: one record removes every
// conversation they own, leaves each its deletion marker, and keeps a
// conversation from being created for them afterwards. Another person's are
// untouched.
func TestAnErasedPersonsConversationsGoInOnePass(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	ada, bob := person(uuid.New(), "ada"), person(uuid.New(), "bob")
	var adas []uuid.UUID
	for range 3 {
		id := n.conversation(ada, "")
		n.say(ada, n.openTurn(ada, id), 1, wire.RoleUser, "hello")
		adas = append(adas, id)
	}
	bobs := n.conversation(bob, "")
	engine := assistantdomain.Call{Owner: ada.Owner,
		By: iam.Actor{Name: "engine", Kind: iam.ActorSystem}, OpID: op("erase")}
	before := n.rows("assistant_ops")
	if _, err := n.writer.EraseOwner(t.Context(), engine); err != nil {
		t.Fatalf("erase ada: %v", err)
	}
	if got := n.rows("assistant_ops") - before; got != 1 {
		t.Errorf("the erasure took %d records, want one", got)
	}
	for _, id := range adas {
		if got := n.count("assistant_conversations", "id", id.String()); got != 0 {
			t.Errorf("ada's conversation %s survived her erasure", id)
		}
		if got := n.count("assistant_messages", "conversation_id", id.String()); got != 0 {
			t.Errorf("ada's messages in %s survived her erasure", id)
		}
		if got := n.count("assistant_deletions", "conversation_id", id.String()); got != 1 {
			t.Errorf("ada's conversation %s left no deletion marker", id)
		}
	}
	if _, err := n.reader.Conversation(t.Context(), bob.Owner, bobs); err != nil {
		t.Errorf("bob's conversation went with ada's erasure: %v", err)
	}
	if _, err := n.writer.CreateConversation(t.Context(), fresh(ada), uuid.New(), ""); !errors.Is(err, assistantdomain.ErrErased) {
		t.Errorf("a conversation created for an erased person answers %v", err)
	}
	if _, err := n.writer.EraseOwner(t.Context(), fresh(engine)); err != nil {
		t.Errorf("erasing an erased person again answers %v", err)
	}
}

// A COMPLIANCE READ OPENS A CONVERSATION ONLY THROUGH ITS RECORDED RECEIPT, and
// its owner sees who read it and why (decision D06).
func TestAComplianceReadIsRecordedBeforeItOpens(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	ada := person(uuid.New(), "ada")
	conversation := n.conversation(ada, "Payroll")
	n.say(ada, n.openTurn(ada, conversation), 1, wire.RoleUser, "hello")
	if _, err := n.reader.AuditTranscript(t.Context(), assistantdomain.AuditReceipt{}); !errors.Is(err, assistantdomain.ErrInvalid) {
		t.Errorf("a compliance read with no receipt answers %v", err)
	}
	admin := assistantdomain.Call{By: iam.Actor{Name: "grace", Kind: iam.ActorHuman,
		OperatorID: "session:grace"}, OpID: op("audit")}
	if _, err := n.writer.RecordAuditRead(t.Context(), admin, conversation, "  "); !errors.Is(err, assistantdomain.ErrInvalid) {
		t.Errorf("a compliance read with no reason answers %v", err)
	}
	receipt, err := n.writer.RecordAuditRead(t.Context(), admin, conversation, "Legal hold 42")
	if err != nil {
		t.Fatalf("record the compliance read: %v", err)
	}
	got, err := n.reader.AuditTranscript(t.Context(), receipt)
	if err != nil || len(got.Messages) != 1 {
		t.Fatalf("the compliance read reads %+v, %v", got.Messages, err)
	}
	own, err := n.reader.Transcript(t.Context(), ada.Owner, conversation)
	if err != nil {
		t.Fatalf("the owner's read: %v", err)
	}
	if len(own.AuditReads) != 1 || own.AuditReads[0].Reader.Name != "grace" ||
		own.AuditReads[0].Reason != "Legal hold 42" {
		t.Errorf("the owner is shown %+v", own.AuditReads)
	}
}

// EVERY SEALED VALUE OPENS ONLY UNDER ITS OWN RECORD.
//
// What a person said is stored sealed, with associated data naming the
// conversation, the record and the column: a value copied under another
// conversation's row does not open there, so a transcript read in which a
// row's ciphertext came from elsewhere fails rather than shows it.
// Mutation: drop the conversation from [assistantdomain.AAD] and the moved
// value opens.
func TestEverySealedValueOpensOnlyUnderItsOwnRecord(t *testing.T) {
	t.Parallel()
	sealer := newSealer(t)
	one, two, record := uuid.New(), uuid.New(), uuid.New()
	sealed, err := sealer.Seal([]byte("the payroll figure"),
		assistantdomain.AAD(one, assistantdomain.RecordMessage, record, assistantdomain.ColumnText))
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	if strings.Contains(sealed, "payroll") {
		t.Fatalf("the sealed value carries its plaintext: %q", sealed)
	}
	if got, err := sealer.Open(sealed, assistantdomain.AAD(one, assistantdomain.RecordMessage,
		record, assistantdomain.ColumnText)); err != nil || string(got) != "the payroll figure" {
		t.Fatalf("the value does not open under its own record: %q, %v", got, err)
	}
	for name, aad := range map[string]string{
		"another conversation": assistantdomain.AAD(two, assistantdomain.RecordMessage, record, assistantdomain.ColumnText),
		"another record":       assistantdomain.AAD(one, assistantdomain.RecordMessage, uuid.New(), assistantdomain.ColumnText),
		"another kind":         assistantdomain.AAD(one, assistantdomain.RecordCard, record, assistantdomain.ColumnText),
		"another column":       assistantdomain.AAD(one, assistantdomain.RecordMessage, record, assistantdomain.ColumnPageTitle),
	} {
		if _, err := sealer.Open(sealed, aad); !errors.Is(err, assistantdomain.ErrUnreadable) {
			t.Errorf("the value opens under %s: %v", name, err)
		}
	}

	// AND THROUGH THE STORE: a message whose ciphertext is copied into
	// another conversation's row does not read there.
	n := newHarness(t)
	c := person(uuid.New(), "ada")
	first := n.conversation(c, "")
	second := n.conversation(c, "")
	n.say(c, n.openTurn(c, first), 1, wire.RoleUser, "the secret")
	n.say(c, n.openTurn(c, second), 1, wire.RoleUser, "harmless")
	if err := n.db.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `
			UPDATE assistant_messages SET text_sealed =
				(SELECT text_sealed FROM assistant_messages WHERE conversation_id = ?)
			WHERE conversation_id = ?`, first.String(), second.String())
		return err
	}); err != nil {
		t.Fatalf("move the ciphertext: %v", err)
	}
	if _, err := n.reader.Transcript(t.Context(), c.Owner, second); !errors.Is(err, assistantdomain.ErrUnreadable) {
		t.Errorf("a value moved to another conversation reads as %v", err)
	}
}

// A SEALER WITH NO KEYRING IS REFUSED rather than read as "seal nothing".
func TestASealerNeedsAKeyring(t *testing.T) {
	t.Parallel()
	if _, err := assistantdomain.NewSealer(nil); err == nil {
		t.Error("a sealer with no keyring was built")
	}
}

// A WRITE NEVER STORES WHAT IT WAS GIVEN IN THE CLEAR: no row of any table this
// domain writes carries a message, a title, a card, a body or a reason as it
// was said.
func TestNothingSaidIsStoredInTheClear(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	c := person(uuid.New(), "ada")
	conversation := n.conversation(c, "PAYROLL-TITLE")
	turn := n.openTurn(c, conversation)
	n.say(c, turn, 1, wire.RoleUser, "PAYROLL-MESSAGE")
	n.propose(c, turn)
	admin := assistantdomain.Call{By: iam.Actor{Name: "grace", Kind: iam.ActorHuman}, OpID: op("audit")}
	if _, err := n.writer.RecordAuditRead(t.Context(), admin, conversation, "PAYROLL-REASON"); err != nil {
		t.Fatalf("record a compliance read: %v", err)
	}
	for _, table := range assistantdomain.ReproducibleTables {
		got := n.table(table)
		// "PAYROLL-" and not "PAYROLL": base64 never emits a '-', so a sealed
		// value cannot spell it out by chance.
		for _, plain := range []string{"PAYROLL-", "Payroll review", "Worklet › Tasks", "Create task"} {
			if strings.Contains(got, plain) {
				t.Errorf("%s holds %q in the clear:\n%s", table, plain, got)
			}
		}
	}
}

// A STORED CARD IN A SHAPE TODAY'S CONTRACT REFUSES IS READ AS A NOTICE, never
// as its body: a pre-ADR-0062 brief (summary, recommendation, neutral row, no
// about line) comes back as one notice on every read the transcript, the card
// and the model's history share, while a card in today's shape and a kind this
// build does not know read as written. Mutation: drop the check and the brief
// reads with no about line, which the dashboard draws empty; replace an
// unknown kind too and a newer peer's card is lost; drop the log or the count
// and the case goes red. A body that does not even decode (a proposal whose
// values were strings before they were phrases) is the same case.
func TestACardInAnEarlierShapeIsReadAsANotice(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	sealer := newSealer(t)
	ada := uuid.New()
	c := person(ada, "ada")
	conversation := n.conversation(c, "Brief: Inbox")
	turn := n.openTurn(c, conversation)
	message := n.say(c, turn, 1, wire.RoleAssistant, "")
	record := func(i int) uuid.UUID {
		id := assistantdomain.CardID(turn, i)
		if _, err := n.writer.RecordCard(t.Context(), fresh(c), turn, wire.CardEvent{
			CardID: id, MessageID: message,
			Card: wire.Card{Type: wire.CardNotice, Notice: &wire.NoticeCard{
				Tone: wire.NoticeInfo, Text: "Placeholder"}},
		}, []string{"worklet"}); err != nil {
			t.Fatalf("record card %d: %v", i, err)
		}
		return id
	}
	store := func(id uuid.UUID, kind wire.CardKind, body string) {
		sealed, err := sealer.Seal([]byte(body), assistantdomain.AAD(conversation,
			assistantdomain.RecordCard, id, assistantdomain.ColumnBody))
		if err != nil {
			t.Fatal(err)
		}
		if err := n.db.Tx(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(t.Context(), `UPDATE assistant_cards SET type = ?,
				body_sealed = ? WHERE id = ?`, string(kind), sealed, id.String())
			return err
		}); err != nil {
			t.Fatalf("store card %s: %v", id, err)
		}
	}
	earlier, today, newer, undecodable := record(1), record(2), record(3), record(4)
	store(earlier, wire.CardBrief, `{"type":"brief","brief":{"scope":{"screen":"inbox",`+
		`"title":"Inbox"},"summary":"Product Manager asks whether to move ENG-20.",`+
		`"needs":[{"ref":{"kind":"task","id":"ENG-20"},"text":"ENG-20 waits on you",`+
		`"tone":"neutral"}],"recommended":{"text":"Open ENG-20"},"follow_ups":["a","b","c"],`+
		`"as_of":"2026-10-27T08:03:17Z"}}`)
	store(newer, "timeline", `{"type":"timeline","timeline":{"events":[]}}`)
	store(undecodable, wire.CardProposal, `{"type":"proposal","proposal":{"proposal_id":`+
		`"`+uuid.NewString()+`","scope":"server","tool":"create_task","title":"Create task",`+
		`"changes":[{"kind":"fact","field":"project","label":"Project","to":"ENG"}],`+
		`"note":"Product Manager is assigned the new task.","digest":"sha256:`+hex64("d")+`",`+
		`"expires_at":"2026-10-27T08:18:17Z","state":"proposed","approve_label":"Approve"}}`)

	want := assistantdomain.UnshownCardNotice()
	got, err := n.reader.Transcript(t.Context(), ada, conversation)
	if err != nil {
		t.Fatalf("read the transcript: %v", err)
	}
	cards := map[uuid.UUID]assistantdomain.Card{}
	for _, card := range got.Cards {
		cards[card.ID] = card
	}
	if card := cards[earlier]; card.Type != wire.CardNotice || card.Card.Brief != nil ||
		card.Card.Notice == nil || *card.Card.Notice != *want.Notice {
		t.Errorf("the earlier brief reads as %+v, want the notice", card.Card)
	}
	if err := cards[earlier].Card.Validate(); err != nil {
		t.Errorf("the notice an earlier card reads as is refused by today's contract: %v", err)
	}
	if card := cards[today]; card.Type != wire.CardNotice || card.Card.Notice.Text != "Placeholder" {
		t.Errorf("a card in today's shape reads as %+v", card.Card)
	}
	if card := cards[newer]; card.Type != "timeline" || card.Card.Type != "timeline" {
		t.Errorf("a newer peer's card reads as %+v, want it as written", card.Card)
	}
	if card := cards[undecodable]; card.Type != wire.CardNotice || card.Card.Proposal != nil ||
		card.Card.Notice == nil || *card.Card.Notice != *want.Notice {
		t.Errorf("a proposal of an earlier contract reads as %+v, want the notice", card.Card)
	}
	one, err := n.reader.Card(t.Context(), ada, earlier)
	if err != nil || one.Type != wire.CardNotice || one.Card.Notice == nil {
		t.Errorf("the earlier brief read alone is %+v, %v, want the notice", one.Card, err)
	}

	// EACH ONE IS SAID AND COUNTED, never its body: the log names the card,
	// its kind and the contract's reason, and the counter its kind, once per
	// read (the transcript and the card read above).
	logged := n.logs.String()
	for _, want := range []string{`"msg":"assistant_card_shown_as_notice"`,
		`"card":"` + earlier.String() + `"`, `"type":"brief"`, "about is not one line"} {
		if !strings.Contains(logged, want) {
			t.Errorf("the log does not carry %s: %s", want, logged)
		}
	}
	if !strings.Contains(logged, `"card":"`+undecodable.String()+`"`) {
		t.Errorf("the log does not name the undecodable proposal: %s", logged)
	}
	for _, said := range []string{"ENG-20", "Product Manager", today.String(), newer.String()} {
		if strings.Contains(logged, said) {
			t.Errorf("the log carries %q, which is a card's body or a card that was shown: %s",
				said, logged)
		}
	}
	adds := n.counts.read()
	types := map[string]int{}
	for _, a := range adds {
		if a.name != metrics.AssistantCardsShownAsNotice || a.n != 1 {
			t.Errorf("counted %+v, want one %s", a, metrics.AssistantCardsShownAsNotice)
		}
		types[a.attrs["type"]]++
	}
	if types["brief"] != 2 || types["proposal"] != 1 || len(adds) != 3 {
		t.Fatalf("counted %+v, want the earlier brief once per read and the proposal once", adds)
	}
}

// A PLAN STATE KEEPS WHAT A NEWER BUILD WROTE: the plans are sealed text no
// record version sees, so a move this build makes during a rolling upgrade
// writes back every key it cannot read, and a key it knows wins over a
// carried copy. Mutation: decode into the struct alone, and the newer key is
// dropped on the next write.
func TestAPlanStateCarriesTheKeysANewerBuildWrote(t *testing.T) {
	t.Parallel()
	var state assistantdomain.PlanState
	if err := json.Unmarshal([]byte(`{"stopped":true,"later":{"step":"a"}}`), &state); err != nil {
		t.Fatal(err)
	}
	state.Skipped = []string{"b"}
	out, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]json.RawMessage
	if err := json.Unmarshal(out, &back); err != nil {
		t.Fatal(err)
	}
	if string(back["later"]) != `{"step":"a"}` || string(back["stopped"]) != "true" ||
		string(back["skipped"]) != `["b"]` {
		t.Errorf("the plan state wrote back %s, want the newer key kept beside the known ones", out)
	}
}

// A TURN'S ROW NAMES THE PROCESS RUNNING IT, from its opening and from each
// resume: a stop from another node is addressed to that process, so a row
// still naming the opener after a resume elsewhere sends the stop to a node
// that answers it runs nothing, and the turn is closed under its new runner.
//
// Mutations, each red: the opening applies no incarnation; the resume moves
// the node and not the incarnation.
func TestATurnsRowNamesTheProcessRunningIt(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	c := person(uuid.New(), "ada")
	turn := n.openTurn(c, n.conversation(c, ""))
	if row, err := n.reader.Turn(t.Context(), c.Owner, turn); err != nil || row.Incarnation != n.boot() {
		t.Fatalf("an opened turn names %q, %v; want %q", row.Incarnation, err, n.boot())
	}
	if _, err := n.writer.ParkTurn(t.Context(), fresh(c), turn, []byte(`[{"role":"user"}]`), 1); err != nil {
		t.Fatal(err)
	}
	if _, err := n.writer.ResumeTurn(t.Context(), fresh(c), turn, "node-b", "node-b:boot-7"); err != nil {
		t.Fatal(err)
	}
	if row, err := n.reader.Turn(t.Context(), c.Owner, turn); err != nil || row.Node != "node-b" ||
		row.Incarnation != "node-b:boot-7" {
		t.Fatalf("a resumed turn names %q on %q, %v; want node-b:boot-7 on node-b", row.Incarnation,
			row.Node, err)
	}
}

// A TURN NAMING NO PROCESS OF ITS NODE IS REFUSED, opened or resumed: its stop
// from another node would have nothing to address, or another node's process.
//
// Mutation: drop checkIncarnation, red.
func TestATurnNamingNoProcessOfItsNodeIsRefused(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	c := person(uuid.New(), "ada")
	for _, incarnation := range []string{"", n.id, n.id + ":", "node-other:boot-1"} {
		if _, _, err := n.writer.OpenTurn(t.Context(), fresh(c), assistantdomain.NewTurn{
			Conversation: n.conversation(c, ""), Turn: uuid.New(), Node: n.id, Incarnation: incarnation,
		}); !errors.Is(err, assistantdomain.ErrInvalid) || !strings.Contains(err.Error(), "incarnation") {
			t.Errorf("a turn opened as %q: %v; want it refused naming the incarnation", incarnation, err)
		}
	}
	turn := n.openTurn(c, n.conversation(c, ""))
	if _, err := n.writer.ParkTurn(t.Context(), fresh(c), turn, []byte(`[{"role":"user"}]`), 1); err != nil {
		t.Fatal(err)
	}
	for _, incarnation := range []string{"", "node-b", "node-a:boot-1"} {
		if _, err := n.writer.ResumeTurn(t.Context(), fresh(c), turn, "node-b", incarnation); !errors.Is(err,
			assistantdomain.ErrInvalid) || !strings.Contains(err.Error(), "incarnation") {
			t.Errorf("a turn resumed on node-b as %q: %v; want it refused naming the incarnation",
				incarnation, err)
		}
	}
}
