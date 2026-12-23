package advisordomain

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/words"
)

// ---- what the machines did ---------------------------------------------- //

// MachineWindow is how long a stretch of a machine's history one read answers.
type MachineWindow string

// The windows, a month as long as what a machine did is kept.
const (
	MachineHour  MachineWindow = "hour"
	MachineDay   MachineWindow = "day"
	MachineWeek  MachineWindow = "week"
	MachineMonth MachineWindow = "month"
)

// MachineWindows are the four, the shortest first.
var MachineWindows = []MachineWindow{MachineHour, MachineDay, MachineWeek, MachineMonth}

// Valid reports whether w is a window this build answers.
func (w MachineWindow) Valid() bool { return slices.Contains(MachineWindows, w) }

// Length is how long w is, nothing for one this build does not answer.
func (w MachineWindow) Length() time.Duration {
	switch w {
	case MachineHour:
		return time.Hour
	case MachineDay:
		return 24 * time.Hour
	case MachineWeek:
		return 7 * 24 * time.Hour
	case MachineMonth:
		return MachineRetention
	}
	return 0
}

// machineSteps are the steps a history is answered in, the shortest first: each a whole
// part of a day, so that [MinMachinePoints] of the last are the longest window.
var machineSteps = []time.Duration{
	time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 15 * time.Minute, 30 * time.Minute,
	time.Hour, 2 * time.Hour, 3 * time.Hour, 4 * time.Hour, 6 * time.Hour, 8 * time.Hour, 12 * time.Hour, 24 * time.Hour,
}

// MachineQuery is a stretch of what one node's machine did: the Window that ends at
// Until, or where what is kept of it ends, in Points steps at the most.
type MachineQuery struct {
	Node   string
	Window MachineWindow
	Until  time.Time //fleettime:local it names a stretch of the kept minutes; nothing is judged by it
	Points int       // MinMachinePoints to MaxMachinePoints
}

func (q MachineQuery) validate() error {
	switch err := printable("node", q.Node, MaxWordBytes); {
	case err != nil:
		return err
	case !q.Window.Valid():
		return invalid("window %q is not one of %s", q.Window, words.Or(MachineWindows))
	case q.Points < MinMachinePoints || q.Points > MaxMachinePoints:
		return invalid("a history has %d to %d points, not %d", MinMachinePoints, MaxMachinePoints, q.Points)
	}
	return nil
}

// MachineKept is a node the log keeps what the machine of did, and from when until when.
type MachineKept struct {
	Node  string
	From  time.Time //fleettime:local it names a minute to a reader, as [Machines] does
	Until time.Time //fleettime:local as From
}

// MachineHistory is a stretch of what one machine did: the steps of it that had a
// reading, the oldest first, and what is kept of that machine in all.
type MachineHistory struct {
	Kept  MachineKept
	From  time.Time //fleettime:local the first step's start, had it a reading
	Until time.Time //fleettime:local the last step's end, had it a reading
	Step  time.Duration
	Steps []machine.Step
}

// MachineHistories reads which nodes' machines the log keeps what they did, the last
// heard of first: [MaxMachines] of them, and how many there are.
func (r *Reader) MachineHistories(ctx context.Context, fresh statelog.Freshness) ([]MachineKept, int, error) {
	var out []MachineKept
	_, err := r.log.Read(ctx, fresh.Query(MachinesScope(), true), func(tx *sql.Tx) error {
		out = nil
		for node := ""; ; {
			err := tx.QueryRowContext(ctx, `
				SELECT node FROM advisor_machines WHERE node > ? ORDER BY node LIMIT 1`, node).Scan(&node)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			spans, err := machineSpans(ctx, tx, node)
			if err != nil {
				return err
			}
			out = append(out, keptOf(node, spans))
		}
	})
	if err != nil {
		return nil, 0, fmt.Errorf("advisordomain: read which machines have a history: %w", err)
	}
	slices.SortFunc(out, func(a, b MachineKept) int {
		return cmp.Or(b.Until.Compare(a.Until), cmp.Compare(a.Node, b.Node))
	})
	return out[:min(len(out), MaxMachines)], len(out), nil
}

// MachineHistory reads a stretch of what one node's machine did, false where nothing is
// kept of it: in the shortest step whose rows are all there and that one answer carries
// ([statelog.RowsOf]), so what a stretch long past has lost is its finer steps alone.
func (r *Reader) MachineHistory(ctx context.Context, q MachineQuery,
	fresh statelog.Freshness) (MachineHistory, bool, error) {

	if err := q.validate(); err != nil {
		return MachineHistory{}, false, err
	}
	var (
		out   MachineHistory
		found bool
	)
	_, err := r.log.Read(ctx, fresh.Query(MachinesScope(), true), func(tx *sql.Tx) error {
		out, found = MachineHistory{}, false
		spans, err := machineSpans(ctx, tx, q.Node)
		if err != nil || len(spans) == 0 {
			return err
		}
		found, out.Kept = true, keptOf(q.Node, spans)
		return out.fill(ctx, tx, q, spans)
	})
	if err != nil {
		return MachineHistory{}, false, fmt.Errorf("advisordomain: read what %s's machine did: %w", q.Node, err)
	}
	return out, found, nil
}

// fill reads h's steps out of the rows of spans.
func (h *MachineHistory) fill(ctx context.Context, tx *sql.Tx, q MachineQuery, spans []machineSpan) error {
	end, length := q.Until, q.Window.Length()
	if end.IsZero() {
		end = h.Kept.Until
	}
	for i, step := range machineSteps {
		if length > time.Duration(q.Points)*step {
			continue
		}
		until := end.Add(step - 1).Truncate(step).UTC()
		from := until.Add(-length).Truncate(step)
		// THE WIDEST SPAN THAT MAKES THE STEP, for the fewest rows.
		at := len(spans) - 1
		for at >= 0 && step%spans[at].span != 0 {
			at--
		}
		if at < 0 {
			continue
		}
		lacks, err := spans[at].lacks(ctx, tx, q.Node, spans[len(spans)-1], from)
		if err != nil {
			return err
		}
		if lacks && i < len(machineSteps)-1 {
			continue
		}
		steps, err := stepsOfMachine(ctx, tx, q.Node, spans[at].span, step, from, until)
		if err != nil {
			return err
		}
		held := statelog.RowsOf(ctx)
		if !slices.ContainsFunc(steps, func(s machine.Step) bool { return !held.TakeEncoded(s) }) {
			h.From, h.Until, h.Step, h.Steps = from, until, step, steps
			return nil
		}
	}
	return fmt.Errorf("%s of it in steps of a day is more than one answer carries", q.Window)
}

// machineSpan is a span of time a machine has rows of, and where its first and its last
// row start.
type machineSpan struct {
	span        time.Duration
	first, last time.Time
}

// machineSpans is each span node's machine has rows of, the widest last. OFF THE ROWS,
// never [MachinesKept]: a newer build that writes this log may keep others.
func machineSpans(ctx context.Context, tx *sql.Tx, node string) ([]machineSpan, error) {
	var out []machineSpan
	for seconds := int64(0); ; {
		err := tx.QueryRowContext(ctx, `
			SELECT span FROM advisor_machines WHERE node = ? AND span > ? ORDER BY span LIMIT 1`,
			node, seconds).Scan(&seconds)
		if errors.Is(err, sql.ErrNoRows) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		var first, last int64
		if err := errors.Join(
			tx.QueryRowContext(ctx, `
				SELECT start FROM advisor_machines WHERE node = ? AND span = ? ORDER BY start LIMIT 1`,
				node, seconds).Scan(&first),
			tx.QueryRowContext(ctx, `
				SELECT start FROM advisor_machines WHERE node = ? AND span = ? ORDER BY start DESC LIMIT 1`,
				node, seconds).Scan(&last)); err != nil {
			return nil, err
		}
		out = append(out, machineSpan{span: time.Duration(seconds) * time.Second,
			first: store.DecodeTime(first), last: store.DecodeTime(last)})
	}
}

// ended reports whether s has no row as late as the widest's last: a newer build keeps
// other spans in its place.
func (s machineSpan) ended(widest machineSpan) bool {
	return s.last.Truncate(widest.span).Before(widest.last)
}

// lacks reports whether s has not every reading since from that is kept: its rows of
// then were dropped, all those of a row of the widest at a time ([applyMachine]).
func (s machineSpan) lacks(ctx context.Context, tx *sql.Tx, node string, widest machineSpan, from time.Time) (bool, error) {
	if s.ended(widest) {
		return true, nil
	}
	var start int64
	err := tx.QueryRowContext(ctx, `
		SELECT start FROM advisor_machines WHERE node = ? AND span = ? AND start >= ? AND start < ? ORDER BY start LIMIT 1`,
		node, spanSeconds(widest.span), store.EncodeTime(from.Truncate(widest.span)),
		store.EncodeTime(s.first.Truncate(widest.span))).Scan(&start)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return true, err
}

// keptOf is from when until when the rows of spans tell what node's machine did, each as
// closely as the narrowest of them that still has its first, or its last, says it.
func keptOf(node string, spans []machineSpan) MachineKept {
	widest, out := spans[len(spans)-1], MachineKept{Node: node}
	for _, s := range slices.Backward(spans) {
		if s.first.Before(widest.first.Add(widest.span)) {
			out.From = s.first
		}
		if !s.ended(widest) {
			out.Until = s.last.Add(s.span)
		}
	}
	return out
}

// stepsOfMachine adds up what node's rows of span from from until until say into steps.
func stepsOfMachine(ctx context.Context, tx *sql.Tx, node string, span, step time.Duration, from, until time.Time) (
	[]machine.Step, error) {

	rows, err := tx.QueryContext(ctx, `
		SELECT start, figures FROM advisor_machines WHERE node = ? AND span = ? AND start >= ? AND start < ? ORDER BY start`,
		node, spanSeconds(span), store.EncodeTime(from), store.EncodeTime(until))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []machine.Step
	for rows.Next() {
		var (
			start   int64
			figures string
			did     machine.Summary
		)
		if err := rows.Scan(&start, &figures); err != nil {
			return nil, err
		}
		at := store.DecodeTime(start)
		if err := json.Unmarshal([]byte(figures), &did); err != nil {
			return nil, fmt.Errorf("the %s from %s: %w", span, at, err)
		}
		if at = at.Truncate(step); len(out) == 0 || !out[len(out)-1].At.Equal(at) {
			out = append(out, machine.Step{At: at})
		}
		last := &out[len(out)-1]
		last.Did = last.Did.Add(did)
	}
	return out, rows.Err()
}
