package store

import (
	"context"
	"database/sql/driver"
	"io"
)

// driverHooks wraps a driver so a case can act on what a pool sends it before
// the driver sees it: hold a BEGIN, refuse a prepare, or answer a query in the
// driver's place. Any hook may be nil, and what none intercepts reaches the
// real driver on the real file.
type driverHooks struct {
	// begin runs before every BEGIN; an error refuses it.
	begin func(ctx context.Context) error
	// began runs after every BEGIN the driver saw, with its answer.
	began func(err error)
	// prepare runs before every prepare; an error is the prepare's answer.
	prepare func(q string) error
	// query runs before every query; an error is the query's answer.
	query func(q string) error
	// answer runs before every query; rows it gives are the query's answer.
	answer func(q string) driver.Rows
}

// wrap is the [Options.WrapDriver] function for these hooks.
func (h *driverHooks) wrap(d driver.Driver) driver.Driver {
	return &hookedDriver{inner: d, hooks: h}
}

type hookedDriver struct {
	inner driver.Driver
	hooks *driverHooks
}

func (d *hookedDriver) Open(name string) (driver.Conn, error) {
	conn, err := d.inner.Open(name)
	if err != nil {
		return nil, err
	}
	return &hookedConn{Conn: conn, hooks: d.hooks}, nil
}

// hookedConn forwards every optional interface the store's connections carry,
// for the reason storetest's fault conn gives: an embedded driver.Conn carries
// none of them, and hiding them moves every statement onto a path production
// never takes.
type hookedConn struct {
	driver.Conn
	hooks *driverHooks
}

func (c *hookedConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	ex, ok := c.Conn.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return ex.ExecContext(ctx, q, args)
}

func (c *hookedConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if c.hooks.query != nil {
		if err := c.hooks.query(q); err != nil {
			return nil, err
		}
	}
	if c.hooks.answer != nil {
		if rows := c.hooks.answer(q); rows != nil {
			return rows, nil
		}
	}
	qr, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return qr.QueryContext(ctx, q, args)
}

func (c *hookedConn) PrepareContext(ctx context.Context, q string) (driver.Stmt, error) {
	if c.hooks.prepare != nil {
		if err := c.hooks.prepare(q); err != nil {
			return nil, err
		}
	}
	pc, ok := c.Conn.(driver.ConnPrepareContext)
	if !ok {
		return c.Conn.Prepare(q)
	}
	return pc.PrepareContext(ctx, q)
}

func (c *hookedConn) IsValid() bool {
	v, ok := c.Conn.(driver.Validator)
	return !ok || v.IsValid()
}

func (c *hookedConn) RetireSwitch() func() {
	r, ok := c.Conn.(interface{ RetireSwitch() func() })
	if !ok {
		return func() {}
	}
	return r.RetireSwitch()
}

func (c *hookedConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if c.hooks.begin != nil {
		if err := c.hooks.begin(ctx); err != nil {
			return nil, err
		}
	}
	tx, err := c.beginTx(ctx, opts)
	if c.hooks.began != nil {
		c.hooks.began(err)
	}
	return tx, err
}

func (c *hookedConn) beginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	bt, ok := c.Conn.(driver.ConnBeginTx)
	if !ok {
		//nolint:staticcheck // SA1019: the fallback database/sql itself uses.
		return c.Conn.Begin()
	}
	return bt.BeginTx(ctx, opts)
}

// answerRows is a query's answer in the driver's place: its columns and its
// rows, a nil value a NULL.
type answerRows struct {
	cols []string
	rows [][]driver.Value
}

func (r *answerRows) Columns() []string { return r.cols }
func (r *answerRows) Close() error      { return nil }

func (r *answerRows) Next(dest []driver.Value) error {
	if len(r.rows) == 0 {
		return io.EOF
	}
	copy(dest, r.rows[0])
	r.rows = r.rows[1:]
	return nil
}
