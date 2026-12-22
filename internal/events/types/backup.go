package types

import (
	"slices"
	"strconv"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/textcut"
)

func init() {
	events.Register[ScheduledBackupEnded]()
	events.Register[BackupTested]()
}

// maxBackupReasonBytes is how much of an error a summary here repeats: a refusal's
// own sentence whole, and of a longer one the head that names what failed.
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

// BackupTested is a test restore of a node's newest backup that ended, or the
// first of a row that could not be run (internal/backupschedule). Whose backup it
// was is the envelope's `node`.
type BackupTested struct {
	Dir string `json:"dir"`
	// Outcome is `applied` for one that passed, and `failed` for any other.
	Outcome AuditOutcome `json:"outcome"`
	// ErrorKind is whose fault one that did not pass is, which a listing tells them
	// apart by, and Error the reason, as [events.Diagnostic] holds it. Both are empty
	// where it passed.
	ErrorKind BackupTestFailure `json:"error_kind"`
	Error     string            `json:"error"`
	Failed    bool              `json:"failed"`
}

// BackupTestFailure is how a test restore that did not pass failed.
type BackupTestFailure string

const (
	// BackupUnrestorable is a backup no restore would take, which the fleet no
	// longer counts.
	BackupUnrestorable BackupTestFailure = "unrestorable"
	// BackupTestNotRun is a test that could not be run, which says nothing of the
	// backup.
	BackupTestNotRun BackupTestFailure = "not_run"
)

// BackupTestFailures is both.
var BackupTestFailures = []BackupTestFailure{BackupUnrestorable, BackupTestNotRun}

// Valid reports whether f is one this build writes.
func (f BackupTestFailure) Valid() bool { return slices.Contains(BackupTestFailures, f) }

// EventType is the "backup_tested" wire type.
func (BackupTested) EventType() string { return "backup_tested" }

// Summary says which backup and how it went, and tells a backup that is no good
// from a test nobody could run: a listing never reads the payload.
func (e BackupTested) Summary() string {
	of := "Test restore of " + e.Dir
	switch {
	case !e.Failed:
		return of + " passed"
	case e.ErrorKind == BackupUnrestorable:
		return of + " failed: " + textcut.Within(e.Error, maxBackupReasonBytes)
	}
	return of + " could not run: " + textcut.Within(e.Error, maxBackupReasonBytes)
}

// NewBackupTested is the record of a test restore of the backup in dir: one that
// passed where kind is empty, and otherwise one that did not, for the reason failure
// gives.
func NewBackupTested(dir string, kind BackupTestFailure, failure string) BackupTested {
	if kind == "" {
		return BackupTested{Dir: dir, Outcome: AuditApplied}
	}
	return BackupTested{Dir: dir, Outcome: AuditFailed, ErrorKind: kind, Error: failure, Failed: true}
}
