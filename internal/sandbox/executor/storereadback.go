package executor

import (
	"bytes"
	"context"
	"database/sql"
	"hash/maphash"
	"runtime/debug"
	"slices"
	"strings"
)

// writtenValues are the texts and blobs a store's scrub wrote, each kept as a
// hash under a seed of this process alone, so no store holds a value made to
// share one's: some twenty bytes for each distinct value.
type writtenValues struct {
	seed maphash.Seed
	of   map[uint64]struct{}
}

func newWrittenValues() *writtenValues {
	return &writtenValues{seed: maphash.MakeSeed(), of: map[uint64]struct{}{}}
}

func (w *writtenValues) add(v []byte) {
	w.of[maphash.Bytes(w.seed, v)] = struct{}{}
}

// has says whether v is one of them. A text is hashed as it is: a copy of it
// may be as large as the store.
func (w *writtenValues) has(v any) bool {
	var sum uint64
	switch x := v.(type) {
	case string:
		sum = maphash.String(w.seed, x)
	case []byte:
		sum = maphash.Bytes(w.seed, x)
	}
	_, ok := w.of[sum]
	return ok
}

// readBack reads every value of the copy back through the driver, its schema's
// among them, and refuses the store where one is neither what the scrub wrote,
// to the byte, nor a value the scrub leaves as it is. By the bytes and never by a
// marker's form, which any text can hold in front of a secret. What the scrub
// wrote is not scrubbed again: a second pass can read a marker as a value and
// star the word beside it, so it is no measure of the first.
func (r *rebuild) readBack(ctx context.Context) error {
	debug.FreeOSMemory() // the last row's copies, before a row as large is read again
	var tables []string
	err := r.readRows(ctx, "the schema", "SELECT type, name, tbl_name, sql FROM sqlite_schema", 4,
		func(row *storeRow) {
			if kind, _ := row.cells[0].v.(string); kind == "table" {
				name, _ := row.cells[1].v.(string)
				tables = append(tables, name)
			}
		})
	if err != nil {
		return err
	}
	for _, table := range tables {
		cols, err := columnsOf(ctx, r.to, table)
		if err != nil {
			return r.refused(err)
		}
		reads := make([]string, len(cols))
		for i, c := range cols {
			reads[i] = "+" + quoteIdent(c) // no declared type ([rebuild.copyTable])
		}
		err = r.readRows(ctx, "table "+keptString(r.s, table),
			"SELECT "+strings.Join(reads, ", ")+" FROM "+quoteIdent(table), len(cols), func(*storeRow) {})
		if err != nil {
			return err
		}
	}
	return nil
}

// readRows hands each the rows of n columns read reads from the copy, once each
// value of it is one the scrub wrote or leaves as it is.
func (r *rebuild) readRows(ctx context.Context, place, read string, n int, each func(*storeRow)) error {
	rows, err := r.to.QueryContext(ctx, read)
	if err != nil {
		return r.refused(err)
	}
	defer func() { _ = rows.Close() }()
	row := newStoreRow(n)
	for rows.Next() {
		if err = readEnded(r.ended); err != nil {
			return err
		}
		if err = rows.Scan(row.ptrs...); err != nil {
			return r.refused(err)
		}
		for _, c := range row.cells {
			clean, readErr := r.clean(ctx, c.v)
			if readErr != nil {
				return readErr
			}
			if !clean {
				return errStoreRefused(r.e.name, "its copy holds a value its scrub did not write, in %s", place)
			}
		}
		each(row)
		clear(row.cells)
	}
	if err = rows.Err(); err != nil {
		return r.refused(err)
	}
	return nil
}

// clean says whether v, a value of the copy, is one the scrub wrote, or one it
// leaves as it is: a number, or a text the driver wrote its own way. A type the
// driver is not known to hand over is neither.
func (r *rebuild) clean(ctx context.Context, v any) (bool, error) {
	if r.wrote.has(v) {
		return true, nil
	}
	switch x := v.(type) {
	case string:
		scrubbed, err := scrubStoreValue(ctx, []byte(x), "", r.s, r.marks, r.buffers)
		return string(scrubbed) == x, err
	case []byte:
		scrubbed, err := scrubStoreBlob(ctx, slices.Clone(x), "", r.s, r.marks, r.buffers)
		return bytes.Equal(scrubbed, x), err
	case nil, int64, float64:
		return true, nil
	}
	return false, nil
}

// columnsOf are table's columns as `SELECT *` names them in db, read off a
// statement that reads no row.
func columnsOf(ctx context.Context, db *sql.DB, table string) ([]string, error) {
	rows, err := db.QueryContext(ctx, "SELECT * FROM "+quoteIdent(table)+" LIMIT 0")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return rows.Columns()
}
