package repoconfig

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Walk is the manifest of h's config in the checkout fsys, in path byte order:
// every file under each of h's [Roots], and of the folders of plugins its config
// names ([AllRoots]), that exists, never following a link
// (package doc). It refuses, before hashing past them, a config beyond
// [MaxFiles] or [MaxBytes], and one holding a link out of the roots, a file
// that is neither regular nor a link, or a path that is not UTF-8. fsys's
// Open must not wait on what it opens: the checkout's writer may swap a FIFO
// in where a listing found a file or a directory.
func Walk(fsys fs.ReadLinkFS, h Harness, plugins ...string) ([]File, error) {
	roots, err := AllRoots(h, plugins...)
	if err != nil {
		return nil, err
	}
	w := walker{fsys: fsys, roots: roots, buf: make([]byte, copyBufferBytes)}
	for _, root := range roots {
		info, err := fsys.Lstat(root)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			return nil, fmt.Errorf("repoconfig: reading %s: %w", root, err)
		case info.IsDir():
			err = fs.WalkDir(fsys, root, func(p string, d fs.DirEntry, err error) error {
				switch {
				case err != nil:
					return fmt.Errorf("repoconfig: reading %s: %w", p, err)
				case !utf8.ValidString(p):
					return fmt.Errorf("%w: a path under %s is not UTF-8", ErrUntrustable, root)
				case d.IsDir():
					return nil
				}
				entry, err := d.Info()
				if err != nil {
					return fmt.Errorf("repoconfig: reading %s: %w", p, err)
				}
				return w.add(p, entry)
			})
		default:
			err = w.add(root, info)
		}
		if err != nil {
			return nil, err
		}
	}
	slices.SortFunc(w.files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	return w.files, nil
}

// copyBufferBytes is io.Copy's own buffer size, allocated once per walk: a
// fresh one per file (io.Copy's, since a limited reader hides the file's
// WriterTo) cost a 16k-file walk half a gigabyte.
const copyBufferBytes = 32 << 10

// walker gathers one [Walk]'s manifest and its running total of bytes.
type walker struct {
	fsys  fs.ReadLinkFS
	roots []string
	files []File
	total int64
	buf   []byte
}

// add appends the file at p, described by its own (never its target's) info.
func (w *walker) add(p string, info fs.FileInfo) error {
	if len(w.files) == MaxFiles {
		return fmt.Errorf("%w: it holds more than %d files", ErrTooLarge, MaxFiles)
	}
	var f File
	var err error
	switch mode := info.Mode(); {
	case mode&fs.ModeSymlink != 0:
		f, err = w.link(p)
	case mode.IsRegular():
		kind := KindFile
		if mode.Perm()&0o111 != 0 {
			kind = KindExec
		}
		f, err = w.regular(p, kind, info.Size())
	default:
		return fmt.Errorf("%w: %q is a %s, not a file or a link", ErrUntrustable, p, mode.Type())
	}
	if err != nil {
		return err
	}
	w.files = append(w.files, f)
	return nil
}

// link is the link at p, digested as its target text, refused where the
// kernel's resolution of it leaves the roots ([walker.resolve]).
func (w *walker) link(p string) (File, error) {
	target, err := w.fsys.ReadLink(p)
	if err != nil {
		return File{}, fmt.Errorf("repoconfig: reading the link %s: %w", p, err)
	}
	if err := w.resolve(p, target); err != nil {
		return File{}, err
	}
	if err := w.spend(p, int64(len(target))); err != nil {
		return File{}, err
	}
	sum := sha256.Sum256([]byte(target))
	return File{Path: p, Kind: KindLink, SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(target))}, nil
}

// maxLinkHops is Linux's MAXSYMLINKS: the kernel refuses a lookup that
// follows more links (ELOOP), so a longer chain loads nothing, and a loop
// must end the walk.
const maxLinkHops = 40

// resolve follows the link at p to target as the kernel does: a component at
// a time, a `..` taken after the link before it, never lexically, since
// `d/../x` past a link d lies beside d's target, not beside d. Every step must
// lie under the roots; the checkout's top is passed through between roots,
// never ended at, since the harness would then read the checkout as a root.
// Past a missing component or a file the kernel finds nothing, and the rest is
// judged as written: what appears there later lies under a root, changing the
// digest.
func (w *walker) resolve(p, target string) error {
	refuse := func(why string) error {
		return fmt.Errorf("%w: the link %q to %q %s", ErrUntrustable, p, target, why)
	}
	var at []string
	if dir := path.Dir(p); dir != "." {
		at = strings.Split(dir, "/")
	}
	pending, hops, found := strings.Split(target, "/"), 1, true
	if path.IsAbs(target) {
		return refuse("is absolute")
	}
	for len(pending) > 0 {
		name := pending[0]
		pending = pending[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			if len(at) == 0 {
				return refuse("leaves the checkout")
			}
			at = at[:len(at)-1]
			continue
		}
		at = append(at, name)
		here := strings.Join(at, "/")
		if !UnderRoots(w.roots, here) {
			return refuse("passes " + strconv.Quote(here) + ", outside the config directories")
		}
		if !found {
			continue
		}
		info, err := w.fsys.Lstat(here)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			found = false
		case err != nil:
			return fmt.Errorf("repoconfig: reading %s: %w", here, err)
		case info.Mode()&fs.ModeSymlink != 0:
			if hops++; hops > maxLinkHops {
				return refuse(fmt.Sprintf("follows more than %d links", maxLinkHops))
			}
			next, err := w.fsys.ReadLink(here)
			if err != nil {
				return fmt.Errorf("repoconfig: reading the link %s: %w", here, err)
			}
			if path.IsAbs(next) {
				return refuse("passes " + strconv.Quote(here) + ", an absolute link")
			}
			at = at[:len(at)-1]
			pending = append(strings.Split(next, "/"), pending...)
		case !info.IsDir():
			found = false
		}
	}
	if len(at) == 0 {
		return refuse("names the checkout itself")
	}
	return nil
}

// regular is the regular file at p, its size as read, which may not carry the
// total past [MaxBytes] whatever its listed size said.
func (w *walker) regular(p string, kind Kind, size int64) (File, error) {
	if err := w.spend(p, size); err != nil {
		return File{}, err
	}
	w.total -= size
	file, err := w.fsys.Open(p)
	if err != nil {
		return File{}, fmt.Errorf("repoconfig: reading %s: %w", p, err)
	}
	defer func() { _ = file.Close() }()
	d := sha256.New()
	n, err := io.CopyBuffer(d, io.LimitReader(file, MaxBytes-w.total+1), w.buf)
	if err != nil {
		return File{}, fmt.Errorf("repoconfig: reading %s: %w", p, err)
	}
	if err := w.spend(p, n); err != nil {
		return File{}, err
	}
	return File{Path: p, Kind: kind, SHA256: hex.EncodeToString(d.Sum(nil)), Bytes: n}, nil
}

// spend adds n bytes to the walk's total, refusing past [MaxBytes].
func (w *walker) spend(p string, n int64) error {
	if n > MaxBytes-w.total {
		return fmt.Errorf("%w: its files hold more than %d bytes (at %q)", ErrTooLarge, MaxBytes, p)
	}
	w.total += n
	return nil
}
