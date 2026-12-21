//go:build unix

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

	"github.com/crewlet/crewlet/internal/hostbox"
)

// openBeyond opens abs, beyond a direct box's home, for reading: its
// directory as the kernel reaches it, every link on the way followed, and
// its last element as [openRegularIn] opens one, a regular file alone.
func openBeyond(abs string) (*os.File, error) {
	dir, err := os.OpenRoot(filepath.Dir(abs))
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	return openRegularIn(dir, filepath.Base(abs))
}

// beyondRead is a direct box's read of p beyond its home, as [directBox.explain]
// says a refusal the path earned.
func (b *directBox) beyondRead(p string, err error) error {
	if err == nil || absent(err) || errors.Is(err, ErrNotRegularFile) || errors.Is(err, ErrFileTooLarge) {
		return err
	}
	return refusedPath(p, err, err)
}

// OpenWholeOutside is [directBox.OpenWhole] of p beyond the box's home, on
// the engine host the box shares.
func (b *directBox) OpenWholeOutside(_ context.Context, p string) (io.ReadCloser, int64, error) {
	abs, err := beyondPath(p)
	if err != nil {
		return nil, 0, err
	}
	r, size, err := openWholeBy(b.layout, p, readLimit(b.readCap), func() (*os.File, error) { return openBeyond(abs) })
	return r, size, b.beyondRead(p, err)
}

// OpenFileOutside is [directBox.OpenFile] of p beyond the box's home.
func (b *directBox) OpenFileOutside(_ context.Context, p string) (io.ReadCloser, error) {
	abs, err := beyondPath(p)
	if err != nil {
		return nil, err
	}
	r, err := openFileBy(b.layout, p, func() (*os.File, error) { return openBeyond(abs) })
	return r, b.beyondRead(p, err)
}

// OpenTailOutside is [directBox.OpenTail] of p beyond the box's home.
func (b *directBox) OpenTailOutside(_ context.Context, p string, n int64) (io.ReadCloser, int64, error) {
	abs, err := beyondPath(p)
	if err != nil {
		return nil, 0, err
	}
	r, size, err := openTailBy(b.layout, p, n, func() (*os.File, error) { return openBeyond(abs) })
	return r, size, b.beyondRead(p, err)
}

// OpenRangeOutside is [directBox.OpenRange] of p beyond the box's home.
func (b *directBox) OpenRangeOutside(_ context.Context, p string, off, n int64) (io.ReadCloser, int64, error) {
	if err := rangeRefused(p, off, n); err != nil {
		return nil, 0, err
	}
	abs, err := beyondPath(p)
	if err != nil {
		return nil, 0, err
	}
	r, size, err := openRangeBy(b.layout, p, off, n, func() (*os.File, error) { return openBeyond(abs) })
	return r, size, b.beyondRead(p, err)
}

// WriteOutsideStaged is [directBox.WriteStreamStaged] of p beyond the box's
// home: its directory made, refused where the engine's user cannot write it
// or p ([beyondUnwritable], [beyondReadOnly]), and p replaced through stage.
func (b *directBox) WriteOutsideStaged(ctx context.Context, p string, content io.Reader, stage string) error {
	abs, at, err := beyondStaged(p, stage)
	if err != nil {
		return err
	}
	dir := filepath.Dir(abs)
	if err = os.MkdirAll(dir, hostbox.DirMode); err != nil && unwritable(err) {
		return beyondUnwritable(b.layout.id, p, dir)
	} else if err != nil {
		return refusedPath(p, fmt.Errorf("local sandbox %s could not create %s: %w", b.layout.id, dir, err), err)
	}
	if unix.Access(dir, unix.W_OK) != nil {
		return beyondUnwritable(b.layout.id, p, dir)
	}
	if err = unix.Access(abs, unix.W_OK); err != nil && unwritable(err) {
		return beyondReadOnly(b.layout.id, abs)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return refusedPath(p, fmt.Errorf("local sandbox %s could not open %s: %w", b.layout.id, dir, err), err)
	}
	defer func() { _ = root.Close() }()
	err = replaceWith(root, filepath.Base(abs), readUnder(ctx, content),
		func(root *os.Root, name string, content io.Reader) error {
			return hostbox.ReplaceFileStaged(root, name, filepath.Base(at), content)
		})
	if err != nil {
		return refusedPath(p, fmt.Errorf("local sandbox %s: write %s: %w", b.layout.id, p, err), err)
	}
	return nil
}

// unwritable is whether err is the system refusing a write for permission
// or a read-only filesystem.
func unwritable(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, unix.EROFS)
}
