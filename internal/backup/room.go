package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/store"
)

// nodeReserve is what a backup leaves free on a disk this node writes to
// itself. A GIBIBYTE: the engine's own floor for a log that grows with the
// company (engine.MinDomainCeiling), about a week of what one starting out
// writes, so whoever is told the disk is short has days to act on it.
const nodeReserve int64 = 1 << 30

// reserveEvery is how many bytes a backup writes between two readings of what
// such a disk has left. A MEBIBYTE: a reading is one statfs beside a write of
// that size, and what lands between two is nothing beside [nodeReserve].
const reserveEvery int64 = 1 << 20

// errReserve stops a backup that has brought a disk this node writes to itself
// down to [nodeReserve].
var errReserve = errors.New("this node needs what is left of the disk")

// NoRoomError is a backup a disk had no room for, and NOTHING OF IT IS KEPT: it
// is refused before the log is pinned or a byte is copied, or, once it has
// begun, stopped and what it wrote removed, since the disk it filled is the one
// that is short.
type NoRoomError struct {
	// Dir is a directory on the disk that is short: the one the backup goes
	// to, or the one Database is in.
	Dir string

	// Database is the database whose own disk is short of room for the
	// write-ahead log its copy holds back, and empty where the disk is the
	// backup's.
	Database string

	// Needs is what the disk must have free, Leaves how much of that must
	// stay free because the node writes there too, and Free what it had when
	// the backup was asked for. Needs is zero for a backup stopped part-way,
	// which needs more than Free by an amount nobody measured.
	Needs, Leaves, Free int64

	// Temporary reports a backup that may have been stopped by the disk this
	// node's temporary files go to instead: a database's copy fills one too,
	// and the driver does not say which refused it.
	Temporary bool

	// err is what stopped a backup part-way.
	err error
}

func (e *NoRoomError) Error() string {
	needs, free := e.Sizes()
	switch {
	case e.Database != "":
		return fmt.Sprintf("backup: the disk holding %s has %s free, and a copy of it holds "+
			"back about %s of its write-ahead log there while it runs, as the last copy "+
			"measured: the node commits to that disk and would stop once the log filled it; "+
			"make room on it, or take the backup while the node writes less",
			e.Database, free, needs)
	case e.Needs == 0:
		return fmt.Sprintf("backup: stopped for want of room, with %s free on the disk holding "+
			"%s when it began; what it had written is removed, so make room or name a "+
			"directory on another disk: %v", free, e.Dir, e.err)
	}
	var leaves string
	if e.Leaves > 0 {
		leaves = fmt.Sprintf(", %s of it to stay free because this node writes to that disk too",
			sizeWords(e.Leaves))
	}
	return fmt.Sprintf("backup: the disk holding %s has %s free and this backup needs %s%s; make "+
		"room there, or name a directory on another disk", e.Dir, free, needs, leaves)
}

func (e *NoRoomError) Unwrap() error { return e.err }

// Sizes is Needs and Free in words a person reads: whole mebibytes, Needs
// rounded up and Free down, so a disk a byte short never reads as having what
// it needs.
func (e *NoRoomError) Sizes() (needs, free string) {
	return sizeWords(wholeMiB(e.Needs + 1<<20 - 1)), sizeWords(wholeMiB(e.Free))
}

// wholeMiB is n in whole mebibytes, rounded down.
func wholeMiB(n int64) int64 { return n >> 20 << 20 }

// disk is the one a backup goes to: what [Service.measure] made of it, then the
// running backup's draw on it.
type disk struct {
	// dir is the backup's directory.
	dir string

	// needs is what the disk must have free and free what it had, measured
	// before a byte was copied.
	needs, free int64

	// leave is what the backup may not take: [nodeReserve] on a disk the node
	// writes to itself, and nothing on any other, where a full disk costs the
	// backup alone.
	leave int64

	// read measures what a directory's disk has free ([machine.FreeBytes]), and
	// same whether two directories share one ([machine.SameVolume]).
	read func(dir string) (int64, error)
	same func(a, b string) bool

	mu sync.Mutex
	// unread is how much was written since the disk was last read.
	unread int64
}

// measure weighs a backup into dir against the disks it draws on, and refuses
// one with no room for it ([NoRoomError]) before anything is pinned or copied:
// see "The disk it goes to" in the package doc.
//
// EACH DATABASE'S OWN DISK is weighed for the log its copy holds back there
// ([store.DB.CopyHoldsBack]), nothing on a node that has copied nothing yet;
// where it is the backup's disk too, the two are weighed together.
func (s *Service) measure(ctx context.Context, dir string, files held, last lastBackup) (*disk, error) {
	d := &disk{dir: dir, read: s.volumeFree, same: s.sameVolume, unread: reserveEvery}
	if s.streamDir != "" && s.sameVolume(dir, s.streamDir) {
		d.leave = nodeReserve
	}
	for _, db := range files.all() {
		info, err := os.Stat(db.Path())
		if err != nil {
			return nil, fmt.Errorf("backup: measure %s: %w", db.Path(), err)
		}
		// THE FILE'S SIZE IS THE MOST ITS COPY TAKES: a copy is compact.
		d.needs += info.Size()
		holds, live := db.CopyHoldsBack(info.Size()), filepath.Dir(db.Path())
		if s.sameVolume(dir, live) {
			d.leave = nodeReserve
			d.needs += holds
			continue
		}
		if holds == 0 {
			continue
		}
		free, err := s.volumeFree(live)
		if err != nil {
			return nil, fmt.Errorf("backup: %w", err)
		}
		if free < holds {
			return nil, &NoRoomError{Dir: live, Database: db.Path(), Needs: holds, Free: free}
		}
	}
	objects, err := s.objectWrites(ctx, files.replicated, last.objects, dir)
	if err != nil {
		return nil, err
	}
	streams, err := s.streamWrites(ctx, last.streams)
	if err != nil {
		return nil, err
	}
	d.needs += objects + streams + d.leave
	if d.free, err = s.volumeFree(dir); err != nil {
		return nil, fmt.Errorf("backup: %w", err)
	}
	if d.free < d.needs {
		return nil, &NoRoomError{Dir: dir, Needs: d.needs, Leaves: d.leave, Free: d.free}
	}
	return d, nil
}

// objectWrites is how many bytes of objects a backup into dir writes: every
// object the live rows name but the ones it links from the last backup's
// objects directory, which take no room. Nothing where they ride a stream.
//
// WALKED, never the two backups' sizes compared: a company that replaced half
// its files keeps its size and still has that half to write.
func (s *Service) objectWrites(ctx context.Context, live *store.DB, last, dir string) (int64, error) {
	if live == nil || s.objects == nil || s.objects.Stream != "" {
		return 0, nil
	}
	required, err := s.requiredTables()
	if err != nil {
		return 0, err
	}
	links, err := linksInto(last, dir)
	if err != nil {
		return 0, err
	}
	var bytes int64
	for next := objectsNamed(live, required, nil); ; {
		ref, ok, err := next(ctx)
		if err != nil {
			return 0, err
		}
		if !ok {
			return bytes, nil
		}
		if links {
			held, err := os.Lstat(filepath.Join(last, filepath.FromSlash(ref.Object.Key.Name())))
			if err == nil && held.Size() == ref.Object.Size {
				continue
			}
		}
		bytes += ref.Object.Size
	}
}

// linksInto reports whether the last backup's objects can be linked into dir
// rather than copied, asked by linking their index: two directories may share a
// disk and still refuse a link between them, as two btrfs subvolumes do.
func linksInto(last, dir string) (bool, error) {
	if last == "" {
		return false, nil
	}
	probe := filepath.Join(dir, "."+ObjectIndexName)
	if err := os.Link(filepath.Join(last, ObjectIndexName), probe); err != nil {
		return false, nil //nolint:nilerr // A refused link is the answer: every object is copied.
	}
	if err := os.Remove(probe); err != nil {
		return false, fmt.Errorf("backup: remove %s: %w", probe, err)
	}
	return true, nil
}

// streamWrites is what the stream snapshots are expected to take: what each
// stream stores now, at the rate its snapshot in the last backup shrank by.
//
// A STREAM THE LAST BACKUP DOES NOT HOLD IS NOT COUNTED. The broker compresses
// what it sends, a log of JSON to a fraction and a bucket of pictures not at
// all, and only a snapshot shows which: counted whole, a first backup that fits
// several times over is refused.
func (s *Service) streamWrites(ctx context.Context, last []StreamArtifact) (int64, error) {
	if s.conn == nil || len(last) == 0 {
		return 0, nil
	}
	js, err := s.api.Client(s.conn)
	if err != nil {
		return 0, fmt.Errorf("backup: reach the JetStream API: %w", err)
	}
	var bytes int64
	for _, was := range last {
		var stored struct {
			Bytes uint64 `json:"bytes"`
		}
		if err := json.Unmarshal(was.State, &stored); err != nil || stored.Bytes == 0 {
			continue
		}
		stream, err := jsprovision.ReadWith(ctx, s.timing, func(ctx context.Context) (jetstream.Stream, error) {
			return js.Stream(ctx, was.Name)
		}, nil)
		if errors.Is(err, jetstream.ErrStreamNotFound) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("backup: measure %s: %w", was.Name, err)
		}
		// ROUNDED, so a stream nothing was added to since weighs what its last
		// snapshot took, to the byte.
		bytes += int64(math.Round(float64(stream.CachedInfo().State.Bytes) *
			(float64(was.Bytes) / float64(stored.Bytes))))
	}
	return bytes, nil
}

// spend says whether the backup may write n more bytes, and refuses them
// ([errReserve]) once the disk is down to what the node must be left with.
func (d *disk) spend(n int) error {
	if d.leave == 0 {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.unread += int64(n); d.unread < reserveEvery {
		return nil
	}
	d.unread = 0
	free, err := d.read(d.dir)
	if err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	if free < d.leave {
		return fmt.Errorf("%w holding %s: %s free, and %s stays free there", errReserve, d.dir,
			sizeWords(wholeMiB(free)), sizeWords(d.leave))
	}
	return nil
}

// ranOut is a backup's failure, told as [NoRoomError] where a disk filled under
// it or it came to the node's reserve, with what it wrote removed.
func (d *disk) ranOut(err error) error {
	short := errors.Is(err, errReserve) || errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT)
	if !short {
		return err
	}
	told := &NoRoomError{Dir: d.dir, Leaves: d.leave, Free: d.free, err: errors.Join(err, removeParts(d.dir))}
	var copying *store.CopyRefusedError
	if errors.As(err, &copying) {
		told.Temporary = slices.ContainsFunc(copying.Temporary,
			func(temporary string) bool { return !d.same(d.dir, temporary) })
	}
	return told
}

// removeParts removes what a backup writes into dir, BY NAME: [emptyDir] found
// the directory empty, and anything else in it since is somebody else's.
func removeParts(dir string) error {
	var failed error
	for _, name := range storeFileNames {
		failed = errors.Join(failed, store.RemoveCopy(filepath.Join(dir, name)))
	}
	for _, name := range []string{streamDirName, objectsDirName, ManifestName + manifestPartSuffix} {
		failed = errors.Join(failed, os.RemoveAll(filepath.Join(dir, name)))
	}
	return failed
}
