package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/backupschedule"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/objstore/s3obj"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/words"
)

// ErrNoCopy refuses an address that is no copy's in the bucket this node's
// `backup.offsite.s3` names, or a node that names none.
var ErrNoCopy = errors.New("engine: no copy of a backup there")

// ErrNoRestoreRoom refuses to fetch a copy the node's disk could not hold and restore.
var ErrNoRestoreRoom = errors.New("engine: the disk has no room to restore this copy")

// bucketScheme begins the address of what a bucket holds.
const bucketScheme = "s3://"

// BackupCopy is one finished copy of a backup in a bucket.
type BackupCopy struct {
	// Address is what [RestoreOptions.From] takes, and Node the node it is of.
	Address, Node string

	// Taken is when the backup began, zero for one somebody put there under a name of
	// their own.
	Taken time.Time

	// Bytes is what it holds beside the company's files, which every copy of a node
	// shares.
	Bytes int64
}

// BackupCopies lists the copies in the bucket b's `backup.offsite.s3` names, by node and
// then oldest first: node's alone where one is named, whose part of the bucket may be
// all the credential reaches.
func BackupCopies(ctx context.Context, b *config.Bootstrap, node string) ([]BackupCopy, error) {
	if !b.Backup.Offsite.On() {
		return nil, noBucketNamed("list")
	}
	s3 := b.Backup.Offsite.S3
	found := map[string][]backup.Copy{}
	if node != "" {
		area, _ := offsiteArea(s3, node)
		bucket, err := openCopies(ctx, area)
		if err != nil {
			return nil, err
		}
		copies, err := backup.NewOffsite(bucket).Copies(ctx)
		if err != nil {
			return nil, err
		}
		found[node] = slices.DeleteFunc(copies, func(c backup.Copy) bool { return !c.Finished })
	} else {
		bucket, err := openCopies(ctx, s3)
		if err != nil {
			return nil, err
		}
		if found, err = backup.Offsites(ctx, bucket); err != nil {
			return nil, err
		}
	}
	var out []BackupCopy
	for _, id := range slices.Sorted(maps.Keys(found)) {
		_, address := offsiteArea(s3, id)
		for _, c := range found[id] {
			taken, _ := time.Parse(backupschedule.Layout, c.Name)
			out = append(out, BackupCopy{Address: address + c.Name, Node: id, Taken: taken, Bytes: c.Bytes})
		}
	}
	return out, nil
}

func noBucketNamed(to string) error {
	return fmt.Errorf("%w: this node's configuration names no bucket to %s them from. Name it as "+
		"backup.offsite.s3, as the backed-up node's does", ErrNoCopy, to)
}

// openCopies reaches the bucket s3 names to read copies from it, with a credential that
// may do no more.
func openCopies(ctx context.Context, s3 config.S3Bucket) (*s3obj.Backend, error) {
	c := bucketConfig(s3)
	c.ReadOnly = true
	bucket, err := s3obj.Open(ctx, c)
	if err != nil {
		return nil, fmt.Errorf("engine: the bucket of the backups (backup.offsite.s3): %w", err)
	}
	return bucket, nil
}

// copyAt is the node and the name of the copy at address, which must be in offsite's
// bucket: that one's endpoint and credential are what reaches it.
func copyAt(offsite config.BackupOffsite, address string) (node, name string, err error) {
	if !offsite.On() {
		return "", "", noBucketNamed("fetch")
	}
	at := bucketAddress(offsite.S3)
	rest, inside := strings.CutPrefix(address, at)
	node, name, _ = strings.Cut(strings.TrimSuffix(rest, "/"), "/")
	if !inside || node == "" || name == "" || strings.Contains(name, "/") {
		return "", "", fmt.Errorf("%w: %s is not one under %s, which backup.offsite.s3 names. "+
			"`crewlet restore -list` prints the address of each", ErrNoCopy, address, at)
	}
	return node, name, nil
}

// restoreCopy is [Restore] of the copy at opts.From, fetched beside the node's store as
// the directory the rest reads.
//
// WHAT ITS MANIFEST AND THE NODE CAN REFUSE IS REFUSED FIRST, since the fetch may take
// hours. What was fetched is removed once the restore completes; after a dry run or a
// failure it stays ([RestoreReport.Fetched]), and the next try fetches only the rest.
func restoreCopy(ctx context.Context, b *config.Bootstrap, opts RestoreOptions) (RestoreReport, error) {
	if err := restorable(b); err != nil {
		return RestoreReport{}, err
	}
	node, name, err := copyAt(b.Backup.Offsite, opts.From)
	if err != nil {
		return RestoreReport{}, err
	}
	area, _ := offsiteArea(b.Backup.Offsite.S3, node)
	bucket, err := openCopies(ctx, area)
	if err != nil {
		return RestoreReport{}, err
	}
	copied := backup.NewOffsite(bucket)
	m, err := copied.Manifest(ctx, name)
	if err != nil {
		return RestoreReport{}, err
	}
	report := RestoreReport{Manifest: m}
	if err = sameNode(b, m, opts.RenameNode); err != nil {
		return report, err
	}
	if err = keysHeld(b, m); err != nil {
		return report, err
	}
	if err = fits(b, m); err != nil {
		return report, err
	}
	locks := &storeLocks{held: map[string]func(){}}
	if err = locks.holdExisting(true, storePaths(b)...); err != nil {
		return report, err
	}
	if report.Held = storesHeld(b, m); len(report.Held) > 0 && !opts.Force && !opts.DryRun {
		return report, fmt.Errorf("%w: it holds %s. Restore onto a fresh node, or pass -force to "+
			"replace what it holds with the backup", ErrNotEmpty, words.And(report.Held))
	}
	into := filepath.Join(filepath.Dir(b.Store.Path), "restoring", node+"-"+name)
	if err = roomToRestore(b, m, into); err != nil {
		return report, err
	}
	coming := int64(0)
	if machine.SameVolume(into, b.Stream.StoreDir) {
		coming = stillToCome(m, into)
	}
	if _, err = bucketFor(b, m, roomOnceStarted(ctx, b, coming)); err != nil {
		return report, err
	}
	opts.Progress.Say("fetching %s to %s", opts.From, into)
	report.Fetched = into
	if err = os.MkdirAll(into, 0o700); err != nil {
		return report, fmt.Errorf("engine: create %s: %w", into, err)
	}
	if err = copied.Fetch(ctx, name, into, opts.Progress); err != nil {
		return report, err
	}
	opts.From = into
	report, err = Restore(ctx, b, opts)
	report.Fetched = into
	if err != nil || opts.DryRun {
		return report, err
	}
	if err = os.RemoveAll(into); err != nil {
		// RESTORED ALL THE SAME: what is left is the disk's space, said by the report.
		opts.Progress.Say("%s could not be removed: %v", into, err)
		return report, nil
	}
	// AND WHAT HELD IT, unless another copy is still there.
	_ = os.Remove(filepath.Dir(into))
	report.Fetched = ""
	return report, nil
}

// storePaths is where b's node keeps its two databases.
func storePaths(b *config.Bootstrap) []string {
	return []string{b.Store.Path, store.ReplicatedPath(b.Store.Path, b.Store.ReplicatedPath)}
}

// storesHeld names each file the node already holds that a restore would replace: its
// databases, its own snapshots, which read further than an older backup, and an unfinished restore's marker.
func storesHeld(b *config.Bootstrap, m backup.Manifest) []string {
	out := filesHeld(b, m)
	if _, err := os.Stat(RestoreMarker(b)); err == nil {
		out = append(out, "an unfinished restore ("+RestoreMarker(b)+")")
	}
	return out
}

// filesHeld is [storesHeld] less the mark of an unfinished restore.
func filesHeld(b *config.Bootstrap, m backup.Manifest) []string {
	var out []string
	for _, path := range storePaths(b) {
		if databaseAt(path) {
			out = append(out, "the store file "+path)
		}
	}
	// ONE THAT CAN'T BE READ counts: the restore fails on it before it has placed a database.
	if files, err := statelog.SnapshotFiles(b.Store.SnapshotDirFor()); err != nil || len(files) > 0 {
		out = append(out, "this node's snapshots in "+b.Store.SnapshotDirFor()+readsFurther(b, m))
	}
	return out
}

// readsFurther is what this node's newest snapshot holds that m doesn't, as a clause, empty for nothing: what whoever
// forces the restore gives up.
func readsFurther(b *config.Bootstrap, m backup.Manifest) string {
	taken, have := newestSnapshot(b.Store.SnapshotDirFor())
	if !have {
		return ""
	}
	var further []words.Said
	for _, domain := range registeredDomains() {
		at := taken.Domains[domain.Name()]
		read, held := readBySnapshot(domain, at).Stood, m.Domains[at.Stream]
		if read.Generation > held.Generation || read.Generation == held.Generation && read.Seq > held.Seq {
			further = append(further, words.Said(fmt.Sprintf("%s up to %d where the backup's database ends at %d", at.Stream, read.Seq, held.Seq)))
		}
	}
	if len(further) == 0 {
		return ""
	}
	slices.Sort(further)
	return fmt.Sprintf(" (the newest, of %s, reads %s)", taken.TakenAt.UTC().Format(time.RFC3339), words.And(further))
}

// roomToRestore refuses a fetch into a disk that has not the room for it, with the
// databases and the streams restored from it where those go to the same one: a disk
// that fills after the first of them leaves the node partly restored.
func roomToRestore(b *config.Bootstrap, m backup.Manifest, into string) error {
	needs := stillToCome(m, into)
	paths := storePaths(b)
	for _, st := range m.Stores {
		live := paths[0]
		if st.Estate == store.EstateReplicated {
			live = paths[1]
		}
		if machine.SameVolume(into, filepath.Dir(live)) {
			needs += st.Bytes
		}
	}
	if b.Stream.URL == "" && machine.SameVolume(into, b.Stream.StoreDir) {
		for _, s := range m.Streams {
			needs += s.Bytes
		}
		if intoBroker(b, m) {
			needs += m.Objects.Bytes
		}
	}
	// A DISK THAT DOES NOT SAY is tried: one too small says so as the copy is fetched.
	if free, err := machine.FreeBytes(into); err == nil && needs > free {
		wants, has := (&backup.NoRoomError{Needs: needs, Free: free}).Sizes()
		return fmt.Errorf("%w: %s and what is restored from it need %s free, and the disk has %s. Free some, "+
			"or fetch the copy to a larger disk with the provider's own tool and pass its directory "+
			"(docs/guides/backup.md, \"Restoring from a bucket\")", ErrNoRestoreRoom, into, wants, has)
	}
	return nil
}

// stillToCome is how much of the copy that m is of isn't in dir yet.
func stillToCome(m backup.Manifest, dir string) int64 {
	var bytes int64
	for _, st := range m.Stores {
		bytes += st.Bytes
	}
	for _, s := range m.Streams {
		bytes += s.Bytes
	}
	if o := m.Objects; o != nil && o.Dir != "" {
		bytes += o.Bytes
	}
	return max(bytes-fetchedAlready(dir), 0)
}

// fetchedAlready is how much of a copy an earlier try left in dir.
func fetchedAlready(dir string) int64 {
	var bytes int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, gone := d.Info(); gone == nil {
				bytes += info.Size()
			}
		}
		return nil
	})
	return bytes
}
