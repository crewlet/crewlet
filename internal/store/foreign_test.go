package store_test

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/crewlet/crewlet/internal/store"
)

// A FOREIGN FILE IS READ, NEVER WRITTEN: a file CreateForeign wrote is read
// back through OpenForeign, which refuses a write and leaves the file's bytes
// as they were; CreateForeign refuses a path that holds anything, and
// OpenForeign one that holds nothing, so neither ever takes another's file.
//
// Mutations, each red: drop `query_only`; drop either path's check.
func TestAForeignFileIsReadNeverWritten(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "foreign")
	created, err := store.CreateForeign(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{"CREATE TABLE t(v TEXT)", "INSERT INTO t VALUES ('kept')",
		"PRAGMA wal_checkpoint(TRUNCATE)"} {
		if _, err = created.ExecContext(t.Context(), stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err = created.Close(); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(p)
	read, err := store.OpenForeign(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	var v string
	if err = read.QueryRowContext(t.Context(), "SELECT v FROM t").Scan(&v); err != nil || v != "kept" {
		t.Errorf("the foreign file reads %q, %v, want what was written", v, err)
	}
	if _, err = read.ExecContext(t.Context(), "INSERT INTO t VALUES ('written')"); err == nil {
		t.Error("a foreign file opened to read took a write")
	}
	if err = read.Close(); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(p); !bytes.Equal(after, before) {
		t.Error("reading a foreign file changed its bytes")
	}
	if db, err := store.CreateForeign(t.Context(), p); !errors.Is(err, fs.ErrExist) {
		if db != nil {
			_ = db.Close()
		}
		t.Errorf("CreateForeign over a file answered %v, want it refused", err)
	}
	if db, err := store.OpenForeign(t.Context(), p+"-none"); err == nil {
		_ = db.Close()
		t.Error("OpenForeign of no file opened one")
	}
	if _, err := os.Stat(p + "-none"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("OpenForeign of no file left one: %v", err)
	}
}
