package machine

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// TreeBytes is the size of every regular file at and under path: nothing for a
// path that is not there, nor for a file that goes while it is read. A link is
// never followed, and a file with several names there counts once.
func TreeBytes(path string) (int64, error) {
	var total int64
	counted := map[string][]fs.FileInfo{} // By length and time, since only a pair tells whether it is one file.
	err := filepath.WalkDir(path, func(at string, entry fs.DirEntry, err error) error {
		var info fs.FileInfo
		if err == nil && entry.Type().IsRegular() {
			info, err = entry.Info()
		}
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			return fmt.Errorf("machine: measure %s: %w", at, err)
		case info != nil:
			like := fmt.Sprint(info.Size(), info.ModTime().UnixNano())
			if !slices.ContainsFunc(counted[like], func(other fs.FileInfo) bool { return os.SameFile(info, other) }) {
				counted[like], total = append(counted[like], info), total+info.Size()
			}
		}
		return nil
	})
	return total, err
}
