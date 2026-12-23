package machine

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
)

// TreeBytes is the size of every regular file at and under path: nothing for a
// path that is not there, nor for a file that goes while it is read. A link is
// never followed.
func TreeBytes(path string) (int64, error) {
	var total int64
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
			total += info.Size()
		}
		return nil
	})
	return total, err
}
