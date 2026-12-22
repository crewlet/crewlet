package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/store"
)

// A DISK THAT FILLS UNDER A BACKUP TAKES THE BACKUP WITH IT, whichever write it
// refused: what the backup wrote is removed, by name, and what somebody else put
// in the directory meanwhile is not. Any other failure leaves the part that was
// written, which has no manifest and so is no backup.
//
// Mutation: clear the whole directory and the stranger's file goes; read only
// ENOSPC and a spent quota leaves everything.
func TestADiskThatFillsTakesTheBackupWithIt(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		err    error
		clears bool
	}{
		"a full disk":   {&os.PathError{Op: "write", Path: "x", Err: syscall.ENOSPC}, true},
		"a spent quota": {&os.PathError{Op: "write", Path: "x", Err: syscall.EDQUOT}, true},
		"the reserve":   {fmt.Errorf("%w: write x: %w", errDestination, errReserve), true},
		"another fault": {&os.PathError{Op: "write", Path: "x", Err: syscall.EIO}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			ours := []string{"store.db", "store.db-wal", "store-replicated.db", "streams/A.snapshot",
				"objects/files/k", "manifest.json.part"}
			for _, file := range append(slices.Clone(ours), "notes.txt") {
				path := filepath.Join(dir, file)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			d := &disk{dir: dir, free: 7, same: func(_, b string) bool { return b == "/beside" }}
			err := d.ranOut(c.err)
			if !errors.Is(err, c.err) {
				t.Errorf("the cause is lost: %v", err)
			}
			var short *NoRoomError
			if got := errors.As(err, &short); got != c.clears || got && (short.Dir != dir || short.Free != 7) {
				t.Errorf("told as %v, want a NoRoomError: %v", err, c.clears)
			}
			for _, file := range ours {
				if _, err := os.Stat(filepath.Join(dir, file)); errors.Is(err, os.ErrNotExist) != c.clears {
					t.Errorf("%s: stat = %v, want it removed: %v", file, err, c.clears)
				}
			}
			if _, err := os.Stat(filepath.Join(dir, "notes.txt")); err != nil {
				t.Errorf("a file the backup never wrote is gone: %v", err)
			}
		})
	}
	if err := (&disk{dir: t.TempDir()}).ranOut(nil); err != nil {
		t.Errorf("a backup that finished reads as %v", err)
	}
}

// A COPY REFUSED BY THE DISK ITS TEMPORARY FILES GO TO IS NOT TOLD AS THE
// BACKUP'S OWN: a database's copy fills both and the driver names neither, so
// where they are two disks the reader is told of both.
//
// Mutation: never ask, and whoever reads it makes room on the wrong one.
func TestACopyThatMayHaveFilledItsTemporaryDiskSaysSo(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		err       error
		temporary bool
	}{
		"temporary files elsewhere": {&store.CopyRefusedError{Temporary: []string{"/beside", "/scratch"},
			Err: syscall.ENOSPC}, true},
		"temporary files beside it": {&store.CopyRefusedError{Temporary: []string{"/beside"},
			Err: syscall.ENOSPC}, false},
		"a write of its own": {&os.PathError{Op: "write", Path: "x", Err: syscall.ENOSPC}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := &disk{dir: t.TempDir(), same: func(_, b string) bool { return b == "/beside" }}
			var short *NoRoomError
			if err := d.ranOut(c.err); !errors.As(err, &short) || short.Temporary != c.temporary {
				t.Errorf("told as %+v, want Temporary %v", err, c.temporary)
			}
		})
	}
}

// THE SIZES NEVER READ AS ENOUGH: a disk a byte short of what a backup needs has
// less in words too, though both are whole mebibytes.
//
// Mutation: round both the same way and they read alike.
func TestADiskAByteShortNeverReadsAsEnough(t *testing.T) {
	t.Parallel()
	for _, needs := range []int64{5 << 30, 5<<30 + 1, 1034<<20 + 1<<19} {
		short := &NoRoomError{Needs: needs, Free: needs - 1}
		if n, f := short.Sizes(); n == f {
			t.Errorf("a disk a byte short of %d reads as having %s of %s", needs, f, n)
		}
	}
}
