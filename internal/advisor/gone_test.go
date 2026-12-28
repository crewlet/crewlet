package advisor_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A SERVER REMOVED ONLY HALFWAY IS NAMED, as the owner's, with the half that is left: every
// log has let go of it and the message broker still counts it. One that a log counts has its
// alarm instead, one that nothing counts is removed, and one that has only just gone may be
// coming back. A fleet that could not be read is said to be unread, never whole.
//
// Mutations: name one that a log counts, that isn't a member, or that went a moment ago; ask
// for the half that is done.
func TestAServerRemovedOnlyHalfwayIsNamed(t *testing.T) {
	t.Parallel()
	ev := advisor.Evidence{Until: monday, Gone: []advisor.GoneNode{
		{Node: "data-1", Silent: statelog.NodeGoneGrace - time.Second, Member: true},
		{Node: "data-2", Silent: statelog.NodeGoneGrace, Member: true},
		{Node: "data-3", Silent: 26 * time.Hour, Logs: 1, Member: true},
		{Node: "data-4", Silent: 73 * time.Hour},
	}}
	found := stalls(t, stallShape, ev, advisor.ClassRemovalUnfinished)
	if len(found) != 1 || found[0].Subject != (advisor.Subject{Kind: advisor.SubjectNode, Name: "data-2"}) {
		t.Fatalf("raised %+v, want data-2's removal alone", found)
	}
	f := found[0]
	if want := "data-2 was evicted from the logs, and the message broker still counts it as a member."; f.Headline != want {
		t.Errorf("it is led by %q, want %q", f.Headline, want)
	}
	if f.Severity != advisor.SeverityCosts || f.Actor != advisor.ActorOwner || f.Area != advisor.AreaDurability ||
		f.Fix.Kind != advisor.FixAskCrewlet || !strings.Contains(f.Fix.Prompt, "take it out of the broker's members") ||
		strings.Contains(f.Fix.Prompt, "evict it") {
		t.Errorf("%+v, want the owner's, costing, its other half prepared by Ask Crewlet", f)
	}
	ev.GoneUnread = true
	answer := advisor.ReadWithEvidence(advisor.Inputs{Company: company(t, stallShape), Revision: "r1",
		Integrations: []integration.State{}}, ev)
	if hasClass(answer, advisor.ClassRemovalUnfinished) || !slices.Contains(answer.Unread, advisor.UnreadGoneNodes) {
		t.Errorf("an unread fleet raised %+v and names %v unread", answer.Findings, answer.Unread)
	}
}

// A SERVER THAT IS GONE IS STARTED AGAIN OR REMOVED, and nothing the engine sees tells which: so
// what its alarm's finding offers is to ask, with what is still kept for it and each step its
// removal takes, in the order that is safe. What isn't known of it is left out.
//
// Mutations: offer what every other alarm does; leave the broker's membership out of a
// removal, or in one of a server that is no member; say of a server nobody counts that its
// changes are kept.
func TestAServerThatIsGoneIsBroughtBackOrRemoved(t *testing.T) {
	t.Parallel()
	const evict, remove, kept = "evict it from the logs", "take it out of the broker's members first, then", "every change for it"
	for name, tc := range map[string]struct {
		gone        []advisor.GoneNode
		logs        int64
		asks, never []string
	}{
		"a member of the broker": {[]advisor.GoneNode{{Node: "data-1", Logs: 3}, {Node: "data-2", Logs: 14, Member: true}}, 14,
			[]string{"14 of the company's logs keep " + kept, "counts it as a member", remove + " " + evict}, nil},
		"counted by one log": {[]advisor.GoneNode{{Node: "data-2", Logs: 1}}, 1,
			[]string{"1 of the company's logs keeps " + kept, "its removal: " + evict}, []string{remove, "broker"}},
		"counted by nobody": {[]advisor.GoneNode{{Node: "data-1", Logs: 3, Member: true}}, 0,
			[]string{"prepare its removal. "}, []string{evict, remove, kept, "broker"}},
	} {
		answer := advisor.ReadWithEvidence(advisor.Inputs{Company: company(t, stallShape), Revision: "r1",
			Integrations: []integration.State{}}, advisor.Evidence{Until: monday, Gone: tc.gone,
			Alarms: advisor.FleetAlarms{Settled: []advisor.FleetAlarm{
				staysFor(string(statelog.KindNodeGone), advisor.SubjectNode, "data-2")}}})
		i := slices.IndexFunc(answer.Findings, func(f advisor.Finding) bool { return f.Class == advisor.ClassEngineAlarm })
		if i < 0 {
			t.Fatalf("%s: a server that is gone isn't found", name)
		}
		f := answer.Findings[i]
		if f.Area != advisor.AreaDurability || f.Fix.Kind != advisor.FixAskCrewlet || !strings.HasPrefix(f.Fix.Sentence, "Start it again.") {
			t.Errorf("%s: %+v, want what keeps the records safe, and first of all to start it again", name, f)
		}
		for _, words := range append(tc.asks, "data-2", "start it again", "Show me each step") {
			if !strings.Contains(f.Fix.Prompt, words) {
				t.Errorf("%s: asks %q, want it to say %q", name, f.Fix.Prompt, words)
			}
		}
		for _, words := range tc.never {
			if strings.Contains(f.Fix.Prompt, words) {
				t.Errorf("%s: asks %q, which has nothing to say of %q", name, f.Fix.Prompt, words)
			}
		}
		var want []advisor.Fact
		if tc.logs > 0 {
			want = []advisor.Fact{{Key: "waiting_logs", Value: tc.logs}}
		}
		if len(f.Evidence) != len(want) || len(want) == 1 && (f.Evidence[0].Key != want[0].Key || f.Evidence[0].Value != want[0].Value) {
			t.Errorf("%s: shows %+v, want %+v", name, f.Evidence, want)
		}
	}
}
