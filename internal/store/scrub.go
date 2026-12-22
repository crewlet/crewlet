package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ErrScrubTable reports a table a scrub was asked to empty and could not
// account for.
var ErrScrubTable = errors.New("store: unscrubbable table")

// ScrubFile empties the named tables in a database file this process does not
// otherwise hold open, and reports what it emptied.
//
// A donated snapshot carries tables that are THIS NODE'S, not the fleet's: each
// domain's deferred records and scope index, holding what this build could not
// decode. A recipient on another build must not inherit them. THE DONOR
// SCRUBS, NOT THE RECIPIENT: scrubbing after the transfer means the donor
// already shipped them.
//
// The list is a DECLARATION from the registered domains, never a literal. This
// REFUSES a name it cannot find: a renamed table left on a list would travel
// and be reported scrubbed. Pages stay as free space (no in-place VACUUM).
func ScrubFile(ctx context.Context, path string, tables []string) ([]string, error) {
	return scrubFile(ctx, path, tables, Options{})
}

// scrubFile is [ScrubFile] on a handle opened with opts, a case's driver
// hooks alone.
func scrubFile(ctx context.Context, path string, tables []string, opts Options) ([]string, error) {
	if path == "" {
		return nil, errors.New("store: scrub: no path")
	}
	for _, name := range tables {
		if !plainIdentifier(name) {
			return nil, fmt.Errorf("%w: %q is not a plain table name, and a "+
				"scrub interpolates it into a statement rather than binding it",
				ErrScrubTable, name)
		}
	}
	pool, err := openPrepared(ctx, path, Options{WrapDriver: opts.WrapDriver})
	if err != nil {
		return nil, fmt.Errorf("store: scrub: open %s: %w", path, err)
	}
	defer func() { _ = pool.Close() }()

	present, err := tableNames(ctx, pool)
	if err != nil {
		return nil, err
	}
	scrubbed := make([]string, 0, len(tables))
	for _, name := range tables {
		if !slices.Contains(present, name) {
			// REFUSED RATHER THAN SKIPPED. A name nobody can find is
			// either a table that was renamed — in which case the real
			// one is travelling, and the manifest would claim it was
			// scrubbed — or a list that has drifted from the schema.
			// Both are the failure this list exists to prevent.
			return nil, fmt.Errorf("%w: %s names %q, which this database does "+
				"not have — the artefact would be offered claiming a table was "+
				"emptied that was never there", ErrScrubTable, path, name)
		}
		if _, err := pool.ExecContext(ctx, `DELETE FROM `+name); err != nil {
			return nil, fmt.Errorf("store: scrub %s in %s: %w", name, path, err)
		}
		scrubbed = append(scrubbed, name)
	}
	slices.Sort(scrubbed)

	// A TRUNCATING CHECKPOINT, so the deletions are in the file itself
	// rather than in a sidecar that will not travel with it. The next
	// thing that happens to this path is a checksum and an offer, and the
	// sidecars are removed below: one the checkpoint left holding the
	// deletions would take them with it ([Checkpoint]).
	if err := Checkpoint(ctx, pool, path); err != nil {
		return nil, fmt.Errorf("store: scrub: %w", err)
	}
	if err := pool.Close(); err != nil {
		return nil, fmt.Errorf("store: scrub: close %s: %w", path, err)
	}
	if err := removeSidecars(path); err != nil {
		return nil, fmt.Errorf("store: scrub: %w", err)
	}
	return scrubbed, nil
}

// EmptyTables reports which of the named tables hold no rows, so a recipient
// can VERIFY a donor's claim rather than trust it.
//
// The verification is a list rather than a memory: the artefact says what it
// emptied, and this answers whether it did.
func EmptyTables(ctx context.Context, path string, tables []string) ([]string, error) {
	if path == "" {
		return nil, errors.New("store: verify scrub: no path")
	}
	for _, name := range tables {
		if !plainIdentifier(name) {
			return nil, fmt.Errorf("%w: %q", ErrScrubTable, name)
		}
	}
	pool, err := openPrepared(ctx, path, Options{})
	if err != nil {
		return nil, fmt.Errorf("store: verify scrub: open %s: %w", path, err)
	}
	defer func() { _ = pool.Close() }()

	present, err := tableNames(ctx, pool)
	if err != nil {
		return nil, err
	}
	var empty []string
	for _, name := range tables {
		if !slices.Contains(present, name) {
			// A table the artefact does not have is empty in every
			// sense the recipient cares about.
			empty = append(empty, name)
			continue
		}
		var n int64
		if err := pool.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM `+name).Scan(&n); err != nil {
			return nil, fmt.Errorf("store: verify scrub: count %s: %w", name, err)
		}
		if n == 0 {
			empty = append(empty, name)
		}
	}
	slices.Sort(empty)
	return empty, nil
}

// tableNames lists the tables a database file actually has.
func tableNames(ctx context.Context, pool *sql.DB) ([]string, error) {
	rows, err := pool.QueryContext(ctx,
		`SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		return nil, fmt.Errorf("store: list tables: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("store: scan a table name: %w", err)
		}
		out = append(out, name)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate the table list: %w", err)
	}
	return out, nil
}

// plainIdentifier is what a table name must be to be interpolated into a
// statement. Deliberately narrower than the engine accepts: the set is what is
// unambiguous rather than what the parser tolerates.
func plainIdentifier(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r == '_':
		case r >= '0' && r <= '9' && i > 0:
		default:
			return false
		}
	}
	return !strings.HasPrefix(name, "sqlite_")
}
