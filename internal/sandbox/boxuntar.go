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
	"strings"
	"time"
)

// errUntarRefused is an archived box holding what no archive the engine makes
// holds ([makeBoxArchive]): a path out of its staging directory or through a
// link, a hard link to anything but a file it holds, a device or pipe, an
// entry out of its place, or more than its bounds. Read as the archive corrupt:
// the turn goes on in a new box.
var errUntarRefused = errors.New("box archive refused")

// untarLimits bound what one archived box may write into its staging.
type untarLimits struct {
	// Entries is the most tar entries of its home, directories and links
	// included.
	Entries int
	// Bytes is the most regular-file bytes.
	Bytes int64
}

// untarred is what an untar read: the archive's head and end, and what it
// wrote.
type untarred struct {
	Head    boxHead
	End     boxEnd
	Entries int
	Bytes   int64
}

// untarBox writes the gzip'd tar stream r into stage, an os.Root over a
// staging directory of its own (ADR-0204): head, home beneath [boxHomeDir],
// end. Every name and hard link target is local and passes through no link the
// archive wrote, and every write goes through the root. A link's target is
// kept verbatim (an absolute one too) and never followed. Files are created
// exclusively, held to permission bits and owned by this process whatever the
// header says; directories keep their owner's write, for the deletions, and
// get their modes last. r is read past the tar's end: a sealed stream's
// plaintext authenticates its last chunk only at io.EOF, so until untarBox
// returns nil nothing it wrote may be kept.
func untarBox(ctx context.Context, stage *os.Root, r io.Reader, lim untarLimits) (untarred, error) {
	var got untarred
	zr, err := gzip.NewReader(r)
	if err != nil {
		return got, fmt.Errorf("%w: not a gzip stream: %w", errUntarRefused, err)
	}
	u := untar{stage: stage, lim: lim, got: &got, links: map[string]bool{}, files: map[string]bool{}}
	tr := tar.NewReader(zr)
	for i := 0; ; i++ {
		if err := ctx.Err(); err != nil {
			return got, err
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return got, fmt.Errorf("%w: %w", errUntarRefused, err)
		}
		switch {
		case u.ended:
			return got, fmt.Errorf("%w: %s follows the archive's end", errUntarRefused, hdr.Name)
		case i == 0 && hdr.Name != boxHeadName:
			return got, fmt.Errorf("%w: the archive opens with %s, not its head", errUntarRefused, hdr.Name)
		case hdr.Name == boxHeadName && i == 0:
			if err := readMeta(tr, hdr, &got.Head); err != nil {
				return got, err
			}
			if got.Head.Format != boxArchiveFormat || !got.Head.Base.Valid() {
				return got, fmt.Errorf("%w: format %d over a %q base, which this build does not restore",
					errUntarRefused, got.Head.Format, got.Head.Base)
			}
		case hdr.Name == boxEndName:
			if err := readMeta(tr, hdr, &got.End); err != nil {
				return got, err
			}
			u.ended = true
		default:
			if err := u.entry(tr, hdr); err != nil {
				return got, err
			}
		}
	}
	if !u.ended {
		return got, fmt.Errorf("%w: the archive has no end", errUntarRefused)
	}
	// THE SEALED STREAM'S END: tar stops at its two zero blocks, gzip at its
	// trailer, and the stream's last chunk is authenticated only at io.EOF.
	if _, err := io.Copy(io.Discard, r); err != nil {
		return got, fmt.Errorf("read box archive's end: %w", err)
	}
	return got, u.closeDirs()
}

// untar is one [untarBox]'s state.
type untar struct {
	stage *os.Root
	lim   untarLimits
	got   *untarred
	ended bool
	// links and files are each link and regular file written, by name: no
	// entry passes through a link, and a hard link names a file.
	links, files map[string]bool
	dirs         []*tar.Header
}

// entry writes one entry of the home.
func (u *untar) entry(r io.Reader, hdr *tar.Header) error {
	if u.got.Entries++; u.got.Entries > u.lim.Entries {
		return fmt.Errorf("%w: more than %d entries", errUntarRefused, u.lim.Entries)
	}
	name, err := u.local(hdr.Name)
	if err != nil {
		return err
	}
	if err := u.write(r, hdr, name); errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%w: %s is written twice", errUntarRefused, name)
	} else if err != nil {
		return err
	}
	return nil
}

// write writes one entry at name.
func (u *untar) write(r io.Reader, hdr *tar.Header, name string) error {
	switch hdr.Typeflag {
	case tar.TypeDir:
		if err := parentOf(u.stage, name); err != nil {
			return err
		}
		if err := u.stage.Mkdir(name, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("restore %s: %w", name, err)
		} else if err != nil {
			if info, lerr := u.stage.Lstat(name); lerr != nil || !info.IsDir() {
				return fmt.Errorf("restore %s: %w", name, err)
			}
		}
		u.dirs = append(u.dirs, hdr)
	case tar.TypeReg:
		if hdr.Size < 0 || hdr.Size > u.lim.Bytes-u.got.Bytes {
			return fmt.Errorf("%w: %s passes the %d bytes an archive may restore", errUntarRefused, name,
				u.lim.Bytes)
		}
		if err := untarFile(u.stage, name, hdr, r); err != nil {
			return err
		}
		u.got.Bytes += hdr.Size
		u.files[name] = true
	case tar.TypeSymlink:
		if err := parentOf(u.stage, name); err != nil {
			return err
		}
		if err := u.stage.Symlink(hdr.Linkname, name); err != nil {
			return fmt.Errorf("restore link %s: %w", name, err)
		}
		u.links[name] = true
	case tar.TypeLink:
		target, err := u.local(hdr.Linkname)
		if err != nil {
			return err
		}
		if !u.files[target] {
			return fmt.Errorf("%w: %s links %s, no file the archive wrote before it", errUntarRefused, name,
				hdr.Linkname)
		}
		if err := u.stage.Link(target, name); err != nil {
			return fmt.Errorf("restore hard link %s: %w", name, err)
		}
		u.files[name] = true
	default:
		return fmt.Errorf("%w: %s is a %q entry, which no box archive holds", errUntarRefused, name,
			hdr.Typeflag)
	}
	return nil
}

// local is a home entry's name as a local path beneath the staging, refused
// unless it lies beneath [boxHomeDir], stays beneath the staging and passes
// through no link the archive wrote.
func (u *untar) local(name string) (string, error) {
	clean, err := localName(name)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(clean, boxHomeDir+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: %q is not beneath the archive's home", errUntarRefused, name)
	}
	for dir := filepath.Dir(clean); dir != "." && dir != boxHomeDir; dir = filepath.Dir(dir) {
		if u.links[dir] {
			return "", fmt.Errorf("%w: %q passes through the link %s", errUntarRefused, name, dir)
		}
	}
	return clean, nil
}

// closeDirs gives each directory its archived mode, its owner's write kept,
// and time, deepest first, after its contents.
func (u *untar) closeDirs() error {
	for i := len(u.dirs) - 1; i >= 0; i-- {
		name, _ := localName(u.dirs[i].Name)
		if err := u.stage.Chmod(name, u.dirs[i].FileInfo().Mode().Perm()|0o700); err != nil {
			return fmt.Errorf("restore %s's mode: %w", name, err)
		}
		if err := u.stage.Chtimes(name, time.Time{}, u.dirs[i].ModTime); err != nil {
			return fmt.Errorf("restore %s's time: %w", name, err)
		}
	}
	return nil
}

// readMeta reads one of the archive's JSON entries into v, at most
// [boxMetaMaxBytes].
func readMeta(r io.Reader, hdr *tar.Header, v any) error {
	if hdr.Typeflag != tar.TypeReg || hdr.Size > boxMetaMaxBytes {
		return fmt.Errorf("%w: %s is not the entry an archive writes", errUntarRefused, hdr.Name)
	}
	if err := json.NewDecoder(io.LimitReader(r, hdr.Size)).Decode(v); err != nil {
		return fmt.Errorf("%w: %s: %w", errUntarRefused, hdr.Name, err)
	}
	return nil
}

// untarFile writes one regular file, exclusively, at its archived permission
// bits and mtime.
func untarFile(stage *os.Root, name string, hdr *tar.Header, r io.Reader) error {
	if err := parentOf(stage, name); err != nil {
		return err
	}
	f, err := stage.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("restore %s: %w", name, err)
	}
	_, err = io.CopyN(f, r, hdr.Size)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("restore %s: %w", name, err)
	}
	if err := stage.Chmod(name, hdr.FileInfo().Mode().Perm()); err != nil {
		return fmt.Errorf("restore %s's mode: %w", name, err)
	}
	if err := stage.Chtimes(name, time.Time{}, hdr.ModTime); err != nil {
		return fmt.Errorf("restore %s's time: %w", name, err)
	}
	return nil
}

// parentOf makes name's directory beneath stage.
func parentOf(stage *os.Root, name string) error {
	if dir := filepath.Dir(name); dir != "." {
		if err := stage.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("restore %s: %w", dir, err)
		}
	}
	return nil
}

// localName is a tar name as a local path, refused unless it stays beneath
// the directory it is read into: never absolute, never through `..`.
func localName(name string) (string, error) {
	clean := path.Clean(name)
	if !filepath.IsLocal(filepath.FromSlash(clean)) || clean == "." {
		return "", fmt.Errorf("%w: %q is not a path beneath the box's home", errUntarRefused, name)
	}
	return filepath.FromSlash(clean), nil
}

// mergeHome moves the staged home from (a directory beneath root, "" for none)
// over the box's home to, then removes deleted from it (each relative to the home),
// all through root and following no link: each directory it descends into is
// one in both trees, and a staged entry replaces whatever the home holds at its
// name. A directory without write permission is opened for the merge and given
// the staged mode after.
func mergeHome(ctx context.Context, root *os.Root, from, to string, deleted []string) error {
	if from != "" {
		if err := mergeDir(ctx, root, from, to, true); err != nil {
			return err
		}
	}
	for _, rel := range deleted {
		name, err := localName(rel)
		if err != nil {
			return err
		}
		if err := removeBeneath(root, to, name); err != nil {
			return fmt.Errorf("restore: removing %s the box deleted: %w", rel, err)
		}
	}
	return nil
}

// mergeDir moves each entry of the staged directory from over to's, giving to
// the staged mode and time after, but the home's own (top), the box's.
func mergeDir(ctx context.Context, root *os.Root, from, to string, top bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dir, err := root.Open(from)
	if err != nil {
		return err
	}
	entries, err := dir.ReadDir(-1)
	if err = errors.Join(err, dir.Close()); err != nil {
		return err
	}
	staged, err := root.Lstat(from)
	if err != nil {
		return err
	}
	if !top {
		if err = root.Chmod(to, 0o700); err != nil {
			return err
		}
	}
	for _, e := range entries {
		src, dst := filepath.Join(from, e.Name()), filepath.Join(to, e.Name())
		held, lerr := root.Lstat(dst)
		switch {
		case lerr == nil && e.IsDir() && held.IsDir():
			if err = mergeDir(ctx, root, src, dst, false); err != nil {
				return err
			}
			continue
		case lerr == nil:
			if err = removeTree(root, dst); err != nil {
				return err
			}
		case !errors.Is(lerr, fs.ErrNotExist):
			return lerr
		}
		if err = root.Rename(src, dst); err != nil {
			return err
		}
	}
	if top {
		return nil
	}
	return errors.Join(root.Chmod(to, staged.Mode().Perm()), root.Chtimes(to, time.Time{}, staged.ModTime()))
}

// removeBeneath removes name beneath home, where every directory on its way
// is one: a path beneath a link names nothing the home holds.
func removeBeneath(root *os.Root, home, name string) error {
	parts := strings.Split(name, string(filepath.Separator))
	at := home
	for _, part := range parts[:len(parts)-1] {
		at = filepath.Join(at, part)
		info, err := root.Lstat(at)
		if errors.Is(err, fs.ErrNotExist) || err == nil && !info.IsDir() {
			return nil
		}
		if err != nil {
			return err
		}
	}
	return removeTree(root, filepath.Join(home, name))
}

// removeTree removes name and all beneath it through root, opening each
// directory without write permission for its removal; one already gone is no
// error. A link is removed, never followed.
func removeTree(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case !info.IsDir():
		return root.Remove(name)
	}
	if err = root.Chmod(name, 0o700); err != nil {
		return err
	}
	dir, err := root.Open(name)
	if err != nil {
		return err
	}
	entries, err := dir.ReadDir(-1)
	if err = errors.Join(err, dir.Close()); err != nil {
		return err
	}
	for _, e := range entries {
		if err = removeTree(root, filepath.Join(name, e.Name())); err != nil {
			return err
		}
	}
	return root.Remove(name)
}
