package sandbox

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/flock"
	"github.com/crewlet/crewlet/internal/hostbox"
)

// keptDir is the directory beneath the box root holding this host's record of
// its kept boxes, a file each, named for its box; keptLock the lock every write
// of one is made under, keptBegan when the directory was made, and keptExt what a
// record's name ends in.
const (
	keptDir   = "kept"
	keptLock  = "lock"
	keptBegan = "began"
	keptExt   = ".json"
)

// keptLockPoll is how often a held lock is tried again: under the few
// milliseconds an fsync takes on an SSD, so a waiter is let in about as soon as
// the holder is done, and each try is one open and one flock.
const keptLockPoll = 5 * time.Millisecond

// keptLockWait is how long one write waits for the lock. The longest hold is
// one record read, compared, renamed into place and synced, milliseconds on a
// working disk, so five seconds outlasts a queue of them behind a disk stalled
// for a second; past it the disk or the holder is stuck, and a launch is better
// in a new box than held. An ending, which would delete its turn's work, tries
// again ([recordKept]).
const keptLockWait = 5 * time.Second

// errNotKeptRecord is a file among the records whose content is none: cut, not
// this engine's, or another box's. Told from a file that could not be read,
// which says nothing of its box.
var errNotKeptRecord = errors.New("not a kept box's record")

// KeptFiles is this host's record of the boxes it keeps after their turn
// ([NodeKeptBoxes]), in files under the box root, beside the boxes: whoever has
// the boxes has their records, whatever became of the node's database, which a
// node holding no data deletes at every start (ADR-0204).
//
// WHO HAS TO AGREE ON IT: this host alone, whichever engine process runs on it,
// as only this host reaches the boxes. Not inside a box's own directory: why a
// box went outlives it ([KeptBox.Gone]), and a container box's home is all its
// run can write, so none writes its own record.
//
// Every write is whole, synced and under one lock, so a take stays one
// compare-and-swap across engine processes; a read takes no lock.
type KeptFiles struct {
	dir    string
	engine EngineID
	// sync makes the names in a directory durable: [hostbox.SyncRoot].
	sync func(*os.Root) error
}

var _ NodeKeptBoxes = (*KeptFiles)(nil)

// NewKeptFiles is the record of the boxes engine keeps under [BoxRoot] of stateDir.
// Nothing is made on disk before the first keep.
func NewKeptFiles(stateDir string, engine EngineID) (*KeptFiles, error) {
	root, err := absBoxRoot(stateDir)
	if err != nil {
		return nil, err
	}
	return &KeptFiles{dir: filepath.Join(root, keptDir), engine: engine, sync: hostbox.SyncRoot}, nil
}

// Began implements [NodeKeptBoxes]: the instant written beside the records as
// their directory was made, which goes only with the box root. One missing or not
// readable as an instant is not known, never none: the directory says a box was
// kept here.
func (k *KeptFiles) Began(context.Context) (at time.Time, ever bool, err error) {
	dir, err := os.OpenRoot(k.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, false, nil
	}
	var raw []byte
	if err == nil {
		defer func() { _ = dir.Close() }()
		raw, err = readRegular(dir, keptBegan)
	}
	switch {
	case absent(err), errors.Is(err, ErrNotRegularFile), errors.Is(err, errRecordOversized):
		return time.Time{}, true, nil
	case err != nil:
		return time.Time{}, false, fmt.Errorf("sandbox: reading when the kept boxes' records %s began: %w", k.dir, err)
	}
	at, err = time.Parse(time.RFC3339Nano, string(raw))
	if err != nil {
		return time.Time{}, true, nil //nolint:nilerr // NO INSTANT, as a file cut or not this engine's.
	}
	return at, true, nil
}

// begin writes when the records began, as their directory is made and never
// again: written later, it would call every box kept before it gone. One not
// written fails no keep, as it decides only which words a turn is told.
func (k *KeptFiles) begin(ctx context.Context, dir *os.Root) {
	if err := replaceIn(dir, keptBegan, []byte(time.Now().UTC().Format(time.RFC3339Nano))); err != nil {
		log.WarnContext(ctx, "sandbox_kept_began_unwritten", "path", filepath.Join(k.dir, keptBegan),
			"error", err.Error(), "detail", "a next turn whose last box was on a volume since replaced is told "+
				"it was not kept rather than gone")
	}
}

// Keep implements [KeptBoxes].
func (k *KeptFiles) Keep(ctx context.Context, box KeptBox) error {
	if err := checkBoxID(box.Box); err != nil {
		return err
	}
	engine, err := k.engine.id()
	if err != nil {
		return fmt.Errorf("sandbox: recording kept box %s: %w", box.Box, err)
	}
	box.Engine = engine
	made, err := k.make(ctx)
	if err != nil {
		return fmt.Errorf("sandbox: making the kept boxes' records %s: %w", k.dir, err)
	}
	err = k.locked(ctx, func(dir *os.Root) error {
		if made {
			k.begin(ctx, dir)
		}
		return k.write(ctx, dir, box)
	})
	if err != nil {
		return fmt.Errorf("sandbox: recording kept box %s under %s: %w", box.Box, k.dir, err)
	}
	return nil
}

// Take implements [KeptBoxes]: the record read, judged and replaced under the
// lock, so of any number of takers one wins. Where it takes nothing the record
// says why: its own reason, else another turn's take, or not kept where a
// release removed it. A take by's own earlier launch made is taken back.
func (k *KeptFiles) Take(ctx context.Context, kept KeptBox, by, handed string) (executorkeep.BoxLoss, error) {
	box := kept.Box
	if err := checkBoxID(box); err != nil {
		return "", err
	}
	var lost executorkeep.BoxLoss
	err := k.locked(ctx, func(dir *os.Root) error {
		r, err := readKept(dir, box)
		switch {
		case absent(err), errors.Is(err, errNotKeptRecord):
			lost = executorkeep.BoxUnkept
			return nil
		case err != nil:
			return err
		case r.Turn != kept.Turn || !r.WaitsFor(by) || r.newer() || r.Handed != kept.Handed || r.Cut != kept.Cut:
			lost = cmp.Or(r.Gone, executorkeep.BoxTaken)
			return nil
		}
		r.TakenBy, r.Handed, r.Cut = by, handed, r.Cut+1
		return k.write(ctx, dir, r)
	})
	switch {
	case absent(err):
		return executorkeep.BoxUnkept, nil // NO BOX WAS EVER KEPT HERE
	case err != nil:
		return "", fmt.Errorf("sandbox: taking kept box %s under %s: %w", box, k.dir, err)
	}
	return lost, nil
}

// Return writes back over read's record where it is still as read: see [KeptBoxes].
func (k *KeptFiles) Return(ctx context.Context, read, back KeptBox) error {
	if err := checkBoxID(read.Box); err != nil {
		return err
	}
	return k.locked(ctx, func(dir *os.Root) error {
		switch r, err := readKept(dir, read.Box); {
		case err != nil:
			return err
		case !r.asRead(read):
			return fmt.Errorf("%w: box %s", errNotTaken, read.Box)
		}
		return k.write(ctx, dir, back)
	})
}

// Change rewrites the record of box, which by took: see [KeptBoxes].
func (k *KeptFiles) Change(ctx context.Context, read KeptBox, change func(*KeptBox)) error {
	if err := checkBoxID(read.Box); err != nil {
		return err
	}
	return k.locked(ctx, func(dir *os.Root) error {
		r, err := readKept(dir, read.Box)
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: box %s", errNotTaken, read.Box)
		}
		if err != nil {
			return err
		}
		r, landed, err := r.changedFrom(read, change)
		if err != nil || landed {
			return err
		}
		return k.write(ctx, dir, r)
	})
}

// unreadRecords is a list short of the records of boxes, which are there and did not read.
type unreadRecords struct {
	boxes []string
	err   error
}

func (u *unreadRecords) Error() string { return u.err.Error() }
func (u *unreadRecords) Unwrap() error { return u.err }

// unreadOf is err, of a list, where the record it is short of may be box's.
func unreadOf(err error, box string) error {
	if short, ok := errors.AsType[*unreadRecords](err); ok && !slices.Contains(short.boxes, box) {
		return nil
	}
	return err
}

// List implements [KeptBoxes]. A record that cannot be read fails it, since its
// box may be kept: no sweep reclaims on an answer short of one. The others are answered
// with the error, or one bad file would end every launch of the node. A file that
// holds no record names no kept box, and is left out for [KeptFiles.Tidy]:
// failing on it would stop every eviction of this host for as long as it lay
// there.
//
// ANOTHER ENGINE'S ARE LEFT OUT ([EngineID]): whether its conversation goes on is
// in records this one cannot read, and a box nothing here names is deleted.
func (k *KeptFiles) List(context.Context) ([]KeptBox, error) {
	engine, err := k.engine.id()
	if err != nil {
		return nil, fmt.Errorf("sandbox: reading this host's kept boxes: %w", err)
	}
	var out []KeptBox
	var short unreadRecords
	err = k.each(func(dir *os.Root, name string) error {
		id, ok := strings.CutSuffix(name, keptExt)
		if !ok {
			return nil
		}
		r, readErr := readKept(dir, id)
		switch {
		case absent(readErr), errors.Is(readErr, errNotKeptRecord): // forgotten since the listing, or none
		case readErr != nil:
			short.boxes, short.err = append(short.boxes, id), errors.Join(short.err, fmt.Errorf("the record %s: %w", name, readErr))
		case r.Engine == engine:
			out = append(out, r)
		}
		return nil
	})
	if err == nil && short.err != nil {
		err = &short
	}
	if err != nil {
		return out, fmt.Errorf("sandbox: reading this host's kept boxes under %s: %w", k.dir, err)
	}
	return out, nil
}

// Forget implements [KeptBoxes].
func (k *KeptFiles) Forget(ctx context.Context, box KeptBox) error {
	if err := checkBoxID(box.Box); err != nil {
		return err
	}
	err := k.locked(ctx, func(dir *os.Root) error {
		if err := dir.Remove(box.Box + keptExt); err != nil {
			return err
		}
		k.settle(ctx, dir)
		return nil
	})
	if err != nil && !absent(err) {
		return fmt.Errorf("sandbox: forgetting kept box %s under %s: %w", box.Box, k.dir, err)
	}
	return nil
}

// Tidy implements [NodeKeptBoxes]: it removes each file that holds no record,
// whose box no reader takes for kept, and each write a crash cut before its
// rename. Judged again under the lock, where no write is under way, so a file
// replaced since it was listed stays.
func (k *KeptFiles) Tidy(ctx context.Context) error {
	var stray []string
	err := k.each(func(dir *os.Root, name string) error {
		if strayKept(dir, name) != nil {
			stray = append(stray, name)
		}
		return nil
	})
	if err == nil && len(stray) > 0 {
		err = k.locked(ctx, func(dir *os.Root) error {
			var failed error
			for _, name := range stray {
				why := strayKept(dir, name)
				if why == nil {
					continue
				}
				if undone := dir.RemoveAll(name); undone != nil {
					failed = errors.Join(failed, undone)
					continue
				}
				log.WarnContext(ctx, "sandbox_kept_record_removed", "path", filepath.Join(k.dir, name),
					"error", why.Error(), "detail", "it named no kept box, so a box it was written for is "+
						"reclaimed and its conversation's next turn starts in a new one")
			}
			k.settle(ctx, dir)
			return failed
		})
	}
	if err != nil {
		return fmt.Errorf("sandbox: tidying the kept boxes' records under %s: %w", k.dir, err)
	}
	return nil
}

// strayKept is why name, among the records, is neither a record nor a file this
// engine keeps there, nil for one that is, or that cannot be read now.
func strayKept(dir *os.Root, name string) error {
	if hostbox.Staged(name) {
		if _, err := dir.Lstat(name); absent(err) {
			return nil // RENAMED INTO PLACE since it was listed: no write was cut
		}
		return errors.New("a write of a record that never finished")
	}
	if id, ok := strings.CutSuffix(name, keptExt); ok {
		if _, err := readKept(dir, id); errors.Is(err, errNotKeptRecord) {
			return err
		}
	}
	return nil
}

// each hands do every name among the records; none where no box was ever kept.
func (k *KeptFiles) each(do func(dir *os.Root, name string) error) error {
	dir, err := os.OpenRoot(k.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	entries, err := fs.ReadDir(dir.FS(), ".")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := do(dir, entry.Name()); err != nil {
			return err
		}
	}
	return nil
}

// make makes the records' directory and reports whether this call did, its name
// synced into the box root: a record synced in a directory a power cut forgets is
// forgotten with it.
func (k *KeptFiles) make(ctx context.Context) (bool, error) {
	root := filepath.Dir(k.dir)
	if err := os.MkdirAll(root, hostbox.DirMode); err != nil {
		return false, err
	}
	if err := os.Mkdir(k.dir, hostbox.DirMode); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return false, nil
		}
		return false, err
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return false, err
	}
	defer func() { _ = dir.Close() }()
	k.settle(ctx, dir)
	return true, nil
}

// locked runs do over the records under their lock, waited for as long as
// [keptLockWait]; [fs.ErrNotExist] where no box was ever kept.
func (k *KeptFiles) locked(ctx context.Context, do func(dir *os.Root) error) error {
	dir, err := os.OpenRoot(k.dir)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	lock, err := k.hold(ctx)
	if err != nil {
		return err
	}
	defer lock.Release()
	return do(dir)
}

// hold takes the records' lock. An flock excludes two takers of one process as
// it does two processes', so it is the only lock there is.
func (k *KeptFiles) hold(ctx context.Context) (*flock.Lock, error) {
	bound := time.NewTimer(keptLockWait)
	defer bound.Stop()
	again := time.NewTicker(keptLockPoll)
	defer again.Stop()
	for {
		lock, err := flock.Try(filepath.Join(k.dir, keptLock))
		if err == nil || !errors.Is(err, flock.ErrHeld) {
			return lock, err
		}
		select {
		case <-ctx.Done():
			return nil, errors.Join(ctx.Err(), err)
		case <-bound.C:
			return nil, fmt.Errorf("still locked after %s: %w", keptLockWait, err)
		case <-again.C:
		}
	}
}

// readKept is box id's record among the records: [fs.ErrNotExist] for none,
// [errNotKeptRecord] for a file that holds none, any other error a file that
// could not be read. A key this build does not know is ignored.
func readKept(dir *os.Root, id string) (KeptBox, error) {
	raw, err := readRegular(dir, id+keptExt)
	switch {
	case errors.Is(err, ErrNotRegularFile), errors.Is(err, errRecordOversized):
		return KeptBox{}, fmt.Errorf("%w: %w", errNotKeptRecord, err)
	case err != nil:
		return KeptBox{}, err
	}
	var r KeptBox
	if err := json.Unmarshal(raw, &r); err != nil {
		return KeptBox{}, fmt.Errorf("%w: %w", errNotKeptRecord, err)
	}
	if r.Box != id || r.Turn == "" {
		return KeptBox{}, fmt.Errorf("%w: it names box %q of turn %q", errNotKeptRecord, r.Box, r.Turn)
	}
	return r, nil
}

// write writes r's record whole, over any of the same box, and makes it durable
// ([KeptFiles.settle]).
func (k *KeptFiles) write(ctx context.Context, dir *os.Root, r KeptBox) error {
	r.Version = keptRecordVersion
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := replaceIn(dir, r.Box+keptExt, raw); err != nil {
		return err
	}
	k.settle(ctx, dir)
	return nil
}

// settle makes the names in dir durable: a rename or a removal is on disk only
// once its directory is. A FAILURE IS SAID, NEVER ANSWERED: the change landed,
// every reader sees it, and a caller told it did not would reclaim a box whose
// record stands, or start fresh beside a box recorded as its own.
func (k *KeptFiles) settle(ctx context.Context, dir *os.Root) {
	if err := k.sync(dir); err != nil {
		log.WarnContext(ctx, "sandbox_kept_record_unsynced", "path", dir.Name(), "error", err.Error(),
			"detail", "the kept boxes' records are as written, and a power cut now could undo the last change")
	}
}
