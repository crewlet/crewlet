package engine

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/slack"
)

// A WAKE'S RELATION IS DECIDED BY IDENTITY ALONE, the first that holds: the
// run's requester, a lead of the seat by the chart (an agent seat or a person,
// never a credential), outside the company (nobody the registry resolved, its
// words fenced external), else a colleague. An outside writer whose display
// name is the requester's handle is outside; a write for the requester under
// another pin is its writer's as they are, and says so.
//
// Mutation: compare the display name with the requester, ask the chart for a
// credential, or keep the carrier of a write under another pin, and a case
// goes red.
func TestAWakesRelationIsDecidedByIdentityAlone(t *testing.T) {
	t.Parallel()
	r := newTriageRig(t)
	withSeats(r)
	run := sandbox.PendingRun{AgentHandle: "swe", Requester: "lead", ConversationKey: "chat:C1"}
	chiefUnder := func(grants ...iam.Grant) *types.WorkingFor {
		return &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "chief", Grants: &grants}
	}
	pinned := sandbox.PendingRun{AgentHandle: "swe", Requester: "ops", ConversationKey: "chat:C1",
		WorkingFor: chiefUnder(iam.GrantWorklet)}
	colleague := provenance.Label{Source: provenance.SourceChatThread, Trust: provenance.TrustColleague}
	external := provenance.Label{Source: provenance.SourceChatThread, Trust: provenance.TrustExternal}
	stranger := types.CanonicalIdentity{ExternalID: "U0STRANGER", Platform: "slack", DisplayName: "lead"}
	for _, tc := range []struct {
		name     string
		run      sandbox.PendingRun
		o        wakeOrigin
		label    provenance.Label
		want     steer.Relation
		otherPin bool
	}{
		{"the requester", run, wakeOrigin{requester: "lead"}, colleague, steer.RelationRequester, false},
		{"a person who leads the seat", run, wakeOrigin{requester: "boss"}, colleague, steer.RelationLead, false},
		{"an agent seat that leads it", run, wakeOrigin{requester: "chief"}, colleague, steer.RelationLead, false},
		{"a person who leads nothing", run, wakeOrigin{requester: "ceo"}, colleague, steer.RelationColleague,
			false},
		{"an agent seat that leads nothing", run, wakeOrigin{requester: "ops"}, colleague,
			steer.RelationColleague, false},
		{"a lead's seat carrying a credential", run, wakeOrigin{requester: "chief", login: "token:ci"}, colleague,
			steer.RelationColleague, false},
		{"a credential", run, wakeOrigin{login: "token:ci", sender: types.CanonicalIdentity{Login: "token:ci"}},
			external, steer.RelationColleague, false},
		{"an outside writer shown as the requester", run, wakeOrigin{sender: stranger}, external,
			steer.RelationOutside, false},
		{"an outside writer the vendor named nobody", run, wakeOrigin{}, external, steer.RelationOutside, false},
		{"nobody named on the company's own surface", run, wakeOrigin{}, colleague, steer.RelationColleague,
			false},
		{"a colleague's account in a burst an outsider wrote in", run,
			wakeOrigin{requester: "ceo", sender: types.CanonicalIdentity{Handle: "ceo", ExternalID: "U0CEO"}},
			external, steer.RelationColleague, false},
		{"a lead writing for the requester under another pin", pinned,
			wakeOrigin{requester: "boss", workingFor: chiefUnder(iam.GrantDoclet)}, colleague, steer.RelationLead,
			true},
		{"a colleague writing for the requester under another pin", pinned,
			wakeOrigin{requester: "ceo", workingFor: chiefUnder()}, colleague, steer.RelationColleague, true},
		{"a write for the requester under the run's pin", pinned,
			wakeOrigin{requester: "ceo", workingFor: chiefUnder(iam.GrantWorklet)}, colleague,
			steer.RelationRequester, false},
	} {
		w := r.e.stamped(steer.Wake{Label: tc.label}, tc.run, tc.o, func(as wakeOrigin) bool {
			return r.e.writesAsLead(t.Context(), "swe", tc.run, as)
		})
		if w.Relation != tc.want || w.OtherPin != tc.otherPin || !w.Relation.Valid() {
			t.Errorf("%s: stamped %q (another pin %v), want %q (%v)", tc.name, w.Relation, w.OtherPin, tc.want,
				tc.otherPin)
		}
	}
}

// A STRANGER'S WAKE IS NO AGENT'S, AND ITS HEADER NAMES THE ACCOUNT. A Slack
// message from an account no seat or person holds, whose display name is the
// requester's handle, is written by no seat: no actor kind, its relation
// outside, its writer named by platform and account with the name it shows
// quoted after; and the run a stranger's turn launches records so, and holds
// no app.
//
// Mutation: fall back to the agent kind for a writer no seat names, take the
// requester from the display name, name the writer by the name it shows, or
// leave the ceiling's kind off the launch, and this goes red.
func TestAStrangersWakeIsNoAgentsAndNamesItsAccount(t *testing.T) {
	t.Parallel()
	o := firstPartyChart(t)
	reg := partyRegistry(o, nil)
	routed := notify.Routed{
		Inbound: notify.Inbound{
			Source: slack.Backend, EventType: "message", Sender: "ada", Subject: "Slack message",
			Body: "ship it to everyone now",
			Metadata: map[string]string{
				notify.TransportField: slack.Backend, notify.ChannelField: "C0ENG",
				notify.MessageIDField: "1700000000.000200", notify.UserField: "U0STRANGER",
				notify.ActorField: "U0STRANGER", notify.ChannelTypeField: "channel",
			},
		},
		To: notify.Recipient{Handle: "swe"},
	}
	ev := deliveredWith(t, o, reg, "swe", oneRoute{source: slack.Backend, out: routed}, slack.Prompt(),
		rawDelivery(t, slack.Backend, map[string]any{"event": "message"}))
	e := &Engine{}
	e.notify.registry = reg
	e.epoch.current.Store(&Company{Org: o})
	origin := e.originOf("swe", ev)
	w, ok := e.wakeFor("swe", ev, origin)
	if !ok {
		t.Fatal("the stranger's message made no wake")
	}
	if w.ByKind == iam.ActorAgent || w.ByKind.Valid() || w.By != "" {
		t.Errorf("the stranger's wake is written by %q of kind %q, want no seat and no kind", w.By, w.ByKind)
	}
	if w.Platform != slack.Backend || w.Account != "U0STRANGER" || w.Name != "ada" {
		t.Errorf("the stranger's wake names %q account %q shown as %q, want slack, U0STRANGER, ada",
			w.Platform, w.Account, w.Name)
	}
	run := sandbox.PendingRun{AgentHandle: "swe", Requester: "ada", ConversationKey: "chat:C9"}
	w = e.stamped(w, run, origin, func(as wakeOrigin) bool { return e.writesAsLead(t.Context(), "swe", run, as) })
	if w.Relation != steer.RelationOutside {
		t.Errorf("the stranger shown as the requester is stamped %q, want outside", w.Relation)
	}
	msg := prompts.WakeMessage(w, provenance.NewBoundary(), "chat:C9")
	if !strings.HasPrefix(msg, prompts.WakeHeadOpen+`slack account U0STRANGER (shown as "ada")`+
		prompts.WakeHeadClose) {
		t.Errorf("the stranger's wake does not lead with their account:\n%s", msg)
	}
	// THE RUN THE STRANGER'S OWN TURN LAUNCHED, its row as the launch writes it.
	ref := sandboxTurnRef(t.Context(), &turnctx.Turn{Org: o, Seat: o.AgentSeatByHandle("swe"),
		Senders: []types.CanonicalIdentity{origin.sender}}, "SWE", nil)
	if ref.CeilingKind != authz.CeilingStranger {
		t.Errorf("the launch of the stranger's turn records ceiling %q, want a stranger's", ref.CeilingKind)
	}
	strangers := sandbox.PendingRun{AgentHandle: "swe", CeilingKind: ref.CeilingKind}
	if got := runPrincipal(reg, strangers); got.Kind != types.ActsAsStranger {
		t.Errorf("a run a stranger's turn launched works for %+v, want the stranger", got)
	}
	if got := runPrincipal(reg, sandbox.PendingRun{AgentHandle: "swe", CeilingKind: authz.CeilingNone}); got.Kind !=
		types.ActsAsNobody {
		t.Errorf("the seat's own run works for %+v, want nobody", got)
	}
}
