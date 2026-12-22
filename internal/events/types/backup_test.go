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

// A TEST'S LINE TELLS A BACKUP THAT IS NO GOOD FROM A TEST NOBODY COULD RUN, which
// says nothing of the backup: one is a copy to replace, the other a disk to make
// room on.
//
// Mutation: one sentence for both, and a full disk reads as a bad backup.
func TestATestRestoresLineSaysWhoseFaultItIs(t *testing.T) {
	t.Parallel()
	const dir = "/var/backups/node-0/one"
	for name, tc := range map[string]struct {
		event   BackupTested
		line    string
		outcome AuditOutcome
	}{
		"passed": {NewBackupTested(dir, "", ""), "Test restore of " + dir + " passed", AuditApplied},
		"no good": {NewBackupTested(dir, BackupUnrestorable, "node.db is not the recorded file"),
			"Test restore of " + dir + " failed: node.db is not the recorded file", AuditFailed},
		"could not be run": {NewBackupTested(dir, BackupTestNotRun, "the disk is full"),
			"Test restore of " + dir + " could not run: the disk is full", AuditFailed},
	} {
		if got := events.New(tc.event, events.TraceContext{}).Summary(); got != tc.line {
			t.Errorf("%s: reads %q, want %q", name, got, tc.line)
		}
		if tc.event.Outcome != tc.outcome || tc.event.Failed != (tc.outcome == AuditFailed) ||
			tc.event.ErrorKind.Valid() != tc.event.Failed {
			t.Errorf("%s: recorded as %+v", name, tc.event)
		}
	}
	if long := events.New(NewBackupTested(dir, BackupUnrestorable, strings.Repeat("and more ", 500)),
		events.TraceContext{}).Summary(); len(long) > maxBackupReasonBytes+80 {
		t.Errorf("a long error makes a line of %d bytes", len(long))
	}
}
