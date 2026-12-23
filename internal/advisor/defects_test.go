package advisor_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/issuereport"
)

// EACH BUG OF CREWLET'S OWN IS ONE FINDING, the owner's to tell the project of: an issue
// drafted from the engine's own record, or a private report for one that somebody outside
// may be able to cause, which no public issue is ever drafted of. Two bugs of one class are
// two findings, and a record that could not be read is said to be unread, never clean.
//
// Mutations: draft an issue of a held one; leave the fingerprint out of the key, so two
// bugs are one; leave it out of the fix, so the page cannot tell which record it is about.
func TestABugOfCrewletsOwnIsTheOwnersToTell(t *testing.T) {
	t.Parallel()
	const panicked, crashed = "The engine panicked", "The engine crashed"
	ev := advisor.Evidence{Until: monday, Defects: []issuereport.Defect{
		{Fingerprint: "aa", Title: panicked, FirstAt: monday.Add(-time.Minute)},
		{Fingerprint: "bb", Title: panicked, FirstAt: monday.Add(-5 * time.Hour)},
		{Fingerprint: "cc", Title: crashed, FirstAt: monday.Add(-73 * time.Hour), Held: true},
	}}
	want := map[string]string{
		"aa": "Crewlet first met this bug of its own in the last hour: The engine panicked.",
		"bb": "Crewlet first met this bug of its own 5 hours ago: The engine panicked.",
		"cc": "Crewlet first met this bug of its own 3 days ago: The engine crashed.",
	}
	found := stalls(t, stallShape, ev, advisor.ClassEngineDefect)
	keys := map[string]bool{}
	for _, f := range found {
		keys[advisor.Key(f)] = true
		if f.Headline != want[f.Fix.Target] {
			t.Errorf("%q leads with %q, want %q", f.Fix.Target, f.Headline, want[f.Fix.Target])
		}
		if f.Severity != advisor.SeverityCosts || f.Actor != advisor.ActorOwner ||
			f.Subject.Kind != advisor.SubjectCompany {
			t.Errorf("%s = %+v, want the owner's, costing the company", f.Fix.Target, f)
		}
		switch held := f.Item == crashed; {
		case held && (f.Fix.Kind != advisor.FixExternalStep || !strings.HasSuffix(f.Fix.URL, "/security/advisories/new")):
			t.Errorf("a held crash is fixed by %+v, want a private report", f.Fix)
		case !held && (f.Fix.Kind != advisor.FixDraftIssue || f.Fix.URL != ""):
			t.Errorf("%s is fixed by %+v, want a drafted issue", f.Fix.Target, f.Fix)
		}
	}
	if len(found) != len(want) || len(keys) != len(want) {
		t.Errorf("%d findings under %d keys, want one of its own for each of %d", len(found), len(keys), len(want))
	}
	ev.DefectsUnread = true
	answer := advisor.ReadWithEvidence(advisor.Inputs{Company: company(t, stallShape), Revision: "r1",
		Integrations: []integration.State{}}, ev)
	if hasClass(answer, advisor.ClassEngineDefect) || !slices.Contains(answer.Unread, advisor.UnreadDefects) {
		t.Errorf("an unread record raised %+v and names %v unread", answer.Findings, answer.Unread)
	}
}
