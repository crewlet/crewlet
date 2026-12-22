package store_test

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/store"
)

// THE FULL MARK IS A FILE AT ITS PAGE LIMIT, NEVER A FULL DISK, as this
// driver gives it ([store.ErrFull]): SQLite's contract lets SQLITE_FULL mean
// either, but a write the disk refuses for room (ENOSPC, /dev/full under the
// log) reaches a caller as the driver's I/O error, which the store marks
// ENOSPC by its kind and never as the page limit. A store's rebuild names its
// page limit by the mark alone (internal/sandbox/executor's rebuild.refused);
// a driver that marks a full disk too turns this red.
//
// Mutation: make ErrFull the driver's generic mark, and the full disk reads
// as it.
func TestTheFullMarkIsAFileAtItsPageLimitNeverAFullDisk(t *testing.T) {
	t.Parallel()
	exec := func(t *testing.T, walFull bool, qs ...string) error {
		t.Helper()
		p := filepath.Join(t.TempDir(), "x.db")
		if walFull {
			if err := os.Symlink("/dev/full", p+"-wal"); err != nil {
				t.Fatal(err)
			}
		}
		db, err := store.CreateForeign(t.Context(), p)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		for _, q := range qs {
			if _, err := db.ExecContext(t.Context(), q); err != nil {
				return err
			}
		}
		return nil
	}
	err := exec(t, false, "PRAGMA page_size = 4096", "PRAGMA max_page_count = 64", "CREATE TABLE t(a BLOB)",
		"INSERT INTO t VALUES(zeroblob(1048576))")
	if !errors.Is(err, store.ErrFull) {
		t.Errorf("a row past the file's page limit came to %v, want the full mark", err)
	}
	err = exec(t, true, "PRAGMA page_size = 4096", "CREATE TABLE t(a BLOB)", "INSERT INTO t VALUES(zeroblob(65536))")
	if errors.Is(err, store.ErrFull) || !errors.Is(err, syscall.ENOSPC) {
		t.Errorf("a write the disk refused for room came to %v, want ENOSPC and not the full mark", err)
	}
}
