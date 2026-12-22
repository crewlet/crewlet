package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	turso "turso.tech/database/tursogo"
)

// checkpointAnswered is driver hooks under which every explicit checkpoint is
// answered with rows, as the driver gave them, in its place.
func checkpointAnswered(rows ...[]driver.Value) *driverHooks {
	return &driverHooks{answer: func(q string) driver.Rows {
		if q != `PRAGMA wal_checkpoint(TRUNCATE)` {
			return nil
		}
		return &answerRows{cols: []string{"busy", "log", "checkpointed"}, rows: rows}
	}}
}

// onFullExt4 is the row the driver answered a TRUNCATE checkpoint with on a
// full ext4 volume, at pages of 4, 16 and 64 KiB alike, with no error and the
// log left whole (#2910's measurement,
// https://github.com/crewlet/crewlet/issues/2910#issuecomment-7922726809).
var onFullExt4 = []driver.Value{int64(1), nil, nil}

// AN EXPLICIT CHECKPOINT IS READ BY ITS ROW: the driver answers one that left
// the log unfolded with no error, so no row, a busy one, a NULL count or fewer
// frames folded than logged is ErrCheckpointIncomplete naming the file, never
// ENOSPC, since a reader holding the log answers busy too. The success shape
// is the driver's 0, 0, 0 (the same measurement), answered live here as well;
// a failure of the driver's keeps its own mark.
//
// Mutation: ignore busy, a NULL, log against checkpointed, or no row, and a
// row goes red.
func TestAnExplicitCheckpointIsReadByItsRow(t *testing.T) {
	t.Parallel()
	refused := fmt.Errorf("%w: database is locked", turso.ErrTursoBusy)
	for _, c := range []struct {
		name       string
		hooks      *driverHooks
		incomplete bool
		mark       error
	}{
		{"as on a full ext4 volume", checkpointAnswered(onFullExt4), true, nil},
		{"folded whole, as the driver answers it", checkpointAnswered([]driver.Value{int64(0), int64(0), int64(0)}), false, nil},
		{"folded whole, its frames counted", checkpointAnswered([]driver.Value{int64(0), int64(7), int64(7)}), false, nil},
		{"busy, its frames counted", checkpointAnswered([]driver.Value{int64(1), int64(7), int64(7)}), true, nil},
		{"a NULL log", checkpointAnswered([]driver.Value{int64(0), nil, int64(0)}), true, nil},
		{"fewer frames folded than logged", checkpointAnswered([]driver.Value{int64(0), int64(7), int64(3)}), true, nil},
		{"no row", checkpointAnswered(), true, nil},
		{"the driver's own failure", &driverHooks{query: func(q string) error {
			if strings.Contains(q, "wal_checkpoint") {
				return refused
			}
			return nil
		}}, false, turso.ErrTursoBusy},
		{"live", &driverHooks{}, false, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p := filepath.Join(t.TempDir(), "x.db")
			pool, err := openPrepared(t.Context(), p, Options{MaxOpenConns: 1, WrapDriver: c.hooks.wrap})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = pool.Close() }()
			if _, err = pool.ExecContext(t.Context(), "CREATE TABLE t(a)"); err != nil {
				t.Fatal(err)
			}
			err = Checkpoint(t.Context(), pool, p)
			switch {
			case errors.Is(err, ErrCheckpointIncomplete) != c.incomplete:
				t.Errorf("the checkpoint came to %v, incomplete = %v, want %v", err, !c.incomplete, c.incomplete)
			case c.incomplete && (!strings.Contains(err.Error(), p) || errors.Is(err, syscall.ENOSPC)):
				t.Errorf("the checkpoint came to %v, want it naming %s and no full disk", err, p)
			case c.mark != nil && !errors.Is(err, c.mark):
				t.Errorf("the checkpoint came to %v, its driver's mark %v lost", err, c.mark)
			case !c.incomplete && c.mark == nil && err != nil:
				t.Errorf("the checkpoint came to %v, want it folded", err)
			}
		})
	}
}

// AN ADOPTION STOPS AT A CHECKPOINT THAT LEFT ITS LOG UNFOLDED, before any
// sidecar goes and before the rename: the live database stays the old one and
// the prepared one stays where it was, for the caller's retry.
//
// Mutation: carry on past the checkpoint's error, and the donor replaces the
// live database.
func TestAnAdoptionStopsAtACheckpointThatLeftItsLogUnfolded(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	live, prepared := filepath.Join(dir, "live.db"), filepath.Join(dir, "prepared.db")
	seedProbe(t, live, "the-old-one")
	seedProbe(t, prepared, "the-donor")
	var err error
	for _, step := range adoptSteps(live, prepared, Options{WrapDriver: checkpointAnswered(onFullExt4).wrap}) {
		if err = step.run(t.Context()); err != nil {
			break
		}
	}
	if !errors.Is(err, ErrCheckpointIncomplete) {
		t.Errorf("an adoption whose checkpoint left its log came to %v, want it stopped by the checkpoint", err)
	}
	if _, statErr := os.Stat(prepared); statErr != nil {
		t.Errorf("the prepared database is gone after a stopped adoption: %v", statErr)
	}
	if mark, _ := readProbe(t, live); mark != "the-old-one" {
		t.Errorf("a stopped adoption left the live database saying %q, want the old one", mark)
	}
}

// A SCRUB STOPS AT A CHECKPOINT THAT LEFT ITS DELETIONS IN THE LOG, before the
// sidecars are removed: removing them would take the deletions with them, and
// the file checksummed and offered next would carry the rows it was scrubbed
// of.
//
// Mutation: remove the sidecars past the checkpoint's error, and the log is
// gone and the scrub answers success.
func TestAScrubStopsAtACheckpointThatLeftItsDeletionsInTheLog(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "artefact.db")
	pool, err := openPrepared(t.Context(), p, Options{MaxOpenConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.ExecContext(t.Context(), "CREATE TABLE local_rows (id INTEGER PRIMARY KEY)")
	if err == nil {
		_, err = pool.ExecContext(t.Context(), "INSERT INTO local_rows (id) VALUES (1), (2), (3)")
	}
	if err = errors.Join(err, pool.Close()); err != nil {
		t.Fatal(err)
	}
	ctx := context.WithoutCancel(t.Context())
	scrubbed, err := scrubFile(ctx, p, []string{"local_rows"}, Options{WrapDriver: checkpointAnswered(onFullExt4).wrap})
	if !errors.Is(err, ErrCheckpointIncomplete) || scrubbed != nil {
		t.Errorf("a scrub whose checkpoint left its log came to %v, %v, want it stopped by the checkpoint",
			scrubbed, err)
	}
	if _, statErr := os.Stat(p + "-wal"); statErr != nil {
		t.Errorf("the log holding the scrub's deletions is gone after a stopped scrub: %v", statErr)
	}
}
