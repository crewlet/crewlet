package advisor

import (
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/words"
)

// The classes of a node's own backups, each on the node's word
// (internal/backupschedule): one whose backups nothing shows would restore, one whose
// backups have waited too long to be copied to their bucket, and a company none of
// whose nodes copies any. A backup that is late is [ClassNoVerifiedBackup]'s, over the
// company's logs.
const (
	ClassBackupUnproven   Class = "durability.backup_unproven"
	ClassBackupUncopied   Class = "durability.backup_uncopied"
	ClassBackupNotOffsite Class = "durability.backup_not_offsite"
)

// OwnBackups is what the live nodes say of the backups each takes of itself.
type OwnBackups struct {
	Unproven []UnprovenBackups
	Uncopied []UncopiedBackups

	// Beside is each node that keeps backups where none of them copies any to a bucket,
	// none where one does or may (one that has said nothing yet), and where the company
	// goes by its operator's word that backups have left their nodes.
	Beside []string

	// Silent is each live node that may keep backups and has not said yet how they stand.
	Silent []string
}

// UnprovenBackups is a node whose own backups nothing shows would restore, as it
// judges itself, on its own clock (TestStatus.Unproven).
type UnprovenBackups struct {
	Node string

	// Failed is how many of its backups in a row failed their test restore, and Due
	// when one was first due that has not passed, on the node's clock and so shown
	// only.
	Failed int
	Due    time.Time

	// NoRoom reports a disk without the room to run the one that is due.
	NoRoom bool
}

// UncopiedBackups is a node whose bucket has not taken a backup it should have, as it
// judges itself (CopyStatus.Overdue), Since on its clock.
type UncopiedBackups struct {
	Node  string
	Since time.Time
}

// hoursBefore is how many whole hours before until at was, none where another node's
// clock put it after.
func hoursBefore(until, at time.Time) int64 { return max(int64(until.Sub(at)/time.Hour), 0) }

// backupUnproven is one finding per node [OwnBackups.Unproven] names. COSTS, where
// no backup at all blocks: the fleet counts none that failed, so a company left
// with no other has that finding too.
func backupUnproven(ev Evidence, _ func(string) SeatKind) []Finding {
	var out []Finding
	for _, b := range ev.Own.Unproven {
		hours := hoursBefore(ev.Until, b.Due)
		item := "due for " + words.Count(int(hours), "hour", "hours")
		sentence := "See why its test restore could not be run."
		switch {
		case b.Failed > 0:
			item = fmt.Sprintf("%d in a row failed, %s", b.Failed, item)
			sentence = "See what its test restores found, then check the disk its backups are on."
		case b.NoRoom:
			sentence = "Make room on the disk its backups are on, or move them to a larger one."
		}
		out = append(out, stallFinding(ClassBackupUnproven, AreaDurability, Subject{Kind: SubjectNode, Name: b.Node},
			item, []Fact{{Key: "failed_tests", Value: int64(b.Failed)}, {Key: "due_hours", Value: hours}}, nil,
			Fix{Kind: FixOpenPage, Page: PageBackups, Options: []Option{}, Sentence: sentence,
				Unchanged: "The node keeps taking its backups, and tests the newest again by itself."}))
	}
	return out
}

// backupUncopied is one finding per node [OwnBackups.Uncopied] names. What the bucket
// answered is on the page, in the provider's words, and never here.
func backupUncopied(ev Evidence, _ func(string) SeatKind) []Finding {
	var out []Finding
	for _, b := range ev.Own.Uncopied {
		hours := hoursBefore(ev.Until, b.Since)
		out = append(out, stallFinding(ClassBackupUncopied, AreaDurability, Subject{Kind: SubjectNode, Name: b.Node},
			"waiting for "+words.Count(int(hours), "hour", "hours"), []Fact{{Key: "uncopied_hours", Value: hours}}, nil,
			Fix{Kind: FixOpenPage, Page: PageBackups, Options: []Option{},
				Sentence:  "See what the bucket answers, then check it and backup.offsite in the node's settings.",
				Unchanged: "The node keeps taking its backups, and tries the copy again at least once an hour."}))
	}
	return out
}

// backupNotOffsite is one finding of the company, where every backup it is known to have
// is on the servers it would be needed for. A NOTE, never more: a disk its provider
// copies, or somebody's own job, is nothing the engine can see.
func backupNotOffsite(ev Evidence, _ func(string) SeatKind) []Finding {
	beside := ev.Own.Beside
	if len(beside) == 0 {
		return nil
	}
	// EVERY NODE THAT HOLDS DATA HAS TO HAVE IT, so only a company's one node is opened itself.
	target, whose := "", "every node that holds data"
	if len(beside) == 1 {
		target, whose = beside[0], beside[0]
	}
	f := stallFinding(ClassBackupNotOffsite, AreaDurability, Subject{Kind: SubjectCompany}, "",
		[]Fact{{Key: "backup_nodes", Value: int64(len(beside))}}, nil,
		Fix{Kind: FixOpenPage, Page: PageNodeSettings, Target: target, Options: []Option{}, Setting: "backup.offsite",
			Sentence:  "Name a bucket as backup.offsite in the settings of " + whose + ".",
			Unchanged: "Every node keeps backing itself up beside its own data."})
	f.Severity = SeverityNote
	return []Finding{f}
}
