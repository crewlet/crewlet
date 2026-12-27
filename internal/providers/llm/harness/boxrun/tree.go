package boxrun

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"time"
)

// ErrTooLarge is a directory that holds more than may be kept of it.
var ErrTooLarge = errors.New("it holds too much to keep")

// Pack is dir as one archive, nil where it holds nothing: its folders, its files
// and its links, a link as it is written and never followed. A socket or a pipe
// is nobody's to carry and is left out. limit bounds what it holds rather than
// what that compresses to, which is what a person can be told, and a file of
// holes compresses to nothing.
func Pack(dir string, limit int64) ([]byte, error) {
	out := &bytes.Buffer{}
	// The fastest: somebody waits for the run, and it is kept for an hour.
	zip, err := gzip.NewWriterLevel(out, gzip.BestSpeed)
	if err != nil {
		return nil, err
	}
	p := packer{dir: dir, to: &bounded{w: zip, left: limit}}
	p.archive = tar.NewWriter(p.to)
	err = filepath.WalkDir(dir, p.entry)
	if err = errors.Join(err, p.archive.Close(), zip.Close()); errors.Is(err, ErrTooLarge) {
		return nil, fmt.Errorf("%w: more than %d MiB", ErrTooLarge, limit>>20)
	}
	if err != nil {
		return nil, fmt.Errorf("packing %s: %w", dir, err)
	}
	if !p.some {
		return nil, nil
	}
	return out.Bytes(), nil
}

// maxPacked is the most an archive of limit may weigh: what does not compress
// is stored as it is, a few bytes more to every 64 KiB.
func maxPacked(limit int64) int64 { return limit + limit>>10 + 1<<10 }

// packer is one [Pack].
type packer struct {
	dir     string
	to      *bounded
	archive *tar.Writer
	// some is that it holds an entry.
	some bool
}

// entry packs what stands at name. What went away since it was listed is left
// out: something the child started may still be at work.
func (p *packer) entry(name string, d fs.DirEntry, err error) error {
	if err == nil {
		err = p.pack(name, d)
	}
	if errors.Is(err, fs.ErrNotExist) && name != p.dir {
		return nil
	}
	return err
}

func (p *packer) pack(name string, d fs.DirEntry) error {
	info, err := d.Info()
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(p.dir, name)
	if err != nil {
		return err
	}
	header := &tar.Header{Name: filepath.ToSlash(rel), Mode: int64(info.Mode().Perm()), ModTime: info.ModTime()}
	switch mode := info.Mode(); {
	case mode.IsDir():
		// READ WHATEVER ITS MODE SAYS, as a file is: the child's word on who may
		// read it was not about its own next run.
		if mode&0o500 != 0o500 {
			if err = os.Chmod(name, mode.Perm()|0o500); err != nil {
				return err
			}
		}
		if name == p.dir {
			return nil
		}
		header.Typeflag = tar.TypeDir
		return p.head(header)
	case mode&fs.ModeSymlink != 0:
		header.Typeflag = tar.TypeSymlink
		if header.Linkname, err = os.Readlink(name); err != nil {
			return err
		}
		return p.head(header)
	case !mode.IsRegular():
		return nil
	case info.Size() > p.to.left:
		return ErrTooLarge
	case mode&0o400 == 0:
		if err = os.Chmod(name, mode.Perm()|0o400); err != nil {
			return err
		}
	}
	f, err := openFile(name)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	header.Typeflag, header.Size = tar.TypeReg, info.Size()
	if err = p.head(header); err != nil {
		return err
	}
	_, err = io.CopyN(p.archive, f, header.Size)
	return err
}

func (p *packer) head(of *tar.Header) error {
	p.some = true
	return p.archive.WriteHeader(of)
}

// bounded writes at most left bytes more.
type bounded struct {
	w    io.Writer
	left int64
}

func (b *bounded) Write(p []byte) (int, error) {
	if int64(len(p)) > b.left {
		return 0, ErrTooLarge
	}
	b.left -= int64(len(p))
	return b.w.Write(p)
}

// unpack lays an archive out in dir, each entry in the place of whatever stands
// at its name.
//
// THROUGH dir'S ROOT, which no name and no link leads out of: an archive may be
// what an earlier box wrote, and a link it left in its own directory is no way
// into the next one's home.
func unpack(dir string, from io.Reader) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	zip, err := gzip.NewReader(from)
	if errors.Is(err, io.EOF) {
		// Not one byte, as [Pack] has it of a directory that holds nothing.
		return nil
	}
	if err != nil {
		return fmt.Errorf("its archive is none: %w", err)
	}
	archive := tar.NewReader(zip)
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("its archive is damaged: %w", err)
		}
		if err := lay(root, header, archive); err != nil {
			return fmt.Errorf("%s: %w", header.Name, err)
		}
	}
}

// lay lays out one entry.
func lay(root *os.Root, header *tar.Header, body io.Reader) error {
	name := filepath.FromSlash(path.Clean(header.Name))
	if !filepath.IsLocal(name) {
		return errors.New("a name that leads out of its directory")
	}
	if header.Typeflag == tar.TypeDir {
		return folder(root, name)
	}
	if err := folder(root, filepath.Dir(name)); err != nil {
		return err
	}
	if err := root.RemoveAll(name); err != nil {
		return err
	}
	switch header.Typeflag {
	case tar.TypeSymlink:
		return root.Symlink(header.Linkname, name)
	case tar.TypeReg:
	default:
		return fmt.Errorf("an entry of type %q, which no archive of ours has", header.Typeflag)
	}
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, body)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := root.Chmod(name, header.FileInfo().Mode().Perm()); err != nil {
		return err
	}
	// A harness goes on with the newest of its own records.
	return root.Chtimes(name, time.Time{}, header.ModTime)
}

// folder makes dir and each folder above it, in the place of anything there that
// is none. Each is its owner's alone, whatever it was: the box has one user.
func folder(root *os.Root, dir string) error {
	if dir == "." {
		return nil
	}
	if err := folder(root, filepath.Dir(dir)); err != nil {
		return err
	}
	if info, err := root.Lstat(dir); err == nil {
		if info.IsDir() {
			return nil
		}
		if err := root.Remove(dir); err != nil {
			return err
		}
	}
	return root.Mkdir(dir, 0o700)
}
