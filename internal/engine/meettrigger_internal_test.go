package engine

import (
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A MEET'S MESSAGE IS READ AS ITS WRITING SEAT'S, WORKED FOR WHOM ITS CALLER
// WORKS FOR, ON THE ITEM THE MEET IS ABOUT: the requester is the seat whose run
// said it, by whichever key it spoke, and never a credential; the carrier and
// item are the meet's (under called_by), the ledger keys it, routing never
// decides it, and it obliges only where its writer asked. A run of the reader's
// own seat is no requester: it is that seat's other run. The engine's own word
// names nobody, is the engine's record, and asks nothing.
//
// Mutation: drop any one reader's meet case (requesterOf, workingForIn,
// workItemOfEvent, recordActor, obliges, Ledgered, ownChannel), answer a run's key
// as the requester, or name the reader's own seat as one, and this goes red.
func TestAMeetsMessageIsReadAsItsSeatsForItsCallersWork(t *testing.T) {
	t.Parallel()
	item := &types.WorkItem{Backend: "worklet", ID: "W-7"}
	carrier := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "cto"}
	said := types.MeetMessage{MeetID: uuid.New(), Seq: 3, From: "ops", FromTurn: "turn-ops", Text: "Is the flake ours?",
		AsksAnswer: true, Conversation: "meet:m", WorkItem: item, WorkItemBasis: types.BasisCalledBy,
		WorkingFor: carrier}
	ev := events.New(said, events.TraceContext{})
	evs := []*events.Event{ev}

	if got := requesterOf(evs, nil, "swe"); got != "ops" {
		t.Errorf("the requester is %q, want the seat that said it", got)
	}
	if login, _ := credentialRequesterOf(evs, evs, nil, "swe"); login != "" {
		t.Errorf("a meet's message is a credential's, %q", login)
	}
	if got := workingForIn(evs, "swe"); got != carrier {
		t.Errorf("it is worked for %+v, want the caller's carrier", got)
	}
	if got, basis := workItemOfEvent(ev); got == nil || *got != *item || basis != types.BasisCalledBy {
		t.Errorf("it is charged to %+v under %q, want the meet's item under called_by", got, basis)
	}
	if self, engine := recordActor(nil, "swe", ev); self || engine {
		t.Errorf("a seat's message reads as self %v, engine %v", self, engine)
	}
	if !obliges(ev) {
		t.Error("a message asking an answer obliges nothing")
	}
	if !inbox.Ledgered(ev.Type) {
		t.Error("the completion ledger does not key a meet's message")
	}
	if to, stay := routeOf([]sandbox.PendingRun{{TurnID: "run-1"}}, ev, wakeOrigin{}, false, false, nil, aLead); len(to) != 0 ||
		stay != stayKind {
		t.Errorf("routing decided a meet's message: %+v, %q", to, stay)
	}
	if _, words, label := said.Quoted(); words != said.Text || label.Source != provenance.SourceMeetMessage {
		t.Errorf("its words are %q under %+v, want its text as a meet's message", words, label)
	}

	for _, from := range []string{"ops", "ops/" + uuid.NewString()} {
		run := said
		run.From = from
		ev := events.New(run, events.TraceContext{})
		if got := requesterOf([]*events.Event{ev}, nil, "swe"); got != "ops" || fromOwnRun("swe", ev) {
			t.Errorf("%s's message to swe is requested by %q, of swe's own run %v, want ops and false", from, got,
				fromOwnRun("swe", ev))
		}
		if got := requesterOf([]*events.Event{ev}, nil, "ops"); got != "" || !fromOwnRun("ops", ev) {
			t.Errorf("%s's message to a run of ops is requested by %q, of its own run %v, want nobody and true",
				from, got, fromOwnRun("ops", ev))
		}
	}

	word := said
	word.From, word.FromTurn, word.AsksAnswer, word.Kind = "", "", false, types.MeetKindClosing
	closing := events.New(word, events.TraceContext{})
	if got := requesterOf([]*events.Event{closing}, nil, "swe"); got != "" {
		t.Errorf("the engine's word names requester %q", got)
	}
	if _, engine := recordActor(nil, "swe", closing); !engine {
		t.Error("the engine's word is not the engine's record")
	}
	if obliges(closing) {
		t.Error("the engine's word obliges an answer")
	}
	if fromOwnRun("swe", closing) {
		t.Error("the engine's word is a run's of the seat that reads it")
	}
}

// WHAT A PERSON SAYS IN A MEET IS THEIRS, WORKED FOR WHOM THE MEET'S CALLER WORKS FOR: they
// are who asked, by their seat's handle or, holding none, by their login; the carrier
// and the item stay the meet's, so their words lend a turn none of their permissions. It
// is no seat's own act, nor the engine's, and asks for no answer.
//
// Mutations, each red: read a login as a seat, name nobody, or take a person's message for
// another run of the reader's seat.
func TestWhatAPersonSaysInAMeetIsTheirsForItsCallersWork(t *testing.T) {
	t.Parallel()
	item := &types.WorkItem{Backend: "worklet", ID: "W-7"}
	carrier := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "cto"}
	for _, tc := range []struct {
		from       string
		kind       iam.ActorKind
		seat, open string
	}{
		{"ada", iam.ActorHuman, "ada", ""},
		{"grace.hopper", iam.ActorOperator, "", "grace.hopper"},
	} {
		ev := events.New(types.MeetMessage{MeetID: uuid.New(), Seq: 3, From: tc.from, FromKind: tc.kind,
			Text: "Ship on Monday instead.", Conversation: "meet:m", WorkItem: item, WorkItemBasis: types.BasisCalledBy,
			WorkingFor: carrier}, events.TraceContext{})
		evs := []*events.Event{ev}
		login, apps := credentialRequesterOf(evs, evs, nil, "swe")
		if got := requesterOf(evs, nil, "swe"); got != tc.seat || login != tc.open || apps != nil {
			t.Errorf("%s's message is asked by seat %q, login %q with apps %v; want %q, %q and none", tc.from, got, login,
				apps, tc.seat, tc.open)
		}
		if got := workingForIn(evs, "swe"); got != carrier {
			t.Errorf("%s's message is worked for %+v, want the caller's carrier", tc.from, got)
		}
		if got, basis := workItemOfEvent(ev); got == nil || *got != *item || basis != types.BasisCalledBy {
			t.Errorf("%s's message is charged to %+v under %q, want the meet's item under called_by", tc.from, got, basis)
		}
		if self, engine := recordActor(nil, "swe", ev); self || engine || fromOwnRun("swe", ev) || obliges(ev) {
			t.Errorf("%s's message reads as self %v, engine %v, swe's own run %v, obliging %v; want none of them",
				tc.from, self, engine, fromOwnRun("swe", ev), obliges(ev))
		}
	}
}
