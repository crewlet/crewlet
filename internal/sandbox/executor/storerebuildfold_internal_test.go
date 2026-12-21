package executor

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/store"
)

// unfoldingCopy is a copy's connector whose every TRUNCATE checkpoint answers
// as the driver did on a full ext4 volume: busy, NULL, NULL, with no error and
// the log left whole (#2910's measurement,
// https://github.com/crewlet/crewlet/issues/2910#issuecomment-7922726809).
// Every other statement reaches the driver on the real file.
type unfoldingCopy struct {
	drv driver.Driver
	dsn string
}

func (c unfoldingCopy) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.drv.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &unfoldingConn{Conn: conn}, nil
}

func (c unfoldingCopy) Driver() driver.Driver { return c.drv }

// unfoldingConn forwards what the rebuild's statements take of the driver's
// connection, but the checkpoint.
type unfoldingConn struct{ driver.Conn }

func (c *unfoldingConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if q == "PRAGMA wal_checkpoint(TRUNCATE)" {
		return &unfoldedRow{}, nil
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, q, args)
}

func (c *unfoldingConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, q, args)
}

func (c *unfoldingConn) PrepareContext(ctx context.Context, q string) (driver.Stmt, error) {
	return c.Conn.(driver.ConnPrepareContext).PrepareContext(ctx, q)
}

func (c *unfoldingConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
}

// unfoldedRow is the checkpoint's one row: busy, NULL, NULL.
type unfoldedRow struct{ read bool }

func (r *unfoldedRow) Columns() []string { return []string{"busy", "log", "checkpointed"} }
func (r *unfoldedRow) Close() error      { return nil }

func (r *unfoldedRow) Next(dest []driver.Value) error {
	if r.read {
		return io.EOF
	}
	r.read = true
	dest[0], dest[1], dest[2] = int64(1), nil, nil
	return nil
}

// A COPY WHOSE CHECKPOINT LEFT ITS LOG UNFOLDED IS NEVER HANDED BACK: the copy
// alone is, so a log left out of it is rows the kept session would lack. The
// rebuild stops at the checkpoint, and since nothing else reads the copy's log
// the engine is told the volume is full, naming the store and refusing nothing
// of the store's ([copyVolumeErrno]).
//
// Mutations, each red: finish the rebuild past the checkpoint's error, or read
// it as the store's failure.
func TestACopyWhoseCheckpointLeftItsLogUnfoldedIsAFullVolumes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := &asideStore{name: "x.db", dir: t.TempDir()}
	src, err := store.CreateForeign(ctx, e.storePath())
	if err != nil {
		t.Fatal(err)
	}
	_, err = src.ExecContext(ctx, "CREATE TABLE t(a TEXT)")
	if err == nil {
		_, err = src.ExecContext(ctx, "INSERT INTO t VALUES ('kept')")
	}
	if err = errors.Join(err, src.Close()); err != nil {
		t.Fatal(err)
	}
	from, err := store.OpenForeign(ctx, e.storePath())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = from.Close() }()
	created, err := store.CreateForeign(ctx, e.copyPath())
	if err != nil {
		t.Fatal(err)
	}
	drv := created.Driver()
	if err = created.Close(); err != nil {
		t.Fatal(err)
	}
	to := sql.OpenDB(unfoldingCopy{drv: drv, dsn: e.copyPath()})
	to.SetMaxOpenConns(1)
	defer func() { _ = to.Close() }()
	pageSize, err := readStoreHeader(e.name, e.storePath())
	if err != nil {
		t.Fatal(err)
	}
	r := &rebuild{e: e, from: from, to: to, s: scrubberOf(nil), room: 1 << 30,
		marks: &storeMarkers{of: map[string]int{}}, buffers: redact.NewStageBuffers(1)}
	err = r.run(ctx, pageSize)
	if !errors.Is(err, store.ErrCheckpointIncomplete) {
		t.Fatalf("a rebuild whose checkpoint left the copy's log came to %v, want it stopped there", err)
	}
	line, err := json.Marshal(storeRebuildAnswerOf(fmt.Errorf("executor: rebuild: %w", err)))
	if err != nil {
		t.Fatal(err)
	}
	answer, read := readStoreRebuildAnswer(line)
	if !read {
		t.Fatalf("the child's own answer %s was not read", line)
	}
	got := answer.err(e.name, scrubberOf(nil))
	if !errors.Is(got, syscall.ENOSPC) || errors.Is(got, errRedaction) || !strings.Contains(got.Error(), e.name) {
		t.Errorf("the child's answer %s came to %v, want a full volume naming the store, no refusal", line, got)
	}
}
