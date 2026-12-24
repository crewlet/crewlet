package usage

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// EVERY STATEMENT THAT READS OR CLEARS ONE OBJECT SEEKS THAT OBJECT'S KEY.
//
// The publisher ([Applied]) and the applier's guard run once per changed
// object per tick on every data node. With no statistics the planner prefers
// the one-column day index over a primary key that does not cover the read,
// walking every day to read one object. Each statement is planned through
// storetest, which asks if the planner unnested a correlated aggregate
// ([storetest.Decorrelated]). Mutation: drop an `INDEXED BY` from the
// spend reads or the person guard and the plan names `_day_idx (day=?)`; from a
// repository's readers and it seeks by the repository alone; from a schedule's
// fires or guard and it names `usage_schedule_runs_schedule_due_idx`; write the
// schedule guard as an unfiltered correlated MAX and the refusal names it.
func TestEveryObjectStatementSeeksItsKey(t *testing.T) {
	t.Parallel()
	db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close the store: %v", err)
		}
	})
	const (
		seat     = "(day=? AND node=? AND agent_id=?)"
		person   = "(day=? AND node=? AND person=?)"
		schedule = "(day=? AND node=? AND scope_type=? AND scope_id=? AND name=?)"
		repo     = "(day=? AND node=? AND repo_id=?)"
	)
	for _, c := range []struct {
		name, query string
		// seeks is every key prefix a plan step may name: the object's
		// whole key, or — for a seat's head row alone — the seat's own
		// index, which holds one row per node for that seat-day.
		seeks []string
	}{
		{"what the fleet holds: a seat's head", appliedSeatHeadSQL,
			[]string{seat, "usage_turns_agent_idx (agent_id=? AND day=?)"}},
		{"what the fleet holds: a seat's spend", appliedSeatTokensSQL, []string{seat}},
		{"what the fleet holds: a seat's reads", appliedSeatReadsSQL, []string{seat}},
		{"what the fleet holds: a seat's tool calls", appliedSeatToolsSQL, []string{seat}},
		{"what the fleet holds: a seat's turn ledger", appliedSeatLedgerSQL, []string{seat}},
		{"what the fleet holds: a seat's refused calls", appliedSeatRefusalsSQL, []string{seat}},
		{"what the fleet holds: a person's spend", appliedPersonSQL, []string{person}},
		{"what the fleet holds: a schedule's fires", appliedScheduleSQL, []string{schedule}},
		{"what the fleet holds: a schedule's superseded fires", appliedSupersededSQL,
			[]string{schedule}},
		{"the apply's guard: a seat's head", applySeatHeadSQL,
			[]string{seat, "usage_turns_agent_idx (agent_id=? AND day=?)"}},
		{"the apply's guard: a schedule's newest", applyScheduleNewestSQL, []string{schedule}},
		{"the apply's guard: a schedule's newest superseded", applySupersededNewestSQL,
			[]string{schedule}},
		{"the apply's guard: a person's newest", applyPersonNewestSQL, []string{person}},
		{"the apply's clear: a seat's spend", applyClearSeatTokensSQL, []string{seat}},
		{"the apply's clear: a seat's reads", applyClearSeatReadsSQL, []string{seat}},
		{"the apply's clear: a seat's tool calls", applyClearSeatToolsSQL, []string{seat}},
		{"the apply's clear: a seat's turn ledger", applyClearSeatLedgerSQL, []string{seat}},
		{"the apply's clear: a seat's refused calls", applyClearSeatRefusalsSQL, []string{seat}},
		{"the apply's clear: a schedule's fires", applyClearScheduleSQL, []string{schedule}},
		{"the apply's clear: a schedule's superseded fires", applyClearSupersededSQL,
			[]string{schedule}},
		{"the apply's clear: a person's spend", applyClearPersonSQL, []string{person}},
		{"what the fleet holds: a repository's day", appliedRepoReadHeadSQL, []string{repo}},
		{"what the fleet holds: a repository's readers", appliedRepoReadsSQL, []string{repo}},
		{"the apply's guard: a repository's day", applyRepoReadHeadSQL, []string{repo}},
		{"the apply's clear: a repository's readers", applyClearRepoReadsSQL, []string{repo}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			args := make([]any, strings.Count(c.query, "?"))
			for i := range args {
				args[i] = "x"
			}
			// A WRITE IS PLANNED IN A WRITE TRANSACTION, by Plan itself:
			// the clears are writes and the estate refuses one in a read.
			steps := storetest.Plan(t, db.Replicated(), c.query, args)
			if line, ok := storetest.Decorrelated(steps); ok {
				t.Errorf("the planner unnested a correlated aggregate into a "+
					"read of the whole table: %s", line)
			}
			for _, step := range steps {
				if !strings.HasPrefix(step, "SEARCH ") {
					t.Errorf("a step does not seek: %s", step)
					continue
				}
				if !containsAny(step, c.seeks) || strings.Contains(step, "_day_idx") {
					t.Errorf("the plan seeks %q, want one of %q — it walks the "+
						"whole day of every node", step, c.seeks)
				}
			}
		})
	}
}

func containsAny(s string, subs []string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// THE TURN LEDGER IS READ BY ITS KEY'S LEADING DAY: a day range of every node
// and every seat, never a walk of the whole table.
//
// Mutation: lead the key with anything but the day, and the plan walks the table.
func TestTheTurnLedgerSeeksItsDayIndex(t *testing.T) {
	t.Parallel()
	db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	t.Cleanup(func() { _ = db.Close() })
	for statement, table := range map[string]string{
		turnLedgerSQL: "usage_turn_ledger", toolRefusalsSQL: "usage_tool_refusals"} {
		steps := storetest.Plan(t, db.Replicated(), statement, []any{"2026-09-17", "2026-09-23"})
		sought := false
		for _, step := range steps {
			if strings.Contains(step, "sqlite_autoindex_"+table+"_1 (day>=? AND day<=?)") {
				sought = true
			}
			if strings.HasPrefix(step, "SCAN l") || strings.HasPrefix(step, "SCAN r") ||
				strings.HasPrefix(step, "SCAN "+table) {
				t.Errorf("%s: the plan walks the table: %s", table, step)
			}
		}
		if !sought {
			t.Errorf("%s: the plan %q does not seek it by day", table, steps)
		}
	}
}

// SERVERS' CALLS ARE READ BY THEIR OWN INDEX: the read is a range of days of
// the servers named, every node and every seat, a seek of
// `usage_tool_calls_server_idx` per server, never a walk of every server's
// range to find them, which the index exists to stop. Several servers make
// the read no wider than one each would.
//
// Mutation: drop the index from the migration, or join the servers' array
// after the table, and the plan names the primary key's day range instead.
func TestServersToolCallsSeekTheirIndex(t *testing.T) {
	t.Parallel()
	db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	t.Cleanup(func() { _ = db.Close() })
	for _, servers := range []string{`["github"]`, `["github","linear","notion"]`} {
		steps := storetest.Plan(t, db.Replicated(), serverToolCallsSQL,
			[]any{servers, "2026-09-17", "2026-09-23"})
		if line, ok := storetest.Decorrelated(steps); ok {
			t.Errorf("%s: the planner unnested a correlated aggregate: %s", servers, line)
		}
		sought := false
		for _, step := range steps {
			if strings.Contains(step, "usage_tool_calls_server_idx (server=?") {
				sought = true
			}
			if strings.HasPrefix(step, "SCAN t") || strings.HasPrefix(step, "SCAN usage_tool_calls") {
				t.Errorf("%s: the plan walks the table: %s", servers, step)
			}
		}
		if !sought {
			t.Errorf("%s: the plan %q does not seek the servers' index", servers, steps)
		}
	}
}

// A PAGE OF FIRES IS READ IN ITS OWN ORDER, and so is what became of each fire:
// the company's newest walk `usage_schedule_runs_newest_idx` from its newest
// end, the schedules' history `usage_schedule_runs_due_idx`, and one schedule's
// seeks `usage_schedule_runs_schedule_due_idx`, each stopped at the page with
// nothing sorted, and every fire's outcome probes `usage_schedule_superseded` by
// its trace. Sorted instead, a page read every fire of the 181-day horizon on
// every poll of the Schedules page; and without the trace index every fire on a
// page walks every superseded fire the fleet holds.
//
// Mutation: drop or narrow an index of replicated 0076 or 0257, or order one
// schedule's history by the columns it fixes, and the plan sorts or walks.
func TestAPageOfFiresIsReadInItsOwnOrder(t *testing.T) {
	t.Parallel()
	db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	t.Cleanup(func() { _ = db.Close() })
	at := time.Date(2031, 4, 16, 9, 0, 0, 0, time.UTC)
	runs := func(q ScheduleRunsQuery) func() (string, []any, error) {
		return func() (string, []any, error) { return scheduleRunsSQL(q) }
	}
	history := func(q ScheduleHistoryQuery) func() (string, []any, error) {
		return func() (string, []any, error) { return scheduleHistorySQL(q) }
	}
	one := ScheduleHistoryQuery{ScopeType: "role", ScopeID: "pm", Name: "standup", Limit: 50}
	for _, c := range []struct {
		name  string
		sql   func() (string, []any, error)
		index string
	}{
		{"the company's runs, scrolled", runs(ScheduleRunsQuery{Outcome: scheduleOutcomeFired,
			BeforeAt: at, BeforeKey: "n1", Limit: 50}), "usage_schedule_runs_newest_idx"},
		{"one seat's runs", runs(ScheduleRunsQuery{Target: "pm", Outcome: scheduleOutcomeFired,
			Limit: 50}), "usage_schedule_runs_newest_idx"},
		{"the company's history", history(ScheduleHistoryQuery{Limit: 50}),
			"usage_schedule_runs_due_idx"},
		{"one schedule's history", history(one),
			"SEARCH r USING INDEX usage_schedule_runs_schedule_due_idx (scope_type=? AND scope_id=? AND name=?"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			query, args, err := c.sql()
			if err != nil {
				t.Fatal(err)
			}
			steps := storetest.Plan(t, db.Replicated(), query, args)
			if line, ok := storetest.Decorrelated(steps); ok {
				t.Errorf("the planner unnested the outcome's probe: %s", line)
			}
			var paged, probed bool
			for _, step := range steps {
				switch {
				case strings.Contains(step, "SORTER"), strings.Contains(step, "TEMP B-TREE"):
					t.Errorf("the plan %q sorts the fires rather than reading them in order", steps)
				case strings.Contains(step, c.index):
					paged = true
				case strings.Contains(step, "usage_schedule_superseded_trace_idx (trace_id=?)"):
					probed = true
				case strings.HasPrefix(step, "SCAN "):
					t.Errorf("the plan %q walks a table: %s", steps, step)
				}
			}
			if !paged {
				t.Errorf("the plan %q does not read %s", steps, c.index)
			}
			if !probed {
				t.Errorf("the plan %q does not probe a fire's trace", steps)
			}
		})
	}
}

// A FOLD IS FOUND AND COUNTED BY SEEKING ITS OWN SCHEDULE'S FIRES: whether a row
// is the first of one is asked of every row a page passes, and a fold's end and
// its count of each fold on it. Mutation: drop an equality from any of the three,
// or replicated 0257's index of one schedule, and a step walks every schedule's.
func TestAFoldSeeksItsOwnSchedule(t *testing.T) {
	t.Parallel()
	db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	t.Cleanup(func() { _ = db.Close() })
	page, pageArgs, err := scheduleHistorySQL(ScheduleHistoryQuery{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	const own = "usage_schedule_runs_schedule_due_idx (scope_type=? AND scope_id=? AND name=? AND scheduled_at"
	key := dueKeyOf(ScheduleRun{})
	end := append(append(key.schedule(), "skipped_paused"), key.bound()...)
	count := append(append(append(key.schedule(), "pm", "skipped_paused"), key.due), key.bound()...)
	for _, c := range []struct {
		name, query string
		args        []any
		step        string
	}{
		{"whether a row is the first", page, pageArgs, "SEARCH n USING INDEX " + own + ">=?"},
		{"its end", foldEndSQL, end, own + "<=?"},
		{"its count", foldSQL + ` AND ` + newerSQL, count, own},
	} {
		steps := storetest.Plan(t, db.Replicated(), c.query, c.args)
		if !slices.ContainsFunc(steps, func(step string) bool { return strings.Contains(step, c.step) }) {
			t.Errorf("%s: the plan %q does not seek %s", c.name, steps, c.step)
		}
		if slices.ContainsFunc(steps, func(step string) bool { return strings.Contains(step, "SORTER") }) {
			t.Errorf("%s: the plan %q sorts", c.name, steps)
		}
	}
}
