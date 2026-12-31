package engine

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE OUTSIDER RIDES EVERY HAND-ON of the work their email started: cto's turn works for
// bob; so does swe's, which what cto writes wakes, and qa's, which swe's wakes, through
// every family's own tool; and so does the turn a meet cto calls starts, a follow-up cto
// set coming due, an item of his work the engine hands a seat, and the merge queue's
// record of a change cto queued for him. Each is his by his thread and by nothing else,
// and holds all its agent holds.
//
// Mutations: carry an outsider as nobody, a stranger or the seat that wrote, or leave
// the carrier off any one of these, and the turn it wakes works for somebody else.
func TestTheOutsiderRidesEveryHandOn(t *testing.T) {
	t.Parallel()
	o := writtenChart(t)
	reg := partyRegistry(o)
	woken := func(handle string, ev *events.Event) *turnctx.Turn {
		t.Helper()
		return turnOn(t, o, reg, handle, ev)
	}
	cto := woken("cto", emailFrom(bob, "please pay it by Friday"))
	if !reflect.DeepEqual(cto.WorkingFor, bob) || cto.Requester != "" || cto.RequesterLogin != "" ||
		cto.ConversationKey != bob.Login {
		t.Fatalf("the turn his email started works for %+v (requester %q, credential %q) in %q, want bob alone",
			cto.WorkingFor, cto.Requester, cto.RequesterLogin, cto.ConversationKey)
	}
	if len(cto.Senders) != 1 || cto.Senders[0].ExternalID != "bob@example.com" || cto.Senders[0].Handle != "" {
		t.Errorf("its sender is %+v, want his address, a colleague's of nobody", cto.Senders)
	}
	if got := memoryAuthors(cto); len(got) != 1 || got[0].Seat != "" {
		t.Errorf("what it learns is marked as from %+v, want somebody outside the company", got)
	}

	works := func(what string, turn *turnctx.Turn) {
		t.Helper()
		if !reflect.DeepEqual(turn.WorkingFor, bob) {
			t.Errorf("%s works for %+v, want bob", what, turn.WorkingFor)
		}
	}
	for _, family := range writeFamilies() {
		swe := wokenTurn(t, o, reg, "swe", family.wake(t, "cto", "swe", family.write(t, o, personSeats{}, cto, "swe")))
		works(family.name+", swe's turn", swe)
		qa := wokenTurn(t, o, reg, "qa", family.wake(t, "swe", "qa", family.write(t, o, personSeats{}, swe, "qa")))
		works(family.name+", qa's turn", qa)
		if got := family.probe(t, o, personSeats{}, qa); heldToTheCeiling(got) {
			t.Errorf("%s: qa's use of %s is refused at the ceiling: %s", family.name, family.other, got.Output)
		}
	}

	row := runOfTurn(t, cto)
	if row.CeilingKind != authz.CeilingOutsider {
		t.Errorf("the run records ceiling %q, want an outsider's", row.CeilingKind)
	}
	for what, turn := range handedOn(t, o, reg, sandbox.CarrierOf(row)) {
		works(what, turn)
	}
}

// A STRANGER RIDES WHAT GOES ON FROM THEIR TURN: cto's turn on a message of somebody the company
// doesn't know uses no app, nor does any that its run starts, a colleague's in a meet that it calls
// among them, nor any that the run of one of these starts. Each is a stranger's, not its seat's own work.
//
// Mutations, each red: read a run that nobody knows who woke as its seat's own; or leave the kind of its
// ceiling off its row.
func TestAStrangerRidesWhatGoesOnFromTheirTurn(t *testing.T) {
	t.Parallel()
	o := writtenChart(t)
	reg := partyRegistry(o)
	usesNoApp := func(what string, turn *turnctx.Turn) {
		t.Helper()
		if held, err := builtin.CeilingOfTurn(t.Context(), turn, personSeats{}); err != nil || held.Kind != authz.CeilingStranger {
			t.Errorf("%s is held to %+v (%v), want a stranger's ceiling", what, held, err)
		}
		for _, family := range writeFamilies() {
			if got := family.probe(t, o, personSeats{}, turn); !heldToTheCeiling(got) {
				t.Errorf("%s: its use of %s answered %q, want it refused at the ceiling", what, family.other, got.Output)
			}
		}
	}
	cto := turnOn(t, o, reg, "cto", strangersMessage())
	usesNoApp("the turn their message wakes", cto)
	for what, turn := range handedOn(t, o, reg, sandbox.CarrierOf(runOfTurn(t, cto))) {
		usesNoApp(what, turn)
		for next, after := range handedOn(t, o, reg, sandbox.CarrierOf(runOfTurn(t, turn))) {
			usesNoApp(what+", then "+next, after)
		}
	}
}

// A TURN'S END SAYS WHOM IT WORKED FOR ALIKE OFF ITS RUN'S ROW AND WITH NO ROW LEFT: a stranger where
// somebody the company doesn't know woke it, whom it names by nothing, and its seat's own work where
// nobody did.
//
// Mutations, each red: leave the kind of the turn's ceiling out of what an end with no row is read from, or
// out of whom a run works for.
func TestATurnsEndSaysWhomItWorkedForWithNoRowLeftToo(t *testing.T) {
	t.Parallel()
	o := writtenChart(t)
	company := &Company{Org: o}
	e := &Engine{}
	e.notify.registry, e.email.book = partyRegistry(o), newSharedBook()
	for name, tc := range map[string]struct {
		woke *events.Event
		want executorkeep.WorkedFor
	}{
		"a stranger's message": {strangersMessage(), executorkeep.WorkedFor{Kind: executorkeep.WorkedForStranger}},
		"an outsider's email": {emailFrom(bob, "please pay it by Friday"),
			executorkeep.WorkedFor{Kind: executorkeep.WorkedForOutsider, WordsOf: bob.Login}},
		"a schedule of the seat's": {events.New(types.TaskAssigned{Agent: "a1", RoleName: "CTO"}, events.TraceContext{}),
			executorkeep.WorkedFor{Kind: executorkeep.WorkedForOwn}},
	} {
		tel := describedOn(t, e, company, "cto", tc.woke)
		run := runOfTurn(t, tel.runnerTurn(company, 0, nil, "task", ReplyFor([]*events.Event{tc.woke}), nil).Context)
		for how, end := range map[string]sandbox.TurnEnd{"off its row": runTurnEnd(run, executorkeep.Ending{}),
			"with no row": telTurnEnd(tel, executorkeep.Ending{})} {
			if end.WorkedFor == nil || *end.WorkedFor != tc.want {
				t.Errorf("a turn on %s ends %s as worked for %+v, want %+v", name, how, end.WorkedFor, tc.want)
			}
		}
	}
}

// strangersMessage is a message to a seat from an account the company doesn't know.
func strangersMessage() *events.Event {
	return events.New(types.ExternalNotification{NotificationSource: "slack", SourceEventType: "message",
		Sender: "Sam", Body: "What do you know of the outage?", Addressed: true,
		Metadata: map[string]string{notify.TransportField: "slack", notify.ActorField: "U0STRANGER",
			notify.UserField: "U0STRANGER"}}, events.TraceContext{})
}

// runOfTurn is the run that turn launches as its row has it, as far as that says whom it works for.
func runOfTurn(t *testing.T, turn *turnctx.Turn) sandbox.PendingRun {
	t.Helper()
	ref := sandboxTurnRef(t.Context(), turn, "")
	return sandbox.PendingRun{AgentHandle: ref.AgentHandle, Requester: ref.Requester, RequesterLogin: ref.RequesterLogin,
		RequesterApps: ref.RequesterApps, WorkingFor: ref.WorkingFor, CeilingKind: ref.CeilingKind}
}

// handedOn is each turn that a run which works for whom carrier says starts by what goes on from it: a
// colleague's in a meet that it calls, its own follow-up coming due, an item of that work handed to a
// seat, and the engine's word on that work.
func handedOn(t *testing.T, o *org.Organization, reg *notify.Registry, carrier *types.WorkingFor) map[string]*turnctx.Turn {
	t.Helper()
	return map[string]*turnctx.Turn{
		"a meet it calls": turnOn(t, o, reg, "swe", events.New(types.MeetStart{Message: types.MeetMessage{
			MeetID: uuid.New(), Seq: 1, From: "cto", For: "swe", WorkingFor: carrier}}, events.TraceContext{})),
		"a follow-up of its own": turnOn(t, o, reg, "cto", events.New(types.TaskAssigned{Agent: "a1", RoleName: "CTO",
			FollowUp: &types.FollowUpFire{ID: uuid.NewString(), Seat: "cto", Turn: "turn-0", Task: "Read the invoice.",
				WorkingFor: carrier}}, events.TraceContext{})),
		"an item of its work handed to a seat": turnOn(t, o, reg, "swe", events.New(types.WorkPickup{Agent: "a2",
			RoleName: "SWE", Item: "t-9", Key: "ENG-9", Status: "todo", Why: types.PickupQueue, Ready: 1,
			WorkingFor: carrier}, events.TraceContext{})),
		"the merge queue's word on its change":            wokenTurn(t, o, reg, "cto", ejectionWake(t, "cto", "cto", carrier)),
		"the engine's word that an item of its can start": wokenTurn(t, o, reg, "swe", unblockedWake(t, "swe", carrier)),
		"the home's word that its change may be merged":   wokenTurn(t, o, reg, "cto", readyWake(t, "cto", carrier)),
	}
}

// A LISTED SYSTEM'S EMAIL IS THE AGENT'S OWN WORK: the engine states it for nobody, so the
// turn it starts names no sender whose apps would hold it and carries no outsider on, though
// it asks nobody either.
//
// Mutation: name the sender of any email, and the turn is a stranger's, who holds no app.
func TestASystemsEmailIsItsAgentsOwnWork(t *testing.T) {
	t.Parallel()
	o := writtenChart(t)
	theirs := events.New(types.ExternalNotification{NotificationSource: types.EmailSource, SourceEventType: "received",
		Sender: "Backups", Body: "The backup failed.", Addressed: true,
		Metadata: map[string]string{notify.ActorField: "backups@example.com"},
		Writer:   notify.FirstPartyWriter(iam.ActorSystem, "", nil, nil)}, events.TraceContext{})
	theirs.Payload = map[string]any{notify.ConversationField: bob.Login, notify.PartitionField: bob.Login}
	turn := turnOn(t, o, partyRegistry(o), "cto", theirs)
	if turn.WorkingFor != nil || turn.Requester != "" || len(turn.Senders) != 0 ||
		builtin.TurnCeilingKind(turn, "cto") != authz.CeilingNone {
		t.Errorf("it works for %+v (requester %q) on %+v's words, under the ceiling %q, want its agent's own work",
			turn.WorkingFor, turn.Requester, turn.Senders, builtin.TurnCeilingKind(turn, "cto"))
	}
	if !turn.AsksNobody() {
		t.Error("it may ask a person")
	}
}

// turnOn is handle's turn on ev as its inbox holds it, described as the dispatch describes
// one, in a company whose book of emails is empty.
func turnOn(t *testing.T, o *org.Organization, reg *notify.Registry, handle string, ev *events.Event) *turnctx.Turn {
	t.Helper()
	e := &Engine{}
	e.notify.registry, e.email.book = reg, newSharedBook()
	return turnOf(t, e, &Company{Org: o}, handle, ev)
}

// turnOf is [turnOn] of company as e's dispatch describes one.
func turnOf(t *testing.T, e *Engine, company *Company, handle string, ev *events.Event) *turnctx.Turn {
	t.Helper()
	return describedOn(t, e, company, handle, ev).runnerTurn(company, 0, nil, "task", ReplyFor([]*events.Event{ev}), nil).Context
}

// describedOn is handle's turn on ev as e's dispatch describes it.
func describedOn(t *testing.T, e *Engine, company *Company, handle string, ev *events.Event) turnTelemetry {
	t.Helper()
	evs := []*events.Event{ev}
	tel, err := e.describeTurn(t.Context(), company, Request{Handle: handle, Events: evs,
		RunID: statelog.NewOpID(time.Now(), ""), ConversationKey: conversationIdentityOf(evs)})
	if err != nil {
		t.Fatalf("describe %s's turn: %v", handle, err)
	}
	return tel
}

// AN EMAIL IS NEVER THE ENGINE'S OWN RECORD, though the engine states it for its sender,
// an outsider or a system: its words are somebody's from outside, fenced as such, and an
// outsider is named by their account.
//
// Mutation: read the writer the engine states for the engine's, and the run is told that
// nobody outside the company had a part in it.
func TestAnEmailIsNeverTheEnginesOwnRecord(t *testing.T) {
	t.Parallel()
	r := newRouterRig(t)
	b := provenance.NewBoundary()
	theirs := emailFrom(bob, "please pay it by Friday")
	system := events.New(types.ExternalNotification{NotificationSource: types.EmailSource, SourceEventType: "received",
		Body: "The backup failed.", Addressed: true, Writer: notify.FirstPartyWriter(iam.ActorSystem, "", nil, nil)},
		events.TraceContext{})
	for name, tc := range map[string]struct {
		ev  *events.Event
		did string
	}{
		"an outsider's": {theirs, `Done by email account "bob@example.com" (shown as "Bob").`},
		"a system's":    {system, ""},
	} {
		o := r.e.originOf("swe", tc.ev)
		if o.engine || o.self || o.requester != "" || o.login != "" {
			t.Errorf("%s email is read as %+v, want nobody's of the company", name, o)
		}
		w, ok := r.e.handedWake("swe", tc.ev, o)
		if !ok {
			t.Fatalf("%s email makes no message", name)
		}
		run := mustRow(t, r.store, "run-1")
		w = r.e.stamped(w, run, o, noLeadAs)
		if w.Relation != steer.RelationOutside {
			t.Errorf("%s email is stamped %q for a person's run, want outside", name, w.Relation)
		}
		msg := prompts.WakeMessage(w, b, "chat:C1")
		if !strings.Contains(msg, "trust="+string(provenance.TrustExternal)) || !strings.Contains(msg, tc.did) ||
			tc.did == "" && strings.Contains(msg, "Done by") {
			t.Errorf("%s email is told so, want its words fenced as from outside and its sender as %q:\n%s", name,
				tc.did, msg)
		}
	}
}

// noLeadAs is a chart by which nobody writes as a lead of the seat.
func noLeadAs(wakeOrigin) bool { return false }
