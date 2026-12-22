package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// A FOREIGN FILE is a SQLite file this engine neither owns nor migrates: a
// harness's session store, which a take rebuilds through the driver
// (internal/sandbox/executor's storerebuild.go). It is opened HERE because
// this package is the driver's one linkage: the native library is prepared
// before any connection, under its cross-process lock ([prepareTursoLibrary]),
// and a second user of the driver would load it unprepared. Of a store's
// handle only the full-disk mark on a failure applies ([volumeDriver]): no
// pool, no migration, no experimental feature.

// foreignSession is what every connection to a foreign file runs first:
// temporary storage in memory, as the store's own handles keep it
// ([openPool]), so a sort leaves no file behind in the process's temporary
// directory.
var foreignSession = []string{"PRAGMA temp_store = MEMORY"}

// PrepareForeign readies the driver's native library as the first foreign
// file's open would: for a process that loads it before it limits itself.
func PrepareForeign() error { return prepareTursoLibrary() }

// OpenForeign opens the SQLite file at path to read it, on one connection
// that refuses every write (`query_only`). A write-ahead log beside it is
// replayed as the file is read. It refuses a path that holds no file.
func OpenForeign(ctx context.Context, path string) (*sql.DB, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("store: a foreign file to read at %s: %w", path, err)
	}
	return openForeign(ctx, path, append([]string{"PRAGMA query_only = 1"}, foreignSession...))
}

// CreateForeign creates a SQLite file at path, on one connection, refusing a
// path that holds anything already: what it writes is all the file holds.
func CreateForeign(ctx context.Context, path string) (*sql.DB, error) {
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("store: a foreign file is created only where none is, and %s is: %w", path,
			errors.Join(fs.ErrExist, err))
	}
	return openForeign(ctx, path, foreignSession)
}

// openForeign is one connection to path, session run on it, a full disk
// marked on its failures as a store's are ([volumeDriver]).
func openForeign(ctx context.Context, path string, session []string) (*sql.DB, error) {
	if err := prepareTursoLibrary(); err != nil {
		return nil, err
	}
	probe, err := sql.Open(driverName, path)
	if err != nil {
		return nil, fmt.Errorf("store: driver %q: %w", driverName, err)
	}
	drv := probe.Driver()
	_ = probe.Close()
	db := sql.OpenDB(&connector{drv: &volumeDriver{inner: drv}, dsn: path, session: session})
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store: open the foreign file %s: %w", path, err)
	}
	return db, nil
}
