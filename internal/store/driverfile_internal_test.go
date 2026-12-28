package store

import (
	"bytes"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/crewlet/crewlet/internal/logging"
)

// OpenBare is a pool on path with no session state, for a test of what the
// driver does on its own defaults.
func OpenBare(path string) (*sql.DB, error) {
	drv, err := registeredDriver()
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(&connector{drv: drv, path: path}), nil
}

// handedDriver keeps what it is asked to open and opens nothing.
type handedDriver struct{ dsn string }

func (d *handedDriver) Open(dsn string) (driver.Conn, error) { d.dsn = dsn; return nil, errStub }

// EVERY STRING THE DRIVER IS HANDED IS TOO LONG FOR A STACK, AND STILL NAMES
// WHAT IT NAMED, whichever way the path was written.
//
// Mutations, each red: hand the path on as it is; pad it by one `/.` too few;
// pad no feature list; keep the memory path's own name.
func TestEveryStringTheDriverReadsIsTooLongForAStack(t *testing.T) {
	// Not parallel: it changes the working directory.
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.Mkdir("data", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("data/x.db", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	want, err := os.Stat("data/x.db")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"data/x.db", "./data/x.db", filepath.Join(dir, "data/x.db")} {
		handed := &handedDriver{}
		if _, err := (heapDriver{inner: handed}).Open(path); !errors.Is(err, errStub) {
			t.Fatalf("open %s: %v", path, err)
		}
		if len(handed.dsn) < driverStringMin {
			t.Errorf("%s is handed on as %s, %d bytes, want %d or more", path, handed.dsn, len(handed.dsn), driverStringMin)
		}
		if got, err := os.Stat(handed.dsn); err != nil || !os.SameFile(want, got) {
			t.Errorf("%s is handed on as %s, which is not that file (%v)", path, handed.dsn, err)
		}
	}

	// EVERY LENGTH a path may have, the shortest a root holds included.
	for n := range 2 * driverStringMin {
		path := filepath.VolumeName(dir) + string(filepath.Separator) + strings.Repeat("a", n+1)
		handed := &handedDriver{}
		if _, err := (heapDriver{inner: handed}).Open(path); !errors.Is(err, errStub) {
			t.Fatalf("open %s: %v", path, err)
		}
		if len(handed.dsn) < driverStringMin || filepath.Clean(handed.dsn) != path {
			t.Errorf("a path of %d bytes is handed on as %s (%d bytes)", len(path), handed.dsn, len(handed.dsn))
		}
	}

	handed := &handedDriver{}
	if _, err := (heapDriver{inner: handed, features: []string{"index_method", "vacuum"}}).Open(memoryPath); !errors.Is(err, errStub) {
		t.Fatal(err)
	}
	path, query, _ := strings.Cut(handed.dsn, "?")
	options, malformed := url.ParseQuery(query)
	if malformed != nil {
		t.Fatal(malformed)
	}
	features := options.Get("experimental")
	if len(path) < driverStringMin || !inMemory(path) {
		t.Errorf("a database in memory is handed on as %s, want a longer name of one", path)
	}
	if got := strings.Trim(features, ","); len(features) < driverStringMin || got != "index_method,vacuum" {
		t.Errorf("the features are handed on as %q, want both, in %d bytes or more", features, driverStringMin)
	}
	// The one short string left, which names no backend when it is misread.
	if options.Del("experimental"); options.Encode() != "vfs=memory" {
		t.Errorf("the driver is handed %s besides, want the memory backend alone", options.Encode())
	}
}

// failingDriver fails its first opens, as the driver does when it misreads the
// name of the memory backend.
type failingDriver struct{ fails, opens int }

func (d *failingDriver) Open(string) (driver.Conn, error) {
	if d.opens++; d.opens <= d.fails {
		return nil, errStub
	}
	return struct{ driver.Conn }{}, nil
}

// AN OPEN IN MEMORY THAT FAILS IS ASKED FOR AGAIN, a few times and no more: it
// may be the driver misreading the one name too short for the heap, which leaves
// nothing behind. A file's open is asked for once, since its error is about the
// file.
//
// Mutations, each red: ask once; ask until it opens; ask again for a file.
func TestAMisreadOpenInMemoryIsAskedForAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		path         string
		fails, opens int
		opened       bool
	}{
		"read at once":     {memoryPath, 0, 1, true},
		"misread once":     {memoryPath, 1, 2, true},
		"misread twice":    {memoryPath, 2, 3, true},
		"misread for good": {memoryPath, 100, 3, false},
		"a file":           {filepath.Join(t.TempDir(), "x.db"), 1, 1, false},
	} {
		inner := &failingDriver{fails: tc.fails}
		_, err := heapDriver{inner: inner}.Open(tc.path)
		if opened := err == nil; opened != tc.opened || !opened && !errors.Is(err, errStub) || inner.opens != tc.opens {
			t.Errorf("%s: open = %v after %d opens, want it opened: %v, after %d", name, err, inner.opens, tc.opened, tc.opens)
		}
	}
}

// offStackChild names, in the environment, the driver a child of the test below
// opens its connections with.
const offStackChild = "CREWLET_TEST_OFF_STACK"

// deep runs f under n more frames of the calling goroutine's stack.
//
//go:noinline
func deep(n int, f func()) byte {
	var frame [48]byte
	if n == 0 {
		f()
		return frame[0]
	}
	frame[n%len(frame)] = byte(n)
	return deep(n-1, f) + frame[n*7%len(frame)]
}

// offStackCases are the drivers and paths those children open.
var offStackCases = map[string]struct {
	path          string
	bare, crashes bool
}{
	"the store's driver": {path: "x"},
	// THE CONTROL: the day it does not crash, the driver keeps a pointer or the
	// toolchain moved the buffer, and [heapDriver]'s longer strings can go.
	"a short path as it is": {path: "x", bare: true, crashes: true},
	// THE EARLY WARNING, still short of driverStringMin: the day it crashes,
	// the toolchain keeps longer buffers on a stack and that length has to grow.
	"40 bytes as they are": {path: strings.Repeat("x", 40), bare: true},
}

// THE DRIVER READS NO STRING OFF A STACK THAT MOVED. A process whose freed
// stacks are unmapped (GODEBUG=efence=1) opens the shortest path there is with
// the stack at every depth, so a stale read crashes it where it would otherwise
// nearly always find the old bytes.
//
// Mutation, red: hand the path on as it is. An unpadded feature list crashed at
// none of these depths, so its length is held by
// [TestEveryStringTheDriverReadsIsTooLongForAStack] alone.
func TestTheDriverReadsNoStringOffAStack(t *testing.T) {
	if name := os.Getenv(offStackChild); name != "" {
		openAtEveryDepth(t, offStackCases[name].path, offStackCases[name].bare)
		return
	}
	t.Parallel()
	for name, tc := range offStackCases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestTheDriverReadsNoStringOffAStack$")
			child.Dir = t.TempDir()
			// No collection: it would unmap what it frees as well, page by page.
			child.Env = append(os.Environ(), offStackChild+"="+name, "GODEBUG=efence=1", "GOGC=off", "GOMEMLIMIT=off")
			out, err := child.CombinedOutput()
			crashed := err != nil && strings.Contains(string(out), "turso_database_new")
			if err != nil && !crashed {
				t.Fatalf("the child failed for another reason: %v\n%.4000s", err, out)
			}
			if crashed != tc.crashes {
				t.Errorf("the driver reading a string off a moved stack: %v, want %v (offStackCases says "+
					"what each means)\n%.4000s", crashed, tc.crashes, out)
			}
		})
	}
}

// openAtEveryDepth opens connections to path, each on a goroutine of its own
// with its stack a little deeper than the last's.
func openAtEveryDepth(t *testing.T, path string, bare bool) {
	if err := prepareTursoLibrary(); err != nil {
		t.Fatal(err)
	}
	drv, err := registeredDriver("index_method")
	if err != nil {
		t.Fatal(err)
	}
	if padded, ok := drv.(heapDriver); ok && bare {
		drv = padded.inner
	}
	// To where the stack has grown for the last time before a frame is a small
	// part of it.
	for n := range 160 {
		opened := make(chan error)
		go func() {
			deep(n, func() {
				conn, err := drv.Open(path)
				if err == nil {
					err = conn.Close()
				}
				opened <- err
			})
		}()
		if err := <-opened; err != nil {
			t.Fatalf("at depth %d: %v", n, err)
		}
	}
}

// A PATH THE DRIVER WOULD CUT SHORT IS REFUSED before it opens the file the rest
// names.
func TestAPathTheDriverWouldCutShortIsRefused(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, err := OpenNode(t.Context(), filepath.Join(dir, "a?b.db"), Options{}); err == nil ||
		!strings.Contains(err.Error(), "?") {
		t.Errorf("open = %v, want the path refused for its ?", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "a")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the driver opened the file before the ? (%v)", err)
	}
}

// strayDriver opens another file for as long as left says, as the driver does
// when it misreads its path.
type strayDriver struct {
	driver.Driver
	stray string
	left  atomic.Int64
}

func (d *strayDriver) wrap(inner driver.Driver) driver.Driver { d.Driver = inner; return d }

func (d *strayDriver) Open(path string) (driver.Conn, error) {
	if d.left.Add(-1) >= 0 {
		path = d.stray
	}
	return d.Driver.Open(path)
}

// tablesIn is how many tables the database at path holds.
func tablesIn(t *testing.T, path string) (n int) {
	t.Helper()
	db, err := OpenForeign(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM sqlite_schema`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// THE MIGRATION NEVER RUNS ON ANOTHER FILE. Its connection is an open's first,
// and on a stray one it would build the schema there and leave the node's own
// file without a table.
//
// Mutation, red: ask no connection for its file.
func TestAnOpenOnAnotherFileMigratesNothingThere(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		opens  int64
		opened bool
	}{
		"once":  {1, true},
		"twice": {2, true},
		"every": {1 << 40, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path, stray := filepath.Join(dir, "node.db"), &strayDriver{stray: filepath.Join(dir, "stray.db")}
			stray.left.Store(tc.opens)
			db, err := OpenNode(t.Context(), path, Options{WrapDriver: stray.wrap})
			switch {
			case !tc.opened:
				if !errors.Is(err, ErrWrongFile) || !strings.Contains(err.Error(), "stray.db") ||
					!strings.Contains(err.Error(), "node.db") {
					t.Errorf("open = %v, want it refused with both files' names", err)
				}
			case err != nil:
				t.Fatalf("open = %v, want the next connection to be on the file", err)
			default:
				if err = db.Close(); err != nil {
					t.Fatal(err)
				}
				if tablesIn(t, path) == 0 {
					t.Error("the node's own file has no table")
				}
			}
			if n := tablesIn(t, stray.stray); n != 0 {
				t.Errorf("the other file has %d tables, want it left as it was", n)
			}
		})
	}
}

// A RUNNING NODE'S READS NEVER SEE ANOTHER FILE: a connection the pool opens
// there is closed, said at ERROR with both names, and another answers.
//
// Mutation, red: refuse it with an error database/sql does not try again on.
func TestAPooledConnectionOnAnotherFileIsReplaced(t *testing.T) {
	// Not parallel: it reads this process's log.
	dir := t.TempDir()
	stray := &strayDriver{stray: filepath.Join(dir, "stray.db")}
	db, err := OpenEstate(t.Context(), EstateNode, filepath.Join(dir, "node.db"), Options{WrapDriver: stray.wrap})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var out bytes.Buffer
	logging.Configure(slog.LevelError, logging.FormatText, &out)
	defer logging.Configure(slog.LevelError, logging.FormatText, io.Discard)
	db.sql.SetMaxIdleConns(0) // so each read below opens a connection
	for _, opens := range []int64{0, 1, 2} {
		stray.left.Store(opens)
		if err := db.Read(t.Context(), func(tx *sql.Tx) error {
			var n int
			return tx.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM schema_migrations`).Scan(&n)
		}); err != nil {
			t.Errorf("a read after %d opens of another file = %v, want it answered", opens, err)
		}
	}
	stray.left.Store(1 << 40)
	if err := db.sql.PingContext(t.Context()); !errors.Is(err, ErrWrongFile) {
		t.Errorf("a connection where every open is on another file = %v, want ErrWrongFile", err)
	}
	stray.left.Store(0)
	said := out.String()
	if !strings.Contains(said, "store_wrong_file") || !strings.Contains(said, "stray.db") ||
		!strings.Contains(said, "node.db") {
		t.Errorf("the log says %q, want both files named", said)
	}
}

// deletingDriver deletes each file it has opened.
type deletingDriver struct{ driver.Driver }

func (d deletingDriver) Open(path string) (driver.Conn, error) {
	conn, err := d.Driver.Open(path)
	return conn, errors.Join(err, os.Remove(path))
}

// THE FILE A CONNECTOR OPENED FIRST IS ITS FILE. Another at its path, which a
// delete leaves too, since an open makes a new one, would have the pool's
// connections on two databases, and is refused in words that say so.
//
// Mutations, each red: compare each connection with the path alone; say a file
// gone from both names is another file.
func TestAFileReplacedUnderAConnectorIsAnother(t *testing.T) {
	t.Parallel()
	if err := prepareTursoLibrary(); err != nil {
		t.Fatal(err)
	}
	drv, unregistered := registeredDriver()
	if unregistered != nil {
		t.Fatal(unregistered)
	}
	for name, tc := range map[string]struct {
		drv  driver.Driver
		done func(path string) error
	}{
		"replaced":             {drv, func(path string) error { return os.Rename(path, path+".old") }},
		"deleted":              {drv, os.Remove},
		"deleted as it opened": {deletingDriver{drv}, func(string) error { return nil }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "x.db")
			c := &connector{drv: drv, path: path}
			// Two, and both still open, as a running node's are.
			for range 2 {
				held, err := c.Connect(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = held.Close() }()
			}
			if err := tc.done(path); err != nil {
				t.Fatal(err)
			}
			c.drv = tc.drv
			conn, err := c.Connect(t.Context())
			if err == nil {
				_ = conn.Close()
			}
			if !errors.Is(err, ErrWrongFile) || !strings.Contains(err.Error(), "replaced or deleted") {
				t.Errorf("connect = %v, want it refused as replaced or deleted", err)
			}
		})
	}
}

// A DATABASE IN MEMORY IS IN MEMORY, its longer name leaving no file behind.
func TestADatabaseInMemoryLeavesNoFile(t *testing.T) {
	// Not parallel: it changes the working directory.
	t.Chdir(t.TempDir())
	if err := prepareTursoLibrary(); err != nil {
		t.Fatal(err)
	}
	drv, err := registeredDriver("index_method")
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(&connector{drv: drv, path: memoryPath})
	if _, err := db.ExecContext(t.Context(), `CREATE TABLE t(a TEXT)`); err != nil {
		t.Errorf("write to it: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Error(err)
	}
	if left, err := os.ReadDir("."); err != nil || len(left) != 0 {
		t.Errorf("it left %v in the working directory (%v)", left, err)
	}
}
