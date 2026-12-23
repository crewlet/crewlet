package statelog_test

import (
	"database/sql"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// A NODE'S EVICTION COUNTS ON EVERY NODE, WHOEVER WROTE IT BELOW A RESTORED REANCHOR.
//
// The node a peer re-anchored past writes one thing still, the eviction of that peer,
// stamped with its own lower generation. [statelog.EvictedOnLog] counts that record, so the
// nodes standing on the restored reanchor must apply it, and their rows NAME it as consumed.
// What was decided from rows stays void, and so does a gate of an ABANDONED generation.
//
// Mutations: ask the rule in applyRun, or in holdsRecord, about no node gate; let a gate past
// the abandoned rule.
func TestARestoredReanchorAppliesTheGatesWrittenBelowIt(t *testing.T) {
	t.Parallel()
	h := newApplyHarness(t, gatingDomain{})
	if err := h.estate.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `
			INSERT INTO statelog_cursor
				(stream, generation, seq, stream_created_at, updated_at, applied_fields)
			VALUES (?, 3, 10, ?, ?, '[]')`,
			probeStream, store.EncodeTime(reanchorCreated), store.EncodeTime(reanchorCreated))
		return err
	}); err != nil {
		t.Fatalf("seed the checkpoint: %v", err)
	}
	// Generation 3, opened over the rows' own 1 by its record at 11: 2 is abandoned.
	placeReanchor(t, h.estate, 3, 1, 11, statelog.Opener{})
	for _, r := range []struct {
		seq  uint64
		kind string
		gen  uint32
	}{
		{11, "edit", 3},
		{12, "eviction", 1}, // a passed node's
		{13, "edit", 1},     // overtaken
		{14, "eviction", 2}, // abandoned
		{15, "edit", 3},
	} {
		id := string(rune('a' + r.seq - 11))
		e := env(r.seq, r.kind, id, "op-"+id, nil)
		e.Gen = r.gen
		h.fetch.offer(r.seq, e)
	}
	if err := h.run(15); err != nil {
		t.Fatalf("run: %v", err)
	}

	at := func(seq uint64) statelog.Position {
		return statelog.Position{Stream: probeStream, Generation: 3, Seq: seq}
	}
	want := []statelog.Position{at(11), at(12), at(15)}
	h.applier.mu.Lock()
	applied := slices.Clone(h.applier.applied)
	h.applier.mu.Unlock()
	if !slices.Equal(applied, want) {
		t.Errorf("applied %v, want %v", applied, want)
	}
	var consumed []statelog.Position
	if err := h.estate.Read(t.Context(), func(tx *sql.Tx) error {
		consumed = nil
		rows, err := tx.QueryContext(t.Context(),
			`SELECT position FROM statelog_consumed WHERE stream = ? ORDER BY position`, probeStream)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var packed int64
			if err := rows.Scan(&packed); err != nil {
				return err
			}
			consumed = append(consumed, statelog.Unpack(probeStream, packed))
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("read what the rows hold: %v", err)
	}
	if !slices.Equal(consumed, want) {
		t.Errorf("the rows say they hold %v, want %v", consumed, want)
	}
}
