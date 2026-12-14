package memsync

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/store"
)

// THE MUTABLE TABLES ARE CARRIED PAST A MARK, NOT WHOLE (crewlet/crewlet#1040).
//
// An onboarding marker is rewritten in place, and node migration 0070 stamps
// each update of a carried column, so a publish carries only what changed
// since the seat's mark. Sent whole, every publish carried the marker again
// beside what the turn wrote, and a release flush spent its bound on rows the
// next holder already had.

// writeMarker writes the seat's onboarding marker and answers its subject on
// the changelog.
func writeMarker(t *testing.T, db *store.DB) string {
	t.Helper()
	exec(t, db, `INSERT INTO agent_onboarding_markers (agent_id, chain_hash, agent_handle, role,
		summary, created_at, updated_at) VALUES (?, 'hash', ?, 'Engineer', 'read the docs', 1, 1)`,
		seat.AgentID, seat.Handle)
	return subjectOf(registered(t, "agent_onboarding_markers"), seat.AgentID)
}

// stampOf is the change sequence of the seat's one row of spec.
func stampOf(t *testing.T, db *store.DB, spec table) int64 {
	t.Helper()
	var stamp int64
	if err := db.SQL().QueryRowContext(t.Context(), "SELECT "+watermark+" FROM "+spec.name+
		" WHERE "+spec.seatCol+" = ?", seat.value(spec)).Scan(&stamp); err != nil {
		t.Fatalf("read the stamp of the seat's %s row: %v", spec.name, err)
	}
	return stamp
}

// EVERY CARRIED COLUMN OF A MUTABLE TABLE STAMPS ITS UPDATE.
//
// An update the stamp missed is a change no publish carries while this node
// holds the seat, and the next holder hydrates the older copy. Each column is
// set to itself, which fires a trigger naming it, and must leave the row a
// fresh stamp from the node's counter, as must a hydration's carried copy over
// it.
//
// Mutation: drop a column from one of node migration 0070's update triggers,
// or a table's update trigger, or have the import keep a stored mutable row,
// and this goes red.
func TestEveryCarriedColumnOfAMutableTableStampsItsUpdate(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	seedMemory(t, db)
	var mutable []string
	for _, spec := range tables {
		if !spec.mutable {
			continue
		}
		mutable = append(mutable, spec.name)
		if stampOf(t, db, spec) <= 0 {
			t.Errorf("the seat's %s row was inserted unstamped", spec.name)
		}
		for _, column := range spec.columns {
			before := stampOf(t, db, spec)
			exec(t, db, "UPDATE "+spec.name+" SET "+column+" = "+column+" WHERE "+spec.seatCol+
				" = ?", seat.value(spec))
			if after, at := stampOf(t, db, spec), sequenceAt(t, db); after <= before || after != at {
				t.Errorf("an update of %s.%s left the row stamped %d (it was %d, the counter is "+
					"at %d), want a fresh stamp: a change no publish carries", spec.name, column,
					after, before, at)
			}
		}
		before := stampOf(t, db, spec)
		copies, _ := exportAll(t, db, spec, 0)
		carryRows(t, db, spec, copies)
		if after, at := stampOf(t, db, spec), sequenceAt(t, db); after <= before || after != at {
			t.Errorf("a hydration's copy of the seat's %s row over the stored one left it "+
				"stamped %d (it was %d, the counter is at %d), want a fresh stamp",
				spec.name, after, before, at)
		}
	}
	if want := []string{"agent_onboarding_markers"}; !slices.Equal(mutable, want) {
		t.Errorf("the registry's mutable tables are %v, want %v", mutable, want)
	}
}

// A PUBLISH CARRIES A CHANGED MARKER, AND LEAVES AN UNCHANGED ONE BEHIND.
//
// Notes and the marker are carried; then a turn writes one note and the next
// publish carries that note alone; then the onboarding is re-marked and the
// next carries the marker alone.
//
// Mutation: carry a mutable table whole, or leave its update unstamped, and
// this goes red.
func TestAPublishCarriesAChangedMarkerAndLeavesAnUnchangedOneBehind(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	writeNotes(t, db, 3, 0)
	marker := writeMarker(t, db)
	js := &roundTripJS{}
	s := syncerOver(db, js)
	if carried, err := s.PublishOwn(t.Context(), seat.Handle); err != nil || carried.Rows != 4 {
		t.Fatalf("the first cycle answered %+v (%v), want the three notes and the marker",
			carried, err)
	}

	note := subjectOf(registered(t, "agent_diary"), writeNotesUnder(t, db, "later", 1, 0)[0])
	name := names{note: "the later note", marker: "the marker"}
	acked, carried, err := publishFor(t, s, js, cycleBound)
	if err != nil || !slices.Equal(acked, []string{note}) || carried != (Carried{Rows: 1}) {
		t.Errorf("the cycle after a note carried %s and answered %+v (%v), want the note alone",
			name.said(acked), carried, err)
	}

	exec(t, db, "UPDATE agent_onboarding_markers SET chain_hash = 'moved' WHERE agent_id = ?",
		seat.AgentID)
	acked, carried, err = publishFor(t, s, js, cycleBound)
	if err != nil || !slices.Equal(acked, []string{marker}) || carried != (Carried{Rows: 1}) {
		t.Errorf("the cycle after a re-mark carried %s and answered %+v (%v), want the marker "+
			"alone", name.said(acked), carried, err)
	}
}
