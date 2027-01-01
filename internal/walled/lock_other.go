//go:build !linux

package walled

// StartAgain gives nothing up here, and starts nothing again: every wall is Linux's. It
// yields the processors, unless a person waits, and returns nil, or [ErrNoLock] where there
// is to be no process without Landlock.
func StartAgain(keep Keep, _ func(wall, dir string) []string) error {
	if keep.Must {
		return ErrNoLock
	}
	if !keep.Prompt {
		yield()
	}
	return nil
}

// RefuseStarts refuses nothing here.
func RefuseStarts() error { return nil }

// GiveUp gives nothing up here, and names no wall.
func GiveUp(string) ([]string, error) { return []string{}, nil }
