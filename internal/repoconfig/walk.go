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
	"strings"
	"unicode/utf8"
)

// Walk is the manifest of h's config in the checkout fsys, in path byte order:
// every file under each of h's [Roots] that exists, never following a link
// (package doc). It refuses, before hashing past them, a config beyond
// [MaxFiles] or [MaxBytes], and one holding a link out of the roots, a file
// that is neither regular nor a link, or a path that is not UTF-8.
func Walk(fsys fs.ReadLinkFS, h Harness) ([]File, error) {
	roots := Roots(h)
	if roots == nil {
		return nil, fmt.Errorf("%w: %q", ErrUnknownHarness, h)
	}
	w := walker{fsys: fsys, roots: roots}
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

// walker gathers one [Walk]'s manifest and its running total of bytes.
type walker struct {
	fsys  fs.ReadLinkFS
	roots []string
	files []File
	total int64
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

// link is the link at p, digested as its target text, refused where that
// target is absolute or lies outside the roots once resolved beside p.
func (w *walker) link(p string) (File, error) {
	target, err := w.fsys.ReadLink(p)
	if err != nil {
		return File{}, fmt.Errorf("repoconfig: reading the link %s: %w", p, err)
	}
	if resolved := path.Join(path.Dir(p), target); path.IsAbs(target) || !underRoots(w.roots, resolved) {
		return File{}, fmt.Errorf("%w: the link %q points outside the config directories, to %q", ErrUntrustable, p, target)
	}
	if err := w.spend(p, int64(len(target))); err != nil {
		return File{}, err
	}
	sum := sha256.Sum256([]byte(target))
	return File{Path: p, Kind: KindLink, SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(target))}, nil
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
	n, err := io.Copy(d, io.LimitReader(file, MaxBytes-w.total+1))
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
