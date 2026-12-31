package worklet

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// A watch is a check the engine runs on an item's behalf until its result
// changes (ADR-0162, "a watch is a wait the engine checks"). Its definition,
// each change of its result and its end are `watch` records on the item's
// own watch subject, applied into `tracker_watches` and never into the item's
// row: the item waits through its own start and wait reason, written by the
// ordinary patch. The run's instants (the last run, the next one) are the
// coordination store's, so a run that finds nothing new writes nothing here.

// WatchEvent is what a watch record says happened.
type WatchEvent string

const (
	// WatchRegistered is a watch's definition, its first record.
	WatchRegistered WatchEvent = "registered"
	// WatchChanged is a run whose result differs from the last one kept.
	WatchChanged WatchEvent = "changed"
	// WatchEnded is a watch's end, with why.
	WatchEnded WatchEvent = "ended"
)

// WatchEvents are the three.
var WatchEvents = []WatchEvent{WatchRegistered, WatchChanged, WatchEnded}

// Valid reports whether an event off the wire is one this build knows.
func (e WatchEvent) Valid() bool { return slices.Contains(WatchEvents, e) }

// WakeOn is which result wakes a watch's item.
type WakeOn string

const (
	// WakeOnChange wakes on a result that differs from the first.
	WakeOnChange WakeOn = "change"
	// WakeOnPass wakes on a passed result.
	WakeOnPass WakeOn = "pass"
	// WakeOnFail wakes on a failed result.
	WakeOnFail WakeOn = "fail"
)

// WakeOns are the three.
var WakeOns = []WakeOn{WakeOnChange, WakeOnPass, WakeOnFail}

// Valid reports whether w is one this build knows.
func (w WakeOn) Valid() bool { return slices.Contains(WakeOns, w) }

// WatchEnd is why a watch ended.
type WatchEnd string

const (
	// WatchWoke is a result that matched, which woke the item.
	WatchWoke WatchEnd = "woke"
	// WatchExpired is a watch whose until passed with no wake.
	WatchExpired WatchEnd = "expired"
	// WatchLeft is an item that left in progress.
	WatchLeft WatchEnd = "left"
	// WatchStopped is a person or the agent who stopped it.
	WatchStopped WatchEnd = "stopped"
)

// WatchEnds are the four.
var WatchEnds = []WatchEnd{WatchWoke, WatchExpired, WatchLeft, WatchStopped}

// Valid reports whether e is one this build knows.
func (e WatchEnd) Valid() bool { return slices.Contains(WatchEnds, e) }

// WatchRecord is one watch record's payload.
type WatchRecord struct {
	// Watch is the watch's id, minted at registration; Task its item.
	Watch string     `json:"watch"`
	Task  string     `json:"task"`
	Event WatchEvent `json:"event"`

	// The definition, on a registered record: the seat that reads it and
	// whose item it wakes, the check, its cadence and its last instant, and
	// what wakes it. Said is the check in the engine's words, the item's
	// wait reason ("watching the latest deploy.yml run"). Until is fleet
	// time, converted by the registering node before the record is written
	// (internal/watch's Registration.End).
	Seat   string              `json:"seat,omitempty"`
	Check  json.RawMessage     `json:"check,omitempty"`
	Every  int64               `json:"every_seconds,omitempty"`
	Until  *fleettime.Deadline `json:"until,omitempty"`
	WakeOn WakeOn              `json:"wake_on,omitempty"`
	Said   string              `json:"said,omitempty"`

	// Result is a changed run's result, and an ended watch's last one.
	Result *WatchResult `json:"result,omitempty"`

	// End and By say why and by whom an ended watch ended (By empty for
	// the engine).
	End WatchEnd `json:"end,omitempty"`
	By  string   `json:"by,omitempty"`
}

// WatchResult is a run's result as a watch keeps it: check.Result's fields and
// wire shape, which internal/watch converts, since this package sits below
// internal/check.
type WatchResult struct {
	Outcome  string    `json:"outcome"`
	Said     string    `json:"said"`
	Observed string    `json:"observed,omitempty"`
	Digest   string    `json:"digest,omitempty"`
	At       time.Time `json:"at"`
}

// WatchRunErrored is check.OutcomeError: a run that read nothing, so it is
// never the first result a change is judged against.
const WatchRunErrored = "error"

// MaxWatchSaid bounds a watch's words, which become the item's wait reason.
const MaxWatchSaid = MaxWaitReason

// check refuses a record that could not say what it records.
func (r WatchRecord) check() error {
	switch {
	case r.Watch == "" || r.Task == "":
		return invalid("a watch record names no watch or no item")
	case !r.Event.Valid():
		return invalid("watch %s's record says %q, which is no event", r.Watch, r.Event)
	}
	switch r.Event {
	case WatchRegistered:
		switch {
		case r.Seat == "" || !json.Valid(r.Check) || r.Every <= 0 || r.Until == nil:
			return invalid("watch %s's definition names no seat, check, cadence or until", r.Watch)
		case r.Until.Shown().Nanosecond()%int(time.Microsecond) != 0:
			// The row keeps microseconds (store.EncodeTime), and a truncated
			// end would pass early: the minter rounds up (watch's End).
			return invalid("watch %s's until %s is finer than the microsecond its row keeps",
				r.Watch, r.Until.Shown().Format(time.RFC3339Nano))
		case !r.WakeOn.Valid():
			return invalid("watch %s wakes on %q", r.Watch, r.WakeOn)
		case r.Said == "" || len(r.Said) > MaxWatchSaid:
			return invalid("watch %s's words are empty or longer than %d bytes", r.Watch, MaxWatchSaid)
		}
	case WatchChanged:
		if r.Result == nil || r.Result.Outcome == "" {
			return invalid("watch %s's change carries no result", r.Watch)
		}
	case WatchEnded:
		if !r.End.Valid() {
			return invalid("watch %s ends for %q", r.Watch, r.End)
		}
	}
	return nil
}

// WatchSubject names an item's watch records by the item's id, so they fall
// under its deletion marker as its flow does, and never contend with a write
// to the item itself.
func WatchSubject(task string) Subject { return Subject{Kind: KindWatch, ID: task} }

// RecordWatch publishes one watch record, scoped to its item's project.
func (w *Writer) RecordWatch(ctx context.Context, opID string, rec WatchRecord) (WriteResult, error) {
	switch {
	case opID == "":
		return WriteResult{}, invalid("a watch record of item %s names no operation id", rec.Task)
	case w.db.IsZero():
		return WriteResult{}, invalid("this writer holds no replicated estate, and a watch record's " +
			"scope is its item's project, which only the item's own row can say")
	}
	if err := rec.check(); err != nil {
		return WriteResult{}, err
	}
	for attempt := 1; ; attempt++ {
		project, err := w.projectOfTask(ctx, rec.Task)
		if err != nil {
			return WriteResult{}, err
		}
		subject := WatchSubject(rec.Task)
		scope := ScopeSet{Subject: true, Container: project}
		at := w.Now()
		result, err := w.published(ctx, statelog.Request{
			Subject: wire(subject),
			Scope:   scope.Resolve(subject),
			OpID:    opID,
			Pattern: statelog.PatternAdditive,
			Decide: func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
				if refused := chargeable(ctx, tx, rec.Task, project, "a watch cannot be recorded on "+
					"rows that no longer exist"); refused != nil {
					return statelog.Decision{}, refused
				}
				return w.decide(ctx, tx, stamp, subject, OpWatch, "", scope, opID, rec, nil, at)
			},
		})
		if !errors.Is(err, errTurnTaskMoved) || attempt == recordTurnAttempts {
			return result, err
		}
	}
}

// WakeFromWatch moves item's start to at with said as its wait's words, as the
// engine: what by was set to look for came. THE WAIT IS WRITTEN FOR WHOM THE WATCH WAS
// SET FOR where an outsider's words came with it (ADR-0109): what it looks at was
// chosen at that work, and the item's pickup would else say that nobody's are in it.
func (w *Writer) WakeFromWatch(ctx context.Context, opID string, item Task, by Watch, said string,
	at time.Time) (WriteResult, error) {

	woken := *w
	woken.watchedFor = by.WrittenFor
	return woken.UpdateTask(ctx, opID, item.ID, item.Project, NoIfMatch,
		TaskPatch{StartAt: &at, WaitReason: &said}, ChangeFields, nil)
}

// Watch is one watch as an item's detail and the watch duty read it.
type Watch struct {
	ID     string             `json:"id"`
	Task   string             `json:"task"`
	Seat   string             `json:"seat"`
	Check  json.RawMessage    `json:"check"`
	Every  int64              `json:"every_seconds"`
	Until  fleettime.Deadline `json:"until"`
	WakeOn WakeOn             `json:"wake_on"`
	Said   string             `json:"said"`

	// First is the first result kept that is not an error, the one a change
	// is judged against; Last the latest kept. Each is nil until a run keeps
	// one.
	First *WatchResult `json:"first"`
	Last  *WatchResult `json:"last"`

	// Ended is nil while the watch runs.
	Ended   *time.Time `json:"ended"`
	End     WatchEnd   `json:"end"`
	EndedBy string     `json:"ended_by"`

	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`

	// WrittenFor is whom w was set for, where that work came with an outsider's
	// words, and nil for every other: the wait that w ends has them too
	// ([Writer.WakeFromWatch]). For the watch duty alone, on no surface.
	WrittenFor *types.WorkingFor `json:"-"`
}

// Active reports whether w still runs.
func (w Watch) Active() bool { return w.Ended == nil }

// watchColumns is every column a watch read scans, in [scanWatch]'s order.
const watchColumns = `id, task_id, seat, spec, every_seconds, until, wake_on, said,
	first_result, last_result, ended_at, end_reason, ended_by, created_by, created_at, working_for`

// scanWatch is one watch's row as [watchColumns] reads it; its until column
// holds the deadline its registered record carried.
//
//fleettime:decode
func scanWatch(scan func(...any) error) (Watch, error) {
	var w Watch
	var spec string
	var first, last, writtenFor sql.NullString
	var until, created int64
	var ended sql.NullInt64
	if err := scan(&w.ID, &w.Task, &w.Seat, &spec, &w.Every, &until, &w.WakeOn, &w.Said,
		&first, &last, &ended, &w.End, &w.EndedBy, &w.CreatedBy, &created, &writtenFor); err != nil {
		return Watch{}, err
	}
	w.Check = json.RawMessage(spec)
	if writtenFor.Valid {
		if err := json.Unmarshal([]byte(writtenFor.String), &w.WrittenFor); err != nil {
			return Watch{}, fmt.Errorf("worklet: whom watch %s was set for does not decode: %w", w.ID, err)
		}
	}
	for _, r := range []struct {
		col sql.NullString
		to  **WatchResult
	}{{first, &w.First}, {last, &w.Last}} {
		if !r.col.Valid {
			continue
		}
		var res WatchResult
		if err := json.Unmarshal([]byte(r.col.String), &res); err != nil {
			return Watch{}, fmt.Errorf("worklet: watch %s's result does not decode: %w", w.ID, err)
		}
		*r.to = &res
	}
	w.Until, w.CreatedAt = fleettime.StoredDeadline(store.DecodeTime(until)), store.DecodeTime(created)
	w.Ended = nullInstantOf(ended)
	return w, nil
}

// itemWatchLimit bounds an item's watches its detail reads: the running ones
// and the latest ended, newest first.
const itemWatchLimit = 20

// readItemWatches is an item's watches, running ones first, then newest.
func readItemWatches(ctx context.Context, tx *sql.Tx, taskID string) ([]Watch, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+watchColumns+` FROM tracker_watches
		WHERE task_id = ? ORDER BY ended_at IS NOT NULL, created_at DESC LIMIT ?`, taskID, itemWatchLimit)
	if err != nil {
		return nil, fmt.Errorf("worklet: read the watches of %s: %w", taskID, err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]Watch, 0)
	for rows.Next() {
		w, err := scanWatch(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// ActiveWatches is a page of the company's running watches in id order,
// after the id given ("" for the first page): the watch duty's read.
func (r *Reader) ActiveWatches(ctx context.Context, after string, limit int,
	fresh statelog.Freshness) ([]Watch, error) {

	var out []Watch
	err := r.readDomain(ctx, fresh, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT `+watchColumns+` FROM tracker_watches
			WHERE ended_at IS NULL AND id > ? ORDER BY id LIMIT ?`, after, limit)
		if err != nil {
			return fmt.Errorf("worklet: read the running watches: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			w, err := scanWatch(rows.Scan)
			if err != nil {
				return err
			}
			out = append(out, w)
		}
		return rows.Err()
	})
	return out, err
}

// WatchCounts are the running watches a cap is judged by: the seat's, and
// the company's.
func (r *Reader) WatchCounts(ctx context.Context, seat string, fresh statelog.Freshness) (bySeat, all int,
	err error) {

	err = r.readDomain(ctx, fresh, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(seat = ?), 0), COUNT(*)
			FROM tracker_watches WHERE ended_at IS NULL`, seat).Scan(&bySeat, &all)
	})
	return bySeat, all, err
}

// WatchByID is one watch, false where none has that id.
func (r *Reader) WatchByID(ctx context.Context, id string, fresh statelog.Freshness) (Watch, bool, error) {
	var w Watch
	found := false
	err := r.readDomain(ctx, fresh, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `SELECT `+watchColumns+` FROM tracker_watches WHERE id = ?`, id)
		got, err := scanWatch(row.Scan)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return nil
		case err != nil:
			return err
		}
		w, found = got, true
		return nil
	})
	return w, found, err
}

// readDomain is one read of the whole domain at fresh.
func (r *Reader) readDomain(ctx context.Context, fresh statelog.Freshness, fn func(*sql.Tx) error) error {
	_, err := r.log.Read(ctx, fresh.Query(statelog.ScopeSet{Paths: []string{pathDomain}}.Normalised(), true), fn)
	return err
}
