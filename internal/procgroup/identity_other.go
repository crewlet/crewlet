//go:build !linux && !darwin

package procgroup

import (
	"context"
	"errors"
	"time"
)

// inspect has no kernel record to read on a platform outside the release
// matrix. It says so rather than answering "no such process", because absence
// is what licenses a caller to act on a pid, and an unread record licenses
// nothing.
func inspect(int) (Process, bool, error) {
	return Process{}, false, errors.ErrUnsupported
}

// bootID has none either.
func bootID() (string, error) { return "", errors.ErrUnsupported }

// groupLiving has no kernel record to read either, for the same reason: a
// group reported as having no living member is one a caller may discard.
func groupLiving(int) (bool, error) {
	return false, errors.ErrUnsupported
}

// groupCPU has no record to read either, and says so rather than answering a
// group that spent nothing.
func groupCPU(int) (time.Duration, error) {
	return 0, errors.ErrUnsupported
}

// uses has no record to read either.
func (t *Tally) uses(context.Context, map[string]bool) (Use, map[string]Use, error) {
	return Use{}, nil, errors.ErrUnsupported
}

// allSpent, all and unshown have no table to read either.
func allSpent(context.Context) ([]Spent, error)   { return nil, errors.ErrUnsupported }
func all(context.Context, string) ([]Seen, error) { return nil, errors.ErrUnsupported }
func unshown() (Unshown, error)                   { return Unshown{}, errors.ErrUnsupported }
