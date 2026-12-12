//go:build unix

package sandbox

import (
	"os"

	"golang.org/x/sys/unix"
)

// hostFile is a file on the engine host opened for a read, and what its open
// found of it ([ChangeOf]): the same descriptor is asked again, so a file
// renamed over the path changes nothing for the inode read, and only that
// inode written, cut or grown in place is a change. The descriptor is its own
// identity, the inode it opened for as long as it is open, so no device or
// inode is compared: they could never differ.
type hostFile struct {
	file   *os.File
	opened unix.Stat_t
}

// openedFile is f as its open found it: ONE fstat, which both sizes the read
// and is what [ChangeOf] compares with, so no growth between two stats can
// pass a cut read for the file.
func openedFile(f *os.File) (hostFile, error) {
	st, err := fstat(f)
	return hostFile{file: f, opened: st}, err
}

// size is the file's size at the open.
func (h hostFile) size() int64 { return h.opened.Size }

// fstat is f's own record in the kernel.
func fstat(f *os.File) (unix.Stat_t, error) {
	var st unix.Stat_t
	rc, err := f.SyscallConn()
	if err != nil {
		return st, err
	}
	var serr error
	if err := rc.Control(func(fd uintptr) { serr = unix.Fstat(int(fd), &st) }); err != nil {
		return st, err
	}
	return st, serr
}

// change compares the file now with its open.
func (h hostFile) change() (FileChange, error) {
	now, err := fstat(h.file)
	if err != nil {
		return "", err
	}
	return h.identity().Change(identityOf(now)), nil
}

// identity is the file as its open found it ([FileIdentity]).
func (h hostFile) identity() FileIdentity { return identityOf(h.opened) }

// identityOf is st as a [FileIdentity].
func identityOf(st unix.Stat_t) FileIdentity {
	return FileIdentity{
		Dev:   uint64(st.Dev), //nolint:unconvert // Dev is an int32 on darwin
		Ino:   st.Ino,
		Size:  st.Size,
		Mtime: st.Mtim.Nano(),
		Ctime: st.Ctim.Nano(),
		Nlink: uint64(st.Nlink), //nolint:unconvert // a link count's type differs by platform
	}
}
