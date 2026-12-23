package advisor_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/integration"
)

// A SERVER THE FLEET STILL COUNTS IS NAMED ONCE IT HAS BEEN GONE FOR AN HOUR, as the
// owner's, with what counts it and only the removal still to make. One back within the
// hour, as after an update, is nobody's to hear of. A fleet that could not be read is said
// to be unread, never whole.
//
// Mutations: raise it at once; put an eviction that is done to the owner again; leave the
// broker's membership out of a removal, or in one of a node that is no member.
func TestAServerGoneForAnHourIsNamed(t *testing.T) {
	t.Parallel()
	ev := advisor.Evidence{Until: monday, Gone: []advisor.GoneNode{
		{Node: "data-1", Silent: time.Hour - time.Second, Logs: 14, Member: true},
		{Node: "data-2", Silent: time.Hour, Logs: 14, Member: true},
		{Node: "data-3", Silent: 26*time.Hour + time.Minute, Logs: 1},
		{Node: "data-4", Silent: 73 * time.Hour, Member: true},
	}}
	const evict, remove = "evict it from the logs", "take it out of the broker's members"
	want := map[string]struct {
		headline, item  string
		asks, asksNever []string
	}{
		"data-2": {"data-2 has been gone for 1 hour, and 14 logs still keep every change for it.", "gone for 1 hour",
			[]string{remove + " first, then " + evict, "start it again"}, nil},
		"data-3": {"data-3 has been gone for 26 hours, and 1 log still keeps every change for it.", "gone for 26 hours",
			[]string{"1 of the company's logs keeps", evict, "start it again"}, []string{remove, "broker"}},
		"data-4": {"data-4 has been gone for 3 days, and the message broker still counts it as a member.",
			"gone for 3 days, evicted from the logs", []string{remove}, []string{evict, "start it again"}},
	}
	found := stalls(t, stallShape, ev, advisor.ClassNodeGone)
	if len(found) != len(want) {
		t.Fatalf("raised %+v, want one for each of the %d gone an hour", found, len(want))
	}
	for _, f := range found {
		w := want[f.Subject.Name]
		if f.Subject.Kind != advisor.SubjectNode || f.Headline != w.headline || f.Item != w.item {
			t.Errorf("%s reads %q (%s) of %+v, want %q (%s)", f.Subject.Name, f.Headline, f.Item, f.Subject,
				w.headline, w.item)
		}
		if f.Severity != advisor.SeverityCosts || f.Actor != advisor.ActorOwner ||
			f.Area != advisor.AreaDurability || f.Fix.Kind != advisor.FixAskCrewlet {
			t.Errorf("%s = %+v, want the owner's, costing, prepared by Ask Crewlet", f.Subject.Name, f)
		}
		for _, words := range w.asks {
			if !strings.Contains(f.Fix.Prompt, words) {
				t.Errorf("%s asks %q, want it to say %q", f.Subject.Name, f.Fix.Prompt, words)
			}
		}
		for _, words := range w.asksNever {
			if strings.Contains(f.Fix.Prompt, words) {
				t.Errorf("%s asks %q, which has nothing to say of %q", f.Subject.Name, f.Fix.Prompt, words)
			}
		}
	}
	ev.GoneUnread = true
	answer := advisor.ReadWithEvidence(advisor.Inputs{Company: company(t, stallShape), Revision: "r1",
		Integrations: []integration.State{}}, ev)
	if hasClass(answer, advisor.ClassNodeGone) || !slices.Contains(answer.Unread, advisor.UnreadGoneNodes) {
		t.Errorf("an unread fleet raised %+v and names %v unread", answer.Findings, answer.Unread)
	}
}
