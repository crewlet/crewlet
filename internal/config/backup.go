package config

import (
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- backup ----------------------------------------------------------------- //

// Backup is this node's own backup schedule: a verified copy of all it holds,
// taken by the engine with nobody asking. Tier A because where a copy goes and
// how often one is taken are facts about this node's disks; every field is
// optional and the zero block is the schedule on, beside the store. See
// docs/guides/backup.md.
type Backup struct {
	// Enabled switches the schedule. Unset is on, on a node that holds data:
	// a node without `data` has nothing to back up ([Bootstrap.BacksUp]).
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty" desc:"Whether this node backs itself up on a schedule. Unset = true on a node with the data role; a node without it holds nothing to back up."`

	// Dir is where the copies go: one directory per node beneath it, so nodes
	// can share one, and one per copy beneath that.
	Dir string `yaml:"dir,omitempty" json:"dir,omitempty" js:"maxlen=932" desc:"Directory this node's scheduled backups go under, as <dir>/<node id>/<time>. Relative paths are resolved against store.path's directory. Empty is <dir of store.path>/backups, on the disk the node itself uses; another disk survives losing that one."`

	// IntervalRaw is how old the newest copy may be before another is taken.
	IntervalRaw string `yaml:"interval,omitempty" json:"interval,omitempty" desc:"How old this node's newest scheduled backup may be before it takes another (30m..360h). Unset = 6h, or half of stream.tracker_retention.backup_max_age where that is shorter; never more than that half, so one missed run is no late backup."`

	// KeepLast is how many of the newest copies are kept, whatever their age.
	KeepLast int `yaml:"keep_last,omitempty" json:"keep_last,omitempty" js:"min=0;max=100" desc:"How many of its newest scheduled backups this node keeps. 0 = 2. A disk running short keeps fewer, and always the newest."`

	// KeepDaily is of how many days, the newest that have a copy, the last one
	// is kept too. A pointer because 0, none, is a setting.
	KeepDaily *int `yaml:"keep_daily,omitempty" json:"keep_daily,omitempty" js:"min=0;max=366" desc:"Of how many days (UTC) the last scheduled backup is kept beside keep_last, counting only days that have one. Unset = 3; 0 keeps none beside keep_last."`

	// Offsite is where each of them is copied as well, off this node.
	Offsite BackupOffsite `yaml:"offsite,omitempty" json:"offsite,omitzero"`
}

// BackupOffsite is a bucket this node copies each of its scheduled backups to, so
// that losing the node does not lose them. Unset is nowhere: a company's whole state
// goes to no bucket nobody named, the one its files are in included.
type BackupOffsite struct {
	// S3 is the bucket. Each node writes and removes only under
	// `<prefix><node id>/`, so nodes may share one, and a credential need reach no
	// further.
	S3 S3Bucket `yaml:"s3,omitempty" json:"s3,omitzero"`

	// KeepLast and KeepDaily are [Backup]'s, over the copies in the bucket.
	KeepLast  int  `yaml:"keep_last,omitempty" json:"keep_last,omitempty" js:"min=0;max=100" desc:"How many of this node's newest backups are kept in the bucket. 0 = 4."`
	KeepDaily *int `yaml:"keep_daily,omitempty" json:"keep_daily,omitempty" js:"min=0;max=366" desc:"Of how many days (UTC) the last backup is kept in the bucket beside keep_last, counting only days that have one. Unset = 14; 0 keeps none beside keep_last."`
}

// The defaults of an unset [Backup] field, and their bounds.
const (
	// DefaultBackupInterval is six hours, the recovery point an incident
	// needs, and four copies a day of a store that may be large.
	DefaultBackupInterval = 6 * time.Hour

	// BackupIntervalFloor and BackupIntervalCeiling are half of what
	// `backup_max_age` may be: a schedule keeps two copies within it.
	BackupIntervalFloor   = BackupMaxAgeFloor / 2
	BackupIntervalCeiling = BackupMaxAgeCeiling / 2

	// DefaultBackupKeepLast is the newest and the one before it: a copy that
	// turns out bad has another beside it.
	DefaultBackupKeepLast = 2
	// DefaultBackupKeepDaily is three days: a long weekend to notice that
	// something was deleted, on a disk the node's own files share.
	DefaultBackupKeepDaily = 3

	// DefaultBackupOffsiteKeepLast is a day of the default interval's.
	DefaultBackupOffsiteKeepLast = 4
	// DefaultBackupOffsiteKeepDaily is two weeks: a bucket has the room a node's own
	// disk has not, and what a purge removed is out of every copy that much later.
	DefaultBackupOffsiteKeepDaily = 14

	maxBackupKeepLast  = 100
	maxBackupKeepDaily = 366

	// maxBackupDirBytes leaves the fleet's register, which names each copy's
	// directory, room for what goes beneath this one: a node id and a time.
	maxBackupDirBytes = coord.MaxBackupDirBytes - 92

	// MaxBackupPrefixBytes leaves a key in the bucket room for what goes after the
	// prefix, S3 holding a whole one to 1,024 bytes: a node id, a backup's time and
	// the longest name of a stream's snapshot.
	MaxBackupPrefixBytes = 512
)

// IsZero lets an unset block drop out of a JSON round trip.
func (b Backup) IsZero() bool {
	return b.Enabled == nil && b.Dir == "" && b.IntervalRaw == "" && b.KeepLast == 0 && b.KeepDaily == nil &&
		b.Offsite.IsZero()
}

// IsZero is [Backup.IsZero]'s, of this block.
func (o BackupOffsite) IsZero() bool {
	return o.S3 == (S3Bucket{}) && o.KeepLast == 0 && o.KeepDaily == nil
}

// On reports whether the node's backups are copied to a bucket.
func (o BackupOffsite) On() bool { return o.S3.Bucket != "" }

// Last is [BackupOffsite.KeepLast] with the default applied.
func (o BackupOffsite) Last() int { return keepOr(o.KeepLast, DefaultBackupOffsiteKeepLast) }

// Daily is [BackupOffsite.KeepDaily] with the default applied.
func (o BackupOffsite) Daily() int { return dailyOr(o.KeepDaily, DefaultBackupOffsiteKeepDaily) }

// On reports whether the schedule is on where there is something to back up.
func (b Backup) On() bool { return b.Enabled == nil || *b.Enabled }

// DirFor is [Backup.Dir] with the default applied and a relative value resolved
// against the store's directory, as [Store.SnapshotDirFor] resolves its own.
func (b Backup) DirFor(store Store) string {
	return besideStore(store.Path, b.Dir, defaultBackupDirName)
}

// defaultBackupDirName is the scheduled backups' directory beside the store.
const defaultBackupDirName = "backups"

// Interval is how old the newest copy may be before another is taken. Unset, it
// follows retention's `backup_max_age` down, so shortening that alone never
// leaves a schedule too slow for it.
func (b Backup) Interval(retention TrackerRetention) time.Duration {
	return durationOr(b.IntervalRaw, min(DefaultBackupInterval, retention.BackupMaxAge()/2))
}

// Last is [Backup.KeepLast] with the default applied.
func (b Backup) Last() int { return keepOr(b.KeepLast, DefaultBackupKeepLast) }

// Daily is [Backup.KeepDaily] with the default applied.
func (b Backup) Daily() int { return dailyOr(b.KeepDaily, DefaultBackupKeepDaily) }

func keepOr(last, fallback int) int {
	if last == 0 {
		return fallback
	}
	return last
}

func dailyOr(days *int, fallback int) int {
	if days == nil {
		return fallback
	}
	return *days
}

func (b *Backup) validate(path Path, store Store, retention TrackerRetention, operate Operate) error {
	var p problems
	if raw := strings.TrimSpace(b.IntervalRaw); raw != "" {
		d, err := time.ParseDuration(raw)
		half := retention.BackupMaxAge() / 2
		switch {
		case err != nil:
			p.add(at(path, "interval"), ErrShape, "%q is not a duration, write it as 6h or 90m", raw)
		case d < BackupIntervalFloor || d > BackupIntervalCeiling:
			p.add(at(path, "interval"), ErrOutOfRange, "%s is outside %s..%s: below it a node with a "+
				"large store does little but copy it, and past it no backup_max_age allows for a "+
				"missed run", raw, BackupIntervalFloor, BackupIntervalCeiling)
		case retention.Floor() == BackupFloorEngine && d > half:
			p.add(at(path, "interval"), ErrConflict, "%s is more than half of "+
				"stream.tracker_retention.backup_max_age (%s), so one missed run lets the newest "+
				"backup pass it, which stops the logs' trim and raises `backup_age`. Lower "+
				"interval to %s or raise backup_max_age", raw, retention.BackupMaxAge(), half)
		}
	}
	checkKept(&p, path, b.KeepLast, DefaultBackupKeepLast, b.KeepDaily, DefaultBackupKeepDaily)
	p.wrap(b.Offsite.validate(at(path, "offsite"), store.Objects))
	if memoryStore(store.Path) {
		if b.On() && !b.IsZero() {
			p.add(path, ErrConflict, "store.path keeps this node's store in memory, and a backup copies "+
				"a file. Remove the block, or name a file")
		}
		return p.err()
	}
	b.validateDir(&p, at(path, "dir"), store, operate)
	return p.err()
}

// checkKept holds how many backups are kept, on a node or in a bucket, to a sane
// count.
func checkKept(p *problems, path Path, last, lastDefault int, daily *int, dailyDefault int) {
	if last < 0 || last > maxBackupKeepLast {
		p.add(at(path, "keep_last"), ErrOutOfRange, "must be 0 (%d) or 1..%d, got %d",
			lastDefault, maxBackupKeepLast, last)
	}
	if daily != nil && (*daily < 0 || *daily > maxBackupKeepDaily) {
		p.add(at(path, "keep_daily"), ErrOutOfRange, "must be 0 (none) to %d, or unset for %d, got %d",
			maxBackupKeepDaily, dailyDefault, *daily)
	}
}

// holds reports whether files, where the company's own are, could lie in the part of
// the bucket one node has to itself, `<prefix><node id>/`. IT ENDS THE UPLOADS IT FINDS
// THERE AND REMOVES FILES NO COPY OF ITS OWN HOLDS, which a live one's would be.
func (o BackupOffsite) holds(files S3Bucket) bool {
	return strings.TrimSuffix(o.S3.Endpoint, "/") == strings.TrimSuffix(files.Endpoint, "/") &&
		o.S3.Bucket == files.Bucket && strings.HasPrefix(files.Prefix+filesUnder, o.S3.Prefix)
}

// filesUnder starts the name of each of the company's files after the prefix
// ([objstore.Key.Name]).
const filesUnder = "files/"

// validate holds the block to a bucket each node can have a part of to itself.
func (o BackupOffsite) validate(path Path, files StoreObjects) error {
	if o.IsZero() {
		return nil
	}
	var p problems
	s3 := at(path, "s3")
	checkKept(&p, path, o.KeepLast, DefaultBackupOffsiteKeepLast, o.KeepDaily, DefaultBackupOffsiteKeepDaily)
	if o.S3 == (S3Bucket{}) {
		p.add(at(s3, "bucket"), ErrMissing, "keep_last and keep_daily count the backups in a bucket, "+
			"and none is named; name it, or remove the block")
		return p.err()
	}
	p.wrap(o.S3.validate(s3, "each backup is copied to a directory of its own"))
	for _, f := range []struct {
		name, value string
		most        int
	}{
		{"endpoint", o.S3.Endpoint, MaxExternalURLLength},
		{"bucket", o.S3.Bucket, MaxS3BucketLength},
	} {
		if n := utf8.RuneCountInString(f.value); n > f.most {
			p.add(at(s3, f.name), ErrOutOfRange, "is %d characters; it can be at most %d", n, f.most)
		}
	}
	if n := len(o.S3.Prefix); n > MaxBackupPrefixBytes {
		p.add(at(s3, "prefix"), ErrOutOfRange, "is %d bytes; it can be at most %d, so each key in the bucket "+
			"has room for what goes after it", n, MaxBackupPrefixBytes)
	}
	if o.On() && files.BackendOrDefault() == ObjectBackendS3 && o.holds(files.S3) {
		p.add(at(s3, "prefix"), ErrConflict, "starts the names store.objects.s3 gives the company's files, "+
			"which a node could take for copies of its own and remove. Give the backups a prefix beside "+
			"the files', such as backups/, or better a bucket")
	}
	return p.err()
}

// validateDir holds the directory the copies go under to what the register can
// name, and keeps it apart from the two others somebody else empties: the
// operate grant's, whose limit counts what is under it and whose collector
// would take these, and the snapshots', whose sweep reads every entry.
func (b *Backup) validateDir(p *problems, path Path, store Store, operate Operate) {
	if !b.On() {
		return
	}
	dir, err := filepath.Abs(b.DirFor(store))
	if err != nil {
		p.add(path, ErrShape, "resolve %q: %v", b.Dir, err)
		return
	}
	if len(dir) > maxBackupDirBytes {
		p.add(path, ErrOutOfRange, "resolves to %d bytes, longer than %d: the fleet's register names "+
			"each backup's directory and holds it to a small value", len(dir), maxBackupDirBytes)
	}
	for _, other := range []struct{ name, dir string }{
		{"operate.backup_dir", operate.BackupDir},
		{"store.snapshot_dir", store.SnapshotDirFor()},
	} {
		if strings.TrimSpace(other.dir) == "" {
			continue
		}
		held, err := filepath.Abs(strings.TrimSpace(other.dir))
		if err != nil || (!contains(held, dir) && !contains(dir, held)) {
			continue
		}
		p.add(path, ErrConflict, "resolves to %s, which shares %s (%s): what empties that directory "+
			"would take this node's backups with it. Give each a directory of its own",
			dir, other.name, held)
	}
}

// besideStore resolves a directory of this node's: unset is fallback beside the
// store, and a relative one is resolved against the store's own directory.
//
// NEVER THE PROCESS'S WORKING DIRECTORY, which is nothing the person who wrote
// the config can see: the same file is applied to a container and run from a
// shell, and would land somewhere different in each.
func besideStore(storePath, dir, fallback string) string {
	dir = strings.TrimSpace(dir)
	switch {
	case dir == "":
		dir = fallback
	case filepath.IsAbs(dir):
		return filepath.Clean(dir)
	}
	return filepath.Join(filepath.Dir(storePath), dir)
}
