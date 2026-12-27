package advisor_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/integration"
)

// A NODE WHOSE BACKUPS NOTHING SHOWS WOULD RESTORE IS THE OWNER'S, one finding a
// node on that node's own word: what its tests found leads, else how long one has
// been due, and the step fits what is wrong. Where the nodes' word could not be read
// nothing is raised, and the answer says what it lacks.
//
// Mutations: send a full disk to be checked for damage, or a damaged one to be
// cleared; drop the source's unread flag, and an unread fleet reads as proven.
func TestANodeWhoseBackupsNothingProvesIsNamed(t *testing.T) {
	t.Parallel()
	ev := advisor.Evidence{Until: monday, Own: advisor.OwnBackups{Unproven: []advisor.UnprovenBackups{
		{Node: "data-1", Failed: 2, Due: monday.Add(-7 * time.Hour)},
		{Node: "data-2", NoRoom: true, Due: monday.Add(-30*time.Hour - time.Minute)},
		{Node: "data-3", Failed: 1, NoRoom: true, Due: monday.Add(-25 * time.Hour)},
		{Node: "data-4", Due: monday.Add(-26 * time.Hour)},
		{Node: "data-5", Failed: 3, Due: monday.Add(time.Minute)},
	}}}
	want := map[string]struct{ headline, item, step string }{
		"data-1": {"data-1's last 2 backups failed their test restore.", "2 in a row failed, due for 7 hours",
			"check the disk"},
		"data-2": {"No backup of data-2 has passed a test restore in the 30 hours since one was due.",
			"due for 30 hours", "Make room"},
		"data-3": {"No backup of data-3 has passed a test restore in the 25 hours since one was due.",
			"1 in a row failed, due for 25 hours", "check the disk"},
		"data-4": {"No backup of data-4 has passed a test restore in the 26 hours since one was due.",
			"due for 26 hours", "could not be run"},
		// ANOTHER NODE'S CLOCK, a minute ahead of the reader's.
		"data-5": {"data-5's last 3 backups failed their test restore.", "3 in a row failed, due for 0 hours",
			"check the disk"},
	}
	found := stalls(t, stallShape, ev, advisor.ClassBackupUnproven)
	if len(found) != len(want) {
		t.Fatalf("raised %+v, want one for each of %d nodes", found, len(want))
	}
	for _, f := range found {
		w := want[f.Subject.Name]
		if f.Subject.Kind != advisor.SubjectNode || f.Headline != w.headline || f.Item != w.item ||
			!strings.Contains(f.Fix.Sentence, w.step) {
			t.Errorf("%s reads %q (%s), to %q; want %+v", f.Subject.Name, f.Headline, f.Item, f.Fix.Sentence, w)
		}
		if f.Severity != advisor.SeverityCosts || f.Actor != advisor.ActorOwner || f.Area != advisor.AreaDurability ||
			f.Fix.Kind != advisor.FixOpenPage || f.Fix.Page != advisor.PageBackups {
			t.Errorf("%s = %+v, want the owner's, costing, taken on the backups page", f.Subject.Name, f)
		}
	}
	ev.OwnUnread = true
	answer := advisor.ReadWithEvidence(advisor.Inputs{Company: company(t, stallShape), Revision: "r1",
		Integrations: []integration.State{}}, ev)
	if hasClass(answer, advisor.ClassBackupUnproven) || !slices.Contains(answer.Unread, advisor.UnreadOwnBackups) {
		t.Errorf("an unread fleet raised %+v and names %v unread", answer.Findings, answer.Unread)
	}
}

// A NODE WHOSE BUCKET TAKES NOTHING IS THE OWNER'S, on that node's own word, with how
// long one has waited; the page has what the bucket answered.
//
// Mutation: leave the class out of the detectors.
func TestANodeWhoseBackupsReachNoBucketIsNamed(t *testing.T) {
	t.Parallel()
	found := stalls(t, stallShape, advisor.Evidence{Until: monday, Own: advisor.OwnBackups{
		Uncopied: []advisor.UncopiedBackups{{Node: "data-1", Since: monday.Add(-25*time.Hour - time.Minute)}}}},
		advisor.ClassBackupUncopied)
	if len(found) != 1 {
		t.Fatalf("raised %+v, want one", found)
	}
	f := found[0]
	if f.Subject.Kind != advisor.SubjectNode || f.Subject.Name != "data-1" || f.Item != "waiting for 25 hours" ||
		f.Headline != "data-1 has had a backup waiting 25 hours to be copied to its bucket." {
		t.Errorf("it reads %q (%s) of %+v", f.Headline, f.Item, f.Subject)
	}
	if f.Severity != advisor.SeverityCosts || f.Actor != advisor.ActorOwner || f.Area != advisor.AreaDurability ||
		f.Fix.Kind != advisor.FixOpenPage || f.Fix.Page != advisor.PageBackups {
		t.Errorf("it is %+v, want the owner's, costing, taken on the backups page", f)
	}
}

// A COMPANY WHOSE BACKUPS ARE ALL BESIDE ITS DATA IS TOLD ONCE, as worth knowing: what
// else copies its disks is nothing the engine sees. The settings that name a bucket are
// opened where one node has them, and the nodes where each has to.
//
// Mutations: raise it with none beside, or as what costs; open one node's settings for
// several.
func TestACompanyWithNoBackupElsewhereIsTold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		beside                 []string
		headline, opens, whose string
	}{
		{nil, "", "", ""},
		{[]string{"data-1"}, "The only backups Crewlet knows of are on the company's own server.", "data-1", "of data-1."},
		{[]string{"data-1", "data-2", "data-3"}, "The only backups Crewlet knows of are on the company's own 3 servers.", "",
			"of every node that holds data."},
	} {
		found := stalls(t, stallShape, advisor.Evidence{Until: monday, Own: advisor.OwnBackups{Beside: tc.beside}},
			advisor.ClassBackupNotOffsite)
		if tc.headline == "" {
			if len(found) != 0 {
				t.Errorf("raised %+v with none beside", found)
			}
			continue
		}
		if len(found) != 1 || found[0].Headline != tc.headline || found[0].Severity != advisor.SeverityNote ||
			found[0].Subject.Kind != advisor.SubjectCompany {
			t.Fatalf("%v raise %+v, want one note of the company reading %q", tc.beside, found, tc.headline)
		}
		if fix := found[0].Fix; fix.Kind != advisor.FixOpenPage || fix.Page != advisor.PageNodeSettings ||
			fix.Target != tc.opens || fix.Setting != "backup.offsite" || !strings.HasSuffix(fix.Sentence, tc.whose) {
			t.Errorf("%v are fixed by %+v, want backup.offsite opened in the settings %s", tc.beside, fix, tc.whose)
		}
	}
}
