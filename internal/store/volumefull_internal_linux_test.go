package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
	turso "turso.tech/database/tursogo"
)

// fullUnderLog is a store at a fresh path under dir holding t(a BLOB), its
// log /dev/full: every write the driver makes there is refused for room, as
// on a full disk, with the driver's own words ("no storage space").
func fullUnderLog(t *testing.T, ready func(context.Context, *sql.DB) error) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "x.db")
	pool, err := openPrepared(t.Context(), p, Options{MaxOpenConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err = ready(t.Context(), pool); err == nil {
		_, err = pool.ExecContext(t.Context(), "PRAGMA wal_checkpoint(TRUNCATE)")
	}
	if closeErr := pool.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Remove(p + "-wal")
	}
	if err == nil {
		err = os.Symlink("/dev/full", p+"-wal")
	}
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// A WRITE REFUSED FOR ROOM IS A FULL DISK on every way a write reaches the
// driver: a statement, a commit, a write that returns rows (its refusal comes
// out of the rows) and a prepared statement, on a store and on a foreign
// file. /dev/full under the log refuses each with a real ENOSPC, so this is
// what turns red the day the driver rewords its StorageFull kind
// ([volumeKinds]), and the refusal keeps the driver's error.
//
// Mutations, each red: never mark, match the whole message rather than the
// kind, or leave a way unwrapped (the rows, the statement, the transaction, a
// foreign file).
func TestAWriteRefusedForRoomIsAFullDisk(t *testing.T) {
	t.Parallel()
	table := func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, "CREATE TABLE t(a BLOB)")
		return err
	}
	ways := map[string]func(context.Context, *sql.DB) error{
		"a statement": func(ctx context.Context, db *sql.DB) error {
			_, err := db.ExecContext(ctx, "INSERT INTO t VALUES(zeroblob(65536))")
			return err
		},
		"a commit": func(ctx context.Context, db *sql.DB) error {
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, "INSERT INTO t VALUES(zeroblob(100))"); err != nil {
				_ = tx.Rollback()
				return err
			}
			return tx.Commit()
		},
		"a write returning rows": func(ctx context.Context, db *sql.DB) error {
			rows, err := db.QueryContext(ctx, "INSERT INTO t VALUES(zeroblob(100)) RETURNING rowid")
			if err != nil {
				return err
			}
			for rows.Next() {
				var id int64
				if err = rows.Scan(&id); err != nil {
					return errors.Join(err, rows.Close())
				}
			}
			return errors.Join(rows.Err(), rows.Close())
		},
		"a prepared statement": func(ctx context.Context, db *sql.DB) error {
			st, err := db.PrepareContext(ctx, "INSERT INTO t VALUES(?)")
			if err != nil {
				return err
			}
			_, err = st.ExecContext(ctx, make([]byte, 100))
			return errors.Join(err, st.Close())
		},
	}
	check := func(t *testing.T, way, p string, err error) {
		t.Helper()
		switch {
		case err == nil:
			t.Fatalf("%s wrote to /dev/full", way)
		case !errors.Is(err, syscall.ENOSPC):
			t.Errorf("%s came to %v, no full disk", way, err)
		case !errors.Is(err, turso.ErrTursoGeneric):
			t.Errorf("%s came to %v, the driver's error lost", way, err)
		case !strings.Contains(err.Error(), filepath.Dir(p)):
			t.Errorf("%s came to %v, naming no directory %s", way, err, filepath.Dir(p))
		}
	}
	for kind, open := range map[string]func(*testing.T, string) (*sql.DB, error){
		"a store": func(t *testing.T, p string) (*sql.DB, error) {
			return openPrepared(t.Context(), p, Options{MaxOpenConns: 1})
		},
		// A foreign file's transaction is the driver's own, where a store's
		// is begin.go's statements: its commit passes the mark's transaction.
		"a foreign file": func(t *testing.T, p string) (*sql.DB, error) {
			return openForeign(t.Context(), p, foreignSession)
		},
	} {
		for way, write := range ways {
			t.Run(kind+"/"+way, func(t *testing.T) {
				t.Parallel()
				p := fullUnderLog(t, table)
				db, err := open(t, p)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = db.Close() }()
				check(t, kind+"'s "+way, p, write(t.Context(), db))
			})
		}
	}
}

// A MIGRATION REFUSED ON A FULL VOLUME IS THE HOST'S ([MigrationEnvironment]),
// never a defect of the file it applied: the driver's refusal alone is its
// generic mark, which reads as a statement the driver refused as written. The
// node estate's first file is applied as the runner applies each
// ([DB.applyOne]); the runner opens with its ledger's CREATE, which a log on
// /dev/full refuses before any file (measured).
//
// Mutation: drop ENOSPC from migrationFailureOf's environment arm, and the
// class comes to statement.
func TestAMigrationRefusedOnAFullVolumeIsTheHosts(t *testing.T) {
	t.Parallel()
	first := SchemaVersions(EstateNode)[0]
	body, err := schemaFS.ReadFile(path.Join("schema", string(EstateNode), first))
	if err != nil {
		t.Fatal(err)
	}
	p := fullUnderLog(t, func(ctx context.Context, db *sql.DB) error {
		return (&DB{sql: db}).createMigrationLedger(ctx)
	})
	pool, err := openPrepared(t.Context(), p, Options{MaxOpenConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pool.Close() }()
	err = (&DB{sql: pool}).applyOne(t.Context(), first, string(body))
	if got := migrationFailureOf(err); got != MigrationEnvironment || !errors.Is(err, syscall.ENOSPC) {
		t.Errorf("migration %s refused on a full volume came to %v, classed %s, want a full disk classed %s",
			first, err, got, MigrationEnvironment)
	}
}

// refusedWritesEnv makes a run of this binary the child of
// TestAVolumesRefusalIsToldByItsKind, its value the errno its writes meet;
// refusedWritesSaid is what the child prints once it has judged a refusal.
const (
	refusedWritesEnv  = "CREWLET_TEST_REFUSED_WRITES"
	refusedWritesSaid = "refused writes judged"
)

// refusedWritesTimeout is how long that child may run before it ends itself,
// saying where it stood: it was measured at 1.2 s under the race detector on
// two cores, so a minute is a stuck child on any runner, and well within the
// package's own. refusedWritesWaitDelay bounds the wait for its output past
// its end: it starts no process, so its pipes close with it.
const (
	refusedWritesTimeout   = time.Minute
	refusedWritesWaitDelay = 5 * time.Second
)

// A VOLUME'S REFUSAL IS TOLD BY ITS KIND, on real refusals: a full disk, a
// quota spent and a read-only filesystem, the last two of which no test can
// mount without root. A child process has the kernel refuse its every
// positioned write with the errno (a seccomp filter), so the kind's words are
// the driver's own, and this turns red the day it rewords one. Each is the
// host's to a migration.
//
// Mutations, each red: drop a kind from [volumeKinds], or give two kinds one
// errno.
func TestAVolumesRefusalIsToldByItsKind(t *testing.T) {
	t.Parallel()
	if v := os.Getenv(refusedWritesEnv); v != "" {
		n, err := strconv.ParseUint(v, 10, 16)
		if err != nil {
			t.Fatal(err)
		}
		judgeRefusedWrite(t, syscall.Errno(n))
		return
	}
	for name, errno := range map[string]syscall.Errno{
		"a full disk": syscall.ENOSPC, "a quota spent": syscall.EDQUOT, "a read-only filesystem": syscall.EROFS,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.CommandContext(t.Context(), os.Args[0], //nolint:gosec // os.Args[0] is this test binary
				"-test.run=^TestAVolumesRefusalIsToldByItsKind$", "-test.timeout="+refusedWritesTimeout.String())
			cmd.Env = append(os.Environ(), refusedWritesEnv+"="+strconv.Itoa(int(errno)))
			cmd.WaitDelay = refusedWritesWaitDelay
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(out), refusedWritesSaid) {
				t.Errorf("a store whose writes meet %v: %v\n%s", errno, err, out)
			}
		})
	}
}

// judgeRefusedWrite opens a store, has the kernel refuse this process's
// writes with errno, and holds a write's failure to it.
func judgeRefusedWrite(t *testing.T, errno syscall.Errno) {
	t.Helper()
	pool, err := openPrepared(t.Context(), filepath.Join(t.TempDir(), "x.db"), Options{MaxOpenConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pool.Close() }()
	if _, err = pool.ExecContext(t.Context(), "CREATE TABLE t(a BLOB)"); err != nil {
		t.Fatal(err)
	}
	if err = refuseWrites(errno); err != nil {
		t.Fatalf("refuse this process's writes: %v", err)
	}
	_, err = pool.ExecContext(t.Context(), "INSERT INTO t VALUES(zeroblob(65536))")
	if !errors.Is(err, errno) || !errors.Is(err, turso.ErrTursoGeneric) {
		t.Errorf("a write came to %v, want %v with the driver's error behind it", err, errno)
	}
	if got := migrationFailureOf(err); got != MigrationEnvironment {
		t.Errorf("a migration refused so is classed %s, want %s", got, MigrationEnvironment)
	}
	t.Logf("%v", err)
	_, _ = os.Stdout.WriteString(refusedWritesSaid + "\n")
}

// refuseWrites has the kernel answer errno to every positioned write of this
// process's, on every thread, for as long as it lives: a store's writes, and
// none of a test binary's own, which are plain ones. It needs no privilege.
func refuseWrites(errno syscall.Errno) error {
	calls := []uint32{unix.SYS_PWRITE64, unix.SYS_PWRITEV, unix.SYS_PWRITEV2}
	// The call's number is the first word a filter is handed.
	filter := []unix.SockFilter{{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS}}
	for i, call := range calls {
		filter = append(filter, unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K,
			Jt: uint8(len(calls) - i), K: call}) //nolint:gosec // at most three
	}
	filter = append(filter,
		unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW},
		unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(errno)}) //nolint:gosec // an errno
	prog := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]} //nolint:gosec // six
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	unsynced, _, e := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER,
		unix.SECCOMP_FILTER_FLAG_TSYNC, uintptr(unsafe.Pointer(&prog))) //nolint:gosec // the call's own argument
	runtime.KeepAlive(filter)
	if e != 0 {
		return e
	}
	if unsynced != 0 {
		return errors.New("a thread did not take the filter: " + strconv.Itoa(int(unsynced)))
	}
	return nil
}
