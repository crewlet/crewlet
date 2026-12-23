package advisor_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/integration"
)

// EACH ERROR THAT KEEPS COMING BACK IS ONE FINDING, the owner's to have looked into, with
// how often it came and on how many servers. Two errors are two findings, so dismissing
// one that is known to come back hides no other, and one that comes more often from hour
// to hour is still the same finding. Errors that could not be read are said to be unread,
// never none.
//
// Mutations: leave the name out of the key, so two errors are one; put the count in it, so
// every hour's is another.
func TestAnErrorThatKeepsComingBackIsOneFinding(t *testing.T) {
	t.Parallel()
	ev := advisor.Evidence{Until: monday, Errors: []advisor.EngineError{
		{Name: "code_repos_not_applied", Lines: 12, Nodes: 2}, {Name: "nats_server", Lines: 1, Nodes: 1}}}
	want := map[string]string{
		"code_repos_not_applied": "Crewlet logged code_repos_not_applied 12 times in the last hour, on 2 servers.",
		"nats_server":            "Crewlet logged nats_server 1 time in the last hour, on 1 server.",
	}
	found := stalls(t, stallShape, ev, advisor.ClassEngineError)
	keys := map[string]string{}
	for _, f := range found {
		keys[advisor.Key(f)] = f.Item
		if f.Headline != want[f.Item] {
			t.Errorf("%q leads with %q, want %q", f.Item, f.Headline, want[f.Item])
		}
		if f.Severity != advisor.SeverityCosts || f.Actor != advisor.ActorOwner ||
			f.Subject.Kind != advisor.SubjectCompany || f.Fix.Kind != advisor.FixAskCrewlet {
			t.Errorf("%s = %+v, want the owner's, costing the company, prepared by Ask Crewlet", f.Item, f)
		}
		if !strings.Contains(f.Fix.Prompt, "`"+f.Item+"`") {
			t.Errorf("%s asks %q, which names no error", f.Item, f.Fix.Prompt)
		}
	}
	if len(found) != len(want) || len(keys) != len(want) {
		t.Fatalf("%d findings under %d keys, want one of its own for each of %d", len(found), len(keys), len(want))
	}
	ev.Errors[0].Lines, ev.Errors[0].Nodes = 40, 3
	for _, f := range stalls(t, stallShape, ev, advisor.ClassEngineError) {
		if keys[advisor.Key(f)] != f.Item {
			t.Errorf("%s logged more often is another finding, %s", f.Item, advisor.Key(f))
		}
	}
	ev.ErrorsUnread = true
	answer := advisor.ReadWithEvidence(advisor.Inputs{Company: company(t, stallShape), Revision: "r1",
		Integrations: []integration.State{}}, ev)
	if hasClass(answer, advisor.ClassEngineError) || !slices.Contains(answer.Unread, advisor.UnreadErrors) {
		t.Errorf("unread errors raised %+v and name %v unread", answer.Findings, answer.Unread)
	}
}
