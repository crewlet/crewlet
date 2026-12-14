package learning

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/store"
)

// The episode retention pass: what bounds a seat's episodes. One row lands per
// finished turn and recall scans a seat's embedded rows linearly at every turn
// start (no ANN index is reachable from the Go driver; BenchmarkRecallScan
// sizes the count bound), so the pass runs three deletes, cheapest first:
//  1. mid-state rows past their horizon (a self_iterate round is half a turn);
//  2. tool-free rows past theirs (a conversation, which decays with its thread);
//  3. the oldest rows past the per-seat count, whatever they hold.
//
// No model runs here: a row is kept whole or deleted, never rewritten.

// ErrPassInFlight reports that a pass for this seat is already running.
var ErrPassInFlight = errors.New("learning: a retention pass for this seat is already running")

// Options are the pass's knobs. The zero value is the shipped default for
// every field ([Options.WithDefaults]).
type Options struct {
	// MaxEpisodes is how many episodes a seat keeps; the oldest past it are
	// deleted.
	MaxEpisodes int

	// NonTerminalMaxAge is when a mid-state row is dropped.
	NonTerminalMaxAge time.Duration

	// ToolFreeMaxAge is when a turn that called NO TOOLS is dropped.
	ToolFreeMaxAge time.Duration
}

const (
	day = 24 * time.Hour

	// defaultMaxEpisodes is the per-seat count bound.
	//
	// A latency budget, not a storage one: recall scans every embedded row a
	// seat owns once per turn, at 7.5 µs per row at 1 536 dimensions
	// (BenchmarkRecallScan). 500 rows is ~3.9 ms at every turn start, a
	// rounding error next to one model round; 2000 is ~15 ms and climbs
	// linearly. It must stay in step with config.DefaultEpisodeLifecycle,
	// which is what an operator edits; a test asserts the two agree.
	defaultMaxEpisodes = 500

	// defaultNonTerminalMaxAge is how long a self_iterate row survives. Two
	// weeks rather than at once: a mid-state turn is still the honest record
	// of what the seat did that day, and an operator investigating a bad week
	// needs the iterations. After that only recall reads it, where it is a
	// half-finished plan competing with finished ones.
	defaultNonTerminalMaxAge = 14 * day

	// defaultToolFreeMaxAge is how long a turn that called no tools stays
	// recallable. Ninety days, as in the chat-thread follow retention: a
	// quarter is when a conversation stops being live on every backend, and a
	// tool-free turn is a conversation. A fact worth keeping past a quarter is
	// one the seat persists with reflect_and_persist, untouched here.
	defaultToolFreeMaxAge = 90 * day
)

// WithDefaults fills the zero fields: the bound a pass holds, and the one
// query_episodes states to the seat it applies to.
func (o Options) WithDefaults() Options {
	if o.MaxEpisodes <= 0 {
		o.MaxEpisodes = defaultMaxEpisodes
	}
	if o.NonTerminalMaxAge <= 0 {
		o.NonTerminalMaxAge = defaultNonTerminalMaxAge
	}
	if o.ToolFreeMaxAge <= 0 {
		o.ToolFreeMaxAge = defaultToolFreeMaxAge
	}
	return o
}

// Lifecycle runs retention passes over one store.
type Lifecycle struct {
	db   *store.DB
	opts Options

	// inflight is the per-seat single-flight: two passes over one seat would
	// race their count bound's read and delete.
	mu       sync.Mutex
	inflight map[string]struct{}
}

// NewLifecycle wraps a database handle.
func NewLifecycle(db *store.DB, o Options) *Lifecycle {
	return &Lifecycle{db: db, opts: o.WithDefaults(), inflight: map[string]struct{}{}}
}

// Options returns the knobs in force, defaults applied.
func (l *Lifecycle) Options() Options { return l.opts }

// terminalOutcomes is [SettledOutcomes] as a SQL tuple, which the mid-state
// sweep keeps. Spelled into the query rather than bound: these are
// compile-time constants, never caller input, and a test holds every value to
// a bare identifier.
var terminalOutcomes = sqlTuple(SettledOutcomes())

// sqlTuple renders values as a SQL tuple literal, unescaped: see
// [terminalOutcomes].
func sqlTuple(vals []string) string {
	quoted := make([]string, 0, len(vals))
	for _, v := range vals {
		quoted = append(quoted, "'"+v+"'")
	}
	return "(" + strings.Join(quoted, ", ") + ")"
}

// PassResult is what one pass removed, never a total.
type PassResult struct {
	NonTerminalDropped int
	ToolFreeDropped    int
	// OverCountDropped is the oldest rows deleted for the seat holding more
	// than [Options.MaxEpisodes].
	OverCountDropped int
}

// Dropped is every row the pass removed.
func (r PassResult) Dropped() int {
	return r.NonTerminalDropped + r.ToolFreeDropped + r.OverCountDropped
}

// Pass runs one retention pass over a seat.
//
// Partial results come back WITH the error: the deletes are independent, the
// ones that committed are real, and a caller logging nothing on error would
// hide rows the pass removed.
func (l *Lifecycle) Pass(ctx context.Context, handle string, now time.Time) (PassResult, error) {
	if handle == "" {
		return PassResult{}, fmt.Errorf("learning: a retention pass needs a seat")
	}
	if !l.claim(handle) {
		return PassResult{}, ErrPassInFlight
	}
	defer l.release(handle)

	var res PassResult
	n, err := l.dropNonTerminal(ctx, handle, now.Add(-l.opts.NonTerminalMaxAge))
	res.NonTerminalDropped = int(n)
	if err != nil {
		return res, err
	}
	n, err = l.dropToolFree(ctx, handle, now.Add(-l.opts.ToolFreeMaxAge))
	res.ToolFreeDropped = int(n)
	if err != nil {
		return res, err
	}
	// LAST, so the horizons take the rows they would take anyway before the
	// count bound reaches past them to rows still within both.
	n, err = l.dropOverCount(ctx, handle)
	res.OverCountDropped = int(n)
	if err != nil {
		return res, err
	}
	if res.Dropped() > 0 {
		log.InfoContext(ctx, "episode_retention_pass", "agent_handle", handle,
			"non_terminal_dropped", res.NonTerminalDropped,
			"tool_free_dropped", res.ToolFreeDropped,
			"over_count_dropped", res.OverCountDropped)
	}
	return res, nil
}

func (l *Lifecycle) claim(handle string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, running := l.inflight[handle]; running {
		return false
	}
	l.inflight[handle] = struct{}{}
	return true
}

func (l *Lifecycle) release(handle string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.inflight, handle)
}

// dropNonTerminal removes mid-state rows that ended before cutoff.
func (l *Lifecycle) dropNonTerminal(ctx context.Context, handle string, cutoff time.Time) (int64, error) {
	return l.exec(ctx, "drop non-terminal episodes",
		`DELETE FROM episodes WHERE agent_handle = ?
		   AND review_outcome NOT IN `+terminalOutcomes+` AND ended_at < ?`,
		handle, store.EncodeTime(cutoff))
}

// dropToolFree removes turns that called no tools and have aged out. The empty
// sequence is tested in both spellings a writer could leave: no list, and an
// empty one.
func (l *Lifecycle) dropToolFree(ctx context.Context, handle string, cutoff time.Time) (int64, error) {
	return l.exec(ctx, "drop tool-free episodes",
		`DELETE FROM episodes WHERE agent_handle = ?
		   AND (tool_sequence IS NULL OR tool_sequence IN ('[]', ''))
		   AND ended_at < ?`,
		handle, store.EncodeTime(cutoff))
}

// dropOverCount deletes a seat's oldest rows past [Options.MaxEpisodes], in
// the order every listing reads them (ended_at, then id, newest first), so the
// rows kept are exactly the newest a listing shows.
//
// ONE TRANSACTION: the newest row past the bound is read, and everything at or
// older than it deleted, against one snapshot.
func (l *Lifecycle) dropOverCount(ctx context.Context, handle string) (int64, error) {
	return l.tx(ctx, "drop episodes past the count", func(tx *sql.Tx) (int64, error) {
		var (
			ended int64
			id    string
		)
		err := tx.QueryRowContext(ctx,
			`SELECT ended_at, id FROM episodes WHERE agent_handle = ?
			 ORDER BY ended_at DESC, id DESC LIMIT 1 OFFSET ?`,
			handle, l.opts.MaxEpisodes).Scan(&ended, &id)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
		res, err := tx.ExecContext(ctx,
			`DELETE FROM episodes WHERE agent_handle = ?
			   AND (ended_at < ? OR (ended_at = ? AND id <= ?))`,
			handle, ended, ended, id)
		if err != nil {
			return 0, err
		}
		return res.RowsAffected()
	})
}

// exec runs one statement and reports the rows it touched.
func (l *Lifecycle) exec(ctx context.Context, what, query string, args ...any) (int64, error) {
	res, err := l.db.SQL().ExecContext(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("learning: %s: %w", what, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("learning: %s: %w", what, err)
	}
	return n, nil
}

// tx runs fn in a transaction and reports the count it produced. A failed
// transaction reports zero, never the count fn reached before it rolled back.
func (l *Lifecycle) tx(ctx context.Context, what string, fn func(*sql.Tx) (int64, error)) (int64, error) {
	var n int64
	err := l.db.Tx(ctx, func(tx *sql.Tx) error {
		var err error
		n, err = fn(tx)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("learning: %s: %w", what, err)
	}
	return n, nil
}
