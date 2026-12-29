package emaildomain

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// The applier is a PURE FUNCTION of the log: it reads no config, clock, key or other
// domain; every instant it writes is the record's or the broker's; and it judges nothing,
// since the writer decided on the very rows this record finds (package doc, "One
// subject"). A step of an email that is gone writes nothing.

// Applier writes this node's copy of the book, and tells whoever waits that it moved.
type Applier struct{ moves *Moves }

// NewApplier builds the email applier, which tells moves of every commit. A nil one is
// told nothing.
func NewApplier(moves *Moves) *Applier { return &Applier{moves: moves} }

// Committed tells [Moves] that the rows moved.
func (a *Applier) Committed(context.Context) { a.moves.Tell() }

// Moves tells whoever waits that this node's copy of the book moved. Its zero value is
// ready, and one is shared by the applier, the engine and everybody who waits.
type Moves struct {
	mu   sync.Mutex
	next chan struct{}
}

// Next is closed when the rows move next. Take it BEFORE reading them, or a commit between
// the two is missed.
func (m *Moves) Next() <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.next == nil {
		m.next = make(chan struct{})
	}
	return m.next
}

// Tell says that the rows moved: with a commit, or because a peer's copy took their place,
// which no commit says.
func (m *Moves) Tell() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.next != nil {
		close(m.next)
		m.next = nil
	}
}

// until has look look at the rows until it is done or ctx ends: now, whenever this node's rows
// moved, and every so often for a node that has none.
func (m *Moves) until(ctx context.Context, every time.Duration, look func() (done bool, err error)) error {
	for {
		moved := m.Next()
		if done, err := look(); done || err != nil {
			return err
		}
		select {
		case <-moved:
		case <-time.After(every):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// Gated reports a record that must produce no rows: one its writer published inside that
// writer's eviction window, the one apply gate on this log.
func (a *Applier) Gated(ctx context.Context, tx *sql.Tx, rec statelog.Record) (statelog.Reason, bool, error) {
	if rec.Writer == "" {
		return "", false, nil
	}
	evicted, err := evictedAt(ctx, tx, rec.Writer, rec.Position.Packed())
	if err != nil || !evicted {
		return "", false, err
	}
	return statelog.ReasonEvicted, true, nil
}

// Apply writes one record's rows, dispatched on what the record does.
func (a *Applier) Apply(ctx context.Context, tx *sql.Tx, rec statelog.Record,
	opts statelog.ApplyOptions) (int, error) {

	record, err := Decode(rec.Payload)
	if err != nil {
		return 0, fmt.Errorf("emaildomain: decode the record at %s: %w", rec.Position, err)
	}
	payload, err := DecodeMutation(record)
	if err != nil {
		return 0, fmt.Errorf("emaildomain: the record at %s: %w", rec.Position, err)
	}
	switch p := payload.(type) {
	case nil:
		// The barrier writes no row, and the framework removes this log's anchors below a
		// trimmed record's floor in this same transaction (ADR-0080).
		return 0, nil
	case Change:
		return applyChange(ctx, tx, rec.Position, opts.MaxVariables, p)
	case Eviction:
		return applyEviction(ctx, tx, rec.Position, opts.StoredAt, p)
	case Generation:
		return applyGeneration(ctx, tx, rec.Position, opts.StoredAt, record.OpID, p)
	}
	return 0, fmt.Errorf("emaildomain: the record at %s carries a %T, which nothing here applies",
		rec.Position, payload)
}

// applyEviction records a node's removal from this log, or its readmission.
func applyEviction(ctx context.Context, tx *sql.Tx, at statelog.Position, storedAt time.Time, e Eviction) (int, error) {
	if e.NodeID == "" {
		return 0, fmt.Errorf("emaildomain: the eviction at %s names no node", at)
	}
	if e.Readmitted {
		return evictions.Readmit(ctx, tx, at, e.NodeID, storedAt)
	}
	return evictions.Evict(ctx, tx, at, e.NodeID, e.EvictedBy, storedAt)
}

// applyGeneration writes a reanchor's audit row, create-only.
func applyGeneration(ctx context.Context, tx *sql.Tx, at statelog.Position, storedAt time.Time, opID string,
	g Generation) (int, error) {

	res, err := tx.ExecContext(ctx, `
		INSERT INTO email_log_generations
			(generation, at, by, new_stream_created_at, prev_last_seq_seen, record_id)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (generation) DO NOTHING`,
		g.Generation, store.EncodeTime(storedAt), g.By, store.EncodeTime(g.StreamAt),
		int64(g.PrevHighest), opID)
	if err != nil {
		return 0, fmt.Errorf("emaildomain: record generation %d at %s: %w", g.Generation, at, err)
	}
	carried, err := evictions.Carry(ctx, tx, at, g.Gates)
	return affected(res) + carried, err
}

// affected is how many rows a statement wrote, the row budget's input.
func affected(res sql.Result) int {
	n, _ := res.RowsAffected()
	return int(n)
}

// The statements a change is written with. A row that is written whole again takes the
// place of what was there, and a step of an email that is gone finds nothing to move.
var (
	putRows = `INSERT INTO email_messages (` + names(new(Row).columns(), itself) + `) VALUES `
	putRow  = `(` + names(new(Row).columns(), func(string) string { return `?` }) + `)`
	putOver = ` ON CONFLICT (id) DO UPDATE SET ` + names(new(Row).columns()[1:],
		func(name string) string { return name + ` = excluded.` + name })
	moveRow = `UPDATE email_messages SET ` + names(new(Step).moving(),
		func(name string) string { return name + ` = ?` }) + ` WHERE id = ?`
)

func itself(name string) string { return name }

const (
	putCounts    = `INSERT INTO email_counts (scope, counter, period, label, used) VALUES `
	putCountOver = ` ON CONFLICT (scope, counter, period) DO UPDATE SET label = excluded.label, used = excluded.used`
	putBlocks    = `INSERT INTO email_blocked (address_key, why) VALUES `
	putBlockOver = ` ON CONFLICT (address_key) DO UPDATE SET why = excluded.why`
	dropRow      = `DELETE FROM email_messages WHERE id = ?`
)

// applyChange writes one decision whole.
func applyChange(ctx context.Context, tx *sql.Tx, at statelog.Position, maxVariables int, c Change) (int, error) {
	written, err := store.InsertRows(ctx, tx, maxVariables, putRows, putRow, putOver, len(c.Rows),
		func(i int) []any { return places(c.Rows[i].columns()) })
	if err != nil {
		return 0, fmt.Errorf("emaildomain: write the emails at %s: %w", at, err)
	}
	var n int
	for i := range c.Steps {
		step := &c.Steps[i]
		if n, err = exec(ctx, tx, moveRow, append(places(step.moving()), step.ID)...); err != nil {
			return 0, fmt.Errorf("emaildomain: move email %s at %s: %w", step.ID, at, err)
		}
		written += n
	}
	if n, err = store.InsertRows(ctx, tx, maxVariables, putCounts, `(?, ?, ?, ?, ?)`, putCountOver, len(c.Counts),
		func(i int) []any {
			k := c.Counts[i]
			return []any{k.Scope, k.Counter, k.Period, k.Label, k.Used}
		}); err != nil {
		return 0, fmt.Errorf("emaildomain: write the counts at %s: %w", at, err)
	}
	written += n
	if n, err = store.InsertRows(ctx, tx, maxVariables, putBlocks, `(?, ?)`, putBlockOver, len(c.Blocks),
		func(i int) []any { return []any{c.Blocks[i].AddressKey, c.Blocks[i].Why} }); err != nil {
		return 0, fmt.Errorf("emaildomain: write whom nobody writes to first at %s: %w", at, err)
	}
	written += n
	// ONE AT A TIME: a list of ids in one statement is looked for in every row there is.
	for _, id := range c.Gone {
		if n, err = exec(ctx, tx, dropRow, id); err != nil {
			return 0, fmt.Errorf("emaildomain: delete email %s at %s: %w", id, at, err)
		}
		written += n
	}
	return written, nil
}

// exec runs one statement and answers how many rows it wrote.
func exec(ctx context.Context, tx *sql.Tx, statement string, args ...any) (int, error) {
	res, err := tx.ExecContext(ctx, statement, args...)
	if err != nil {
		return 0, err
	}
	return affected(res), nil
}
