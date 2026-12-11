package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/flock"
	"github.com/crewlet/crewlet/internal/sandbox/homecache"
)

// A kept box sealed to move, the local cells' half (ADR-0204; boxarchive.go has
// the format, boxrestore.go the coordinator's half): a kept box's home sealed,
// and a new box made with a sealed home restored into it.

// homeRecord is the box's record of the cached home its home was copied from,
// its key, written once the copy is in, before anything else writes the home:
// its change time is what a seal holds the home's files to ([heldAgainst]).
const homeRecord = "home"

// restoreLimits bound what one sealed box may write to the node's disk: its
// bytes, what one new box takes at most ([keptFreeFloor]); and its entries, the
// count at which their tar headers and first blocks alone, a KiB each, reach
// those bytes.
var restoreLimits = untarLimits{Entries: int(keptFreeFloor >> 10), Bytes: keptFreeFloor}

// restoring is the directory beneath the backend's root a restore stages a
// sealed home in, one directory per turn, each beside the lock its restore
// holds ([Local.sweepStaging]).
const restoring = "restoring"

// recordHome writes the cached home box's home was copied from to its records
// ([homeRecord]). One not written is said and seals the box whole.
func recordHome(layout boxLayout, key homecache.Key) {
	if err := writeRecord(layout, homeRecord, []byte(key)); err != nil {
		localLog.Warn("local_sandbox_home_unrecorded", "sandbox_id", layout.id, "error", err.Error(),
			"detail", "a box whose cached home is not recorded is sealed whole")
	}
}

// SealBox writes kept box id's home onto w as its archive: held against the
// cached home its home was copied from where this node still holds that home's
// tree (held from collection while it is read), else whole. The box is left
// as it is.
func (l *Local) SealBox(ctx context.Context, id string, w io.Writer) (SealedHome, error) {
	layout, err := l.layout(id)
	if err != nil {
		return SealedHome{}, err
	}
	if l.opts.Home != "" {
		return SealedHome{}, localErrorf("local sandbox: a box at a fixed home is sealed by none")
	}
	if !l.HoldsBox(id) {
		return SealedHome{}, boxGone{localErrorf("box %q's home is gone from this host", id)}
	}
	base, release, err := l.heldBase(ctx, layout)
	if err != nil {
		return SealedHome{}, err
	}
	defer release()
	head, end, err := makeBoxArchive(ctx, w, layout.home(), base)
	if err != nil {
		return SealedHome{}, err
	}
	return SealedHome{Base: head.Base, BaseKey: head.BaseKey, End: end}, nil
}

// heldBase is the cached home box layout's home was copied from, held until
// release, nil where it records none or this node holds its tree no more.
func (l *Local) heldBase(ctx context.Context, layout boxLayout) (*heldAgainst, func(), error) {
	none := func() {}
	key, since, recorded := recordedHome(layout)
	if l.opts.Placement != Container || !recorded {
		return nil, none, nil
	}
	cache, err := l.homeCache()
	if err != nil {
		localLog.Warn("local_sandbox_homes_unread", "sandbox_id", layout.id, "error", err.Error(),
			"detail", "the box is sealed whole")
		//nolint:nilerr // A CACHE THAT CANNOT ANSWER SEALS WHOLE, as CreateProvisioned creates without it.
		return nil, none, nil
	}
	dir, release, held, err := cache.Hold(ctx, key)
	switch {
	case err != nil:
		return nil, none, fmt.Errorf("sandbox: holding the cached home box %s started from: %w", layout.id, err)
	case !held:
		return nil, none, nil
	}
	return &heldAgainst{dir: dir, key: string(key), since: since}, release, nil
}

// recordedHome is the cached home layout's box records it was copied from and
// when that record was written ([homeRecord]), false where it records none.
func recordedHome(layout boxLayout) (homecache.Key, unix.Timespec, bool) {
	raw, err := readRecord(layout, homeRecord)
	var st unix.Stat_t
	if err != nil || unix.Lstat(filepath.Join(layout.records(), homeRecord), &st) != nil {
		return "", unix.Timespec{}, false
	}
	return homecache.Key(raw), st.Ctim, true
}

// RestoreBox makes a new box for spec whose home is the one archive holds,
// sealed under row: where row is a delta, its cached home provisioned first
// (steps, as [Local.SetupKey] takes them), which must be the one row is held
// against ([ErrBoxBaseMismatch]); then archive staged beneath this backend's
// root and authenticated to its end ([untarBox]) and merged over the home
// ([mergeHome]), deletions included. A failure removes the box. The box
// records its setup as [Local.CreateProvisioned]'s does.
func (l *Local) RestoreBox(ctx context.Context, spec Spec, steps []SetupStep, row executorkeep.BoxArchiveRow,
	archive io.Reader) (Sandbox, error) {

	switch {
	case l.opts.Home != "":
		return nil, localErrorf("local sandbox: a box at a fixed home restores no sealed box")
	case row.Base == executorkeep.BoxBaseDelta && (l.opts.Placement != Container || len(steps) == 0):
		return nil, fmt.Errorf("%w: this cell makes no cached home", ErrBoxBaseMismatch)
	case !filepath.IsLocal(row.Turn) || filepath.Base(row.Turn) != row.Turn:
		return nil, localErrorf("local sandbox: %q is not a turn a staging directory is named by", row.Turn)
	}
	l.sweepStaging()
	staging, release, err := l.stage(row.Turn)
	if err != nil {
		return nil, err
	}
	defer release()
	box, err := l.create(ctx, spec, createOptions{fill: func(layout boxLayout) error {
		if row.Base == executorkeep.BoxBaseDelta {
			cached, key, provisionErr := l.provisionHome(ctx, spec, steps, layout.home())
			if provisionErr != nil {
				return provisionErr
			}
			if cached == 0 || string(key) != row.BaseKey {
				return fmt.Errorf("%w: it holds %q, the sealed box %q", ErrBoxBaseMismatch, key, row.BaseKey)
			}
			// THE RECORD BEFORE THE MERGE: what the merge writes is changed
			// since, so the next seal holds it.
			recordHome(layout, key)
		}
		return l.restoreHome(ctx, staging, layout, row, archive)
	}})
	if err != nil {
		return nil, err
	}
	if layout, lerr := l.layout(box.ID()); lerr == nil {
		l.recordSetup(ctx, layout, spec, steps)
	}
	return box, nil
}

// restoreHome stages archive in staging and merges it over layout's home.
func (l *Local) restoreHome(ctx context.Context, staging string, layout boxLayout, row executorkeep.BoxArchiveRow,
	archive io.Reader) error {

	stage, err := os.OpenRoot(staging)
	if err != nil {
		return err
	}
	defer func() { _ = stage.Close() }()
	got, err := untarBox(ctx, stage, archive, restoreLimits)
	if err != nil {
		return err
	}
	if got.Head.Base != row.Base || got.Head.BaseKey != row.BaseKey {
		return fmt.Errorf("%w: its head says a %q base %q, its row a %q base %q", errUntarRefused,
			got.Head.Base, got.Head.BaseKey, row.Base, row.BaseKey)
	}
	root, err := os.OpenRoot(l.root)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	from, err := filepath.Rel(l.root, filepath.Join(staging, boxHomeDir))
	if err != nil {
		return err
	}
	to, err := filepath.Rel(l.root, layout.home())
	if err != nil {
		return err
	}
	if _, err = root.Lstat(from); errors.Is(err, fs.ErrNotExist) {
		from = "" // A HOME HOLDING NOTHING THE CACHE DID NOT: deletions alone
	} else if err != nil {
		return err
	}
	return mergeHome(ctx, root, from, to, got.End.Deleted)
}

// stage makes turn's staging directory beneath the backend's root, holding its
// lock until release, which removes both: a second restore of the same turn on
// this node at once is refused.
func (l *Local) stage(turn string) (string, func(), error) {
	dir := filepath.Join(l.root, restoring)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, fmt.Errorf("sandbox: making %s: %w", dir, err)
	}
	lock, err := flock.Try(filepath.Join(dir, turn+".lock"))
	if err != nil {
		return "", nil, fmt.Errorf("sandbox: staging turn %s's sealed box: %w", turn, err)
	}
	staging := filepath.Join(dir, turn)
	removeStaged := func() {
		if removeErr := removeStaging(staging); removeErr != nil {
			localLog.Warn("local_sandbox_staging_unremoved", "path", staging, "error", removeErr.Error(),
				"detail", "the next sweep removes it")
		}
	}
	removeStaged()
	if err = os.Mkdir(staging, 0o700); err != nil {
		lock.Release()
		return "", nil, fmt.Errorf("sandbox: making %s: %w", staging, err)
	}
	return staging, func() {
		removeStaged()
		removeLock(lock, filepath.Join(dir, turn+".lock"))
	}, nil
}

// sweepStaging removes every staging directory no restore holds the lock of:
// one a restore that ended with its process left, found by every restore and
// at every collection of the node's cached homes, which runs at boot.
func (l *Local) sweepStaging() {
	dir := filepath.Join(l.root, restoring)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		lock, err := flock.Try(filepath.Join(dir, e.Name()+".lock"))
		if err != nil {
			continue // held: a restore runs, or the lock cannot be read
		}
		if err := removeStaging(filepath.Join(dir, e.Name())); err != nil {
			localLog.Warn("local_sandbox_staging_unremoved", "path", e.Name(), "error", err.Error())
		}
		removeLock(lock, filepath.Join(dir, e.Name()+".lock"))
	}
}

// removeLock removes a held staging lock's file, then releases it: a restore
// opening the path after the removal locks a file of its own, and one that
// opened it before finds it held, so no lock file outlives its restore.
func removeLock(lock *flock.Lock, path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		localLog.Warn("local_sandbox_staging_unremoved", "path", path, "error", err.Error())
	}
	lock.Release()
}

// removeStaging removes a staging directory, opening every directory within it
// that the archive left without write permission; one already gone is no
// error.
func removeStaging(staging string) error {
	parent, err := os.OpenRoot(filepath.Dir(staging))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	defer func() { _ = parent.Close() }()
	return removeTree(parent, filepath.Base(staging))
}
