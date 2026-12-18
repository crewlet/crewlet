package engine

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
)

// postFor is [routerRig.postAs] by an agent seat writing for carrier.
func (r *routerRig) postFor(t *testing.T, seat string, carrier *types.WorkingFor, words string,
	seq uint64) *events.Event {

	t.Helper()
	ev := events.New(types.ExternalNotification{NotificationSource: "chatlet", SourceEventType: "post",
		Sender: seat, Body: words, Addressed: true,
		Writer: &types.NotificationWriter{Kind: iam.ActorAgent, Seat: seat, WorkingFor: carrier}},
		events.TraceContext{})
	ev.Payload = map[string]any{notify.ConversationField: "chat:C1", notify.PartitionField: "chat:C1",
		notify.TriggerField: statelog.Position{Stream: "chat", Generation: 1, Seq: seq}.String()}
	if err := r.q.Publish(t.Context(), r.subject, ev); err != nil {
		t.Fatal(err)
	}
	return ev
}

// forSeat is a carrier naming handle's seat.
func forSeat(handle string) *types.WorkingFor {
	return &types.WorkingFor{Kind: types.WorkingForSeat, Seat: handle}
}

// A SEAT WRITING FOR SOMEBODY WRITES AS THEM (ADR-0109's amendment): chief, a
// seat that leads swe, writing for a stranger or for ceo, a person who leads
// nothing, is another writer, decided before any model weighs it; ops, a seat
// that leads nothing, writing for boss, a person who leads swe, is weighed as
// a lead, and so is chief writing for boss or for nobody: their input joins.
//
// Mutation: read the lead from the writing seat, or only from a carrier, and
// this goes red.
func TestASeatWritingForSomebodyIsWeighedAsThem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		seat    string
		carrier *types.WorkingFor
		joins   bool
	}{
		{"chief for a stranger", "chief", &types.WorkingFor{Kind: types.WorkingForStranger}, false},
		{"chief for ceo", "chief", forSeat("ceo"), false},
		{"chief for nobody", "chief", nil, true},
		{"chief for boss", "chief", forSeat("boss"), true},
		{"ops for boss", "ops", forSeat("boss"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newTriageRig(t, decisionRun("input", "a fact the work needs"))
			withSeats(r)
			memo := newRouteMemo()
			ev := r.postFor(t, tc.seat, tc.carrier, "the customer is on the EU region", 7)
			r.e.routeSeat(t.Context(), "swe", r.subject, r.group, memo)
			switch {
			case tc.joins && !slices.Equal(r.filed(t), []string{ev.ID.String()}):
				t.Errorf("the run's record holds wakes %v, want the lead's input %s", r.filed(t), ev.ID)
			case !tc.joins && !stayedApart(t, r, memo, ev):
				t.Errorf("filed %v, %d model requests; want a turn of its own, unweighed",
					r.filed(t), len(r.model.Seen()))
			}
		})
	}
}

// A SEAT WRITING FOR THE TURN'S REQUESTER IS THE REQUESTER: chief writing for
// lead, whom swe's run works for, in its conversation joins on the requester
// rule (ADR-0167), with no model call.
//
// Mutation: read the requester from the writing seat, and this goes red.
func TestASeatWritingForTheRequesterIsTheRequester(t *testing.T) {
	t.Parallel()
	r := newTriageRig(t)
	withSeats(r)
	ev := r.postFor(t, "chief", forSeat("lead"), "use staging, not production", 7)
	r.e.routeSeat(t.Context(), "swe", r.subject, r.group, newRouteMemo())
	if got := r.filed(t); !slices.Equal(got, []string{ev.ID.String()}) || len(r.model.Seen()) != 0 {
		t.Errorf("filed %v with %d model requests; want the requester's wake %s, unweighed",
			got, len(r.model.Seen()), ev.ID)
	}
}

// THE FIXED RULE AND THE TRIAGE NAME ONE REQUESTER: whoever a wake writes as is
// the run's requester for both or for neither, carrier or none on either side,
// so a wake is never the requester to one and another writer to the other.
//
// Mutation: compare the writing seat or the carriers apart from the
// composition in either, and a case goes red.
func TestTheFixedRuleAndTheTriageAgreeOnTheRequester(t *testing.T) {
	t.Parallel()
	ev := events.New(types.ExternalNotification{NotificationSource: "chatlet", SourceEventType: "post",
		Sender: "ops", Body: "words"}, events.TraceContext{})
	credential := &types.WorkingFor{Kind: types.WorkingForCredential, Login: "token:ci",
		Apps: []iam.Grant{iam.GrantWorklet}}
	for _, tc := range []struct {
		name      string
		writer    string
		login     string
		carrier   *types.WorkingFor
		run       sandbox.PendingRun
		requester bool
	}{
		{"a seat for the requester", "ops", "", forSeat("lead"),
			sandbox.PendingRun{Requester: "lead"}, true},
		{"the requester for itself to a run carried for them", "lead", "", nil,
			sandbox.PendingRun{Requester: "ops", WorkingFor: forSeat("lead")}, true},
		{"one carrier on both", "ops", "", forSeat("lead"),
			sandbox.PendingRun{Requester: "chief", WorkingFor: forSeat("lead")}, true},
		{"the asking seat for itself to a run carried for another", "ops", "", nil,
			sandbox.PendingRun{Requester: "ops", WorkingFor: forSeat("lead")}, false},
		{"a seat for another", "ops", "", forSeat("ceo"),
			sandbox.PendingRun{Requester: "lead"}, false},
		{"one credential, its apps", "ops", "", credential,
			sandbox.PendingRun{Requester: "chief", WorkingFor: credential}, true},
		{"one credential, fewer apps", "ops", "",
			&types.WorkingFor{Kind: types.WorkingForCredential, Login: "token:ci"},
			sandbox.PendingRun{Requester: "chief", WorkingFor: credential}, false},
		{"a run nobody woke", "lead", "", nil, sandbox.PendingRun{}, false},
	} {
		tc.run.AgentHandle, tc.run.ConversationKey = "swe", "chat:C1"
		o := wakeOrigin{requester: tc.writer, login: tc.login, workingFor: tc.carrier, conversation: "chat:C1"}
		rule, _ := routeOf(tc.run, ev, o, false, false)
		if fixed, triage := rule != ruleNone, isRequester(tc.run, o); fixed != tc.requester || triage != tc.requester {
			t.Errorf("%s: the fixed rule says requester %v, the triage %v; want %v",
				tc.name, fixed, triage, tc.requester)
		}
	}
}

// A WRITER WHOSE CARRIER COMPOSES TO NOBODY IS NEITHER A LEAD NOR THE REQUESTER,
// never read as the seat that wrote it: chief, which leads swe and is run-1's
// requester here, writing for an empty seat, a stranger or a kind this build
// does not know. A lead's wake that carries a login is no lead's either.
//
// Mutation: fall back to the writing seat where the carrier composes to
// nobody, or weigh a wake that carries a login as a lead's, and a case goes
// red.
func TestAWriterWhoseCarrierComposesToNobodyIsNeitherLeadNorRequester(t *testing.T) {
	t.Parallel()
	r := newTriageRig(t)
	withSeats(r)
	run := sandbox.PendingRun{AgentHandle: "swe", Requester: "chief", ConversationKey: "chat:C1"}
	for _, tc := range []struct {
		name    string
		login   string
		carrier *types.WorkingFor
	}{
		{"an empty seat", "", forSeat(" ")},
		{"a stranger", "", &types.WorkingFor{Kind: types.WorkingForStranger}},
		{"an unknown kind", "", &types.WorkingFor{Kind: "guild", Seat: "boss"}},
		{"a credential with no login", "", &types.WorkingFor{Kind: types.WorkingForCredential}},
		{"a login on a lead's wake", "token:ci", nil},
	} {
		o := wakeOrigin{requester: "chief", login: tc.login, workingFor: tc.carrier, conversation: "chat:C1"}
		if rel := r.e.relationsOf(t.Context(), "swe", run, o, false); rel.lead {
			t.Errorf("chief writing for %s is weighed as a lead", tc.name)
		}
		if isRequester(run, o) {
			t.Errorf("chief writing for %s is taken as the requester", tc.name)
		}
	}
}

// A WRITE FOR THE REQUESTER UNDER ANOTHER PIN IS NEVER A LEAD'S (ADR-0109):
// a run works for chief, which leads swe, under worklet, or unpinned with a
// login its request carried; ops writing for chief under doclet or none is
// neither the requester nor a lead, so it is never weighed and waits as another
// writer's, while the same write under worklet is the requester's, and boss, a
// lead writing as themselves, is still a lead.
//
// Mutation: read the lead from the carrier's seat whatever its pin, compare
// the login as well as the seat, or drop the pin from the requester check, and
// a case goes red.
func TestAWriteForTheRequesterUnderAnotherPinIsNeverALeads(t *testing.T) {
	t.Parallel()
	r := newTriageRig(t)
	withSeats(r)
	chiefUnder := func(grants ...iam.Grant) *types.WorkingFor {
		return &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "chief", Grants: &grants}
	}
	pinned := sandbox.PendingRun{AgentHandle: "swe", Requester: "ops", ConversationKey: "chat:C1",
		WorkingFor: chiefUnder(iam.GrantWorklet)}
	login := sandbox.PendingRun{AgentHandle: "swe", Requester: "chief", RequesterLogin: "token:ci",
		ConversationKey: "chat:C1"}
	for _, tc := range []struct {
		name            string
		run             sandbox.PendingRun
		o               wakeOrigin
		lead, requester bool
	}{
		{"ops for chief under doclet", pinned, wakeOrigin{requester: "ops", workingFor: chiefUnder(iam.GrantDoclet)},
			false, false},
		{"ops for chief under none", pinned, wakeOrigin{requester: "ops", workingFor: chiefUnder()}, false, false},
		{"ops for chief under worklet", pinned, wakeOrigin{requester: "ops", workingFor: chiefUnder(iam.GrantWorklet)},
			true, true},
		{"boss as themselves", pinned, wakeOrigin{requester: "boss"}, true, false},
		{"ops for chief under doclet, to chief's run with a login", login,
			wakeOrigin{requester: "ops", workingFor: chiefUnder(iam.GrantDoclet)}, false, false},
	} {
		run := tc.run
		tc.o.conversation = "chat:C1"
		rel := r.e.relationsOf(t.Context(), "swe", run, tc.o, false)
		if rel.lead != tc.lead || isRequester(run, tc.o) != tc.requester {
			t.Errorf("%s: lead %v, requester %v; want %v, %v", tc.name, rel.lead, isRequester(run, tc.o),
				tc.lead, tc.requester)
		}
		_, stay := routeOf(run, &events.Event{Type: types.ExternalNotification{}.EventType()}, tc.o, false, false)
		if !tc.lead && !tc.requester && weighed(stay, rel) {
			t.Errorf("%s: weighed for triage as %q", tc.name, stay)
		}
	}
}

// EVERY FACT OF A STEER IS READ FROM WHOM ITS WAKE WRITES AS: a person's wake
// carrying chief, a seat that leads swe, writes as chief, so a triage calling
// it a steer files no note (a steer note is a person lead's own) and it waits
// as a request; boss, a person who leads swe, writing as themselves, files
// their note under their own seat.
//
// Mutation: read the person, or the steer's filer, from the raw writer, and
// this goes red.
func TestASteerIsFiledOnlyAsThePersonItWritesAs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, writer string
		carrier      *types.WorkingFor
		by           string
	}{
		{"a person writing for a lead seat", "ceo", forSeat("chief"), ""},
		{"a person lead writing as themselves", "boss", nil, "boss"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newTriageRig(t, decisionRun("steer", "it changes course"))
			withSeats(r)
			ev := r.postAs(t, iam.ActorHuman, tc.writer, "@swe stop the migration", 7)
			o := r.e.originOf("swe", ev)
			o.workingFor = tc.carrier
			run := mustRow(t, r.store, "run-1")
			memo, read := newRouteMemo(), &routeRead{}
			r.e.triageRun(ctx, "swe", run, ev, o, r.e.relationsOf(ctx, "swe", run, o, false), memo, read)
			r.e.fileSteers(ctx, "swe", read, memo)
			notes := personNotes(t, r)
			switch {
			case len(r.filed(t)) != 0:
				t.Errorf("the steer was joined as a wake item %v", r.filed(t))
			case tc.by == "" && len(notes) != 0:
				t.Errorf("a steer written as chief was filed as %s's note", notes[0].By)
			case tc.by != "" && (len(notes) != 1 || notes[0].By != tc.by):
				t.Errorf("the lead's steer is filed as %v, want one note by %s", notes, tc.by)
			}
		})
	}
}
