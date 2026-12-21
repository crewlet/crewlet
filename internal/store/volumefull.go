package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"syscall"

	turso "turso.tech/database/tursogo"
)

// A volume's refusal is told by the driver's own I/O error kind: the package
// doc's "A volume's refusal is the driver's I/O error kind" has why, and what
// pins its words.

// volumeError is a driver failure that says the volume holding the store
// refused it: kind's errno to every caller that asks, with the driver's own
// error kept behind it.
type volumeError struct {
	kind volumeKind
	dir  string
	err  error
}

func (e *volumeError) Error() string {
	return fmt.Sprintf("store: the volume holding %s %s: %v", e.dir, e.kind.says, e.err)
}

func (e *volumeError) Unwrap() []error { return []error{e.kind.errno, e.err} }

// volumeKind is one refusal of a volume's: the errno Rust std's unix
// decode_error_kind makes the kind of, alone
// (library/std/src/sys/io/error/unix.rs), and what to do about it.
type volumeKind struct {
	errno syscall.Errno
	says  string
}

// volumeKinds are the kinds that name a volume's refusal, by how
// ErrorKind::as_str shows each (library/core/src/io/error.rs): StorageFull,
// QuotaExceeded and ReadOnlyFilesystem.
var volumeKinds = map[string]volumeKind{
	"no storage space": {syscall.ENOSPC, "has no free space or no free inodes left; free some there"},
	"quota exceeded":   {syscall.EDQUOT, "is at its quota; free some there or raise it"},
	"read-only filesystem or storage medium": {syscall.EROFS,
		"is read-only; find why it was mounted or remounted so, and make it writable"},
}

// volumeKindOf is the kind a generic failure of the driver's names WHERE THE
// KIND SITS, so a statement quoting its words is none: Turso writes a failed
// call as "I/O error (<call>): <kind>", whole, and tursogo puts its generic
// mark before it (statusToError). The call differs by write and is not read.
func volumeKindOf(err error) (volumeKind, bool) {
	call, ok := strings.CutPrefix(err.Error(), turso.ErrTursoGeneric.Error()+": I/O error (")
	if !ok {
		return volumeKind{}, false
	}
	_, said, _ := strings.Cut(call, "): ")
	kind, ok := volumeKinds[said]
	return kind, ok
}

// volumeMark marks the failures of one store's connections.
type volumeMark struct {
	path string // "" for a store in memory, which no volume holds
}

func volumeMarkOf(dsn string) volumeMark {
	if dsn == "" || strings.HasPrefix(dsn, ":memory:") {
		return volumeMark{}
	}
	return volumeMark{path: dsn}
}

// of is err, marked as its volume's refusal where the driver said nothing but
// its generic failure and that failure names a volume's kind ([volumeKindOf]).
func (m volumeMark) of(err error) error {
	if err == nil || m.path == "" || !errors.Is(err, turso.ErrTursoGeneric) {
		return err
	}
	kind, ok := volumeKindOf(err)
	if !ok {
		return err
	}
	return &volumeError{kind: kind, dir: filepath.Dir(m.path), err: err}
}

// volumeDriver is the driver beneath every other wrapper (begin.go's, a
// test's fault injector), so each failure the driver answers passes it once.
// Its connection, statement, rows and transaction claim exactly the optional
// interfaces the driver's do (TestTheVolumeMarkHidesAndAddsNoInterface):
// database/sql picks its paths by them.
type volumeDriver struct {
	inner driver.Driver
}

// volumeConnInner is what the driver's connection is required to be.
type volumeConnInner interface {
	driver.Conn
	driver.ConnPrepareContext
	driver.ConnBeginTx
	driver.Pinger
	driver.ExecerContext
	driver.QueryerContext
}

func (d *volumeDriver) Open(name string) (driver.Conn, error) {
	mark := volumeMarkOf(name)
	conn, err := d.inner.Open(name)
	if err != nil {
		return nil, mark.of(err)
	}
	inner, ok := conn.(volumeConnInner)
	if !ok {
		_ = conn.Close()
		return nil, fmt.Errorf("store: the driver's connection %T lacks an interface the volume mark "+
			"forwards (volumefull.go)", conn)
	}
	return &volumeConn{inner: inner, mark: mark}, nil
}

type volumeConn struct {
	inner volumeConnInner
	mark  volumeMark
}

func (c *volumeConn) Prepare(q string) (driver.Stmt, error) {
	s, err := c.inner.Prepare(q)
	return c.stmt(s, err)
}

func (c *volumeConn) PrepareContext(ctx context.Context, q string) (driver.Stmt, error) {
	s, err := c.inner.PrepareContext(ctx, q)
	return c.stmt(s, err)
}

func (c *volumeConn) stmt(s driver.Stmt, err error) (driver.Stmt, error) {
	if err != nil {
		return nil, c.mark.of(err)
	}
	inner, ok := s.(volumeStmtInner)
	if !ok {
		_ = s.Close()
		return nil, fmt.Errorf("store: the driver's statement %T lacks an interface the volume mark "+
			"forwards (volumefull.go)", s)
	}
	return &volumeStmt{inner: inner, mark: c.mark}, nil
}

func (c *volumeConn) Close() error { return c.mark.of(c.inner.Close()) }

//nolint:staticcheck // SA1019: the method driver.Conn still requires.
func (c *volumeConn) Begin() (driver.Tx, error) {
	tx, err := c.inner.Begin()
	return c.tx(tx, err)
}

func (c *volumeConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.inner.BeginTx(ctx, opts)
	return c.tx(tx, err)
}

func (c *volumeConn) tx(tx driver.Tx, err error) (driver.Tx, error) {
	if err != nil {
		return nil, c.mark.of(err)
	}
	return &volumeTx{inner: tx, mark: c.mark}, nil
}

func (c *volumeConn) Ping(ctx context.Context) error { return c.mark.of(c.inner.Ping(ctx)) }

func (c *volumeConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	r, err := c.inner.ExecContext(ctx, q, args)
	return r, c.mark.of(err)
}

func (c *volumeConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := c.inner.QueryContext(ctx, q, args)
	if err != nil {
		return nil, c.mark.of(err)
	}
	return &volumeRows{inner: rows, mark: c.mark}, nil
}

// volumeStmtInner is what the driver's statement is required to be.
type volumeStmtInner interface {
	driver.Stmt
	driver.StmtExecContext
	driver.StmtQueryContext
}

type volumeStmt struct {
	inner volumeStmtInner
	mark  volumeMark
}

func (s *volumeStmt) Close() error  { return s.mark.of(s.inner.Close()) }
func (s *volumeStmt) NumInput() int { return s.inner.NumInput() }

//nolint:staticcheck // SA1019: the method driver.Stmt still requires.
func (s *volumeStmt) Exec(args []driver.Value) (driver.Result, error) {
	r, err := s.inner.Exec(args)
	return r, s.mark.of(err)
}

//nolint:staticcheck // SA1019: the method driver.Stmt still requires.
func (s *volumeStmt) Query(args []driver.Value) (driver.Rows, error) {
	rows, err := s.inner.Query(args)
	return s.rows(rows, err)
}

func (s *volumeStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	r, err := s.inner.ExecContext(ctx, args)
	return r, s.mark.of(err)
}

func (s *volumeStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := s.inner.QueryContext(ctx, args)
	return s.rows(rows, err)
}

func (s *volumeStmt) rows(rows driver.Rows, err error) (driver.Rows, error) {
	if err != nil {
		return nil, s.mark.of(err)
	}
	return &volumeRows{inner: rows, mark: s.mark}, nil
}

// volumeRows marks Next: a statement that writes and returns rows (RETURNING)
// steps its write there.
type volumeRows struct {
	inner driver.Rows
	mark  volumeMark
}

func (r *volumeRows) Columns() []string { return r.inner.Columns() }
func (r *volumeRows) Close() error      { return r.mark.of(r.inner.Close()) }

// Next hands io.EOF back as it is: the mark passes every error but the
// driver's generic one untouched.
func (r *volumeRows) Next(dest []driver.Value) error { return r.mark.of(r.inner.Next(dest)) }

type volumeTx struct {
	inner driver.Tx
	mark  volumeMark
}

func (t *volumeTx) Commit() error   { return t.mark.of(t.inner.Commit()) }
func (t *volumeTx) Rollback() error { return t.mark.of(t.inner.Rollback()) }
