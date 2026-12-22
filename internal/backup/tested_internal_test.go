package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A BACKUP HAS A TEST RESTORE'S ROOM BEFORE IT BEGINS: it asks the one running to
// end, saying why, and writes nothing until it has. Whoever asked for the backup may
// give up meanwhile.
//
// Mutations: begin beside it, or as soon as it was asked, and the backup's directory
// is there.
func TestABackupWaitsForTheTestRestoreItEnds(t *testing.T) {
	t.Parallel()
	ctx, giveUp := context.WithCancel(t.Context())
	defer giveUp()
	s := &Service{}
	var why error
	s.testing.Store(&testRun{ended: make(chan struct{}), stop: func(cause error) {
		why = cause
		giveUp()
	}})
	dir := filepath.Join(t.TempDir(), "backup")
	if _, err := s.Take(ctx, dir); !errors.Is(err, context.Canceled) {
		t.Errorf("a backup given up while a test restore was ending answers %v, want the giving up", err)
	}
	if !errors.Is(why, ErrBackupRunning) {
		t.Errorf("the test restore was ended with %v, want %v", why, ErrBackupRunning)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the backup began before the test restore had ended (stat: %v)", err)
	}
	if s.running.Load() {
		t.Error("no backup can be taken after it")
	}
}

// A FULL DISK IS NO WORD AGAINST A BACKUP, however it is told: by a write it refused,
// or by a copy that would not open where there was no room for that.
//
// Mutations: read either alone, and the other's backup is refused.
func TestAFullDiskIsNoFaultOfTheBackup(t *testing.T) {
	t.Parallel()
	other := fmt.Errorf("%w: the copy will not open", ErrUnverified)
	for name, tc := range map[string]struct {
		err  error
		free int64
		want bool
	}{
		"a full disk":              {fmt.Errorf("copy: %w", &os.PathError{Op: "write", Path: "x", Err: syscall.ENOSPC}), 100, true},
		"a spent quota":            {&os.PathError{Op: "write", Path: "x", Err: syscall.EDQUOT}, 100, true},
		"no room left to open one": {other, 99, true},
		"room to open one":         {other, 100, false},
	} {
		if got := diskWasFull(tc.err, tc.free, 100); got != tc.want {
			t.Errorf("%s: the disk's fault %v, want %v", name, got, tc.want)
		}
	}
}
