package engine

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/chain"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tools"
)

// plannedFor is the wake of a follow-up that agent planned in conversation, whose work was for whom.
func plannedFor(agent, conversation string, whom *types.WorkingFor) *events.Event {
	return inConversation(conversation, events.New(types.TaskAssigned{Agent: "a1", RoleName: agent, FollowUp: &types.FollowUpFire{
		ID: uuid.NewString(), Seat: agent, Turn: "turn-0", Task: "Look whether they answered.", WorkingFor: whom}}, events.TraceContext{}))
}

// inConversation is ev as the inbox holds a wake in conversation.
func inConversation(conversation string, ev *events.Event) *events.Event {
	ev.Payload = map[string]any{notify.ConversationField: conversation, notify.PartitionField: conversation}
	return ev
}

// nobodys is whom a follow-up of an agent's own work is for.
func nobodys() *types.WorkingFor { return &types.WorkingFor{Kind: types.WorkingForNobody} }

// A TURN IN AN EMAIL'S CONVERSATION CARRIES THE WORDS OF WHOEVER HAS WRITTEN THERE FROM OUTSIDE, whatever woke it and
// whomever it works for, who stays the same, a stranger too: so its run is joined with nobody's without them, and all
// that it writes says so. UNTIL ANYBODY WROTE THERE ARE NONE, or no news of a wrong address could be acted on. What a
// colleague or a system wrote is nobody's from outside, and the outsider's own turn is theirs already. What comes to a
// turn while it works, it is shown.
//
// Mutations, each red: leave the carrier as the wake brought it; mark it before anybody wrote; count whoever wrote; not
// look at who sent the wake; or give it nowhere to note what it is shown.
func TestATurnCarriesTheWordsThatStandInItsConversation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := gateOf(t, emailNode(coordmem.NewFleet(), "node-a", seatedEmailCompany(t, twoAgentsDoc)))
		company := s.e.Company()
		s.e.notify.registry = partyRegistry(company.Org)
		first := s.beginsOne(email.WhoOutsider, "tom@parts.example", "", email.WordSend)
		s.delivers(first)
		tom, ben := types.OutsiderOf(s.message(first).Thread), &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ben", Grants: &[]iam.Grant{}}
		key := &types.WorkingFor{Kind: types.WorkingForCredential, Login: "deploy-bot", Apps: []iam.Grant{iam.GrantWorklet}}
		with := func(w *types.WorkingFor, of string) *types.WorkingFor { return types.WithWords(w, "maya", of) }
		wakes := map[string]struct {
			ev       func() *events.Event
			had, has *types.WorkingFor // whom it works for before anybody wrote, and since
		}{
			"its own follow-up":    {func() *events.Event { return plannedFor("maya", tom.Login, nobodys()) }, nil, with(nil, tom.Login)},
			"one for a colleague":  {func() *events.Event { return plannedFor("maya", tom.Login, ben) }, ben, with(ben, tom.Login)},
			"one for a credential": {func() *events.Event { return plannedFor("maya", tom.Login, key) }, key, with(key, tom.Login)},
			"a stranger's": {func() *events.Event { return plannedFor("maya", tom.Login, nil) }, &types.WorkingFor{Kind: types.WorkingForStranger},
				&types.WorkingFor{Kind: types.WorkingForStranger, WordsOf: tom.Login}},
			"one with somebody else's words": {func() *events.Event {
				own := nobodys()
				own.WordsOf = mia.Login
				return plannedFor("maya", tom.Login, own)
			}, with(nil, mia.Login), with(nil, types.WordsUntold)},
			"a colleague's meet": {func() *events.Event {
				return inConversation(tom.Login, events.New(types.MeetStart{Seat: "maya", Caller: "ben",
					Message: types.MeetMessage{MeetID: uuid.New(), Seq: 1, From: "ben", For: "maya"}}, events.TraceContext{}))
			}, nil, with(&types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ben"}, tom.Login)},
			"one of an account that nobody knows": {func() *events.Event {
				return inConversation(tom.Login, events.New(types.ExternalNotification{NotificationSource: "tracker", Sender: "u-tom", Body: "Send it.",
					Addressed: true}, events.TraceContext{}))
			}, nil, &types.WorkingFor{Kind: types.WorkingForStranger, WordsOf: tom.Login}},
		}
		ceilings := map[string]authz.CeilingKind{}
		for _, wrote := range []bool{false, true} {
			if wrote {
				s.answersThat(first)
			}
			for name, wake := range wakes {
				turn, want := turnOf(t, s.e, company, "maya", wake.ev()), wake.had
				if wrote {
					want = wake.has
				}
				if !reflect.DeepEqual(turn.WorkingFor, want) {
					t.Errorf("%s, answered %v: it works for %+v, want %+v", name, wrote, turn.WorkingFor, want)
				}
				of, _ := want.OutsidersWords()
				ref := sandboxTurnRef(t.Context(), turn, "Maya")
				run := sandbox.PendingRun{AgentHandle: "maya", ConversationKey: tom.Login, Requester: ref.Requester, WorkingFor: ref.WorkingFor}
				if joins := mayJoinFor(runsFor(run), whomOf(forSeat("ben"))); joins != (of == "") {
					t.Errorf("%s, answered %v: what its run hands on joins a colleague's run: %v", name, wrote, joins)
				}
				if kind := builtin.TurnCeilingKind(turn, "maya"); !wrote {
					ceilings[name] = kind
				} else if kind != ceilings[name] {
					t.Errorf("%s: it is held as %q since somebody wrote, want %q as before", name, kind, ceilings[name])
				}
			}
		}

		turn := turnOf(t, s.e, company, "maya", plannedFor("maya", tom.Login, nobodys()))
		for _, family := range writeFamilies() {
			if of, _ := family.write(t, company.Org, personSeats{}, turn, "ben").OutsidersWords(); of != tom.Login {
				t.Errorf("%s: it hands on the words of %q, want tom's", family.name, of)
			}
		}
		if turn.OutsideWords.Came(mia.Login); turn.WordsOf() != types.WordsUntold {
			t.Errorf("once it is shown mia's too it has the words of %q, want that nobody can tell whose", turn.WordsOf())
		}
		for _, who := range []email.Who{email.WhoPerson, email.WhoSystem} {
			theirs := types.EmailConversation(s.message(s.takes(who, "maya")).Thread)
			if got := turnOf(t, s.e, company, "maya", plannedFor("maya", theirs, nobodys())); got.WorkingFor != nil {
				t.Errorf("where a %s wrote it works for %+v, want its own work", who, got.WorkingFor)
			}
		}
		s.book.answers(false) // it says so without the book
		if got := turnOf(t, s.e, company, "maya", inConversation(tom.Login, emailFrom(tom, "We have forty."))); !reflect.DeepEqual(got.WorkingFor, tom) {
			t.Errorf("tom's own turn works for %+v, want him", got.WorkingFor)
		}
	})
}

// theirBook is a book as its test fills it. Whoever goes by the rows of one server alone finds nothing in it, as
// where those are behind.
type theirBook struct {
	allEmails

	first func() // what happens as somebody asks it

	mu     sync.Mutex
	emails []email.Message
	more   bool // more than a list has room for
	unread error
}

func (b *theirBook) List(_ context.Context, f email.Filter) ([]email.Message, bool, error) {
	if b.first != nil {
		b.first()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case b.unread != nil:
		return nil, false, b.unread
	case !f.UpToDate:
		return nil, false, nil
	}
	return slices.DeleteFunc(slices.Clone(b.emails), func(m email.Message) bool { return m.Thread != f.Thread }), b.more, nil
}

// away has nobody read the book while it is.
func (b *theirBook) away(is bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.unread = nil
	if is {
		b.unread = fmt.Errorf("list the emails: %w", &estate.ErrUnserved{Detail: "data-a is out of service"})
	}
}

// bobAnswers has bob write in his conversation, which is agent's, now.
func (b *theirBook) bobAnswers(agent string) {
	thread, _ := types.EmailThread(bob.Login)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.emails = slices.Insert(b.emails, 0, email.Message{ID: uuid.New(), Thread: thread, Agent: agent, Kind: email.KindMail,
		State: email.StateAccepted, Party: email.Party{Who: email.WhoOutsider}, At: time.Now().UTC()})
}

// WHERE NOBODY CAN TELL WHOSE WORDS A TURN WOULD CARRY IT DOESN'T BEGIN, and what woke it comes again as a failure of
// the server's and not of the work: nothing it hands on goes as clean. A turn that says it by itself needs no book.
//
// Mutations, each red: take a book that can't be read for one with nobody's words, or ask it for every turn.
func TestATurnWhoseWordsNobodyCanTellDoesNotBegin(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		conversation string
		ev           *events.Event
		begins       bool
	}{
		"its own work":            {bob.Login, plannedFor("swe", bob.Login, nobodys()), false},
		"for a colleague":         {bob.Login, plannedFor("swe", bob.Login, &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "lead", Grants: &[]iam.Grant{}}), false},
		"with his words":          {bob.Login, plannedFor("swe", bob.Login, withWordsOf("swe", bob)), true},
		"his own":                 {bob.Login, emailFrom(bob, "I have them."), true},
		"in another conversation": {"chat:C1", plannedFor("swe", "chat:C1", nobodys()), true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, p := starting(t, refusingModels(t))
			book := &theirBook{}
			book.away(true)
			e.notify.registry, e.email.book = notify.NewRegistry(e.Company().Org), book
			_, err := e.runTurn(t.Context(), Request{Handle: "swe", RunID: "run-1", WorkKey: "wk-1", WorkSince: time.Now().UTC(),
				ConversationKey: tc.conversation, Depth: 3, Events: []*events.Event{tc.ev}})
			if began := len(startsOf(p.published())) == 1; began != tc.begins || !began && (err == nil || !nodesFailure(t.Context(), err)) {
				t.Errorf("it began: %v, want %v, and ends in %v", began, tc.begins, err)
			}
		})
	}
}

// whoseWords is a tool that notes the words that the turn calling it carries. It has the name of one that every
// agent is offered, since a run is shown none of the engine's that nobody has decided on.
type whoseWords struct {
	mu  sync.Mutex
	saw []string
}

func (*whoseWords) Name() string               { return builtin.LookupColleagueTool }
func (*whoseWords) Description() string        { return "notes whose words came with the work" }
func (*whoseWords) Parameters() map[string]any { return map[string]any{"type": "object"} }

func (w *whoseWords) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return w.CallForTurn(ctx, nil, args)
}

func (w *whoseWords) CallForTurn(_ context.Context, turn *turnctx.Turn, _ map[string]any) (tools.Result, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	of := "no turn"
	if turn != nil {
		of, _ = turn.WorkingFor.OutsidersWords()
	}
	w.saw = append(w.saw, of)
	return tools.Result{Output: "noted"}, nil
}

// wordlessRows is a store whose rows can't say whose words came with a run's work while it is mute.
type wordlessRows struct {
	sandbox.PendingStore
	mute atomic.Bool
}

func (s *wordlessRows) HoldWords(ctx context.Context, turnID, of string) error {
	if s.mute.Load() {
		return errStoreDown
	}
	return s.PendingStore.HoldWords(ctx, turnID, of)
}

// AN ANSWER THAT CAME WHILE A RUN WAS OUT STANDS IN ALL THAT ITS TURN DOES AFTER, though nobody showed it to the run:
// another one can have worked the conversation meanwhile. The run's row says so first, and then the segment that
// goes on. WHERE THE BOOK CAN'T BE READ, OR THE ROW WRITTEN, THE TURN WAITS and starts no second run.
//
// Mutations, each red: go on without asking the book; with an unread one; with a row that doesn't say it; or with the
// run as it was claimed.
func TestAnAnswerThatCameWhileARunWasOutStandsInWhatFollows(t *testing.T) {
	t.Parallel()
	for name, fails := range map[string]func(*theirBook, *wordlessRows){
		"":                       nil,
		"the book can't be read": func(b *theirBook, _ *wordlessRows) { b.away(true) },
		"the row can't say it":   func(_ *theirBook, r *wordlessRows) { r.mute.Store(true) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			model := &reviewWatch{sendBack: 1}
			e, _ := indicatingWith(t, notify.StatusAlways, model)
			steerable(t, e)
			notes, book := &whoseWords{}, &theirBook{}
			if err := e.Company().Tools.Register(notes, tools.OriginBuiltin); err != nil {
				t.Fatal(err)
			}
			e.email.book = book
			rows := &wordlessRows{PendingStore: sandbox.NewCoordStore(e.backends.Fleet, e.FleetTime)}
			rig := rigRunsOn(t, e, rows, modelPlayer(t, func(offered []string) llmtest.Run {
				run := model.run(offered)
				run.Responses = slices.Insert(run.Responses, 0, llmtest.Response{Calls: []llmtest.Call{{Name: notes.Name(), Args: "{}"}}})
				return run
			}))
			e.Company().Config.TurnEngine.MaxIterations = 2 // room for the round that the review sends back
			res, err := e.runTurn(t.Context(), Request{Handle: "swe", WorkKey: "wk-1", WorkSince: time.Now().UTC(), RunID: "run-1",
				ConversationKey: bob.Login, Events: []*events.Event{plannedFor("swe", bob.Login, nobodys())}})
			if err != nil || !res.Suspended {
				t.Fatalf("premise: the turn parks on its run: %+v, %v", res, err)
			}
			says := func() string {
				of, _ := sandbox.CarrierOf(rig.row(t, "run-1")).OutsidersWords()
				return of
			}
			book.bobAnswers("swe")
			if fails != nil {
				fails(book, rows)
				if err := rig.collect(t, "run-1"); err != nil || len(rig.started()) != 1 {
					t.Fatalf("the turn goes on: %d runs, %v", len(rig.started()), err)
				}
				eventually(t, "the turn to wait for its next attempt", func() bool {
					return rig.row(t, "run-1").HeldFor == sandbox.ResumeFailing
				})
				if of := says(); of != "" {
					t.Errorf("premise: its row says that the words of %q came with it", of)
				}
				return
			}
			if err := rig.collect(t, "run-1"); err != nil || len(rig.started()) != 2 {
				t.Fatalf("premise: the review sends the turn to a second run: %v, %d runs", err, len(rig.started()))
			}
			if of := says(); of != bob.Login {
				t.Errorf("its row says that the words of %q came with it, want bob's", of)
			}
			if err := rig.collect(t, "run-1"); err != nil {
				t.Fatal(err)
			}
			notes.mu.Lock()
			defer notes.mu.Unlock()
			if !slices.Equal(notes.saw, []string{"", bob.Login}) {
				t.Errorf("its two runs worked with the words of %q, want nobody's and then bob's", notes.saw)
			}
		})
	}
}

// A MEET HEARS NOTHING FROM A RUN THAT CAME TO HAVE AN OUTSIDER'S WORDS SINCE IT JOINED: the others are there without
// them, and would hear them as a colleague's. The run still hears the others, says that it is done, and leaves. Whoever
// has the words that the meet was called with is heard, and so is a run with none.
//
// Mutations, each red: let it speak, or give a reason as it leaves; or keep it from hearing the end.
func TestAMeetHearsNoWordsThatCameToARunSinceItJoined(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	speaks := func(ctx context.Context, d *meetDesk, turn *turnctx.Turn, job string, id uuid.UUID) (builtin.MeetEnding, error) {
		got, err := d.Speak(ctx, turn, job, id, builtin.MeetSaid{Text: "On it."})
		return builtin.MeetEnding{Seq: got.Seq}, err
	}
	leaves := func(why string) meetEnds {
		return func(ctx context.Context, d *meetDesk, turn *turnctx.Turn, job string, id uuid.UUID) (builtin.MeetEnding, error) {
			_, err := d.Leave(ctx, turn, job, id, why)
			return builtin.MeetEnding{}, err
		}
	}
	m := r.meetWithSwe(t)
	if got, err := r.endsMeet(t, "swe-work", m.ID, speaks); err != nil || got.Seq != 2 {
		t.Fatalf("premise: before that it is heard: %+v, %v", got, err)
	}
	r.took(t, "lead-turn", m, 2, "lead")
	if err := r.rt.pending.HoldWords(t.Context(), "swe-work", bob.Login); err != nil {
		t.Fatal(err)
	}
	if put, err := r.endsMeet(t, "lead-turn", m.ID, putsOutcome); err != nil || put.Seq != 3 {
		t.Fatalf("premise: the others go on with it: %+v, %v", put, err)
	}
	r.took(t, "swe-work", m, 3, "swe")
	for what, call := range map[string]meetEnds{"a message": speaks, "an outcome": putsOutcome, "what is missing": saysMissing,
		"a reason to leave": leaves("they want more")} {
		if _, err := r.endsMeet(t, "swe-work", m.ID, call); meetRefusedFor(err) != builtin.MeetRefusedApart {
			t.Errorf("%s of its own comes to %v, want it refused", what, err)
		}
	}
	if got := r.meetOf(t, m.ID); got.Seq != 3 || r.participant(t, m.ID, "swe").State != meet.StateJoined {
		t.Errorf("after that the meet is at message %d, and swe %+v", got.Seq, r.participant(t, m.ID, "swe"))
	}
	if _, err := r.endsMeet(t, "swe-work", m.ID, saysDone); err != nil || r.meetOf(t, m.ID).Open() {
		t.Errorf("it can't say that it is done: %v", err)
	}

	next := func(whom *types.WorkingFor) uuid.UUID {
		t.Helper()
		id := r.openMeet(t, "lead-turn", map[string]string{"swe": "swe-work"}).ID
		if _, err := r.e.meets.Update(t.Context(), id, func(cur meet.Meet) (meet.Meet, error) {
			cur.WorkingFor = whom
			return cur, nil
		}); err != nil {
			t.Fatal(err)
		}
		r.joinsMeet(t, "swe-work", id)
		r.joinsMeet(t, "lead-turn", id)
		return id
	}
	clean, theirs := next(nil), next(withWordsOf("lead", bob))
	if _, err := r.endsMeet(t, "swe-work", clean, leaves("")); err != nil || r.participant(t, clean, "swe").State != meet.StateLeft {
		t.Errorf("it can't leave without a word: %v, and is %+v", err, r.participant(t, clean, "swe"))
	}
	for _, turn := range []string{"swe-work", "lead-turn"} {
		if _, err := r.endsMeet(t, turn, theirs, speaks); err != nil {
			t.Errorf("in a meet called with bob's words %s isn't heard: %v", turn, err)
		}
	}
}

// A SEAT WHOSE STARTED TURN FAILED BEFORE IT HAD A RUN LEAVES THE MEET, and never as one whose turn ended: that start is
// spent, and no run of the turn's has an ending that says it, so the others would wait for it until the meet closes for
// being idle. Where a person paused the seat and stopped the turn they hear what the pause itself tells them, whichever
// of the two comes first.
//
// Mutations, each red: log the failure alone; tell of a turn that ended; or of a stopped one as of any other.
func TestASeatWhoseStartedTurnFailedLeavesTheMeet(t *testing.T) {
	t.Parallel()
	for why, meanwhile := range map[meet.Reason]func(*testing.T, *meetRig, *theirBook){
		meet.ReasonUnavailable: func(_ *testing.T, _ *meetRig, b *theirBook) { b.away(true) },
		meet.ReasonPaused: func(t *testing.T, r *meetRig, _ *theirBook) {
			seat, err := r.e.seatID("swe")
			if err != nil {
				t.Error(err)
			}
			r.e.stopMeetHolds() // so that the pause's own leave doesn't come first
			r.e.applySeatPause(t.Context(), coord.SeatPauseUpdate{Seat: seat, Pause: &coord.SeatPause{Seat: seat, By: "jane",
				ByKind: iam.ActorHuman, StopRunning: true, At: time.Now()}})
		},
	} {
		t.Run(string(why), func(t *testing.T) {
			t.Parallel()
			r, book := newMeetRig(t), &theirBook{}
			book.first = func() { meanwhile(t, r, book) }
			r.e.email.book = book
			id, run := r.startedIn(t, bob.Login)
			run()
			if p := r.participant(t, id, "swe"); p.State != meet.StateLeft || p.Reason != why {
				t.Errorf("swe, whose turn had no run, is %s %q, want left %q", p.State, p.Reason, why)
			}
		})
	}
}

// THE MEET IS TOLD WHAT FAILED A STARTED TURN, since by that the others know whether to call the seat again: its budget or its
// models' limit, that a person stopped it, or the pause or hold behind that where there is one.
//
// Mutations, each red: tell of every stopped turn as of a paused seat; or of the budget or the limit as of any failure.
func TestTheMeetIsToldWhatFailedAStartedTurn(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	limit := &llm.Error{Kind: llm.KindRateLimit, RetryAt: time.Now().Add(time.Hour), Err: errors.New("spent")}
	for _, tc := range []struct {
		name string
		err  error
		want meet.Reason
	}{
		{"somebody stopped it", turn.ErrStoppedByPerson, meet.ReasonStopped},
		{"nothing to go on from", errSessionApart, meet.ReasonEnded},
		{"its budget is used up", &toolloop.BudgetError{Scope: "company"}, meet.ReasonOutOfBudget},
		{"every model is at its limit", &chain.Error{Attempted: []string{"a"}, Failures: []error{limit}, Err: limit}, meet.ReasonModelsAtLimit},
		{"one of its models is", &chain.Error{Attempted: []string{"a", "b"}, Failures: []error{limit, errors.New("down")}, Err: limit},
			meet.ReasonUnavailable},
		{"no machine would start", errors.New("no box"), meet.ReasonUnavailable},
	} {
		if got := r.e.failedReason("swe", fmt.Errorf("engine: start the turn: %w", tc.err)); got != tc.want {
			t.Errorf("%s: swe leaves for %q, want %q", tc.name, got, tc.want)
		}
	}
	r.pause(t, "swe")
	if got := r.e.failedReason("swe", turn.ErrStoppedByPerson); got != meet.ReasonPaused {
		t.Errorf("swe, whom somebody paused, leaves for %q, want %q", got, meet.ReasonPaused)
	}
}

// AN AGENT THAT A MEET BRINGS INTO ANOTHER ONE'S CONVERSATION WITH AN OUTSIDER HAS THE WORDS THAT IT WAS HANDED, and none
// that the outsider writes there: no tool shows it those. So whatever wakes it there works as its wake says, unless
// earlier work of its own that is over had the words, whose session it may go on with.
//
// Mutations, each red: mark it once anybody wrote there; ask nothing of its earlier work; count that whosever words it
// had, or that it was over before they first wrote; take a page of their emails for all; or take what there was no room
// for, or what can't be read, to have had none.
func TestAnAgentInAnotherOnesConversationHasTheWordsThatItWasHanded(t *testing.T) {
	t.Parallel()
	o := &org.Organization{Name: "Acme", Roles: []*org.Role{{Name: "Lead", DeclaredHandle: "lead"}, {Name: "SWE", DeclaredHandle: "swe"}}}
	o.Normalize()
	type had struct {
		words string
		ended time.Duration // since bob first wrote
	}
	crowd := func(ended time.Duration) []had {
		over := []had{{mia.Login, ended}}
		for i := range coord.MaxRunsOver {
			over = append(over, had{mia.Login, time.Hour + time.Duration(i)*time.Second})
		}
		return over
	}
	for name, tc := range map[string]struct {
		over   []had
		more   bool
		unread string
		of     string // whose words it has
	}{
		"it has worked for nobody from outside":        {},
		"it had bob's words":                           {over: []had{{bob.Login, time.Minute}}, of: bob.Login},
		"it had mia's":                                 {over: []had{{mia.Login, time.Minute}}},
		"it had somebody's, and nobody can tell whose": {over: []had{{types.WordsUntold, time.Minute}}, of: bob.Login},
		"it had those before bob wrote":                {over: []had{{types.WordsUntold, -time.Minute}}},
		"nobody can tell when bob first wrote":         {over: []had{{types.WordsUntold, -time.Minute}}, more: true, of: bob.Login},
		"nor had it anybody's then":                    {more: true},
		"it had so many that not all are known":        {over: crowd(time.Minute), of: bob.Login},
		"those were over before bob wrote":             {over: crowd(-time.Minute)},
		"nobody can read what it had":                  {unread: "over"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet, book := coordmem.NewFleet(), &theirBook{more: tc.more}
			book.bobAnswers("lead")
			wrote := book.emails[0].At
			for _, run := range tc.over {
				if err := fleet.AddRunOver(t.Context(), "swe", coord.RunOver{WordsOf: run.words, Began: wrote.Add(-time.Hour), Ended: wrote.Add(run.ended)}); err != nil {
					t.Fatal(err)
				}
			}
			e := &Engine{}
			e.notify.registry, e.email.book = notify.NewRegistry(o), book
			e.sandbox.Store(&sandboxRuntime{pending: &seatRuns{PendingStore: sandbox.NewCoordStore(fleet, unmeasuredFleet), unread: tc.unread}})
			said := types.MeetMessage{MeetID: uuid.New(), Seq: 1, From: "lead", For: "swe", WorkingFor: forSeat("lead")}
			for wake, w := range map[string]struct {
				ev   *events.Event
				whom *types.WorkingFor
			}{
				"a meet's call":     {inConversation(bob.Login, events.New(types.MeetStart{Seat: "swe", Caller: "lead", Message: said}, events.TraceContext{})), forSeat("lead")},
				"a message in it":   {inConversation(bob.Login, events.New(said, events.TraceContext{})), forSeat("lead")},
				"its own follow-up": {plannedFor("swe", bob.Login, nobodys()), nil},
			} {
				req := Request{Handle: "swe", RunID: "run-1", WorkKey: "wk-1", WorkSince: time.Now().UTC(), ConversationKey: bob.Login, Events: []*events.Event{w.ev}}
				tel, err := e.describeTurn(t.Context(), &Company{Org: o}, req)
				if tc.unread != "" {
					if !nodesFailure(t.Context(), err) {
						t.Errorf("%s: its turn begins for %+v (%v), want that it waits", wake, tel.workingFor, err)
					}
					continue
				}
				want := types.WithWords(w.whom, "swe", tc.of)
				if err != nil || !reflect.DeepEqual(tel.workingFor, want) {
					t.Errorf("%s: its turn works for %+v (%v), want %+v", wake, tel.workingFor, err, want)
				}
			}
		})
	}
}

// AND THE MEET GOES ON HEARING IT where the outsider wrote while its run waited there: a message, an outcome, and why it
// leaves. That another run of its had their words meanwhile, elsewhere, says nothing of this one.
//
// Mutations, each red: mark a run that goes on once anybody wrote there, or by what other runs of its agent's had.
func TestAMeetGoesOnHearingAnAgentInAnotherOnesConversation(t *testing.T) {
	t.Parallel()
	r, book := newMeetRig(t), &theirBook{}
	r.e.email.book = book
	waitHeld(t, r.e, "swe")
	m := r.openMeet(t, "lead-turn", map[string]string{"swe": "swe-work"})
	r.launchSwe(t, "swe-work", bob.Login, m.ID)
	r.joinsMeet(t, "lead-turn", m.ID)
	book.bobAnswers("lead")
	if err := r.rt.pending.KeepOver(t.Context(), sandbox.PendingRun{TurnID: "swe-elsewhere", AgentHandle: "swe", WorkingFor: withWordsOf("swe", bob),
		CreatedAt: time.Now().UTC(), Status: sandbox.StatusFinishing, Ending: &sandbox.RecordedEnding{At: time.Now().UTC()}}); err != nil {
		t.Fatal(err)
	}
	run, err := r.e.wordsSince(t.Context(), r.row(t, "swe-work"))
	if _, came := run.WorkingFor.OutsidersWords(); err != nil || came {
		t.Fatalf("swe's run goes on for %+v, %v; want its own work", run.WorkingFor, err)
	}
	desk, swe := newMeetDesk(r.e), &turnctx.Turn{RunID: "swe-work"}
	job := r.row(t, "swe-work").LaunchID
	if _, err := desk.Speak(t.Context(), swe, job, m.ID, builtin.MeetSaid{Text: "The rungs are here."}); err != nil {
		t.Errorf("a message of swe's comes to %v", err)
	}
	if _, err := desk.PutOutcome(t.Context(), swe, job, m.ID, "forty rungs are here"); err != nil {
		t.Errorf("an outcome of swe's comes to %v", err)
	}
	if _, err := desk.Leave(t.Context(), swe, job, m.ID, "there is other work"); err != nil {
		t.Errorf("why swe leaves comes to %v", err)
	}
}
