package backup

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"syscall"
)

// openRoom is what a test restore wants free beside the copy it opens, for the
// files an open writes there. SIXTY-FOUR MEBIBYTES: many times what they take, and
// little beside a database worth a backup.
const openRoom = 64 << 20

// testRun is a test restore that is running: stop ends it, saying why, and ended is
// closed once it has, with what it wrote gone.
type testRun struct {
	stop  context.CancelCauseFunc
	ended chan struct{}
}

// Test reads the backup in dir as a restore would and stops short of being one:
// every file against its digest and whether this build can restore it ([Verify]),
// then each store copy written into scratch, a directory of the caller's, opened
// there and integrity-checked ([Verified.OpenStores]). One at a time.
//
// IT LEAVES THE NODE WHAT A SCHEDULED BACKUP DOES ([share.leaves]), since nobody
// chose its moment either, and is refused before a byte is read where the disk has
// less ([NoRoomError]). A BACKUP TAKES ITS PLACE, whose room it would take: beside
// one it does not begin, and one that begins ends it ([ErrBackupRunning]).
//
// [ErrUnverified] is a word against the backup, and every other error none.
func (s *Service) Test(ctx context.Context, dir, scratch string) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	run := &testRun{stop: stop, ended: make(chan struct{})}
	defer close(run.ended)
	// KNOWN BEFORE IT ASKS, as a backup claims its run before it looks for a test:
	// of two that begin together, one sees the other.
	s.testing.Store(run)
	defer s.testing.Store(nil)
	if s.running.Load() {
		return ErrBackupRunning
	}
	err := s.test(ctx, dir, scratch)
	if cause := context.Cause(ctx); err != nil && cause != nil {
		// CUT SHORT, which a file half read tells as the backup's fault.
		return fmt.Errorf("backup: the test restore of %s was ended: %w", dir, cause)
	}
	return err
}

func (s *Service) test(ctx context.Context, dir, scratch string) error {
	m, err := readManifest(dir)
	if err != nil {
		return err
	}
	room, err := s.Room(scratch)
	if err != nil {
		return err
	}
	// ONE COPY AT A TIME, so the largest is all it ever holds.
	var holds int64 = openRoom
	for _, st := range m.Stores {
		holds = max(holds, st.Bytes+openRoom)
	}
	short := &NoRoomError{Testing: true, Dir: scratch, Needs: holds + room.Leaves, Leaves: room.Leaves, Free: room.Free}
	if short.Free < short.Needs {
		return short
	}
	v, err := Verify(ctx, dir, s.logs, nil)
	if err != nil {
		return err
	}
	if err = v.OpenStores(ctx, scratch, nil); err == nil {
		return nil
	}
	if free, freeErr := s.volumeFree(scratch); freeErr == nil && diskWasFull(err, free, holds) {
		short.Needs, short.err = 0, err
		return short
	}
	return err
}

// diskWasFull reports whether err is the disk's rather than the backup's, for a copy
// that wanted holds bytes and left free of them once it was removed: a write the disk
// refused, or a copy that would not open where the disk had no room for that either,
// which the driver does not tell apart from a bad one.
func diskWasFull(err error, free, holds int64) bool { return filled(err) || free < holds }

// endTest ends the test restore that is running, if one is, and returns once it
// has: its room is the backup's that asks.
func (s *Service) endTest(ctx context.Context) error {
	run := s.testing.Load()
	if run == nil {
		return nil
	}
	run.stop(ErrBackupRunning)
	select {
	case <-run.ended:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("backup: waiting for a test restore on this node to end: %w", ctx.Err())
	}
}

// filled reports a write a disk refused for want of room.
func filled(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT)
}

// Withdraw takes back what this node announced of the backup in dir, which a test
// found no restore would take: no log is trimmed on its word again
// ([coord.BackupPoint.Verified]), and `backup_age` stands until another is taken.
// What was announced since is of another backup and is left as it is.
func (s *Service) Withdraw(ctx context.Context, dir string) error {
	s.announcing.Lock()
	defer s.announcing.Unlock()
	points, err := s.backups.BackupPoints(ctx)
	if err != nil {
		return fmt.Errorf("backup: read the fleet's backup register: %w", err)
	}
	for _, p := range points {
		if p.Owner != s.nodeID || !p.Verified || filepath.Clean(p.Dir) != filepath.Clean(dir) {
			continue
		}
		p.Verified = false
		if err := s.backups.PutBackupPoint(ctx, p); err != nil {
			return fmt.Errorf("backup: take back the announcement of %s: %w", dir, err)
		}
	}
	return nil
}
