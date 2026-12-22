//go:build linux || darwin

package machine

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// StatVolume reads the volume dir is on. A DIRECTORY NOT MADE YET is judged by
// the nearest above it that exists, the volume it will be made on; any other
// failure is an error.
func StatVolume(dir string) (VolumeStat, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return VolumeStat{}, fmt.Errorf("machine: read the volume of %s: %w", dir, err)
	}
	for at := dir; ; {
		var st unix.Stat_t
		err := unix.Stat(at, &st)
		if err == nil {
			return statAt(at, uint64(st.Dev)) //nolint:unconvert // int32 on darwin
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return VolumeStat{}, fmt.Errorf("machine: read the volume of %s: %w", dir, err)
		}
		parent := filepath.Dir(at)
		if parent == at {
			return VolumeStat{}, fmt.Errorf("machine: no directory above %s exists", dir)
		}
		at = parent
	}
}

// statAt is the volume of a directory that exists, on device dev.
func statAt(dir string, dev uint64) (VolumeStat, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return VolumeStat{}, fmt.Errorf("machine: read the volume of %s: %w", dir, err)
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	block := blockOf(&st)
	return VolumeStat{Path: dir, Dev: dev, FSID: st.Fsid.Val, Block: block, Blocks: st.Blocks, Free: st.Bfree,
		Available: int64(st.Bavail) * block, Mount: mountedOn(&st)}, nil
}
