package config

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

const backupStore = "store:\n  path: /var/lib/crewlet/crewlet.db\n"

// THE ZERO BLOCK IS THE SCHEDULE ON, WITH THE DEFAULTS: a company nobody set
// up backups for has them.
func TestAnUnsetBackupBlockIsTheScheduleOn(t *testing.T) {
	t.Parallel()
	boot, err := ParseRunnableBootstrap([]byte(backupStore), EnvOnly())
	if err != nil {
		t.Fatalf("a document with no backup block: %v", err)
	}
	b := boot.Backup
	if !boot.BacksUp() || !b.IsZero() {
		t.Errorf("BacksUp %v and the block zero %v, want both", boot.BacksUp(), b.IsZero())
	}
	if got := b.DirFor(boot.Store); got != "/var/lib/crewlet/backups" {
		t.Errorf("the backups go to %q, want them beside the store", got)
	}
	if got := b.Interval(boot.Stream.TrackerRetention); got != 6*time.Hour {
		t.Errorf("the interval is %s, want 6h", got)
	}
	if b.Last() != 2 || b.Daily() != 3 {
		t.Errorf("keeps the last %d and %d daily, want 2 and 3", b.Last(), b.Daily())
	}
	none := 0
	if got := (Backup{KeepDaily: &none}).Daily(); got != 0 {
		t.Errorf("keep_daily: 0 keeps %d", got)
	}
}

// THE DEFAULT INTERVAL FOLLOWS backup_max_age DOWN, never up: somebody who
// shortens how old a backup may be, and says nothing of the schedule, must not
// be left with one too slow for it.
//
// Mutation: answer DefaultBackupInterval whatever the age, and the short rows
// go red.
func TestTheDefaultBackupIntervalKeepsWithinTheMaxAge(t *testing.T) {
	t.Parallel()
	for maxAge, want := range map[string]time.Duration{
		"": 6 * time.Hour, "720h": 6 * time.Hour, "12h": 6 * time.Hour,
		"8h": 4 * time.Hour, "1h": 30 * time.Minute,
	} {
		retention := TrackerRetention{BackupMaxAgeRaw: maxAge}
		if got := (Backup{}).Interval(retention); got != want {
			t.Errorf("backup_max_age %q gives an interval of %s, want %s", maxAge, got, want)
		}
		if got := (Backup{IntervalRaw: "45m"}).Interval(retention); got != 45*time.Minute {
			t.Errorf("backup_max_age %q replaced a stated interval with %s", maxAge, got)
		}
	}
}

// A BACKUP SETTING THAT CANNOT DO WHAT IT SAYS IS REFUSED, naming the field.
func TestBackupSettingsAreHeldToWhatTheyCanDo(t *testing.T) {
	t.Parallel()
	seats := "node:\n  roles: [seats]\nstore:\n  scratch: true\n" +
		"stream:\n  leaf:\n    urls: [nats://node-a.example.com:7422]\ncoordination:\n  type: embedded-kv\n"
	operate := "operate:\n  credential_sha256: " + strings.Repeat("ab", 32) +
		"\n  allowed_sources: [10.0.0.0/8]\n  backup_dir: /srv/operate\n"
	for _, tc := range []struct {
		name, doc, path string
		want            error
	}{
		{"an interval that is no duration", "backup:\n  interval: daily\n", "backup.interval", ErrShape},
		{"an interval under the floor", "backup:\n  interval: 29m\n", "backup.interval", ErrOutOfRange},
		{"an interval over the ceiling", "backup:\n  interval: 361h\n", "backup.interval", ErrOutOfRange},
		{"an interval past half the max age", "backup:\n  interval: 13h\n", "backup.interval", ErrConflict},
		{"a negative keep_last", "backup:\n  keep_last: -1\n", "backup.keep_last", ErrOutOfRange},
		{"a keep_last past its bound", "backup:\n  keep_last: 101\n", "backup.keep_last", ErrOutOfRange},
		{"a negative keep_daily", "backup:\n  keep_daily: -1\n", "backup.keep_daily", ErrOutOfRange},
		{"a keep_daily past its bound", "backup:\n  keep_daily: 367\n", "backup.keep_daily", ErrOutOfRange},
		{"a directory the register cannot name",
			"backup:\n  dir: /" + strings.Repeat("d", maxBackupDirBytes) + "\n", "backup.dir", ErrOutOfRange},
		{"the snapshots' directory", "backup:\n  dir: snapshots\n", "backup.dir", ErrConflict},
		{"the store's own directory, which holds the snapshots'", "backup:\n  dir: .\n", "backup.dir", ErrConflict},
		{"inside the operate backups'", operate + "backup:\n  dir: /srv/operate/own\n", "backup.dir", ErrConflict},
		{"an ancestor of the operate backups'", operate + "backup:\n  dir: /srv\n", "backup.dir", ErrConflict},
		{"a store in memory", "store:\n  path: \":memory:\"\nbackup:\n  enabled: true\n", "backup", ErrConflict},
		{"a node that holds no data", seats + "backup:\n  enabled: true\n", "backup", ErrConflict},
		{"a directory on a node that holds no data", seats + "backup:\n  dir: /srv/b\n", "backup", ErrConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			doc := tc.doc
			if !strings.Contains(doc, "store:") {
				doc = backupStore + doc
			}
			err := rejectsBootstrap(t, doc, tc.path)
			if !errors.Is(err, tc.want) {
				t.Errorf("refused with %v, want %v", err, tc.want)
			}
			if got := Problems(err); len(got) != 1 || got[0].Path != tc.path {
				t.Errorf("%v does not name %s alone", err, tc.path)
			}
		})
	}
	for _, tc := range []struct {
		name, doc string
		backsUp   bool
	}{
		{"every setting stated", backupStore + "backup:\n  enabled: true\n  dir: /srv/backups\n" +
			"  interval: 12h\n  keep_last: 100\n  keep_daily: 366\n", true},
		// THE HALF IS THE ENGINE FLOOR'S RULE: under `operator` the age that
		// matters is the acknowledgement's, which this schedule never writes.
		{"a slow interval where the trim waits on a person", backupStore +
			"stream:\n  store_dir: /var/lib/crewlet/stream\n  tracker_retention:\n    backup_floor: operator\n" +
			"backup:\n  interval: 48h\n", true},
		{"off, whatever its directory", backupStore + operate + "backup:\n  enabled: false\n  dir: /srv\n", false},
		{"off on a node that holds no data", seats + "backup:\n  enabled: false\n", false},
		{"unset on a node that holds no data", seats, false},
		{"unset on a store in memory", "store:\n  path: \":memory:\"\n", false},
		{"a directory sharing only a prefix of another's", backupStore + "backup:\n  dir: snapshots-kept\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			boot, err := ParseRunnableBootstrap([]byte(tc.doc), EnvOnly())
			if err != nil {
				t.Fatalf("refused: %v", err)
			}
			if got := boot.BacksUp(); got != tc.backsUp {
				t.Errorf("BacksUp is %v, want %v", got, tc.backsUp)
			}
		})
	}
}

// THE LONGEST DIRECTORY A NODE MAY BE GIVEN STILL FITS THE FLEET'S REGISTER
// with the widest node id and a time beneath it, so a schedule validation
// takes is never refused when it runs.
func TestTheLongestBackupDirLeavesRoomForItsCopies(t *testing.T) {
	t.Parallel()
	dir := "/" + strings.Repeat("d", maxBackupDirBytes-1)
	if _, err := ParseRunnableBootstrap([]byte(backupStore+"backup:\n  dir: "+dir+"\n"), EnvOnly()); err != nil {
		t.Fatalf("the longest directory is refused: %v", err)
	}
	id := strings.Repeat("n", 64)
	if !ValidNodeID(id) || ValidNodeID(id+"n") {
		t.Fatal("64 bytes is no longer the widest node id, so this case proves nothing")
	}
	if got := len(filepath.Join(dir, id, "20060102T150405.000000000Z")); got > coord.MaxBackupDirBytes {
		t.Errorf("a copy's directory is %d bytes, past the register's %d", got, coord.MaxBackupDirBytes)
	}
}

// A BACKUP IS SOMEBODY'S JOB ONLY WHERE THE ENGINE DOES NOT TAKE ONE, or where
// the trim waits for a person to say a copy left its host.
func TestABackupOwnerIsAskedForOnlyWhereAPersonOwesTheBackup(t *testing.T) {
	t.Parallel()
	const operator = "stream:\n  store_dir: /var/lib/crewlet/stream\n  tracker_retention:\n    backup_floor: operator\n"
	for _, tc := range []struct {
		name, doc, says string
	}{
		{"the engine's own schedule", backupStore, ""},
		{"the schedule off", backupStore + "backup:\n  enabled: false\n", "runs no backup schedule of its own"},
		{"a trim that waits on a person", backupStore + operator, "acknowledge each backup"},
		{"the schedule off, and its owner named",
			backupStore + "backup:\n  enabled: false\nretention:\n  backup_owner: platform-oncall\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			boot, err := ParseRunnableBootstrap([]byte(tc.doc), EnvOnly())
			if err != nil {
				t.Fatalf("refused: %v", err)
			}
			warnings := boot.Warnings()
			at := slices.IndexFunc(warnings, func(w Warning) bool { return w.Path == "retention.backup_owner" })
			switch {
			case tc.says == "" && at >= 0:
				t.Errorf("warned about an owner nobody needs: %s", warnings[at].Message)
			case tc.says != "" && at < 0:
				t.Errorf("no warning, want one saying it %s", tc.says)
			case tc.says != "" && !strings.Contains(warnings[at].Message, tc.says):
				t.Errorf("warned %q, want it to say it %s", warnings[at].Message, tc.says)
			}
		})
	}
}
