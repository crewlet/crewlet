package usage_test

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
)

func TestZZCost(t *testing.T) {
	db := openStore(t)
	seed := func(name string, n int, outcome string, step time.Duration) {
		if err := db.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
			st, err := tx.PrepareContext(t.Context(), `INSERT INTO usage_schedule_runs (day, node, scope_type, scope_id, name, fired_at, target, outcome,
				trace_id, turn_id, version, scheduled_at, fire_label) VALUES (?, 'n1', 'role', ?, ?, ?, 'pm', ?, ?, '', 1, ?, '')`)
			if err != nil {
				return err
			}
			defer st.Close()
			for i := range n {
				at := monday.Add(-time.Duration(i) * step)
				if _, err := st.ExecContext(t.Context(), at.Format("2006-01-02"), "s"+name, name, store.EncodeTime(at), outcome, fmt.Sprint(name, i), store.EncodeTime(at)); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	cost := func(what string) {
		for range 3 {
			s := time.Now()
			rows, more, err := usage.ScheduleHistory(t.Context(), db.Replicated(), usage.ScheduleHistoryQuery{Limit: 50})
			fmt.Println("COST", what, time.Since(s), len(rows), more, err)
		}
	}
	for i := range 40 {
		seed(fmt.Sprintf("g%03d", i), 20, "fired", time.Hour)
	}
	cost("40 schedules that ran")
	for i := range 400 {
		seed(fmt.Sprintf("h%03d", i), 20, "fired", time.Hour)
	}
	cost("400 schedules that ran")
	s := time.Now()
	for i := range 10 {
		seed(fmt.Sprintf("p%d", i), 52128, "skipped_paused", 5*time.Minute)
	}
	fmt.Println("SEED", time.Since(s))
	cost("and 10 paused for 181 days")
	s = time.Now()
	rows, _, err := usage.ScheduleHistory(t.Context(), db.Replicated(), usage.ScheduleHistoryQuery{ScopeType: "role", ScopeID: "sp1", Name: "p1", Limit: 50})
	fmt.Println("COST one paused", time.Since(s), len(rows), rows[0].Count, err)
}
