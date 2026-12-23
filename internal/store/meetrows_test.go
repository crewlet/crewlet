package store_test

import (
	"database/sql"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/store"
)

// A MEET'S ROW IS FOUND BY THE MEET AND BY EVERY SEAT IT NAMES, and a listed one
// names its meet, since a log narrowed to one meet keeps a row by it. Only a
// meet's row lends its seats' fields (`sender`, `seat`, `caller`, `to`, `seats`)
// that meaning: on a row of no meet (a fleet move's `to`, a code read's `seat`)
// they name nobody. The meet's id is the row's `meet_id` column, off the tag the
// writer's rule lifts.
//
// Mutation: drop the meet's seats from the parties, and each seat finds only
// the rows its tags name; read them on every row, and ops is a party to the
// row of no meet; write no meet_id column, and the column reads empty; leave
// MeetID off the read row, and the listing names no meet.
func TestAMeetsRowIsFoundByTheMeetAndEverySeatItNames(t *testing.T) {
	t.Parallel()
	db := open(t)
	db.SetEventSeats(func(handle string) (string, bool) {
		if slices.Contains([]string{"lead", "eng", "qa", "ops", "pm"}, handle) {
			return "id-" + handle, true
		}
		return "", false
	})
	log := db.Events()
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	for i, row := range []struct{ id, typ, payload string }{
		{"called", "meet_called", `{"meet_id":"m-1","caller":"pm","seats":["ops"],"turn_id":"t-1"}`},
		{"joined", "meet_joined", `{"meet_id":"m-1","seat":"eng","how":"run","turn_id":"t-2"}`},
		{"said", "meet_message_sent", `{"meet_id":"m-1","seq":2,"sender":"lead","to":["eng","qa"],"content":"[redacted]","turn_id":"t-3"}`},
		{"elsewhere", "llm_fleet_moved", `{"from":"lead","to":"ops","seat":"ops","sender":"ops","seats":["ops"]}`},
	} {
		raw := []byte(row.payload)
		if err := log.Append(t.Context(), store.EventRecord{
			ID: row.id, Type: row.typ, Category: "meet", Time: at.Add(time.Duration(i) * time.Second),
			Tags: store.ExtractTags(raw), Payload: raw,
		}); err != nil {
			t.Fatalf("append %s: %v", row.id, err)
		}
	}

	for seat, want := range map[string][]string{
		"id-pm":   {"called"},
		"id-ops":  {"called"},
		"id-eng":  {"joined", "said"},
		"id-lead": {"said"},
		"id-qa":   {"said"},
	} {
		rows, err := log.List(t.Context(), store.ListQuery{FloorAt: time.Now(), At: time.Now(), RelatedAgent: seat, Limit: 10})
		if err != nil {
			t.Fatalf("list %s: %v", seat, err)
		}
		got := idsOf(rows)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s is a party to %v, want %v", seat, got, want)
		}
	}

	columns := map[string]string{}
	if err := db.Read(t.Context(), func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(t.Context(), `SELECT event_id, meet_id FROM crewlet_events`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var id, meet string
			if err := rows.Scan(&id, &meet); err != nil {
				return err
			}
			columns[id] = meet
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("read the meet_id column: %v", err)
	}
	want := map[string]string{"called": "m-1", "joined": "m-1", "said": "m-1", "elsewhere": ""}
	for id, meet := range want {
		if columns[id] != meet {
			t.Errorf("row %s has meet_id %q, want %q", id, columns[id], meet)
		}
	}
	listed, err := log.List(t.Context(), store.ListQuery{FloorAt: time.Now(), At: time.Now(), Limit: 10})
	if err != nil {
		t.Fatalf("list every row: %v", err)
	}
	named := map[string]string{}
	for _, row := range listed {
		named[row.ID] = row.MeetID
	}
	if !maps.Equal(named, want) {
		t.Errorf("the listed rows name meets %v, want %v", named, want)
	}
}
