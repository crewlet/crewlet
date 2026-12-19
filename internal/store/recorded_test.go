package store_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/store"
)

// told is what an event log told of its writes: the rows of each, by id, and
// whether each row could be read as it was told.
type told struct {
	writes   [][]string
	readable []bool
}

// listen installs a hook on db that reads each row back as it is told, on the
// writer's context.
func listen(t *testing.T, db *store.DB) *told {
	t.Helper()
	got := &told{}
	db.SetEventsRecorded(func(ctx context.Context, recs []store.EventRecord) {
		var ids []string
		for _, rec := range recs {
			ids = append(ids, rec.ID)
			_, err := db.Events().ByID(ctx, rec.ID, time.Now())
			got.readable = append(got.readable, err == nil)
		}
		got.writes = append(got.writes, ids)
	})
	t.Cleanup(func() { db.SetEventsRecorded(nil) })
	return got
}

// THE EVENT LOG TELLS WHAT IT WROTE ONCE IT CAN BE READ, from both its
// writers: a node's own event and a custody batch. A reader it moves asks for
// the row then, so a tell before the commit, of a write that failed, or of a
// batch settled already, not written and told before its keeper settled it,
// would send it to read a row that is not there, or again for nothing.
//
// Mutations, each red: tell before the transaction; tell an append that
// failed; tell no custody batch; tell a batch settled already.
func TestTheEventLogTellsWhatItWroteOnceItCanBeRead(t *testing.T) {
	t.Parallel()
	db := open(t)
	log := db.Events()
	got := listen(t, db)
	at := time.Now().UTC().Add(-time.Minute)

	rec := store.EventRecord{ID: "held-1", Type: "agent_turn_browser_held", Source: "engine",
		Category: "system", Time: at, Tags: map[string]string{"turn_id": "turn-7"}, Payload: []byte(`{}`)}
	if err := log.Append(t.Context(), rec); err != nil {
		t.Fatalf("append: %v", err)
	}
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	failed := rec
	failed.ID = "held-2"
	if err := log.Append(gone, failed); err == nil {
		t.Fatal("premise: an append on an ended context was written")
	}
	b := custodyBatch("batch-1", at)
	if err := log.WriteCustody(t.Context(), b, at); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := log.SettleCustody(t.Context(), "batch-1", true); err != nil {
		t.Fatalf("settle: %v", err)
	}
	if err := log.WriteCustody(t.Context(), b, at); err != nil {
		t.Fatalf("write a settled batch again: %v", err)
	}

	want := [][]string{{"held-1"}, {"batch-1-a", "batch-1-b"}}
	if !slices.EqualFunc(got.writes, want, slices.Equal[[]string]) {
		t.Errorf("told %v, want the append and the batch's first write, once each", got.writes)
	}
	if slices.Contains(got.readable, false) {
		t.Errorf("a row was told before it could be read: %v", got.readable)
	}
}

// A WRITE MADE AGAIN IS TOLD AGAIN, though its insert adds nothing: an event
// published again under its id and instant, and a custody batch delivered
// again before it was settled. A teller whose first word was lost, its publish
// failed or its node stopped between the write and the word, speaks with the
// repeat; a repeat costs a reader of the row one more read.
//
// Mutations, each red: an append that finds its row already there tells
// nothing; a batch written again tells nothing.
func TestAWriteMadeAgainIsToldAgain(t *testing.T) {
	t.Parallel()
	db := open(t)
	log := db.Events()
	got := listen(t, db)
	at := time.Now().UTC().Add(-time.Minute)

	rec := store.EventRecord{ID: "held-1", Type: "agent_turn_browser_held", Source: "engine",
		Category: "system", Time: at, Tags: map[string]string{"turn_id": "turn-7"}, Payload: []byte(`{}`)}
	b := custodyBatch("batch-1", at)
	for range 2 {
		if err := log.Append(t.Context(), rec); err != nil {
			t.Fatalf("append: %v", err)
		}
		if err := log.WriteCustody(t.Context(), b, at); err != nil {
			t.Fatalf("write: %v", err)
		}
	}

	once := [][]string{{"held-1"}, {"batch-1-a", "batch-1-b"}}
	if want := slices.Concat(once, once); !slices.EqualFunc(got.writes, want, slices.Equal[[]string]) {
		t.Errorf("told %v, want each write told again as it was made again, %v", got.writes, want)
	}
	if slices.Contains(got.readable, false) {
		t.Errorf("a row was told before it could be read: %v", got.readable)
	}
}
