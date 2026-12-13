package store

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// EVERY USAGE COUNT SEEKS ITS WINDOW, AND SEEKS THE IN-FLIGHT KEY FROM EACH ROW
// IT COUNTS.
//
// Each statement leaves out a custody batch in flight ([keptRowSQL]) on two
// non-default plans: THE LOG IS SOUGHT BY TYPE AND TIME, a day's spend by its
// label (`event_type IN (…)` walks thirty days of a type for one day's), and THE
// IN-FLIGHT IDENTITIES ARE SOUGHT, ONE PROBE PER ROW by `(event_time,
// event_id)` (`NOT IN` is checked whole per row: 2.4 s at five thousand rows).
// It must still READ the custody key once per log step, UNION branches too.
// Mutation: drop [keptRowSQL] from a statement or branch, write it `NOT IN`,
// use `event_type IN (…)`, compare a turn id to the bare JSON value in
// [usageLegacyTurnsSQL], or join the log first in [markUsageRederiveSQL].
func TestEveryUsageCountSeeksItsWindow(t *testing.T) {
	t.Parallel()
	db, err := OpenNode(t.Context(), filepath.Join(t.TempDir(), "node.db"), Options{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	at := now()
	w := UsageWindow{Start: at.Add(-24 * time.Hour), End: at}

	for _, s := range []struct {
		name string
		sql  func(UsageWindow) (string, []any)
	}{
		{"the fingerprint", usageMarkSQL},
		{"the spend", usageTokensSQL},
		{"a person's spend", usagePeopleSQL},
		{"the ended turns", usageEndedTurnsSQL},
		{"the turn segments", usageSegmentsSQL},
		{"the working stretches", usageWorkSQL},
		{"the reads", usageReadsSQL},
		{"the repository reads", usageRepoReadsSQL},
		{"the changes and reviews", usageCodeSQL},
		{"the tool calls", usageToolsSQL},
		{"the superseded fires", usageSupersededSQL},
	} {
		query, args := s.sql(w)
		seeksWindowProbingEachRow(t, s.name, planOf(t, db, query, args))
	}

	// THE RECORDS OF A TURN WHOSE END STATES NO TALLY are found by the turn
	// rather than by the day — they can fall on the day before — so that
	// read seeks the turn index once per turn named, and still probes the
	// in-flight key from each row it folds.
	legacy, legacyArgs, err := usageLegacyTurnsSQL(UsageWindow{Start: w.Start, End: w.End,
		Accepted: "done", SentBack: "self_iterate"}, []string{"t-1", "t-2"})
	if err != nil {
		t.Fatal(err)
	}
	plan := planOf(t, db, legacy, legacyArgs)
	turnSeeks, turnProbes := 0, 0
	for _, step := range strings.Split(plan, "\n") {
		switch {
		case scansLog(step), strings.HasPrefix(step, "SCAN u"),
			strings.Contains(step, "LIST SUBQUERY"):
			t.Errorf("an untallied turn's records: the plan is %q — step %q walks what it "+
				"should seek", plan, step)
		case strings.HasPrefix(step, "SEARCH e "):
			turnSeeks++
			if !strings.Contains(step, "crewlet_events_turn_idx (turn_id=?)") {
				t.Errorf("an untallied turn's records: the plan is %q — step %q does not "+
					"seek the turn index", plan, step)
			}
		case strings.HasPrefix(step, "SEARCH u "):
			turnProbes++
		}
	}
	if turnSeeks != 1 || turnProbes != 1 {
		t.Errorf("an untallied turn's records: the plan is %q — want one seek of the turn "+
			"index and one probe of the batches in flight", plan)
	}

	// A REPOSITORY'S NAME is a label read once per repository, off the row of
	// its newest read — found by that read's INSTANT, a seek of the log's key
	// rather than of the window — and the row it reads is one this node keeps.
	name, nameArgs := usageRepoNameSQL("repo-1", EncodeTime(at))
	plan = planOf(t, db, name, nameArgs)
	nameSeeks, nameProbes := 0, 0
	for _, step := range strings.Split(plan, "\n") {
		switch {
		case scansLog(step), strings.HasPrefix(step, "SCAN u"), strings.Contains(step, "LIST SUBQUERY"):
			t.Errorf("a repository's name: the plan is %q — step %q walks what it should seek", plan, step)
		case strings.HasPrefix(step, "SEARCH e "):
			nameSeeks++
			if !strings.Contains(step, "event_time=?") {
				t.Errorf("a repository's name: the plan is %q — step %q does not seek the read's "+
					"instant", plan, step)
			}
		case strings.HasPrefix(step, "SEARCH u "):
			nameProbes++
		}
	}
	if nameSeeks != 1 || nameProbes != 1 {
		t.Errorf("a repository's name: the plan is %q — want one seek of the log by the read's "+
			"instant and one probe of the batches in flight", plan)
	}

	query, args := markUsageRederiveSQL("batch-1")
	if plan := planOf(t, db, query, args); !strings.HasPrefix(plan,
		"SEARCH u USING INDEX custody_unsettled_rows_batch_idx") ||
		!strings.Contains(plan, "SEARCH e ") || scansAnyLog(plan) || strings.Contains(plan, "SCAN d") {
		t.Errorf("a kept settle's mark: the plan is %q — it must start from the batch's "+
			"identities and seek the log, and each row's days, for each", plan)
	}
}

// AN IN-FLIGHT BATCH COSTS A COUNT A PROBE PER ROW, HOWEVER LARGE IT IS.
//
// Beside the backlog a coordination outage leaves (fifty thousand identities),
// the fingerprint of a busy day counts the day's rows, and its plan on that
// database still seeks the window and probes the in-flight key per row
// ([TestEveryUsageCountSeeksItsWindow]), where a `NOT IN` list over the batches'
// JSON took seconds. The plan decides it: one call timed on a loaded runner
// measured the runner. Mutation: those of the case above, each red here.
func TestAnInFlightBacklogDoesNotSlowAUsageCount(t *testing.T) {
	t.Parallel()
	db, err := OpenNode(t.Context(), filepath.Join(t.TempDir(), "node.db"), Options{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	day := now().Add(-24 * time.Hour)
	bulk := func(n int, insert string, row func(i int) []any) {
		t.Helper()
		tx, err := db.sql.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		for i := range n {
			if _, err := tx.ExecContext(t.Context(), insert, row(i)...); err != nil {
				_ = tx.Rollback()
				t.Fatal(err)
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	bulk(5000, `INSERT INTO crewlet_events (event_time, event_id, event_type, source,
		category, actor, payload, tags) VALUES (?, ?, 'agent_phase_completed', 's', 'agent',
		'a', '{}', '{}')`, func(i int) []any {
		return []any{EncodeTime(day.Add(time.Duration(i) * time.Second)), fmt.Sprintf("ev-%d", i)}
	})
	bulk(50_000, `INSERT INTO custody_unsettled_rows (row_time, row_id, batch_id)
		VALUES (?, ?, 'backlog')`, func(i int) []any {
		return []any{EncodeTime(day.Add(-48*time.Hour + time.Duration(i)*time.Millisecond)),
			fmt.Sprintf("x-%d", i)}
	})
	query, args := usageMarkSQL(UsageWindow{Start: day.Add(-time.Hour), End: now()})
	var count, newest int64
	if err := db.sql.QueryRowContext(t.Context(), query, args...).Scan(&count, &newest); err != nil {
		t.Fatal(err)
	}
	if count != 5000 {
		t.Fatalf("the fingerprint beside fifty thousand identities in flight counted %d rows, "+
			"want the day's 5000", count)
	}
	seeksWindowProbingEachRow(t, "the fingerprint beside fifty thousand identities in flight",
		planOf(t, db, query, args))
}

// AND A FLEET READ'S KEPT ROWS COST THE ROWS NAMED, NOT THE BACKLOG.
//
// Every fleet read that names unsettled rows asks every node which of them it
// keeps ([EventLog.KeptRows]). Read whole into a set beside the rows named, the
// in-flight table cost each such read about 170 ms beside the fifty thousand
// identities a coordination outage leaves; probed from each row named, the
// answer is the same for a millisecond. So beside that backlog the read answers
// both rows named with ONE statement on the in-flight table, [keptSQL]'s, whose
// plan there probes it per row: what it runs decides, not a clock.
//
// Mutation: read the in-flight table whole again, and this goes red.
func TestAnInFlightBacklogDoesNotSlowTheKeptRows(t *testing.T) {
	t.Parallel()
	var (
		mu  sync.Mutex
		ran []string
	)
	hooks := &driverHooks{query: func(q string) error {
		if strings.Contains(q, "custody_unsettled_rows") {
			mu.Lock()
			ran = append(ran, q)
			mu.Unlock()
		}
		return nil
	}}
	db, err := OpenNode(t.Context(), filepath.Join(t.TempDir(), "node.db"), Options{WrapDriver: hooks.wrap})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	day := now().Add(-24 * time.Hour)
	tx, err := db.sql.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 50_000 {
		if _, err := tx.ExecContext(t.Context(), `INSERT INTO custody_unsettled_rows
			(row_time, row_id, batch_id) VALUES (?, ?, 'backlog')`,
			EncodeTime(day.Add(time.Duration(i)*time.Millisecond)), fmt.Sprintf("x-%d", i)); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	named := []UnsettledRow{{Time: day, ID: "kept-1"}, {Time: day.Add(time.Minute), ID: "kept-2"}}
	for _, r := range named {
		if err := db.Events().Append(t.Context(), EventRecord{ID: r.ID, Type: "x", Time: r.Time,
			Category: "agent", Payload: []byte(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	ran = nil
	mu.Unlock()
	kept, err := db.Events().KeptRows(t.Context(), named)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	statements := slices.Clone(ran)
	mu.Unlock()
	if len(kept) != 2 {
		t.Fatalf("the kept rows of two named beside fifty thousand identities in flight "+
			"answered %d, want both", len(kept))
	}
	query, args, err := keptSQL(named)
	if err != nil {
		t.Fatal(err)
	}
	if len(statements) != 1 || statements[0] != query {
		t.Fatalf("the kept rows ran %d statement(s) on the in-flight table, want keptSQL's "+
			"one: %q", len(statements), statements)
	}
	probesInFlightPerRow(t, "the kept rows beside fifty thousand identities in flight",
		planOf(t, db, query, args))
}

// scansLog reports a plan step that walks the event log rather than seeking it.
func scansLog(step string) bool {
	return step == "SCAN e" || strings.HasPrefix(step, "SCAN e ") ||
		strings.HasPrefix(step, "SCAN crewlet_events") || strings.HasPrefix(step, "SCAN scheduled_runs")
}

// scansAnyLog is [scansLog] over every step of a plan.
func scansAnyLog(plan string) bool {
	for _, step := range strings.Split(plan, "\n") {
		if scansLog(step) {
			return true
		}
	}
	return false
}

// seeksWindowProbingEachRow holds a usage count's plan to seeking its window
// and probing the in-flight key once per log step, walking neither.
func seeksWindowProbingEachRow(t *testing.T, name, plan string) {
	t.Helper()
	logSteps, probes := 0, 0
	for _, step := range strings.Split(plan, "\n") {
		switch {
		case scansLog(step), strings.HasPrefix(step, "SCAN custody_"),
			strings.HasPrefix(step, "SCAN u"), strings.Contains(step, "LIST SUBQUERY"),
			strings.Contains(step, "custody_unsettled_rows") && !strings.HasPrefix(step, "SEARCH u "):
			t.Errorf("%s: the plan is %q: step %q walks what it should seek", name, plan, step)
		case strings.HasPrefix(step, "SEARCH e ") && (strings.Contains(step, "crewlet_events_segment_start_idx") ||
			strings.Contains(step, "crewlet_events_work_start_idx")):
			logSteps++
			col := spanColumn(step)
			if !strings.Contains(step, col+"_start>") || !strings.Contains(step, col+"_start<") {
				t.Errorf("%s: the plan is %q: step %q does not seek the spans' starts within "+
					"both bounds, so it walks every span that began before the day", name, plan, step)
			}
		case strings.HasPrefix(step, "SEARCH e ") && (strings.Contains(step, "crewlet_events_segment_ms_idx") ||
			strings.Contains(step, "crewlet_events_work_ms_idx")):
			// THE SPANS LONGER THAN A DAY, the one seek bounded below alone.
			logSteps++
			if !strings.Contains(step, spanColumn(step)+"_ms>") {
				t.Errorf("%s: the plan is %q: step %q does not seek the spans by their length",
					name, plan, step)
			}
		case strings.HasPrefix(step, "SEARCH d "):
			// A DAY'S SHARES OF SPEND, sought by its label (node/0079).
			logSteps++
			if !strings.Contains(step, "crewlet_spend_days_day_idx (charge_day=?") {
				t.Errorf("%s: the plan is %q: step %q does not seek the day's label, so it "+
					"walks every day's shares of spend", name, plan, step)
			}
		case strings.HasPrefix(step, "SEARCH e ") && strings.Contains(step, "event_time=? AND event_id=?"):
			// A SHARE'S RECORD, by its key: one row a share, read with it.
		case strings.HasPrefix(step, "SEARCH e ") || strings.HasPrefix(step, "SEARCH crewlet_events"):
			logSteps++
			if !strings.Contains(step, "event_time>") || !strings.Contains(step, "event_time<") {
				t.Errorf("%s: the plan is %q: step %q does not seek the window, so it "+
					"walks every row of its kind the log holds", name, plan, step)
			}
		case strings.HasPrefix(step, "SEARCH u "):
			probes++
			if !strings.Contains(step, "(row_time=? AND row_id=?)") {
				t.Errorf("%s: the plan is %q: step %q does not probe the in-flight "+
					"key by the row's identity", name, plan, step)
			}
		}
	}
	if logSteps == 0 {
		t.Errorf("%s: the plan is %q: it never seeks the log", name, plan)
	}
	if probes != logSteps {
		t.Errorf("%s: the plan is %q: %d step(s) read the log and %d probe the "+
			"batches in flight, so a batch two nodes hold is in both their days",
			name, plan, logSteps, probes)
	}
}

// probesInFlightPerRow holds the kept rows' plan to probing the in-flight key
// from each row named, never reading the in-flight table whole.
func probesInFlightPerRow(t *testing.T, name, plan string) {
	t.Helper()
	if !strings.Contains(plan, "SEARCH u USING COVERING INDEX") {
		t.Errorf("%s: the plan is %q: it does not probe the in-flight key from the rows named",
			name, plan)
	}
	for _, step := range strings.Split(plan, "\n") {
		if strings.HasPrefix(step, "SCAN u") || strings.HasPrefix(step, "SCAN custody_unsettled_rows") {
			t.Errorf("%s: the plan is %q: step %q reads the in-flight table whole", name, plan, step)
		}
	}
}

// spanColumn is the span a plan step seeks: a segment's (node/0076) or a
// working stretch's (node/0077).
func spanColumn(step string) string {
	if strings.Contains(step, "crewlet_events_work_") {
		return "work"
	}
	return "segment"
}
