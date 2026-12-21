package store

import (
	"context"
	"database/sql"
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

// A FULL DISK IS THE DRIVER'S GENERIC FAILURE NAMING THE StorageFull KIND,
// and only that: the six refusals recorded on full ext4 and XFS volumes
// (#2910's measurement, pages of 4, 16 and 64 KiB each) and a single
// write's are ENOSPC, whatever call the driver names. A failure it marks
// otherwise too (busy, a constraint, its page limit) is told by that mark, and
// another layer's error is not the driver's, both even in those words; a
// quota's kind is not read (the package doc says why); a store in memory has
// no volume. A marked failure keeps the driver's error.
//
// Mutation: never mark, mark every generic failure, mark any failure in the
// kind's words, ignore the other marks, match the whole message rather than
// the kind, or drop the driver's error, and a row goes red.
func TestAFullDiskIsTheDriversStorageFullKindAlone(t *testing.T) {
	t.Parallel()
	generic := func(rest string) error { return fmt.Errorf("%w: %s", turso.ErrTursoGeneric, rest) }
	const recorded = "turso: error: I/O error (pwritev): no storage space"
	full := generic("I/O error (pwritev): no storage space")
	type row struct {
		dsn    string
		err    error
		marked bool
	}
	cases := map[string]row{
		"a single write refused for room":      {dsn: "/v/x.db", err: generic("I/O error (pwrite): no storage space"), marked: true},
		"a parse error":                        {dsn: "/v/x.db", err: generic(`Parse error: near "SELEC": syntax error`)},
		"a quota spent":                        {dsn: "/v/x.db", err: generic("I/O error (pwritev): quota exceeded")},
		"the page limit":                       {dsn: "/v/x.db", err: fmt.Errorf("%w: page limit", ErrFull)},
		"a busy store, in the kind's words":    {dsn: "/v/x.db", err: fmt.Errorf("%w: %w", turso.ErrTursoBusy, full)},
		"a constraint, in the kind's words":    {dsn: "/v/x.db", err: fmt.Errorf("%w: %w", turso.ErrTursoConstraint, full)},
		"another layer's, in the kind's words": {dsn: "/v/x.db", err: errors.New("fault injector: no storage space")},
		"a cancelled statement":                {dsn: "/v/x.db", err: context.Canceled},
		"a store in memory refused for room":   {dsn: ":memory:", err: full},
	}
	if full.Error() != recorded {
		t.Fatalf("the driver's generic mark reads %q, not as #2910's measurement recorded it: %q", full, recorded)
	}
	for _, fs := range []string{"ext4", "xfs"} {
		for _, page := range []string{"4096", "16384", "65536"} {
			cases[fs+" at page "+page+", as recorded"] = row{dsn: "/v/x.db", err: full, marked: true}
		}
	}
	for name, c := range cases {
		got := volumeMarkOf(c.dsn).of(c.err)
		if errors.Is(got, syscall.ENOSPC) != c.marked {
			t.Errorf("%s: %v reads as a full disk = %v, want %v", name, got, !c.marked, c.marked)
		}
		if !errors.Is(got, c.err) {
			t.Errorf("%s: the mark dropped the driver's error %v from %v", name, c.err, got)
		}
		if c.marked && !strings.Contains(got.Error(), "/v ") {
			t.Errorf("%s: %v names no directory /v to free", name, got)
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
	probe, err := sql.Open(driverName, ":memory:")
	if err != nil {
		t.Fatalf("resolve the driver: %v", err)
	}
	drv := probe.Driver()
	_ = probe.Close()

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
