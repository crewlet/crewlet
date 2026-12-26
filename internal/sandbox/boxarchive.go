package sandbox

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
)

// A KEPT BOX SEALED TO MOVE (ADR-0204; docs/concepts/code-sandbox.md, "A box
// sealed to move"): where a node evicts a kept box, its home is sealed into one
// object the executor log names, and its conversation's next turn, on whichever
// node it runs, makes a new box of the same setup and restores the home into it.
// Only the home moves: what the turn wrote outside it went with the container,
// as it does when a kept box's container is made again. This file is the
// archive's format and its make; boxuntar.go is its restore's first half, and
// boxrestore.go the coordinator's.

// BoxArchives is the fleet's sealed boxes as the sandbox reaches them: the
// executor log's rows (executordomain's [executorkeep.BoxArchiveRow]) and the
// object store's sealed objects (executordomain.SessionStore's PutBox and
// OpenBox). The engine's; nil seals no box.
type BoxArchives interface {
	// Sealing is the seat budget a sealed box is named under, or off, why the
	// company seals and restores none ([executorkeep.BoxArchiveOff]). THREE
	// ANSWERS: an error is one that could not be had, or that a rolling upgrade
	// holds back, and says nothing of whether boxes are sealed.
	Sealing(ctx context.Context) (budget int64, off string, err error)

	// Put seals archive into a new object for handle's turn as it streams. Past
	// [executorkeep.BoxArchiveMaxBytes] sealed it is [ErrBoxArchiveTooLarge].
	Put(ctx context.Context, handle, turn string, archive io.ReadCloser) (objstore.Object, error)

	// Name names row's sealed box on the log under budget, asked again under one
	// operation however often. nil is a name known to stand and [ErrBoxNameRefused]
	// one no log takes, now or later; what came of any other is Naming's to say.
	Name(ctx context.Context, row executorkeep.BoxArchiveRow, budget int64) error

	// Naming is what came of naming row's box, as the log stands now.
	Naming(ctx context.Context, row executorkeep.BoxArchiveRow) (executorkeep.BoxNaming, error)

	// Read is the sealed box turn left, `linearizable`; [ErrNoBoxArchive]
	// where none is named.
	Read(ctx context.Context, handle, turn string) (executorkeep.BoxArchiveRow, error)

	// Take records by as the turn restoring row's box, from the turn row says holds
	// it, which by's launch judged over: [ErrBoxArchiveTaken] where it may not yet,
	// another having taken it since, [ErrNoBoxArchive] where the row is gone.
	Take(ctx context.Context, row executorkeep.BoxArchiveRow, by string) error

	// Return gives row's box, as by read it before its take, back to the
	// conversation's next turn, tries counted ([executorkeep.BoxArchiveRow.Tries]).
	// A row by no longer holds, or that changed since by read it where nobody
	// does, is left, and no error.
	Return(ctx context.Context, row executorkeep.BoxArchiveRow, by string, tries int) error

	// Open streams row's archive, authenticated as it is read; provisional
	// until io.EOF. A row whose object is gone is [ErrBoxArchiveMissing], and
	// one that does not open as the row's, [ErrBoxArchiveCorrupt], at the call
	// or at the Read that reaches the fault; a store none of it came from,
	// [ErrBoxArchiveUnanswered].
	Open(ctx context.Context, row executorkeep.BoxArchiveRow) (io.ReadCloser, error)

	// Release takes row off the log, for reason, while the turn row says holds it
	// does. A row already gone is no error, nor is one another turn holds by now.
	Release(ctx context.Context, row executorkeep.BoxArchiveRow, reason executorkeep.BoxRelease) error
}

var (
	// ErrNoBoxArchive is a turn that left no sealed box the log names.
	ErrNoBoxArchive = errors.New("sandbox: the log names no sealed box for the turn")
	// ErrBoxNameRefused is a sealed box the log can name under no try: what the name
	// says is not one it takes.
	ErrBoxNameRefused = errors.New("sandbox: the log can never name the sealed box")
	// ErrBoxArchiveTaken is a sealed box another turn is restoring, or whose
	// taker the log does not hold yet. Both pass: a box another turn's job started
	// in is [ErrNoBoxArchive].
	ErrBoxArchiveTaken = errors.New("sandbox: the sealed box is not this turn's to take now")
	// ErrBoxArchiveMissing is a sealed box whose object is gone.
	ErrBoxArchiveMissing = errors.New("sandbox: the sealed box's object is gone")
	// ErrBoxArchiveCorrupt is a sealed box that does not open as its row's.
	ErrBoxArchiveCorrupt = errors.New("sandbox: the sealed box does not open as its row's")
	// ErrBoxArchiveUnanswered is a sealed box no byte of which came from the object
	// store, which says nothing of the box.
	ErrBoxArchiveUnanswered = errors.New("sandbox: the object store gave none of the sealed box")
	// ErrBoxArchiveTooLarge is a home past [executorkeep.BoxArchiveMaxBytes]
	// sealed.
	ErrBoxArchiveTooLarge = errors.New("sandbox: the box is past the bound a sealed box is held to")
)

// boxArchiveFormat is the format a box's archive is written in, which its
// head names: a restore refuses another.
const boxArchiveFormat = 1

// The archive's entries: its head first, the home's under boxHomeDir, its end
// last, in one gzip'd tar.
const (
	boxHeadName = "crewlet-box/head.json"
	boxEndName  = "crewlet-box/end.json"
	boxHomeDir  = "home"
)

// boxDeletedMaxBytes bounds the paths a delta names as deleted from its
// cached home: past it the archive is the whole home, which names none.
// 16 MiB is some 200,000 paths, a Go module cache emptied; an end that size is
// read whole by the restore, so it is bounded.
const boxDeletedMaxBytes = 16 << 20

// boxMetaMaxBytes bounds the head and the end as a restore reads them: the
// deleted paths' bound and room for the rest.
const boxMetaMaxBytes = boxDeletedMaxBytes + 1<<20

// boxHead is an archive's first entry: its format and what its home is held
// against.
type boxHead struct {
	Format  int                  `json:"format"`
	Base    executorkeep.BoxBase `json:"base"`
	BaseKey string               `json:"base_key,omitempty"`
}

// boxEnd is an archive's last entry: what its home left out and how much it
// holds, counted as written.
type boxEnd struct {
	// Deleted are the paths of the cached home the box no longer holds, in
	// the order a walk meets them, a directory's alone where it went whole.
	Deleted []string `json:"deleted,omitempty"`
	// Sockets, Pipes and Devices are what of the home no archive holds: a
	// restored box makes its own.
	Sockets int `json:"sockets,omitempty"`
	Pipes   int `json:"pipes,omitempty"`
	Devices int `json:"devices,omitempty"`
	// Entries and Bytes are the home's entries and regular-file bytes.
	Entries int   `json:"entries"`
	Bytes   int64 `json:"bytes"`
}

// heldAgainst is the cached home a box's home started from: its tree, its key,
// and since, the change time of the box's record written once the tree was
// copied in ([homeRecord]). A file of the home changed since its copy has a
// change time no earlier: the kernel sets it at every write, rename or chmod,
// and nothing sets it back, whereas a tool may set a file's modification time
// to anything (npm stamps every file 1985).
type heldAgainst struct {
	dir, key string
	since    unix.Timespec
}

// makeBoxArchive writes home, a stopped box's home, onto w as a gzip'd tar of
// [boxHead], the home and [boxEnd]: held against base where it is not nil and
// the paths deleted from it fit [boxDeletedMaxBytes], else whole. A file is
// left out as unchanged only where it is the cached home's in kind,
// permissions, size and time, and its change time is before base.since. The
// home's own temporary files are left out. Nothing is followed: every file is
// read through a root over the home, a link is written as a link, a socket,
// pipe or device counted and left out, and a hard link to a path the archive
// does not hold written as a file. Gzip at its fastest level: the store's bytes
// cost less than the minutes a slower level adds to every make (ADR-0204 has
// the measurement).
func makeBoxArchive(ctx context.Context, w io.Writer, home string, base *heldAgainst) (boxHead, boxEnd, error) {
	var end boxEnd
	head := boxHead{Format: boxArchiveFormat, Base: executorkeep.BoxBaseWhole}
	if base != nil {
		deleted, fits, err := deletedFrom(ctx, home, base.dir)
		if err != nil {
			return head, end, err
		}
		if fits {
			head.Base, head.BaseKey, end.Deleted = executorkeep.BoxBaseDelta, base.key, deleted
		} else {
			base = nil
		}
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return head, end, fmt.Errorf("sandbox: opening the box's home: %w", err)
	}
	defer func() { _ = root.Close() }()
	zw, err := gzip.NewWriterLevel(w, gzip.BestSpeed)
	if err != nil {
		return head, end, err
	}
	tw := tar.NewWriter(zw)
	if err = writeMeta(tw, boxHeadName, head); err != nil {
		return head, end, err
	}
	linked := map[fileID]string{}
	err = filepath.WalkDir(home, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		rel, rerr := filepath.Rel(home, p)
		if rerr != nil || rel == "." {
			return rerr
		}
		if rel == filepath.Base(boxTmp) && d.IsDir() {
			return filepath.SkipDir
		}
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		name := path.Join(boxHomeDir, filepath.ToSlash(rel))
		switch mode := info.Mode(); {
		case mode&fs.ModeSocket != 0:
			end.Sockets++
			return nil
		case mode&fs.ModeNamedPipe != 0:
			end.Pipes++
			return nil
		case mode&(fs.ModeDevice|fs.ModeCharDevice|fs.ModeIrregular) != 0:
			end.Devices++
			return nil
		case !d.IsDir() && base != nil && unchanged(filepath.Join(base.dir, rel), p, info, base.since):
			return nil
		}
		return writeHomeEntry(tw, root, rel, name, info, linked, &end)
	})
	if err != nil {
		return head, end, fmt.Errorf("sandbox: archiving the box's home: %w", err)
	}
	if err = writeMeta(tw, boxEndName, end); err != nil {
		return head, end, err
	}
	if err = tw.Close(); err != nil {
		return head, end, err
	}
	return head, end, zw.Close()
}

// boxTmp is the home's directory of temporary files, which no archive holds.
const boxTmp = ".tmp"

// fileID is a file's device and inode: what two hard links share.
type fileID struct{ dev, ino uint64 }

// writeHomeEntry writes one entry of the home: a directory, a link as its
// target verbatim, a file by its bytes or, where the archive already holds
// another path of it, as a hard link to that path.
func writeHomeEntry(tw *tar.Writer, root *os.Root, rel, name string, info fs.FileInfo,
	linked map[fileID]string, end *boxEnd) error {

	var target string
	if info.Mode()&fs.ModeSymlink != 0 {
		var err error
		if target, err = root.Readlink(rel); err != nil {
			return err
		}
	}
	hdr, err := tar.FileInfoHeader(info, target)
	if err != nil {
		return err
	}
	hdr.Name, hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname = name, 0, 0, "", ""
	if info.IsDir() {
		hdr.Name += "/"
	}
	end.Entries++
	if !info.Mode().IsRegular() {
		return tw.WriteHeader(hdr)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Nlink > 1 {
		id := fileID{dev: uint64(st.Dev), ino: st.Ino} //nolint:gosec,unconvert // Dev is narrower on some platforms
		if first, held := linked[id]; held {
			hdr.Typeflag, hdr.Linkname, hdr.Size = tar.TypeLink, first, 0
			return tw.WriteHeader(hdr)
		}
		linked[id] = name
	}
	if err = tw.WriteHeader(hdr); err != nil {
		return err
	}
	f, err := root.Open(rel)
	if err != nil {
		return err
	}
	n, err := io.CopyN(tw, f, info.Size())
	end.Bytes += n
	return errors.Join(err, f.Close())
}

// unchanged reports whether the home's path p, info, is still the cached
// home's copy: changed no later than since ([heldAgainst]), and the same kind,
// permissions, size and time as the cached path, as a copy keeps them
// (homecache's copyTree), and for a link the same target.
func unchanged(cached, p string, info fs.FileInfo, since unix.Timespec) bool {
	var st unix.Stat_t
	if err := unix.Lstat(p, &st); err != nil || !timespecBefore(st.Ctim, since) {
		return false
	}
	was, err := os.Lstat(cached)
	if err != nil || was.Mode() != info.Mode() || was.Size() != info.Size() || !was.ModTime().Equal(info.ModTime()) {
		return false
	}
	if info.Mode()&fs.ModeSymlink == 0 {
		return true
	}
	a, aerr := os.Readlink(cached)
	b, berr := os.Readlink(p)
	return aerr == nil && berr == nil && a == b
}

// timespecBefore reports whether a is strictly before b: a file changed in the
// same clock tick as the record is counted changed, as it may be.
func timespecBefore(a, b unix.Timespec) bool {
	return a.Sec < b.Sec || a.Sec == b.Sec && a.Nsec < b.Nsec
}

// deletedFrom is every path of base the home no longer holds (a directory's
// alone where it went whole), and false where they pass [boxDeletedMaxBytes].
func deletedFrom(ctx context.Context, home, base string) ([]string, bool, error) {
	var (
		deleted []string
		size    int
	)
	err := filepath.WalkDir(base, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		rel, rerr := filepath.Rel(base, p)
		if rerr != nil || rel == "." {
			return rerr
		}
		if _, lerr := os.Lstat(filepath.Join(home, rel)); !errors.Is(lerr, fs.ErrNotExist) {
			return lerr
		}
		rel = filepath.ToSlash(rel)
		if size += len(rel) + 4; size > boxDeletedMaxBytes {
			return errDeletedPastBound
		}
		deleted = append(deleted, rel)
		if d.IsDir() {
			return filepath.SkipDir
		}
		return nil
	})
	switch {
	case errors.Is(err, errDeletedPastBound):
		return nil, false, nil
	case err != nil:
		return nil, false, fmt.Errorf("sandbox: reading the cached home the box started from: %w", err)
	}
	return deleted, true, nil
}

// errDeletedPastBound ends [deletedFrom]'s walk at its bound.
var errDeletedPastBound = errors.New("the deleted paths pass their bound")

// writeMeta writes v as one JSON entry of the archive.
func writeMeta(tw *tar.Writer, name string, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err = tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o600,
		Size: int64(len(body))}); err != nil {
		return err
	}
	_, err = tw.Write(body)
	return err
}
