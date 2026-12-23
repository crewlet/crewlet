package engine

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
)

// postFor publishes to swe's inbox a message an agent seat wrote for carrier in
// conversation, addressed to swe.
func (r *routerRig) postFor(t *testing.T, seat string, carrier *types.WorkingFor, conversation, words string,
	seq uint64) *events.Event {

	t.Helper()
	ev := events.New(types.ExternalNotification{NotificationSource: "chatlet", SourceEventType: "post",
		Sender: seat, Body: words, Addressed: true, Comment: &types.NotificationComment{},
		Writer: &types.NotificationWriter{Kind: iam.ActorAgent, Seat: seat, WorkingFor: carrier}},
		events.TraceContext{})
	ev.Payload = map[string]any{notify.ConversationField: conversation, notify.PartitionField: conversation,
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

// A SEAT WRITING FOR SOMEBODY LEADS ONLY AS THEM (ADR-0109's amendment): about
// none of the run's work, chief, a seat that leads swe, writing for a stranger
// or for ceo, a person who leads nothing, joins no run; ops, a seat that leads
// nothing, writing for boss, a person who leads swe, joins as a lead's message,
// and so does chief writing for boss or for nobody.
//
// Mutation: read the lead from the writing seat, or only from a carrier, and
// this goes red.
func TestASeatWritingForSomebodyLeadsOnlyAsThem(t *testing.T) {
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
			r := newChartRig(t)
			withSeats(r)
			ev := r.postFor(t, tc.seat, tc.carrier, "chat:C9", "the customer is on the EU region", 7)
			r.e.routeSeat(t.Context(), "swe", r.subject, r.group, newSeatRoute())
			var want []string
			if tc.joins {
				want = []string{ev.ID.String()}
			}
			if got := r.filed(t); !slices.Equal(got, want) {
				t.Errorf("the run's record holds wakes %v, want %v", got, want)
			}
		})
	}
}

// THE REQUESTER IS WHOM A WAKE WRITES AS, carrier or none on either side: a seat
// writing for the requester is stated as theirs, and the asking seat writing
// for itself to a run carried for another is not.
//
// Mutation: compare the writing seat, or the carriers, apart from the
// composition, and a case goes red.
func TestTheRequesterIsWhomAWakeWritesAs(t *testing.T) {
	t.Parallel()
	credential := &types.WorkingFor{Kind: types.WorkingForCredential, Login: "token:ci",
		Apps: []iam.Grant{iam.GrantWorklet}}
	for _, tc := range []struct {
		name      string
		writer    string
		carrier   *types.WorkingFor
		run       sandbox.PendingRun
		requester bool
	}{
		{"a seat for the requester", "ops", forSeat("lead"), sandbox.PendingRun{Requester: "lead"}, true},
		{"the requester for itself to a run carried for them", "lead", nil,
			sandbox.PendingRun{Requester: "ops", WorkingFor: forSeat("lead")}, true},
		{"one carrier on both", "ops", forSeat("lead"),
			sandbox.PendingRun{Requester: "chief", WorkingFor: forSeat("lead")}, true},
		{"the asking seat for itself to a run carried for another", "ops", nil,
			sandbox.PendingRun{Requester: "ops", WorkingFor: forSeat("lead")}, false},
		{"a seat for another", "ops", forSeat("ceo"), sandbox.PendingRun{Requester: "lead"}, false},
		{"one credential, its apps", "ops", credential,
			sandbox.PendingRun{Requester: "chief", WorkingFor: credential}, true},
		{"one credential, fewer apps", "ops",
			&types.WorkingFor{Kind: types.WorkingForCredential, Login: "token:ci"},
			sandbox.PendingRun{Requester: "chief", WorkingFor: credential}, false},
		{"a run nobody woke", "lead", nil, sandbox.PendingRun{}, false},
	} {
		tc.run.AgentHandle = "swe"
		o := wakeOrigin{requester: tc.writer, workingFor: tc.carrier}
		got := wakeRelation(tc.run, o, func(wakeOrigin) bool { return false }) == steer.RelationRequester
		if got != tc.requester {
			t.Errorf("%s: stated as the requester's %v, want %v", tc.name, got, tc.requester)
		}
	}
}

// A WRITER WHOSE CARRIER COMPOSES TO NOBODY IS NEITHER A LEAD NOR THE REQUESTER,
// never read as the seat that wrote it: chief, which leads swe and is run-1's
// requester here, writing for an empty seat, a stranger or a kind this build
// does not know. A lead's wake that carries a login is no lead's either.
//
// Mutation: fall back to the writing seat where the carrier composes to
// nobody, or take a wake that carries a login as a lead's, and a case goes
// red.
func TestAWriterWhoseCarrierComposesToNobodyIsNeitherLeadNorRequester(t *testing.T) {
	t.Parallel()
	r := newChartRig(t)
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
		if r.e.writesAsLead(t.Context(), "swe", run, o) {
			t.Errorf("chief writing for %s is taken as a lead", tc.name)
		}
		if isRequester(run, o) {
			t.Errorf("chief writing for %s is taken as the requester", tc.name)
		}
	}
}

// A WRITE FOR THE REQUESTER UNDER ANOTHER PIN IS NEVER A LEAD'S (ADR-0109):
// a run works for chief, which leads swe, under worklet, or unpinned with a
// login its request carried; ops writing for chief under doclet or none is
// neither the requester nor a lead, while the same write under worklet is the requester's, and boss, a
// lead writing as themselves, is still a lead.
//
// Mutation: read the lead from the carrier's seat whatever its pin, compare
// the login as well as the seat, or drop the pin from the requester check, and
// a case goes red.
func TestAWriteForTheRequesterUnderAnotherPinIsNeverALeads(t *testing.T) {
	t.Parallel()
	r := newChartRig(t)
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
		lead := r.e.writesAsLead(t.Context(), "swe", run, tc.o)
		if lead != tc.lead || isRequester(run, tc.o) != tc.requester {
			t.Errorf("%s: lead %v, requester %v; want %v, %v", tc.name, lead, isRequester(run, tc.o),
				tc.lead, tc.requester)
		}
	}
}
