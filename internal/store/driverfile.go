package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/words"
)

// memoryPath is the path of a database no file holds.
const memoryPath = ":memory:"

func inMemory(path string) bool { return strings.HasPrefix(path, memoryPath) }

// driverStringMin is the least length of a string the driver is handed, and
// why: tursogo (v0.8.4's bindings_db.go, makeCStringBytes, and its main today)
// passes each to its library as the ADDRESS of a buffer, in a uintptr, which the
// runtime neither follows nor keeps alive. Go puts a buffer of up to 32 bytes on
// the goroutine's stack, so one that moves before the library has read the
// string leaves it reading freed memory: another opener's path, or any text,
// which it then CREATES as an empty database. A longer buffer is on the heap,
// which does not move.
//
// Twice that limit, because the limit is the compiler's own and no contract:
// TestTheDriverReadsNoStringOffAStack runs the toolchain in use. All of this
// goes once the driver keeps a pointer.
const driverStringMin = 64

// heapDriver is the driver tursogo registers, handed no string short enough to
// be on a stack ([driverStringMin]). It is beneath every other wrapper, so what
// they are asked for, and say, is the path as it is.
type heapDriver struct {
	inner driver.Driver
	// features are the experimental features its connections opt into.
	features []string
}

// registeredDriver is the ONE way this package reaches the driver; no other
// does (internal/storegate's TestTheDriverIsReachedOneWay).
func registeredDriver(features ...string) (driver.Driver, error) {
	// Lazy: it validates the driver's name and nothing else, and database/sql
	// has no other accessor for a registered driver.
	probe, err := sql.Open(driverName, "")
	if err != nil {
		return nil, fmt.Errorf("store: driver %q: %w", driverName, err)
	}
	defer func() { _ = probe.Close() }()
	return heapDriver{inner: probe.Driver(), features: features}, nil
}

// memoryOpens is how often a database in memory is asked for before its error is
// the caller's: as often as database/sql asks for a connection that was on
// another file. A short name was misread some 7 times in 90,000 opens, so three
// failures in a row are something else.
const memoryOpens = 3

func (d heapDriver) Open(path string) (driver.Conn, error) {
	dsn, err := d.dsn(path)
	if err != nil {
		return nil, err
	}
	conn, err := d.inner.Open(dsn)
	// A database in memory keeps one short string ([heapDriver.dsn]). Misread, it
	// fails the open before anything exists, so the open is asked for again. A
	// file's error is its own.
	for n := 1; err != nil && inMemory(path) && n < memoryOpens; n++ {
		conn, err = d.inner.Open(dsn)
	}
	return conn, err
}

// dsn is what the driver is handed to open path: every string in it longer than
// a stack holds, naming what the short one names.
func (d heapDriver) dsn(path string) (string, error) {
	// The driver reads what follows as its own options, and would open the
	// file the rest of the path names.
	if strings.Contains(path, "?") {
		return "", fmt.Errorf("store: the path %s holds a ?, which the driver cannot open: name the file without one", path)
	}
	var options []string
	if inMemory(path) {
		// A longer name is as much in memory, but only for a connection that
		// says so. `memory` itself cannot be made longer: misread, it names no
		// backend and the open fails, so it never opens a file, and
		// [heapDriver.Open] asks again.
		path = memoryPath + strings.Repeat("-", driverStringMin)
		options = append(options, "vfs=memory")
	} else {
		abs, err := absolute(path)
		if err != nil {
			return "", err
		}
		// `/.` at the front, where it names the same directory on every
		// platform and leaves the file's own name, and its sidecars', alone.
		volume := filepath.VolumeName(abs)
		here := string(filepath.Separator) + "."
		path = volume + strings.Repeat(here, max(0, driverStringMin-len(abs)+1)/2) + abs[len(volume):]
	}
	if len(d.features) > 0 {
		// The library splits the list at its commas and passes over an empty name.
		options = append(options, "experimental="+strings.Join(d.features, ",")+strings.Repeat(",", driverStringMin))
	}
	if len(options) == 0 {
		return path, nil
	}
	return path + "?" + strings.Join(options, "&"), nil
}

// absolute is path from the root, which a later change of the working directory
// does not move, or path itself where no file holds it.
func absolute(path string) (string, error) {
	if path == "" {
		return "", errors.New("store: no path names the database file to open")
	}
	if inMemory(path) {
		return path, nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("store: resolve %s against the working directory: %w", path, err)
	}
	return abs, nil
}

// ErrWrongFile is a connection refused because it is not on the file it was
// opened for. The connection is closed before any statement of its caller's
// runs, so nothing was read from the other file or written to it.
var ErrWrongFile = errors.New("store: the driver opened another file")

// wrongFileError is [ErrWrongFile] with both names. It answers for
// [driver.ErrBadConn] as well, which is how database/sql is told to try again:
// the next open is a new one, so a caller sees this error only once every try,
// three of them, came to another file.
type wrongFileError struct {
	want, opened string
	// replaced is the node's own file put aside: another is at its path, which
	// may be one the driver made because it was deleted, or none is.
	replaced bool
}

func (e *wrongFileError) Error() string {
	if e.replaced {
		return fmt.Sprintf("%v: the file at %s was replaced or deleted while this process had it open; "+
			"put the right one there, then restart",
			ErrWrongFile, e.want)
	}
	return fmt.Sprintf("%v: asked for %s, it is on %s", ErrWrongFile, e.want, e.opened)
}

func (e *wrongFileError) Is(target error) bool {
	return target == ErrWrongFile || target == driver.ErrBadConn
}

// connector opens driver connections, refuses one that is not on its file and
// applies session state to the rest.
type connector struct {
	drv     driver.Driver
	path    string // [absolute]
	session []string

	// open counts the connections made through this connector, by the pool
	// and beside it. Nil for one whose pool no handle closes.
	open *openConns

	// file is the file its first connection was on, which every later one has
	// to be on too: a path that names another file by then was replaced under
	// the connections still open on the first. Guarded by mu.
	mu   sync.Mutex
	file os.FileInfo
}

func (c *connector) Driver() driver.Driver { return c.drv }

func (c *connector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.drv.Open(c.path)
	if err != nil {
		return nil, fmt.Errorf("store: connect %s: %w", c.path, err)
	}
	if err := c.ready(ctx, conn); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// ready is what a connection passes before anybody has it.
func (c *connector) ready(ctx context.Context, conn driver.Conn) error {
	// THE FILE FIRST: a session statement writes (`journal_mode`), and it
	// would write to the wrong one.
	if err := c.onFile(ctx, conn); err != nil {
		return err
	}
	exec, ok := conn.(driver.ExecerContext)
	if !ok {
		return fmt.Errorf("store: driver %T cannot execute session pragmas", c.drv)
	}
	for _, stmt := range c.session {
		if _, err := exec.ExecContext(ctx, stmt, nil); err != nil {
			return fmt.Errorf("store: session %q: %w", stmt, err)
		}
	}
	return nil
}

// onFile refuses a connection that is not on this connector's file, whatever
// put it there. THE FILE, NEVER ITS SPELLING: the driver shares one database
// among every connection to a file and names it as the first spelled it. The
// other file is left as it is, since it may be somebody's.
func (c *connector) onFile(ctx context.Context, conn driver.Conn) error {
	opened, err := mainFile(ctx, conn)
	if err != nil {
		return fmt.Errorf("store: ask which file a connection to %s is on: %w", c.path, err)
	}
	if inMemory(c.path) {
		if opened == "" {
			return nil
		}
		return c.refuse(ctx, opened, false)
	}
	want, err := os.Stat(c.path)
	if errors.Is(err, os.ErrNotExist) {
		// An open creates its file, so a new database's is elsewhere. Where
		// that one is gone as well, it was deleted since.
		_, err = os.Stat(opened)
		return c.refuse(ctx, opened, opened != "" && errors.Is(err, os.ErrNotExist))
	}
	if err != nil {
		return fmt.Errorf("store: the file a connection is to be on: %w", err)
	}
	// A file no path names is not the one just read at c.path.
	got, err := os.Stat(opened)
	if err != nil || !os.SameFile(want, got) {
		return c.refuse(ctx, opened, false)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.file == nil {
		c.file = got
	}
	if !os.SameFile(c.file, got) {
		return c.refuse(ctx, opened, true)
	}
	return nil
}

func (c *connector) refuse(ctx context.Context, opened string, replaced bool) error {
	if opened == "" {
		opened = "a database in memory"
	}
	detail := "the connection was closed before any statement of its caller's ran, and another is " +
		"opened in its place; that file is left as it is, and one nobody knows may be deleted"
	if replaced {
		detail = "the file at this path was replaced or deleted while this process had it open, so " +
			"its connections would be on two databases; after a delete the one there now is new " +
			"and empty. Put the right one there, then restart"
	}
	log.ErrorContext(ctx, "store_wrong_file", "path", c.path, "opened", opened, "replaced", replaced,
		"detail", detail)
	return &wrongFileError{want: c.path, opened: opened, replaced: replaced}
}

// mainFile is the file a connection's main database is on, by the driver's own
// account, and empty for one in memory.
func mainFile(ctx context.Context, conn driver.Conn) (file string, err error) {
	query, ok := conn.(driver.QueryerContext)
	if !ok {
		return "", fmt.Errorf("the driver's connection %T cannot be asked", conn)
	}
	rows, err := query.QueryContext(ctx, "PRAGMA database_list", nil)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	names := rows.Columns()
	name, at := slices.Index(names, "name"), slices.Index(names, "file")
	if name < 0 || at < 0 {
		return "", fmt.Errorf("PRAGMA database_list answered the columns %s, without a name and a file",
			words.And(names))
	}
	row := make([]driver.Value, len(names))
	for {
		if err := rows.Next(row); errors.Is(err, io.EOF) {
			return "", errors.New("PRAGMA database_list names no main database")
		} else if err != nil {
			return "", err
		}
		if row[name] != "main" {
			continue
		}
		file, ok := row[at].(string)
		if !ok {
			return "", fmt.Errorf("PRAGMA database_list answered the file %v (%T)", row[at], row[at])
		}
		return file, nil
	}
}
