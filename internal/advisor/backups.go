package advisor

import (
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/words"
)

// ClassBackupUnproven is the owner's: a node whose own backups nothing shows would
// restore, which the node judges itself, on its own clock
// (internal/backupschedule's TestStatus.Unproven). A backup that is late is
// [ClassNoVerifiedBackup]'s, over the company's logs.
const ClassBackupUnproven Class = "durability.backup_unproven"

// UnprovenBackups is one such node.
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

// backupUnproven is one finding per node [Evidence.Unproven] names. COSTS, where
// no backup at all blocks: the fleet counts none that failed, so a company left
// with no other has that finding too.
func backupUnproven(ev Evidence, _ func(string) SeatKind) []Finding {
	var out []Finding
	for _, b := range ev.Unproven {
		hours := max(int64(ev.Until.Sub(b.Due)/time.Hour), 0)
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
