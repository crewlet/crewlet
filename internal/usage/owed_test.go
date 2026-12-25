package usage_test

import (
	"database/sql"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
)

// saverOf is what saves db's rows, as the engine builds it.
func saverOf(db *store.DB) usage.Saver {
	return usage.Saver{Estate: db.Replicated().Reader(), Owed: db}
}

// applyAt applies rec to db at a position.
func applyAt(t *testing.T, db *store.DB, rec usage.Record, generation uint32, seq uint64) {
	t.Helper()
	at := recordAt(t, rec, seq)
	at.Position.Generation = generation
	if err := applyRecord(t.Context(), db, at); err != nil {
		t.Fatalf("apply %s: %v", rec.Subject, err)
	}
}

// owedOf lists what a node keeps for the log.
func owedOf(t *testing.T, db *store.DB) []string {
	t.Helper()
	kept, err := db.UsageOwed(t.Context(), store.UsageOwed{}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(kept))
	for _, rec := range kept {
		out = append(out, rec.Object)
	}
	return out
}

// goneDay is node-gone's seat-day at a count of turns and of failed ones.
func goneDay(turns, failed int64) usage.Record {
	return usage.Record{
		RecordEnvelope: usage.RecordEnvelope{Subject: usage.Subject{Kind: usage.KindSeat, Node: "node-gone",
			Day: "2026-09-23", Seat: "seat-1"}},
		Handle: "alice", Role: "Dev", Turns: &usage.Turns{Count: turns, Failed: failed},
	}
}

// dayOn is [goneDay] on another node.
func dayOn(node string, turns, failed int64) usage.Record {
	rec := goneDay(turns, failed)
	rec.Subject.Node = node
	return rec
}

// ONLY WHAT THE LOG LOST IS SAVED, ONCE for each generation of each copy of the rows, and
// a second loss before the first is put back adds to it.
//
// A generation opens at the last sequence the rows and the log agree on, so the rows of
// the one before past it are what it lost: not the rows below, which the log still holds,
// and not the rows of the new one.
//
// Mutations: save every older row; save on every start; keep the later of two saves of one
// day in place of both.
func TestASaveKeepsWhatTheLogLostAndNoMore(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	nameTheCopy(t, db, "copy-1")
	at := func(generation uint32, seq uint64) statelog.Position {
		return statelog.Position{Stream: usage.Domain{}.Stream().Name, Generation: generation, Seq: seq}
	}
	applyAt(t, db, dayOn("held", 1, 0), 1, 4)
	applyAt(t, db, dayOn("below", 1, 0), 1, 10)
	applyAt(t, db, dayOn("lost", 9, 0), 1, 11)
	applyAt(t, db, dayOn("since", 1, 0), 2, 11)
	save := func(p statelog.Position, want ...string) {
		t.Helper()
		if err := saverOf(db).Lost(t.Context(), p); err != nil {
			t.Fatal(err)
		}
		var objects []string
		for _, node := range want {
			objects = append(objects, dayOn(node, 0, 0).Subject.String())
		}
		slices.Sort(objects)
		if got := owedOf(t, db); !slices.Equal(got, objects) {
			t.Fatalf("at %s the node keeps %v, want %v", p, got, objects)
		}
	}
	save(at(2, 10), "lost")

	// ANOTHER START of the same rows looks through nothing again.
	applyAt(t, db, dayOn("late", 1, 0), 1, 12)
	save(at(2, 10), "lost")

	// A SECOND RESTORE, from an older copy, over what a peer wrote of the same day since.
	applyAt(t, db, dayOn("lost", 4, 3), 2, 30)
	save(at(3, 5), "lost", "since", "late", "below")
	kept, err := db.UsageOwed(t.Context(), store.UsageOwed{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, owed := range kept {
		rec, err := usage.Decode(owed.Body)
		if err != nil {
			t.Fatal(err)
		}
		if rec.Subject.Node == "lost" && (rec.Turns.Count != 9 || rec.Turns.Failed != 3) {
			t.Errorf("the day saved twice is kept at %d turns and %d failed, want 9 and 3", rec.Turns.Count,
				rec.Turns.Failed)
		}
	}
}

// AN ADOPTION KEEPS WHAT THE COPY DOES NOT SAY, by what the rows hold: a day it lacks, and
// one it holds with other figures, also under the same version, which after a restore can
// name two records. A day both hold alike is not kept, whichever versions they give it.
//
// Mutations: keep only what the copy lacks altogether; keep every row; compare the
// versions as well.
func TestAnAdoptionKeepsWhatTheCopyLacks(t *testing.T) {
	t.Parallel()
	here, copied := openStore(t), openStore(t)
	applyAt(t, here, dayOn("alike", 1, 0), 2, 1)
	applyAt(t, copied, dayOn("alike", 1, 0), 2, 1)
	applyAt(t, here, dayOn("alike-put-back", 1, 0), 1, 2)
	applyAt(t, copied, dayOn("alike-put-back", 1, 0), 2, 3)
	applyAt(t, here, dayOn("another-record", 5, 0), 2, 4)
	applyAt(t, copied, dayOn("another-record", 4, 0), 2, 4)
	applyAt(t, here, dayOn("another-version", 5, 0), 1, 5)
	applyAt(t, copied, dayOn("another-version", 4, 0), 2, 5)
	applyAt(t, here, dayOn("lacking", 5, 0), 2, 6)
	applyAt(t, copied, dayOn("the-copys-own", 5, 0), 2, 7)
	keepsAtAdoption(t, here, copied, "another-record", "another-version", "lacking")
}

// keepsAtAdoption holds what here keeps, as copied replaces it, to [dayOn] of nodes.
func keepsAtAdoption(t *testing.T, here, copied *store.DB, nodes ...string) {
	t.Helper()
	if err := saverOf(here).Unheld(t.Context(), copied.Replicated().Reader()); err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, node := range nodes {
		want = append(want, dayOn(node, 0, 0).Subject.String())
	}
	slices.Sort(want)
	if got := owedOf(t, here); !slices.Equal(got, want) {
		t.Errorf("the adoption keeps %v, want %v", got, want)
	}
}

// A ROW MISSING FROM ANY TABLE of a day is seen, so a table this domain gains is one an
// adoption compares.
//
// Mutation: compare the tables that name the objects alone.
func TestAnAdoptionSeesARowMissingFromAnyTable(t *testing.T) {
	t.Parallel()
	for table, class := range (usage.Domain{}).Tables() {
		if class == statelog.Local {
			continue
		}
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			here, copied := openStore(t), openStore(t)
			for i, rec := range wholeRecords() {
				applyAt(t, here, rec, 1, uint64(i+1))
				applyAt(t, copied, rec, 1, uint64(i+1))
			}
			keepsAtAdoption(t, here, copied)
			if err := copied.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
				_, err := tx.ExecContext(t.Context(), `DELETE FROM `+table+` WHERE rowid = (SELECT MIN(rowid) FROM `+table+`)`)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := saverOf(here).Unheld(t.Context(), copied.Replicated().Reader()); err != nil {
				t.Fatal(err)
			}
			if got := owedOf(t, here); len(got) != 1 {
				t.Errorf("a copy that lacks a row of %s has the adoption keep %v, want that row's day alone", table, got)
			}
		})
	}
}

// A RECORD THESE ROWS HOLD UNREAD IS KEPT AS THE LOG HELD IT, for only a build that reads
// it can say what the log lost with it.
//
// Mutation: save the readable rows alone, and the record is gone with them.
func TestASaveKeepsAnUnreadRecordWhole(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	frame := []byte("signed bytes of a newer build")
	if err := db.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `
			INSERT INTO usage_log_deferred (position, subject, subject_kind, subject_id, payload, stored_at)
			VALUES (7, 'the.wire.subject', 'seat', 'some-id', ?, 0)`, frame)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := saverOf(db).Lost(t.Context(), statelog.Position{Stream: usage.Domain{}.Stream().Name, Generation: 2}); err != nil {
		t.Fatal(err)
	}
	kept, err := db.UsageOwed(t.Context(), store.UsageOwed{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 1 || !kept[0].Framed || kept[0].Object != "seat.some-id" || string(kept[0].Body) != string(frame) {
		t.Errorf("the node keeps %+v, want the signed bytes under their object", kept)
	}
}

// A DAY WHOSE ROWS CAN'T BE READ HOLDS NOTHING UP: the save goes on to the days after it,
// before an adoption, which replaces the damaged row, as before the applier starts.
//
// Mutation: end the save at the first record it cannot read.
func TestASaveGoesOnPastARowItCannotRead(t *testing.T) {
	t.Parallel()
	for name, save := range map[string]func(*testing.T, *store.DB) error{
		"before the applier": func(t *testing.T, db *store.DB) error {
			return saverOf(db).Lost(t.Context(), statelog.Position{Stream: usage.Domain{}.Stream().Name, Generation: 2})
		},
		"before an adoption": func(t *testing.T, db *store.DB) error {
			return saverOf(db).Unheld(t.Context(), openStore(t).Replicated().Reader())
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openStore(t)
			later := goneDay(5, 0)
			later.Subject.Day = "2026-09-24"
			sameDay := dayOn("node-other", 3, 0)
			for i, rec := range []usage.Record{goneDay(9, 0), sameDay, later} {
				applyAt(t, db, rec, 1, uint64(1000+i))
			}
			if err := db.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
				_, err := tx.ExecContext(t.Context(), `UPDATE usage_turns SET duration_hist = 'damaged'
					WHERE node = 'node-gone' AND day = '2026-09-23'`)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := save(t, db); err != nil {
				t.Fatalf("one damaged day ended the save: %v", err)
			}
			want := []string{sameDay.Subject.String(), later.Subject.String()}
			slices.Sort(want)
			if got := owedOf(t, db); !slices.Equal(got, want) {
				t.Errorf("the node keeps %v, want every readable day: %v", got, want)
			}
		})
	}
}
