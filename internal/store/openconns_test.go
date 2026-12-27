package store_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// A CLOSE RETURNS ONLY ONCE NOTHING READS THE FILE: a read, a write and a raw
// query's rows each run to their end under it, reading as they did, while a
// call that comes after it began is told the estate is not open.
//
// Mutations, each red: do not wait; count only what the pool's entry points
// draw, so the raw query is missed.
func TestACloseWaitsForWhatStillReadsTheFile(t *testing.T) {
	t.Parallel()
	count := func(ctx context.Context, q interface {
		QueryRowContext(context.Context, string, ...any) *sql.Row
	}) error {
		var n int
		return q.QueryRowContext(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&n)
	}
	for name, hold := range map[string]func(context.Context, *store.DB, func()) error{
		"a read": func(ctx context.Context, db *store.DB, held func()) error {
			return db.Read(ctx, func(tx *sql.Tx) error { held(); return count(ctx, tx) })
		},
		"a write": func(ctx context.Context, db *store.DB, held func()) error {
			return db.Tx(ctx, func(tx *sql.Tx) error { held(); return count(ctx, tx) })
		},
		"a raw query's rows": func(ctx context.Context, db *store.DB, held func()) error {
			rows, err := db.SQL().QueryContext(ctx, `SELECT version FROM schema_migrations`)
			if err != nil {
				return err
			}
			held()
			for rows.Next() {
			}
			return errors.Join(rows.Err(), rows.Close())
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				node, replicated := openReplicated(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
				defer func() { _ = node.Close() }()
				release := make(chan struct{})
				read, closed := make(chan error, 1), make(chan error, 1)
				go func() { read <- hold(t.Context(), replicated, func() { <-release }) }()
				synctest.Wait()
				go func() { closed <- node.CloseReplicated() }()
				synctest.Wait()
				early := false
				select {
				case err := <-closed:
					early = true
					t.Errorf("the close returned %v with %s still on the file", err, name)
				default:
				}
				if err := replicated.Read(t.Context(), func(*sql.Tx) error { return nil }); !errors.Is(err, store.ErrNoEstate) {
					t.Errorf("a read begun under the close = %v, want ErrNoEstate", err)
				}
				close(release)
				if err := <-read; err != nil {
					t.Errorf("%s under the close: %v, want it to run to its end", name, err)
				}
				if early {
					return
				}
				synctest.Wait()
				select {
				case err := <-closed:
					if err != nil {
						t.Errorf("CloseReplicated: %v", err)
					}
				default:
					t.Errorf("the close still waits with nothing on the file")
				}
			})
		})
	}
}

// AN ADOPTION WAITS OUT A COPY RUNNING ON THE FILE IT REPLACES, then folds the
// file's log and replaces it. A checkpoint beside a copy's hold answers busy:
// the adoption then failed for a fault of this node's own, with a peer's good
// snapshot in hand. The copy answers ErrNoEstate, as a call on a closed estate
// does, and leaves nothing behind.
//
// Mutation, red: do not wait, and the adoption fails at its checkpoint.
func TestAnAdoptionWaitsOutTheCopyOnItsFile(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		prepared := filepath.Join(dir, "prepared.db")
		donor, err := store.OpenEstate(t.Context(), store.EstateReplicated, prepared, store.Options{})
		if err != nil {
			t.Fatal(err)
		}
		if err = donor.Close(); err != nil {
			t.Fatal(err)
		}
		hold := storetest.NewCopyHold()
		node, replicated := openReplicated(t, filepath.Join(dir, "node.db"), store.Options{WrapDriver: hold.Wrap}, 1)
		defer func() { _ = node.Close() }()
		dest := filepath.Join(dir, "copy.db")
		copied, adopted := make(chan error, 1), make(chan error, 1)
		hold.Arm()
		defer hold.Release(errors.New("the case ended"))
		go func() {
			_, copyErr := replicated.Backup(t.Context(), dest)
			copied <- copyErr
		}()
		if held := hold.Wait(1, storetest.CopyHoldWait); held != 1 {
			t.Fatalf("%d copies are held at their VACUUM INTO, want one", held)
		}
		go func() {
			if closeErr := node.CloseReplicated(); closeErr != nil {
				adopted <- closeErr
				return
			}
			adopted <- store.AdoptFile(t.Context(), replicated.Path(), prepared)
		}()
		synctest.Wait()
		select {
		case err = <-adopted:
			t.Fatalf("the adoption ended (%v) with a copy still on the file", err)
		default:
		}
		// The estate is not the node's any more, and the copy is still what holds it up.
		if !node.Copying() {
			t.Error("a node whose estate's close waits for a copy says that none is taken")
		}
		hold.Release(nil)
		if err = <-adopted; err != nil {
			t.Fatalf("the adoption, once the copy ended: %v", err)
		}
		if err = <-copied; !errors.Is(err, store.ErrNoEstate) {
			t.Errorf("the copy the close waited out = %v, want ErrNoEstate", err)
		}
		if left, _ := filepath.Glob(dest + "*"); len(left) != 0 {
			t.Errorf("the copy left %v", left)
		}
		if _, err = node.OpenReplicated(t.Context(), 1); err != nil {
			t.Errorf("reopen after the adoption: %v", err)
		}
	})
}

// A PINNED WRITER HOLDS NO CLOSE UP between its transactions: the close hands
// its connection back, a transaction asked of it answers ErrNoEstate, and its
// owner's Close is no error.
//
// Mutations, each red: leave the pinned connections to their owners (the close
// waits for ever); answer the connection's own end from the owner's Close.
func TestACloseHandsBackAnIdlePinnedWriter(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		node, replicated := openReplicated(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
		defer func() { _ = node.Close() }()
		w, err := replicated.Writer(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if err = node.CloseReplicated(); err != nil {
			t.Fatalf("CloseReplicated: %v", err)
		}
		if err = w.Tx(t.Context(), func(*sql.Tx) error { return nil }); !errors.Is(err, store.ErrNoEstate) {
			t.Errorf("a transaction on the writer after the close = %v, want ErrNoEstate", err)
		}
		if err = w.Close(); err != nil {
			t.Errorf("the owner's Close after it: %v", err)
		}
	})
}
