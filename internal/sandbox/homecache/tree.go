package homecache

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/crewlet/crewlet/internal/redact"
)

// scanChunk is how much of a file the scan holds at once: a home's files run
// to hundreds of megabytes (a harness's binary), never read whole.
const scanChunk = 1 << 20

// scanReadsMost is how many files of its homes a node reads at once at the most, and a node
// of few CPUs only as many as half of them. Measured on four CPUs with 1 GB in 40,000 files,
// cached: 4.0 s one at a time, 2.5 s two, 1.8 s four; two homes at once in its two places
// took 4.7 s and 1.9 CPUs, and 3 CPUs in four.
const scanReadsMost = 4

// scanReads holds one place for each file this NODE's scans read at once, of however many
// homes: several turns may end together, and the engine works on the same CPUs. By the file
// rather than the scan, so a small home beside a large one is not kept waiting for all of it.
var scanReads = make(chan struct{}, max(1, min(scanReadsMost, runtime.GOMAXPROCS(0)/2)))

// linkPrefix names a link being swapped into a tree, beside the objects.
const linkPrefix = ".link-"

// publish makes home key's tree: the box's own paths dropped, every credential
// value looked for ([walk]), identical files shared, and the whole renamed into place.
func (c *Cache) publish(ctx context.Context, home string, key Key, secrets []string) error {
	for _, rel := range c.exclude {
		if err := removeTree(filepath.Join(home, rel)); err != nil {
			return fmt.Errorf("homecache: dropping %s from a built home: %w", rel, err)
		}
	}
	dirs, files, hits, err := walk(ctx, home, knownOf(secrets), true)
	if err != nil {
		return fmt.Errorf("homecache: reading a built home: %w", err)
	}
	if len(hits) > 0 {
		return &secretAt{path: hits[0].said}
	}
	// A shared file replaces its copy by a rename into its directory, which a
	// directory without write permission (Go's module cache) refuses: each is
	// opened for the sharing and given its mode back after.
	for _, d := range dirs {
		if err = os.Chmod(filepath.Join(home, d.rel), d.mode|0o700); err != nil {
			return fmt.Errorf("homecache: opening %s of a built home: %w", d.rel, err)
		}
	}
	for _, f := range files {
		if err = c.share(filepath.Join(home, f.rel), f.name); err != nil {
			return err
		}
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err = os.Chmod(filepath.Join(home, dirs[i].rel), dirs[i].mode); err != nil {
			return fmt.Errorf("homecache: closing %s of a built home: %w", dirs[i].rel, err)
		}
	}
	if err = os.Rename(home, c.tree(key)); err != nil {
		return fmt.Errorf("homecache: publishing %s: %w", key, err)
	}
	return nil
}

// Scrub removes from home every path whose name, link target or contents hold
// one of secrets (each of at least [minSecretBytes]), by the scan a publish
// makes ([walk]): what a box kept after its turn must not hold
// (internal/sandbox's keptbox.go). It answers each removed path as a reader is
// told it, never the value (a name holding one is said as "(a name in it)" in
// its directory), and the bytes of the regular files that stay. A directory
// without write permission is opened for a removal in it and given its mode
// back after. ONE CUT BY ctx REMOVED NOTHING, its error ctx's cause.
func Scrub(ctx context.Context, home string, secrets []string) (removed []string, kept int64, err error) {
	_, files, hits, err := walk(ctx, home, knownOf(secrets), false)
	for _, h := range hits {
		if err != nil {
			break
		}
		if err = removeFrom(home, h.rel); err == nil {
			removed = append(removed, h.said)
		}
	}
	if err != nil {
		return removed, 0, fmt.Errorf("homecache: scrubbing %s of credential values: %w", home, err)
	}
	for _, f := range files {
		kept += f.size
	}
	return removed, kept, nil
}

// removeFrom removes the path rel of home, its directory opened for it and closed after.
func removeFrom(home, rel string) error {
	path := filepath.Join(home, rel)
	parent := filepath.Dir(path)
	info, err := os.Stat(parent)
	if err != nil {
		return err
	}
	if err = os.Chmod(parent, info.Mode().Perm()|0o700); err != nil {
		return err
	}
	return errors.Join(removeTree(path), os.Chmod(parent, info.Mode().Perm()))
}

// homeFile is a regular file of a home: its path, its object name where the
// walk named it ([fileReader.read]), and its size.
type homeFile struct {
	rel, name string
	size      int64
}

// holder is a path of a home that holds a credential value, and what a reader is told of it.
type holder struct{ rel, said string }

// scanned is a path a walk met, and what its reader found of it.
type scanned struct {
	homeFile
	holds, regular bool
	said           string
}

// walk reads home once, for a publish and a [Scrub] alike: every directory and
// every regular file, each file read in [scanChunk] pieces, never whole, and
// named where name says; hits are the paths whose name, link target or contents
// hold a value of known (of a name holding it, "(a name in it)" in its directory is
// said). All three are in the walk's order, whichever file was read first. NOTHING IS
// REMOVED while files are read but a socket, pipe or device a process left: nothing a
// copy can make. Up to [scanReads] files are read at once.
func walk(ctx context.Context, home string, known *redact.Known, name bool) (
	dirs []dirMode, files []homeFile, hits []holder, err error) {

	var met []*scanned
	next := make(chan *scanned)
	readers, reading := errgroup.WithContext(ctx)
	for range cap(scanReads) {
		readers.Go(func() error {
			r := fileReader{known: known, name: name}
			for f := range next {
				if ferr := r.readInTurn(reading, home, f); ferr != nil {
					return ferr
				}
			}
			return nil
		})
	}
	err = filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(home, path)
		if err != nil || rel == "." {
			return err
		}
		if known.Within([]byte(rel)) {
			// The name itself holds the value, so only its directory is said.
			met = append(met, &scanned{homeFile: homeFile{rel: rel}, holds: true,
				said: filepath.Join(filepath.Dir(rel), "(a name in it)")})
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		switch t := d.Type(); {
		case t.IsDir():
			info, ierr := d.Info()
			if ierr != nil {
				return ierr
			}
			dirs = append(dirs, dirMode{rel: rel, mode: info.Mode().Perm()})
			return nil
		case t&fs.ModeSymlink != 0:
			target, lerr := os.Readlink(path)
			if lerr == nil && known.Within([]byte(target)) {
				met = append(met, &scanned{homeFile: homeFile{rel: rel}, holds: true, said: rel})
			}
			return lerr
		case t.IsRegular():
			f := &scanned{homeFile: homeFile{rel: rel}, regular: true, said: rel}
			met = append(met, f)
			select {
			case next <- f:
				return nil
			case <-reading.Done():
				return context.Cause(reading)
			}
		default:
			return os.Remove(path)
		}
	})
	close(next)
	if rerr := readers.Wait(); rerr != nil {
		err = rerr // WHAT ENDED THE WALK TOO, where both ended
	}
	if err != nil {
		return nil, nil, nil, err
	}
	for _, f := range met {
		if f.holds {
			hits = append(hits, holder{rel: f.rel, said: f.said})
		} else if f.regular {
			files = append(files, f.homeFile)
		}
	}
	return dirs, files, hits, nil
}

// dirMode is a directory of a home and its permissions.
type dirMode struct {
	rel  string
	mode fs.FileMode
}

// removeTree removes the tree at path, directories without write permission
// included, which os.RemoveAll cannot empty.
func removeTree(path string) error {
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	return os.RemoveAll(path)
}

// minSecretBytes is the shortest value looked for as a credential: the floor
// of the kept sessions' scrub (internal/sandbox/executor's minScrubBytes), for
// its reason. A shorter value (a port, a version, a word) is as likely to be
// in a harness's binary as a secret is, and would cut every key it touched.
const minSecretBytes = 8

// secretAt is a build that left a credential value at path, relative to the
// home: never the value.
type secretAt struct{ path string }

func (e *secretAt) Error() string {
	return fmt.Sprintf("homecache: a build left a credential value at %s in the home", e.path)
}

// spelledMost bounds the text read for one value, and so what a scan holds of a
// file beside its chunk ([digest]). No value a launch hands is spelled longer
// (sandbox.MaxHandedBytes) but one of 87 KiB nearly all escapes, which is still
// found as it is.
const spelledMost = scanChunk

// knownOf finds every value of secrets at least [minSecretBytes] long, as it is
// and as any JSON encoder writes it, and a private key by each line of its body
// too ([redact.KeyLines]): a tool that wrote one into a file of the home may have
// written a document. NO OTHER VALUE IS SPLIT: a line of a JSON document is as
// likely to be another file's.
func knownOf(secrets []string) *redact.Known {
	values := slices.Clone(secrets)
	for _, s := range secrets {
		values = append(values, redact.KeyLines(s)...)
	}
	return redact.NewKnown(slices.DeleteFunc(values, func(s string) bool {
		return len(s) < minSecretBytes
	}), spelledMost)
}

// fileReader reads one file after another for a [walk], in buffers of its own: a home may
// hold a hundred thousand small files.
type fileReader struct {
	known  *redact.Known
	name   bool
	buf    []byte
	window []byte
}

// readInTurn is [fileReader.read] of f in home, in one of the node's places ([scanReads]).
func (r *fileReader) readInTurn(ctx context.Context, home string, f *scanned) error {
	select {
	case scanReads <- struct{}{}:
		defer func() { <-scanReads }()
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	return r.read(ctx, filepath.Join(home, f.rel), f)
}

// read reads the file at path once into f: its object name where the reader names
// (its content's digest and its permissions, which every hard link of it shares), its
// size, and whether it holds a value of known, across chunk boundaries too.
func (r *fileReader) read(ctx context.Context, path string, f *scanned) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	keep := max(0, r.known.Longest()-1)
	if r.buf == nil {
		r.buf, r.window = make([]byte, scanChunk), make([]byte, 0, scanChunk+keep)
	}
	h := sha256.New()
	tail := 0 // how much of the window's start is the end of what was read before
	for {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		n, rerr := file.Read(r.buf)
		if n > 0 {
			if r.name {
				h.Write(r.buf[:n])
			}
			r.window = append(r.window[:tail], r.buf[:n]...)
			if r.known.Within(r.window) {
				f.holds = true
				return nil
			}
			tail = copy(r.window, r.window[max(0, len(r.window)-keep):])
		}
		if errors.Is(rerr, io.EOF) {
			break
		} else if rerr != nil {
			return rerr
		}
	}
	f.size = info.Size()
	if r.name {
		f.name = hex.EncodeToString(h.Sum(nil)) + "-" + strconv.FormatUint(uint64(info.Mode().Perm()), 8)
	}
	return nil
}

// share makes the file at path one inode with every other tree's file of the
// same object name: linked in as that object, or replaced by a link to it.
// A file this user may not link (fs.protected_hardlinks) stays as it is.
func (c *Cache) share(path, name string) error {
	obj := filepath.Join(c.objects(), name)
	for {
		err := os.Link(path, obj)
		switch {
		case err == nil, errors.Is(err, fs.ErrPermission):
			return nil
		case !errors.Is(err, fs.ErrExist):
			return fmt.Errorf("homecache: sharing %s: %w", path, err)
		}
		tmp := filepath.Join(c.objects(), linkPrefix+rand.Text())
		err = os.Link(obj, tmp)
		if errors.Is(err, fs.ErrNotExist) {
			continue // collected since: this file becomes the object
		} else if err != nil {
			return fmt.Errorf("homecache: sharing %s: %w", path, err)
		}
		err = os.Rename(tmp, path)
		// A rename onto another name of the same inode does nothing, and
		// leaves tmp: a home holding the same file twice under two names.
		_ = removeMissingOK(tmp)
		if err != nil {
			return fmt.Errorf("homecache: sharing %s: %w", path, err)
		}
		return nil
	}
}

// sweepObjects removes every object no tree holds: one with no name but its
// own. A link a publish is swapping in is left; one a crash left keeps its
// object, which costs that object's bytes.
func (c *Cache) sweepObjects() error {
	entries, err := os.ReadDir(c.objects())
	if err != nil {
		return fmt.Errorf("homecache: listing %s: %w", c.objects(), err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), linkPrefix) {
			continue
		}
		info, ierr := e.Info()
		if errors.Is(ierr, fs.ErrNotExist) {
			continue
		} else if ierr != nil {
			return fmt.Errorf("homecache: reading %s: %w", e.Name(), ierr)
		}
		if linksOf(info) == 1 {
			if rerr := removeMissingOK(filepath.Join(c.objects(), e.Name())); rerr != nil {
				return fmt.Errorf("homecache: removing %s: %w", e.Name(), rerr)
			}
		}
	}
	return nil
}

// linksOf is the file's link count; a platform whose stat gives none is taken
// to have another name, so nothing is swept on a guess.
func linksOf(info fs.FileInfo) int {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return int(st.Nlink)
	}
	return 2
}

// copyTree copies the tree at src into dst, a box's home: files, directories
// and links, with their permissions and times. Within dst through [os.Root],
// so no link already in dst reaches past it.
func copyTree(src, dst string) error {
	root, oerr := os.OpenRoot(dst)
	if oerr != nil {
		return fmt.Errorf("homecache: opening %s: %w", dst, oerr)
	}
	defer func() { _ = root.Close() }()
	type dir struct {
		rel  string
		mode fs.FileMode
		at   time.Time
	}
	var dirs []dir
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil || rel == "." {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			if merr := root.Mkdir(rel, 0o700); merr != nil && !errors.Is(merr, fs.ErrExist) {
				return merr
			}
			dirs = append(dirs, dir{rel: rel, mode: info.Mode().Perm(), at: info.ModTime()})
			return nil
		case d.Type()&fs.ModeSymlink != 0:
			target, lerr := os.Readlink(path)
			if lerr != nil {
				return lerr
			}
			if rerr := root.Remove(rel); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
				return rerr
			}
			return root.Symlink(target, rel)
		default:
			return copyFile(root, path, rel, info)
		}
	})
	if err != nil {
		return fmt.Errorf("homecache: copying a home into %s: %w", dst, err)
	}
	// Deepest first, and after their contents: a directory without write
	// permission takes no file, and writing into one moves its time.
	for i := len(dirs) - 1; i >= 0; i-- {
		d := dirs[i]
		if jerr := errors.Join(root.Chmod(d.rel, d.mode), root.Chtimes(d.rel, d.at, d.at)); jerr != nil {
			return fmt.Errorf("homecache: copying a home into %s: %w", dst, jerr)
		}
	}
	return nil
}

// copyFile copies one file; io.Copy between two files is copy_file_range on
// Linux, which shares the blocks where the filesystem can (XFS, btrfs).
func copyFile(root *os.Root, path, rel string, info fs.FileInfo) error {
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, cerr := io.Copy(out, in)
	if err = errors.Join(cerr, out.Close()); err != nil {
		return err
	}
	return errors.Join(root.Chmod(rel, info.Mode().Perm()), root.Chtimes(rel, info.ModTime(), info.ModTime()))
}
