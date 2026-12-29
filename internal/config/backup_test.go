package config

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/objstore"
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
	// NO BUCKET NOBODY NAMED, the one the company's files are in included.
	if o := b.Offsite; o.On() || o.Last() != 4 || o.Daily() != 14 {
		t.Errorf("off site: on %v, the last %d and %d daily; want off, and 4 and 14 once on", o.On(), o.Last(), o.Daily())
	}
	if got := (BackupOffsite{KeepDaily: &none}).Daily(); got != 0 {
		t.Errorf("offsite.keep_daily: 0 keeps %d", got)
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

// ONE PLACE IS ONE HOWEVER ITS ADDRESS IS WRITTEN: in another case, with the scheme's own port or a slash at the end, and by each of Amazon's
// endpoints. Another host, port or path is another place.
//
// Mutations: compare the addresses as they are written; leave the port or the case as it is; tell Amazon's endpoints from one another, or take any
// host that ends alike for one of them.
func TestTheCompanysFilesAreKnownByEachWayToWriteTheirAddress(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		files, backups string
		one            bool
	}{
		{"https://minio.example", "HTTPS://Minio.Example:443/", true},
		{"https://minio.example:0443", "https://minio.example:", true},
		{"http://minio.example:80/s3", "http://minio.example/s3/", true},
		{"https://minio.example:9000", "https://MINIO.example:9000", true},
		{"", "https://s3.eu-central-1.amazonaws.com", true},
		{"https://s3.amazonaws.com", "https://s3.dualstack.us-east-1.amazonaws.com:443", true},
		{"", "https://s3.cn-north-1.amazonaws.com.cn", true},
		{"https://minio.example", "https://minio.example:9000", false},
		{"https://minio.example:80", "http://minio.example", false},
		{"https://minio.example/a", "https://minio.example/b", false},
		{"https://minio.example", "https://minio.example.org", false},
		{"", "https://s3.amazonaws.com.example.org", false},
		{"", "https://notamazonaws.com", false},
	} {
		for _, at := range [][2]string{{tc.files, tc.backups}, {tc.backups, tc.files}} {
			files := StoreObjects{Backend: ObjectBackendS3, S3: S3Bucket{Endpoint: at[0], Bucket: "acme", Prefix: "acme/"}}
			if one := (BackupOffsite{S3: S3Bucket{Endpoint: at[1], Bucket: "acme"}}).Holds(files); one != tc.one {
				t.Errorf("files at %q and backups at %q are in one place: %v, want %v", at[0], at[1], one, tc.one)
			}
		}
	}
}

// A BACKUP SETTING THAT CANNOT DO WHAT IT SAYS IS REFUSED, naming the field.
func TestBackupSettingsAreHeldToWhatTheyCanDo(t *testing.T) {
	t.Parallel()
	seats := "node:\n  roles: [seats]\nstore:\n  scratch: true\n" +
		"stream:\n  leaf:\n    urls: [nats://node-a.example.com:7422]\ncoordination:\n  type: embedded-kv\n"
	bucket := "backup:\n  offsite:\n    s3:\n      bucket: acme-backups\n      region: eu-central-1\n"
	// filesIn is the company's files in the same bucket, of what more its block says.
	filesIn := func(more string) string {
		return backupStore + "  objects:\n    backend: s3\n    s3:\n      bucket: acme-backups\n" +
			"      region: eu-central-1\n" + more + bucket
	}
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
		{"a bucket on a node that holds no data", seats + bucket, "backup", ErrConflict},
		{"a bucket with no name", "backup:\n  offsite:\n    s3:\n      region: eu-central-1\n",
			"backup.offsite.s3.bucket", ErrMissing},
		{"a bucket with no region", "backup:\n  offsite:\n    s3:\n      bucket: acme-backups\n",
			"backup.offsite.s3.region", ErrMissing},
		{"how many to keep in no bucket", "backup:\n  offsite:\n    keep_last: 3\n",
			"backup.offsite.s3.bucket", ErrMissing},
		{"half a bucket's key", bucket + "      access_key_id: abc\n", "backup.offsite.s3", ErrConflict},
		{"a bucket whose name is past its bound", "backup:\n  offsite:\n    s3:\n      region: eu-central-1\n      bucket: " +
			strings.Repeat("b", MaxS3BucketLength+1) + "\n", "backup.offsite.s3.bucket", ErrOutOfRange},
		{"a bucket whose address is past its bound", bucket + "      endpoint: https://minio.example/" +
			strings.Repeat("a", MaxExternalURLLength) + "\n", "backup.offsite.s3.endpoint", ErrOutOfRange},
		{"a bucket at no address", bucket + "      endpoint: minio.example\n",
			"backup.offsite.s3.endpoint", ErrShape},
		{"a bucket's prefix with no room for a key", bucket + "      prefix: " +
			strings.Repeat("p", MaxBackupPrefixBytes+1) + "\n", "backup.offsite.s3.prefix", ErrOutOfRange},
		{"where the company's files are", filesIn("") + "      prefix: files/\n", "backup.offsite.s3.prefix", ErrConflict},
		{"at the prefix of the company's files", filesIn("      prefix: acme/\n") + "      prefix: acme/\n",
			"backup.offsite.s3.prefix", ErrConflict},
		// A NODE CALLED acme would have the live files in its part.
		{"around the company's files", filesIn("      prefix: acme/\n"), "backup.offsite.s3.prefix", ErrConflict},
		{"around them, its address spelled another way",
			filesIn("      prefix: acme/\n      endpoint: https://minio.example/\n") + "      endpoint: https://minio.example\n",
			"backup.offsite.s3.prefix", ErrConflict},
		{"a negative count in the bucket", bucket + "    keep_last: -1\n", "backup.offsite.keep_last", ErrOutOfRange},
		{"too many days in the bucket", bucket + "    keep_daily: 367\n", "backup.offsite.keep_daily", ErrOutOfRange},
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
		{"a bucket of their own beside the company's files'", backupStore + "  objects:\n    backend: s3\n    s3:\n" +
			"      bucket: acme-files\n      region: eu-central-1\n" + bucket, true},
		{"a prefix of their own in the company's bucket", filesIn("") + "      prefix: backups/\n", true},
		{"a prefix beside the files'", filesIn("      prefix: acme/\n") + "      prefix: acme-backups/\n", true},
		{"a prefix under the files'", filesIn("      prefix: acme/\n") + "      prefix: acme/backups/\n", true},
		{"the files' prefix in a bucket of the same name elsewhere",
			filesIn("      prefix: acme/\n") + "      endpoint: https://minio.example\n", true},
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

// THE COMPANY'S FILES ARE WHERE THE BACKUPS ARE KEPT OFF: the refusal goes by the
// directory every file's name starts with, and says nothing once that one moves.
func TestTheBackupsAreKeptOffWhereTheFilesAre(t *testing.T) {
	t.Parallel()
	if name := objstore.KeyAt(time.Now()).Name(); !strings.HasPrefix(name, filesUnder) {
		t.Errorf("a file is named %s, not under %s", name, filesUnder)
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
