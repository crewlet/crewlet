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
	reg := partyRegistry(o, nil)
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

	row := sandboxTurnRef(t.Context(), cto, "CTO")
	if row.CeilingKind != authz.CeilingOutsider {
		t.Errorf("the run records ceiling %q, want an outsider's", row.CeilingKind)
	}
	carrier := sandbox.CarrierOf(sandbox.PendingRun{AgentHandle: "cto", Requester: row.Requester,
		WorkingFor: row.WorkingFor})
	works("a meet cto calls, swe's turn", woken("swe", events.New(types.MeetStart{Message: types.MeetMessage{
		MeetID: uuid.New(), Seq: 1, From: "cto", For: "swe", WorkingFor: carrier}}, events.TraceContext{})))
	works("a follow-up of cto's", woken("cto", events.New(types.TaskAssigned{Agent: "a1", RoleName: "CTO",
		FollowUp: &types.FollowUpFire{ID: uuid.NewString(), Seat: "cto", Turn: "turn-0", Task: "Read the invoice.",
			WorkingFor: carrier}}, events.TraceContext{})))
	works("an item of his work handed to swe", woken("swe", events.New(types.WorkPickup{Agent: "a2", RoleName: "SWE",
		Item: "t-9", Key: "ENG-9", Status: "todo", Why: types.PickupQueue, Ready: 1, WorkingFor: carrier},
		events.TraceContext{})))
	works("the merge queue's word on cto's change", wokenTurn(t, o, reg, "cto", ejectionWake(t, "cto", "cto", carrier)))
	works("the engine's word that an item of his can start", wokenTurn(t, o, reg, "swe", unblockedWake(t, "swe", carrier)))
	works("the home's word that cto's change may be merged", wokenTurn(t, o, reg, "cto", readyWake(t, "cto", carrier)))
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
	turn := turnOn(t, o, partyRegistry(o, nil), "cto", theirs)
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
	evs := []*events.Event{ev}
	req := Request{Handle: handle, Events: evs, RunID: statelog.NewOpID(time.Now(), ""),
		ConversationKey: conversationIdentityOf(evs)}
	tel, err := e.describeTurn(t.Context(), company, req)
	if err != nil {
		t.Fatalf("describe %s's turn: %v", handle, err)
	}
	return tel.runnerTurn(company, 0, nil, "task", ReplyFor(req.Events), nil).Context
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
