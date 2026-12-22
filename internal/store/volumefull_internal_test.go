package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	turso "turso.tech/database/tursogo"
)

// A VOLUME'S REFUSAL IS THE DRIVER'S GENERIC FAILURE WHOSE I/O ERROR NAMES THE
// KIND, and only that: a full disk (the refusal recorded on full ext4 and XFS
// volumes, #2910's measurement), a quota spent and a read-only filesystem, each
// its own errno, whatever call the driver names. The kind is read where it
// sits: a statement quoting its words, a kind this package does not know (a
// reworded one among them) and a failure of another mark stay what they are;
// another layer's error is not the driver's, even in those words; and a store
// in memory has no volume. A marked failure keeps the driver's error.
//
// Mutation: drop a kind, match its words anywhere, mark any failure in them,
// read a store in memory, or drop the driver's error, and a row goes red.
func TestAVolumesRefusalIsTheDriversKindWhereItSits(t *testing.T) {
	t.Parallel()
	const recorded = "turso: error: I/O error (pwritev): no storage space"
	generic := func(rest string) error { return fmt.Errorf("%w: %s", turso.ErrTursoGeneric, rest) }
	full := generic("I/O error (pwritev): no storage space")
	if full.Error() != recorded {
		t.Fatalf("the driver's generic mark reads %q, not as #2910's measurement recorded it: %q", full, recorded)
	}
	for name, c := range map[string]struct {
		dsn  string
		err  error
		want syscall.Errno // 0 for a failure handed on as it is
	}{
		"a full disk, as recorded":           {"/v/x.db", full, syscall.ENOSPC},
		"a single write refused for room":    {"/v/x.db", generic("I/O error (pwrite): no storage space"), syscall.ENOSPC},
		"a quota spent":                      {"/v/x.db", generic("I/O error (pwritev): quota exceeded"), syscall.EDQUOT},
		"a read-only filesystem":             {"/v/x.db", generic("I/O error (pwritev): read-only filesystem or storage medium"), syscall.EROFS},
		"a kind this package does not know":  {"/v/x.db", generic("I/O error (pwritev): no storage space left"), 0},
		"a statement quoting the kind":       {"/v/x.db", generic("Parse error: no such function: no storage space"), 0},
		"a statement quoting a whole error":  {"/v/x.db", generic("Parse error: no such function: I/O error (pwritev): no storage space"), 0},
		"a parse error":                      {"/v/x.db", generic(`Parse error: near "SELEC": syntax error`), 0},
		"the page limit":                     {"/v/x.db", fmt.Errorf("%w: page limit", ErrFull), 0},
		"a busy store, in the kind's words":  {"/v/x.db", fmt.Errorf("%w: I/O error (pwritev): no storage space", turso.ErrTursoBusy), 0},
		"another layer's, in the same words": {"/v/x.db", errors.New(recorded), 0},
		"a cancelled statement":              {"/v/x.db", context.Canceled, 0},
		"a store in memory":                  {":memory:", full, 0},
	} {
		got := volumeMarkOf(c.dsn).of(c.err)
		for _, errno := range []syscall.Errno{syscall.ENOSPC, syscall.EDQUOT, syscall.EROFS} {
			if errors.Is(got, errno) != (errno == c.want) {
				t.Errorf("%s: %v reads as %v = %v, want %v", name, got, errno, errno != c.want, errno == c.want)
			}
		}
		if !errors.Is(got, c.err) {
			t.Errorf("%s: the mark dropped the driver's error %v from %v", name, c.err, got)
		}
		if c.want != 0 && !strings.Contains(got.Error(), "/v ") {
			t.Errorf("%s: %v names no directory /v to act on", name, got)
		}
	}
}

// A STATEMENT THE DRIVER REFUSES AS WRITTEN IS NO FULL DISK on a volume with
// room: its live generic failure (a parse error) passes the mark unmarked.
//
// Mutation: mark every generic failure, and it reads as a full disk.
func TestAStatementRefusedAsWrittenIsNoFullDisk(t *testing.T) {
	t.Parallel()
	db, err := openForeign(t.Context(), filepath.Join(t.TempDir(), "x.db"), foreignSession)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	_, err = db.ExecContext(t.Context(), "SELEC 1")
	if !errors.Is(err, turso.ErrTursoGeneric) || errors.Is(err, syscall.ENOSPC) {
		t.Errorf("SELEC 1 came to %v, want the driver's generic failure and no full disk", err)
	}
}

// A COPY REFUSED FOR ROOM NAMES THE DISKS IT WRITES, never the one it reads: the
// mark names the file its connection is on, which a copy only reads, and an
// operator sent there makes room on the wrong disk. Any other failure is handed
// on as it is.
//
// Mutation: hand every failure on and the full disk is the database's.
func TestACopyRefusedForRoomNamesTheDisksItWrites(t *testing.T) {
	t.Setenv("TURSO_TMPDIR", "/spare")
	t.Setenv("TMPDIR", "/scratch")
	full := volumeMarkOf("/v/x.db").of(fmt.Errorf("%w: I/O error (pwritev): no storage space", turso.ErrTursoGeneric))
	got := copyRefused(full, "/b/store.db.part")
	if !errors.Is(got, syscall.ENOSPC) || !errors.Is(got, turso.ErrTursoGeneric) {
		t.Errorf("the copy's refusal lost its errno or the driver's error: %v", got)
	}
	var refused *CopyRefusedError
	if !errors.As(got, &refused) || refused.Dir != "/b" ||
		!slices.Equal(refused.Temporary, []string{"/spare", "/scratch"}) {
		t.Fatalf("copyRefused = %#v, want the copy's directory and both its temporary files'", got)
	}
	for _, want := range []string{"/b)", "/spare", "/scratch"} {
		if !strings.Contains(got.Error(), want) {
			t.Errorf("the refusal does not name %s: %v", want, got)
		}
	}
	if strings.Contains(got.Error(), "holding /v ") {
		t.Errorf("the refusal sends an operator to the disk the copy only reads: %v", got)
	}
	for _, err := range []error{nil, context.Canceled} {
		if got := copyRefused(err, "/b/store.db.part"); !errors.Is(got, err) {
			t.Errorf("copyRefused(%v) = %v, want it handed on", err, got)
		}
	}
}

// THE VOLUME MARK HIDES AND ADDS NO INTERFACE OF THE DRIVER'S. database/sql
// picks its exec, query, prepare, reset and scan paths by the optional
// interfaces a connection, statement or rows implements, so a wrapper missing
// one sends every statement a different way than the driver meant, and one
// claiming one the driver lacks answers for it wrongly; either is silent. Held
// against the driver's own sets, so a driver bump that adds one turns it red.
//
// Mutation: drop a forwarded interface from volumefull.go, or claim one more
// (a Validator, a NamedValueChecker), and a row goes red.
func TestTheVolumeMarkHidesAndAddsNoInterface(t *testing.T) {
	t.Parallel()
	if err := prepareTursoLibrary(); err != nil {
		t.Fatalf("prepare the driver's library: %v", err)
	}
	drv, err := registeredDriver()
	if err != nil {
		t.Fatalf("resolve the driver: %v", err)
	}

	type parts struct {
		drv  driver.Driver
		conn driver.Conn
		stmt driver.Stmt
		rows driver.Rows
		tx   driver.Tx
	}
	open := func(d driver.Driver) parts {
		t.Helper()
		ctx := t.Context()
		conn, err := d.Open(":memory:")
		if err != nil {
			t.Fatalf("open a connection: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		stmt, err := conn.Prepare("SELECT 1")
		if err != nil {
			t.Fatalf("prepare: %v", err)
		}
		t.Cleanup(func() { _ = stmt.Close() })
		rows, err := conn.(driver.QueryerContext).QueryContext(ctx, "SELECT 1", nil)
		if err != nil {
			t.Fatalf("query: %v", err)
		}
		t.Cleanup(func() { _ = rows.Close() })
		tx, err := conn.(driver.ConnBeginTx).BeginTx(ctx, driver.TxOptions{})
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		t.Cleanup(func() { _ = tx.Rollback() })
		return parts{drv: d, conn: conn, stmt: stmt, rows: rows, tx: tx}
	}
	raw, wrapped := open(drv), open(&volumeDriver{inner: drv})

	for kind, checks := range map[string]map[string]func(parts) bool{
		"driver": {
			"DriverContext": func(p parts) bool { _, ok := p.drv.(driver.DriverContext); return ok },
		},
		"connection": {
			"Execer":             func(p parts) bool { _, ok := p.conn.(driver.Execer); return ok }, //nolint:staticcheck // SA1019: database/sql still consults it.
			"ExecerContext":      func(p parts) bool { _, ok := p.conn.(driver.ExecerContext); return ok },
			"Queryer":            func(p parts) bool { _, ok := p.conn.(driver.Queryer); return ok }, //nolint:staticcheck // SA1019: database/sql still consults it.
			"QueryerContext":     func(p parts) bool { _, ok := p.conn.(driver.QueryerContext); return ok },
			"ConnPrepareContext": func(p parts) bool { _, ok := p.conn.(driver.ConnPrepareContext); return ok },
			"ConnBeginTx":        func(p parts) bool { _, ok := p.conn.(driver.ConnBeginTx); return ok },
			"Pinger":             func(p parts) bool { _, ok := p.conn.(driver.Pinger); return ok },
			"NamedValueChecker":  func(p parts) bool { _, ok := p.conn.(driver.NamedValueChecker); return ok },
			"SessionResetter":    func(p parts) bool { _, ok := p.conn.(driver.SessionResetter); return ok },
			"Validator":          func(p parts) bool { _, ok := p.conn.(driver.Validator); return ok },
		},
		"statement": {
			"StmtExecContext":   func(p parts) bool { _, ok := p.stmt.(driver.StmtExecContext); return ok },
			"StmtQueryContext":  func(p parts) bool { _, ok := p.stmt.(driver.StmtQueryContext); return ok },
			"NamedValueChecker": func(p parts) bool { _, ok := p.stmt.(driver.NamedValueChecker); return ok },
			"ColumnConverter":   func(p parts) bool { _, ok := p.stmt.(driver.ColumnConverter); return ok }, //nolint:staticcheck // SA1019: database/sql still consults it.
		},
		"rows": {
			"RowsColumnScanner":              func(p parts) bool { _, ok := p.rows.(driver.RowsColumnScanner); return ok },
			"RowsNextResultSet":              func(p parts) bool { _, ok := p.rows.(driver.RowsNextResultSet); return ok },
			"RowsColumnTypeScanType":         func(p parts) bool { _, ok := p.rows.(driver.RowsColumnTypeScanType); return ok },
			"RowsColumnTypeDatabaseTypeName": func(p parts) bool { _, ok := p.rows.(driver.RowsColumnTypeDatabaseTypeName); return ok },
			"RowsColumnTypeLength":           func(p parts) bool { _, ok := p.rows.(driver.RowsColumnTypeLength); return ok },
			"RowsColumnTypeNullable":         func(p parts) bool { _, ok := p.rows.(driver.RowsColumnTypeNullable); return ok },
			"RowsColumnTypePrecisionScale":   func(p parts) bool { _, ok := p.rows.(driver.RowsColumnTypePrecisionScale); return ok },
		},
	} {
		for _, name := range slices.Sorted(maps.Keys(checks)) {
			has := checks[name]
			if r, w := has(raw), has(wrapped); r != w {
				t.Errorf("the driver's %s implements driver.%s = %v, and the volume mark's = %v: forward "+
					"exactly the driver's set in volumefull.go", kind, name, r, w)
			}
		}
	}
}
