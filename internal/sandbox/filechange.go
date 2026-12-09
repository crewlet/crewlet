package sandbox

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// FileChange is what became of a box file between the open a read was made
// from and now ([ChangeOf]): a read that is to stand for the file, or for its
// start, asks it once it has read what it wanted.
type FileChange string

const (
	// FileUnchanged is a file as the open found it: what was read of it is
	// the file as it stood.
	FileUnchanged FileChange = "unchanged"
	// FileAppended is a file grown past the size the open found: what was
	// read, to that size, is the start of a file still being written.
	FileAppended FileChange = "appended"
	// FileChanged is a file shrunk below the size the open found, or written
	// over within it, or a body that cannot tell: what was read may join two
	// versions of the file, so it stands for neither.
	FileChanged FileChange = "changed"
)

// Valid reports whether c is one of the changes a body tells.
func (c FileChange) Valid() bool {
	switch c {
	case FileUnchanged, FileAppended, FileChanged:
		return true
	}
	return false
}

// changeTeller is a body that tells what became of its file since its open.
type changeTeller interface {
	Change() (FileChange, error)
}

// ChangeOf is what became of the file body was opened on ([Sandbox.OpenWhole],
// [Sandbox.OpenRange], [Sandbox.OpenTail], [Sandbox.OpenFile]) since the open.
// A body that cannot tell is [FileChanged]: a read that cannot show it stood
// for one version of a file shows nothing of it. A local box asks the
// descriptor it opened ([hostFile]), its identity, for its size, modification
// time and change time; the change time, which every write and every reset of
// the modification time sets, also catches a same-size rewrite whose
// modification time was put back. What it cannot tell: a process inside the
// box that deliberately truncates and regrows the harness's own output past
// the open's size reads as an append; nothing else cuts a job's streams, since
// the executor's clear before each job start leaves them new files.
func ChangeOf(body io.Reader) (FileChange, error) {
	if t, ok := body.(changeTeller); ok {
		return t.Change()
	}
	return FileChanged, nil
}

// FileIdentity is the open a read was made from, as a box that reads by path
// across requests names it (a remote box: internal/boxproto's
// Box-File-Identity): the file's device and inode, which tell whether a later
// open is of the same file, and its size, modification and change times and
// link count, which tell what became of that file since ([FileIdentity.Change]).
// Absent is a file not there at the open.
type FileIdentity struct {
	Absent       bool
	Dev, Ino     uint64
	Size         int64
	Mtime, Ctime int64
	Nlink        uint64
}

// absentIdentity is [FileIdentity]'s text for a file not there at its open.
const absentIdentity = "absent"

// String is i's text form, which [ParseFileIdentity] reads.
func (i FileIdentity) String() string {
	if i.Absent {
		return absentIdentity
	}
	return fmt.Sprintf("%d.%d.%d.%d.%d.%d", i.Dev, i.Ino, i.Size, i.Mtime, i.Ctime, i.Nlink)
}

// ParseFileIdentity reads [FileIdentity.String]'s form.
func ParseFileIdentity(s string) (FileIdentity, error) {
	if s == absentIdentity {
		return FileIdentity{Absent: true}, nil
	}
	parts := strings.Split(s, ".")
	if len(parts) != 6 {
		return FileIdentity{}, fmt.Errorf("sandbox: a file identity %q is not six numbers", s)
	}
	var i FileIdentity
	var err error
	unsigned := func(p string) uint64 {
		n, perr := strconv.ParseUint(p, 10, 64)
		err = cmp.Or(err, perr)
		return n
	}
	signed := func(p string) int64 {
		n, perr := strconv.ParseInt(p, 10, 64)
		err = cmp.Or(err, perr)
		return n
	}
	i.Dev, i.Ino, i.Size = unsigned(parts[0]), unsigned(parts[1]), signed(parts[2])
	i.Mtime, i.Ctime, i.Nlink = signed(parts[3]), signed(parts[4]), unsigned(parts[5])
	if err != nil || i.Size < 0 {
		return FileIdentity{}, fmt.Errorf("sandbox: a file identity %q is not six numbers", s)
	}
	return i, nil
}

// SameFile reports whether i and now are opens of one file.
func (i FileIdentity) SameFile(now FileIdentity) bool {
	return !i.Absent && !now.Absent && i.Dev == now.Dev && i.Ino == now.Ino
}

// Change is what became of the file i opened, by now, a later look at the
// same file ([FileIdentity.SameFile]), as a local box tells it ([ChangeOf]):
// the change time, which no user sets, tells a write whose modification time
// was put back; but an unlink moves it too, and the clear before each job
// unlinks the last job's streams under a read of them, so a FALLEN link count
// leaves it unread. A raised one (an `ln` in the box) does not: it would turn
// the check off.
func (i FileIdentity) Change(now FileIdentity) FileChange {
	switch {
	case now.Size < i.Size:
		return FileChanged
	case now.Size > i.Size:
		return FileAppended
	case now.Mtime != i.Mtime, now.Ctime != i.Ctime && now.Nlink >= i.Nlink:
		return FileChanged
	}
	return FileUnchanged
}

// identified is a body that names the open it reads ([IdentityOf]).
type identified interface {
	Identity() FileIdentity
}

// IdentityOf is the open body reads, where it can name it: a box service
// answers it with each read, so its engine can tell a later open of the same
// file and what became of it since.
func IdentityOf(body io.Reader) (FileIdentity, bool) {
	if b, ok := body.(identified); ok {
		return b.Identity(), true
	}
	return FileIdentity{}, false
}

// ErrCannotReadAgain is [ReadAgain] of a body that cannot read its range
// again, or, where it reads again by its path (a remote box's), whose path no
// longer names the file its open opened: a reader that needs those bytes again
// fails closed.
var ErrCannotReadAgain = errors.New("sandbox: this read cannot read its file again")

// againReader is a body that reads its range again.
type againReader interface {
	ReadAgain(p []byte, off int64) (int, error)
}

// ReadAgain reads len(p) bytes of the range body was opened on
// ([Sandbox.OpenRange], [Sandbox.OpenTail], [Sandbox.OpenWhole],
// [Sandbox.OpenFile]) again, from off within it, as [io.ReaderAt] does: from
// the file the open opened, as it stands now, never past the range's end at
// the open, and never by its path, which may name another file since. A body
// that cannot is [ErrCannotReadAgain]. What it reads is the file now: whether
// it is what an earlier read read is the caller's to check, with [ChangeOf].
func ReadAgain(body io.Reader, p []byte, off int64) (int, error) {
	if r, ok := body.(againReader); ok {
		return r.ReadAgain(p, off)
	}
	return 0, ErrCannotReadAgain
}

// hostSection is a section of a file on the engine host, closed with it,
// telling what became of the file since its open and reading it again.
type hostSection struct {
	io.Reader
	io.Closer
	section *io.SectionReader
	host    hostFile
}

// hostRange is at most n bytes from off of the file h opened, sized by the
// open's own stat and no other: an offset at or past that size is nothing.
func hostRange(h hostFile, off, n int64) hostSection {
	off = min(off, h.size())
	s := io.NewSectionReader(h.file, off, min(n, h.size()-off))
	return hostSection{Reader: s, Closer: h.file, section: s, host: h}
}

// Change implements [ChangeOf].
func (h hostSection) Change() (FileChange, error) { return h.host.change() }

// Identity implements [IdentityOf].
func (h hostSection) Identity() FileIdentity { return h.host.identity() }

// ReadAgain implements [ReadAgain].
func (h hostSection) ReadAgain(p []byte, off int64) (int, error) { return h.section.ReadAt(p, off) }

// hostWhole is a file on the engine host read to its end ([Sandbox.OpenFile]),
// telling what became of it since its open.
type hostWhole struct {
	*os.File
	host hostFile
}

// Change implements [ChangeOf].
func (h hostWhole) Change() (FileChange, error) { return h.host.change() }

// Identity implements [IdentityOf].
func (h hostWhole) Identity() FileIdentity { return h.host.identity() }

// ReadAgain implements [ReadAgain], to the size the open found.
func (h hostWhole) ReadAgain(p []byte, off int64) (int, error) {
	return io.NewSectionReader(h.File, 0, h.host.size()).ReadAt(p, off)
}

// absentBody is a file that was not there at its open: nothing was read and
// nothing promised, so whatever is there now is no change to what was read.
type absentBody struct{ io.Reader }

func (absentBody) Close() error { return nil }

// Change implements [ChangeOf].
func (absentBody) Change() (FileChange, error) { return FileUnchanged, nil }

// Identity implements [IdentityOf].
func (absentBody) Identity() FileIdentity { return FileIdentity{Absent: true} }

// ReadAgain implements [ReadAgain]: nothing, as the open read.
func (absentBody) ReadAgain(p []byte, _ int64) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	return 0, io.EOF
}

// absentFile is the body of a file not there at its open.
func absentFile() io.ReadCloser { return absentBody{bytes.NewReader(nil)} }

// fakeBody is a fake box's file as its open found it ([FakeSandbox]), told as
// a host file is ([hostFile]): its inode is asked again, so a file written
// over the path since is one the reader holds open, unchanged; an edit in
// place since is a change by the size it leaves, grown past the open's an
// append whatever it wrote, as a host's size is all a host can tell.
type fakeBody struct {
	io.Reader
	box  *FakeSandbox
	path string
	// absent is the file not there at the open, read as nothing.
	absent bool
	inode  uint64
	edits  uint64
	opened []byte
	// from and n are the range the open read of opened.
	from, n int64
}

func (fakeBody) Close() error { return nil }

// Change implements [ChangeOf].
func (f fakeBody) Change() (FileChange, error) {
	f.box.mu.Lock()
	now, there := f.box.files[f.path]
	same := there && f.box.inodes[f.path] == f.inode
	edits := f.box.edits[f.path]
	f.box.mu.Unlock()
	switch {
	case !same || edits == f.edits:
		return FileUnchanged, nil
	case len(now) > len(f.opened):
		return FileAppended, nil
	}
	return FileChanged, nil
}

// Identity implements [IdentityOf], told as [fakeBody.Change] tells: its
// inode names the file, and its count of edits in place stands for both
// times, so an edit since is a change by the size it leaves.
func (f fakeBody) Identity() FileIdentity {
	if f.absent {
		return FileIdentity{Absent: true}
	}
	edits := int64(f.edits)
	return FileIdentity{Ino: f.inode, Size: int64(len(f.opened)), Mtime: edits, Ctime: edits, Nlink: 1}
}

// ReadAgain implements [ReadAgain]: the file as it stands now while the open's
// inode is still at the path, else as the open found it, as a host's inode
// written over at its path is left as it was.
func (f fakeBody) ReadAgain(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("sandbox: a negative offset")
	}
	f.box.mu.Lock()
	file := f.opened
	if now, there := f.box.files[f.path]; there && f.box.inodes[f.path] == f.inode {
		file = now
	}
	end := min(f.from+f.n, int64(len(file)))
	start := min(f.from+off, end)
	n := copy(p, file[start:end])
	f.box.delivered += int64(n)
	f.box.mu.Unlock()
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}
