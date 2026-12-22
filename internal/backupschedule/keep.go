package backupschedule

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/machine"
)

// Keep is which finished backups stay: the newest Last of them, and the last of
// each of the newest Daily days (UTC) that have one.
//
// DAYS THAT HAVE ONE, never the last few on the calendar: a node that was off
// for a week still holds what it had, until new days take their place.
type Keep struct{ Last, Daily int }

// drops is which of the backups taken at these times Keep lets go.
func (k Keep) drops(stamps []time.Time) []time.Time {
	newest := slices.SortedFunc(slices.Values(stamps), func(a, b time.Time) int { return b.Compare(a) })
	var out []time.Time
	day, days := "", 0
	for i, at := range newest {
		stays := i < k.Last
		if d := at.UTC().Format(time.DateOnly); d != day {
			day, days = d, days+1
			stays = stays || days <= k.Daily
		}
		if !stays {
			out = append(out, at)
		}
	}
	return out
}

// givesBack is how much of the disk removing the first n+1 of dirs gives back,
// for each n.
//
// A FILE COUNTS WITH THE LAST OF ITS NAMES: backups share the company's files by
// linking them, so most of an old one is also in the next, and counted whole it
// would promise room its removal does not make.
func givesBack(ctx context.Context, dirs []string) ([]int64, error) {
	type file struct{ dev, ino uint64 }
	met := map[file]int{}
	out := make([]int64, 0, len(dirs))
	var total int64
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err == nil {
				err = ctx.Err()
			}
			if err != nil || !entry.Type().IsRegular() {
				return err
			}
			info, err := os.Lstat(path)
			if err != nil {
				return err
			}
			st, ok := info.Sys().(*syscall.Stat_t)
			if !ok {
				return fmt.Errorf("%s: this platform does not say how many names a file has", path)
			}
			//nolint:gosec,unconvert // a device's, an inode's and a link count's types differ by platform
			id, names := file{dev: uint64(st.Dev), ino: uint64(st.Ino)}, int(st.Nlink)
			if met[id]++; met[id] == names {
				total += info.Size()
				delete(met, id)
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("backupschedule: measure %s: %w", dir, err)
		}
		out = append(out, total)
	}
	return out, nil
}

// Holds is how much of its disk the backups under a node's own directory take
// up, one a stop cut short and a test restore's copy included: what the disk has
// again once they have given way, for whatever the node sizes from its free space
// ([Options.Dir]).
func Holds(dir string) (int64, error) {
	entries, err := os.ReadDir(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("backupschedule: read %s: %w", dir, err)
	}
	var dirs []string
	for _, entry := range entries {
		_, err := time.Parse(Layout, entry.Name())
		if entry.IsDir() && (err == nil || entry.Name() == scratchDir) {
			dirs = append(dirs, filepath.Join(dir, entry.Name()))
		}
	}
	return takeUp(dirs)
}

// takeUp is how much of the disk the backups at dirs take up, the oldest first.
//
// THE COMPANY'S FILES COUNT ONCE, as the newest finished one's manifest sums
// them: the backups share them, and a company may keep a million, whose names no
// start should wait to read.
func takeUp(dirs []string) (int64, error) {
	var own, shared int64
	for _, dir := range dirs {
		bytes, err := unshared(dir)
		if err != nil {
			return 0, err
		}
		own += bytes
		if m, err := backup.ReadManifest(dir); err == nil && m.Objects != nil && m.Objects.Dir != "" {
			shared = m.Objects.Bytes
		}
	}
	return own + shared, nil
}

// unshared is the size of what a backup holds but the company's files.
func unshared(dir string) (int64, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, fmt.Errorf("backupschedule: read %s: %w", dir, err)
	}
	var total int64
	for _, entry := range entries {
		if entry.Name() == backup.ObjectsDirName {
			continue
		}
		bytes, err := machine.TreeBytes(filepath.Join(dir, entry.Name()))
		if err != nil {
			return 0, fmt.Errorf("backupschedule: %w", err)
		}
		total += bytes
	}
	return total, nil
}
