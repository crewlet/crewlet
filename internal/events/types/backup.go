package types

import (
	"strconv"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/textcut"
)

func init() {
	events.Register[ScheduledBackupEnded]()
}

// maxBackupReasonBytes is how much of [ScheduledBackupEnded.Error] its summary
// repeats: a refusal's own sentence whole, and of a longer one the head that
// names what failed.
const maxBackupReasonBytes = 400

// ScheduledBackupEnded is a backup a node's own schedule took, or did not manage
// to (internal/backupschedule): with [BackupRequested], every backup the fleet's
// history lists. Which host holds it is the envelope's `node`, as there.
//
// NOT THE RUNTIME AUDIT'S, which is what people did: nobody asked for this one.
//
// ONE RECORD FOR A ROW OF FAILURES, the first's. The schedule tries again within
// the hour, and a record of each try would push every other backup off the page
// the history is read a page at a time.
type ScheduledBackupEnded struct {
	Dir string `json:"dir"`
	// Outcome is `applied` or `failed`, as [BackupRequested.Outcome] is.
	Outcome AuditOutcome `json:"outcome"`
	// Streams is how many streams the manifest covers, and none of one that
	// failed.
	Streams int `json:"streams"`
	// Error is why there is none, as [events.Diagnostic] holds it.
	Error  string `json:"error"`
	Failed bool   `json:"failed"`
}

// EventType is the "scheduled_backup_ended" wire type.
func (ScheduledBackupEnded) EventType() string { return "scheduled_backup_ended" }

// Summary says where the copy went, or why there is none: a listing never reads
// the payload, and the reason is what a failed row is read for.
func (e ScheduledBackupEnded) Summary() string {
	if e.Failed {
		return "Scheduled backup failed: " + textcut.Within(e.Error, maxBackupReasonBytes)
	}
	return "Scheduled backup to " + e.Dir + " (" + strconv.Itoa(e.Streams) + " streams)"
}

// NewScheduledBackupEnded is the record of a backup to dir over that many
// streams, or of one that came to nothing where failure says why.
func NewScheduledBackupEnded(dir string, streams int, failure string) ScheduledBackupEnded {
	if failure != "" {
		return ScheduledBackupEnded{Dir: dir, Outcome: AuditFailed, Error: failure, Failed: true}
	}
	return ScheduledBackupEnded{Dir: dir, Outcome: AuditApplied, Streams: streams}
}
