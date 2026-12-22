package types

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events"
)

// A FAILED ONE SAYS WHY in the line a history lists, which never reads the
// payload, and no sentence of a driver's makes that line a page.
//
// Mutation: drop the cut, and the line is as long as the error.
func TestAScheduledBackupsLineSaysWhereItWentOrWhyThereIsNone(t *testing.T) {
	t.Parallel()
	line := func(e ScheduledBackupEnded) string { return events.New(e, events.TraceContext{}).Summary() }

	if got, want := line(NewScheduledBackupEnded("/var/backups/node-0/one", 14, "")),
		"Scheduled backup to /var/backups/node-0/one (14 streams)"; got != want {
		t.Errorf("a finished one reads %q, want %q", got, want)
	}
	const why = "backup: the disk holding /var/backups has 2.0 GiB free and this backup needs 9.0 GiB"
	if got, want := line(NewScheduledBackupEnded("/var/backups/node-0/one", 0, why)),
		"Scheduled backup failed: "+why; got != want {
		t.Errorf("a failed one reads %q, want %q", got, want)
	}
	long := line(NewScheduledBackupEnded("/var/backups/node-0/one", 0, why+strings.Repeat(" and more", 500)))
	if len(long) > maxBackupReasonBytes+40 || !strings.Contains(long, why) {
		t.Errorf("a long error makes a line of %d bytes: %q", len(long), long)
	}
}

// THE FLAG IS THE OUTCOME'S, which the store reads a row's `failed` tag from: one
// that finished is never counted among the failures, nor one that did not as a
// backup.
func TestAScheduledBackupsFlagFollowsItsOutcome(t *testing.T) {
	t.Parallel()
	if e := NewScheduledBackupEnded("/b", 14, ""); e.Outcome != AuditApplied || e.Failed || e.Streams != 14 {
		t.Errorf("a finished backup is recorded as %+v", e)
	}
	if e := NewScheduledBackupEnded("/b", 14, "no room"); e.Outcome != AuditFailed || !e.Failed ||
		e.Streams != 0 || e.Error != "no room" {
		t.Errorf("one that failed is recorded as %+v", e)
	}
}
