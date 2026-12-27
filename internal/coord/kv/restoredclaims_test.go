package kv

import (
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
)

// A CLAIM THAT CAN'T BE READ KEEPS NO OTHER FROM ITS LOG'S END, and a restore none from finishing: each of its own
// readers raises it. A mark on a log that came back empty says nothing any more, so there is none: one at zero is no
// mark that a node could write.
//
// Mutations: fail on a claim that doesn't decode; keep the mark at zero.
func TestHoldingTheStoreToItsLogsPassesOverAClaimThatCantBeRead(t *testing.T) {
	t.Parallel()
	ctx, store := t.Context(), openFleet(t, embeddedNATS(t))
	for _, m := range []coord.FeedMark{{Stream: "HELD", Group: "g", Floor: 9}, {Stream: "EMPTY", Group: "g", Floor: 9}} {
		if _, err := store.RaiseFeedMark(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{coord.FeedMarkKey("HELD", "damaged"), coord.DocumentKey(coord.BackupPointClass, "damaged")} {
		if _, err := store.positions.Put(ctx, key, []byte("{")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.chatReads.Put(ctx, coord.ChatReadKey("damaged"), []byte("{")); err != nil {
		t.Fatal(err)
	}
	changed, err := store.HoldToLogs(ctx, func(at coord.Position) coord.Position {
		at.Seq = min(at.Seq, map[string]uint64{"HELD": 4}[at.Stream])
		return at
	}, func(cursor int64) int64 { return min(cursor, 4) })
	if err != nil || changed != 2 {
		t.Fatalf("%d claims were held (%v), want the two marks", changed, err)
	}
	if held, found, err := store.FeedMark(ctx, "HELD", "g"); err != nil || !found || held.Floor != 4 {
		t.Errorf("the mark says %+v, %v (%v), want 4", held, found, err)
	}
	if empty, found, err := store.FeedMark(ctx, "EMPTY", "g"); err != nil || found {
		t.Errorf("the empty log's mark says %+v (%v), want none", empty, err)
	}
}
