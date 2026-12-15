package worklet_test

import (
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

func totalOf(t *testing.T, answer worklet.Answer, key string) worklet.Total {
	t.Helper()
	for _, total := range answer.Totals {
		if total.Key == key {
			return total
		}
	}
	t.Fatalf("the answer carries no total %q, only %v", key, answer.Totals)
	return worklet.Total{}
}

// A TOTAL IS OVER THE WHOLE SET, never over the page: one over the page changes
// as somebody scrolls, which a header's number must not.
func TestATotalCountsTheWholeSetRatherThanThePage(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)

	for i, points := range []float64{1, 2, 3, 5, 8} {
		task := newTask("t-" + itoa(i))
		task.Points = points
		task.EstimateMinutes = (i + 1) * 30
		if _, err := r.writer.CreateTask(t.Context(), "op-"+itoa(i), task, nil); err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		r.drain()
	}

	// A PAGE OF TWO over a set of five: the totals must describe five.
	answer := r.ask(map[string]any{
		"container": "project:ENG", "limit": 2,
		"totals": "points:sum,estimate_min:sum,points:max,points:avg,tasks:count",
	})
	if len(answer.Rows) != 2 {
		t.Fatalf("the page is %d rows, want the 2 that were asked for",
			len(answer.Rows))
	}
	for key, want := range map[string]float64{
		"points:sum":       19,
		"estimate_min:sum": 450,
		"points:max":       8,
		"points:avg":       3.8,
		"tasks:count":      5,
	} {
		got := totalOf(t, answer, key)
		if got.Value == nil {
			t.Fatalf("%s came back absent, want %v", key, want)
		}
		if *got.Value != want {
			t.Fatalf("%s is %v over a 2-row page, want %v over the whole set "+
				"of 5", key, *got.Value, want)
		}
	}
}

// A TOTAL SHARES THE ANSWER'S OWN PREDICATE: a header adding up more than the
// board shows cannot be reconciled with it.
func TestATotalAddsUpOnlyWhatTheFilterMatched(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)

	for i, spec := range []struct {
		points float64
		status worklet.Status
	}{{1, worklet.StatusTodo}, {2, worklet.StatusTodo}, {100, worklet.StatusDone}} {
		task := newTask("t-" + itoa(i))
		task.Points = spec.points
		task.Status, task.StatusGroup = spec.status, spec.status.Group()
		if _, err := r.writer.CreateTask(t.Context(), "op-"+itoa(i), task, nil); err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		r.drain()
	}

	open := totalOf(t, r.ask(map[string]any{
		"container": "project:ENG", "status": "todo", "totals": "points:sum",
	}), "points:sum")
	if open.Value == nil || *open.Value != 3 {
		t.Fatalf("the filtered total is %v, want 3 — the done task's 100 must "+
			"not be in a sum the board does not show", open.Value)
	}
}

// NO ROW CONTRIBUTING IS ABSENT, NOT ZERO, which would make an empty board
// read as free (see [worklet.Total]'s Value).
func TestATotalOverNothingIsAbsentRatherThanZero(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)

	// A task with no due date, the NULLABLE case: `estimate_min` is NOT NULL
	// DEFAULT 0 in the store, so it cannot tell "no estimate" from zero.
	if _, err := r.writer.CreateTask(t.Context(), "op-1", newTask("t-1"), nil); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	r.drain()

	got := totalOf(t, r.ask(map[string]any{
		"container": "project:ENG", "totals": "due_at:max",
	}), "due_at:max")
	if got.At != nil || got.Value != nil {
		t.Fatalf("a max over a column no row set answered %v/%v, want no "+
			"answer at all", got.At, got.Value)
	}

	// AND OVER AN EMPTY SET, which is the other way a total has nothing
	// to say: a filter that matched no row at all.
	empty := totalOf(t, r.ask(map[string]any{
		"container": "project:ENG", "status": "done", "totals": "points:sum",
	}), "points:sum")
	if empty.Value != nil {
		t.Fatalf("a sum over no rows answered %v, want no answer — zero would "+
			"read as work that adds up to nothing", *empty.Value)
	}

	// AND A COUNT IS STILL A NUMBER, because "none" is a count somebody
	// asked for rather than a value nothing produced.
	count := totalOf(t, r.ask(map[string]any{
		"container": "project:ENG", "status": "done", "totals": "tasks:count",
	}), "tasks:count")
	if count.Value == nil || *count.Value != 0 {
		t.Fatalf("a count over an empty set is %v, want 0", count.Value)
	}
}

// A DATE TOTAL ANSWERS AN INSTANT, and never a number beside it.
func TestADateTotalAnswersAnInstant(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)

	early := wednesday.Add(-48 * time.Hour)
	late := wednesday.Add(72 * time.Hour)
	for i, due := range []time.Time{early, late} {
		task := newTask("t-" + itoa(i))
		task.DueAt = &[]time.Time{due}[0]
		if _, err := r.writer.CreateTask(t.Context(), "op-"+itoa(i), task, nil); err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		r.drain()
	}

	answer := r.ask(map[string]any{
		"container": "project:ENG", "totals": "due_at:min,due_at:max",
	})
	first := totalOf(t, answer, "due_at:min")
	if first.At == nil || !first.At.Equal(early) {
		t.Fatalf("the earliest due is %v, want %v", first.At, early)
	}
	if first.Value != nil {
		t.Fatalf("a date total also answered a number %v, so a renderer has "+
			"two values for one fact", *first.Value)
	}
	last := totalOf(t, answer, "due_at:max")
	if last.At == nil || !last.At.Equal(late) {
		t.Fatalf("the latest due is %v, want %v", last.At, late)
	}
}

// A TOTAL NOTHING COULD MEAN IS REFUSED, naming what is wrong.
func TestATotalThatMeansNothingIsRefused(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	seedFields(t, r)

	for name, tc := range map[string]struct{ totals, want string }{
		"an op that is not one": {"points:mode", "not an aggregate"},
		"a column with no meaning summed": {"status:sum",
			"not a column a total may be taken over"},
		"a sum of dates":           {"due_at:sum", "number of microseconds"},
		"a field nothing resolves": {"f.nonesuch:sum", "names no field"},
		"an aggregate over prose":  {"f.owner:sum", "number with no meaning"},
	} {
		t.Run(name, func(t *testing.T) {
			q, err := worklet.ParseQuery(worklet.MapParams(map[string]any{
				"container": "project:ENG", "totals": tc.totals,
			}), wednesday, berlin)
			if err != nil {
				// SOME ARE REFUSED AT THE PARSE and some at the
				// compile — what matters is that none is answered.
				if !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("the refusal %q does not say %q", err, tc.want)
				}
				return
			}
			q.Level = statelog.ReadStale
			_, err = r.reader.Tasks(t.Context(), q, wednesday)
			if err == nil {
				t.Fatal("a total that means nothing was answered")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("the refusal %q does not say %q", err, tc.want)
			}
		})
	}
}

// A CUSTOM FIELD'S TOTAL READS ITS OWN TABLE: a declared field's values are
// rows keyed by field id, typed per column, not columns of the task.
func TestACustomFieldsTotalAddsUpItsValues(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	seedFields(t, r)

	seedWithFields(t, r, "t-1", map[string]any{"f-effort": 8})
	seedWithFields(t, r, "t-2", map[string]any{"f-effort": 2})
	seedWithFields(t, r, "t-3", nil)

	answer := r.ask(map[string]any{
		"container": "project:ENG",
		"totals":    "f.effort:sum,f.effort:max,f.effort:count,f.effort:median,f.effort:p90",
	})
	for key, want := range map[string]float64{
		"f.effort:sum": 10, "f.effort:max": 8,
		// THREE TASKS AND TWO SET IT: a count over a field is how many
		// tasks have one, never how many value rows it produced.
		"f.effort:count": 2,
		// AND AN ORDER STATISTIC IS OVER THE VALUES SET, never a zero
		// for the task that set none: 2 and 8, the lower middle is 2.
		"f.effort:median": 2, "f.effort:p90": 8,
	} {
		got := totalOf(t, answer, key)
		if got.Value == nil || *got.Value != want {
			t.Fatalf("%s is %v, want %v", key, got.Value, want)
		}
	}
}

// A TOTAL DOES NOT MOVE AS SOMEBODY PAGES: the cursor says where the PAGE
// starts, so it stays out of the predicate the totals and the hint share, or
// page two's header sums page two onwards.
func TestATotalDoesNotMoveAsSomebodyPages(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)

	for i, points := range []float64{1, 2, 3, 5, 8} {
		task := newTask("t-" + itoa(i))
		task.Points = points
		if _, err := r.writer.CreateTask(t.Context(), "op-"+itoa(i), task, nil); err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		r.drain()
	}

	first := r.ask(map[string]any{
		"container": "project:ENG", "limit": 2, "totals": "points:sum",
		"subtasks": "separate",
	})
	if first.NextCursor == "" {
		t.Fatal("a 2-row page of 5 minted no cursor")
	}
	second := r.ask(map[string]any{
		"container": "project:ENG", "limit": 2, "totals": "points:sum",
		"cursor": first.NextCursor, "subtasks": "separate",
	})
	for name, answer := range map[string]worklet.Answer{
		"page one": first, "page two": second,
	} {
		got := totalOf(t, answer, "points:sum")
		if got.Value == nil || *got.Value != 19 {
			t.Fatalf("%s's total is %v, want 19 — a total is over the whole "+
				"set, and one that moves as somebody pages is a number nobody "+
				"can act on", name, got.Value)
		}
		if answer.TotalHint != 5 {
			t.Fatalf("%s's hint is %d, want 5", name, answer.TotalHint)
		}
	}
	// AND THE ROWS DID MOVE, or the cursor was ignored rather than kept
	// out of the shared predicate.
	if len(second.Rows) == 0 || second.Rows[0].ID == first.Rows[0].ID {
		t.Fatalf("page two starts at %v, same as page one", second.Rows)
	}
}

// PAGE TWO OF A CUSTOM-FIELD SORT IS REACHABLE: a `sort=f.<slug>` cursor
// compares the sort join's alias, which the hint and the totals do not carry,
// so a cursor in their shared predicate is a hard error on page two.
func TestPageTwoOfACustomFieldSortIsReachable(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	seedFields(t, r)

	for i, effort := range []float64{1, 2, 3, 5} {
		seedWithFields(t, r, "t-"+itoa(i), map[string]any{"f-effort": effort})
	}

	first := r.ask(map[string]any{
		"container": "project:ENG", "sort": "f.effort", "limit": 2,
		"totals": "f.effort:sum", "subtasks": "separate",
	})
	if first.NextCursor == "" {
		t.Fatal("a 2-row page of 4 minted no cursor")
	}
	second := r.ask(map[string]any{
		"container": "project:ENG", "sort": "f.effort", "limit": 2,
		"totals": "f.effort:sum", "cursor": first.NextCursor,
		"subtasks": "separate",
	})
	if len(second.Rows) != 2 {
		t.Fatalf("page two of a field-sorted query has %d rows, want 2",
			len(second.Rows))
	}
	if got := totalOf(t, second, "f.effort:sum"); got.Value == nil || *got.Value != 11 {
		t.Fatalf("page two's field total is %v, want 11", got.Value)
	}
}

// A SPEND TOTAL SAYS HOW MANY OF ITS TURNS WENT UNREAD: a total over a column
// a runner reads carries the set's unread turns, so a sum reads as the lower
// bound it is; one over a count the engine keeps itself carries none.
//
// Mutation: drop the set's count from the read, or put it on spend_turns, and
// this goes red.
func TestASpendTotalSaysHowManyOfItsTurnsWentUnread(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	for i := range 2 {
		if _, err := r.writer.CreateTask(t.Context(), "op-"+itoa(i), newTask("t-"+itoa(i)), nil); err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		r.drain()
		turn := sampleTurn("t-" + itoa(i))
		turn.TurnID, turn.Spend.Gapped = "run-"+itoa(i), i
		if _, err := r.writer.RecordTurn(t.Context(), "turn/run-"+itoa(i)+"/dispatch", turn); err != nil {
			t.Fatalf("RecordTurn: %v", err)
		}
		r.drain()
	}
	answer := r.ask(map[string]any{
		"container": "project:ENG", "totals": "spend_tokens:sum,spend_turns:sum,spend_gapped:sum",
	})
	if got := totalOf(t, answer, "spend_tokens:sum"); got.Value == nil || *got.Value != 2800 || got.Gapped != 1 {
		t.Errorf("the tokens total is %v with %d unread turns, want 2800 with 1", got.Value, got.Gapped)
	}
	if got := totalOf(t, answer, "spend_turns:sum"); got.Gapped != 0 {
		t.Errorf("the turns total carries %d unread turns, a count the engine keeps itself", got.Gapped)
	}
	if got := totalOf(t, answer, "spend_gapped:sum"); got.Value == nil || *got.Value != 1 {
		t.Errorf("spend_gapped sums to %v, want 1", got.Value)
	}
}
