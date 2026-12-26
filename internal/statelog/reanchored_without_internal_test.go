package statelog

import (
	"testing"
	"time"
)

// WHAT ROWS WENT ON WITHOUT IS BOUNDED BY THEIR OWN REANCHORS: from where the rows of each had read, or from the first
// record it says they lacked, up to its record, what the others had read and the log's beginning. Only the reanchors
// these rows went through count, and none that the others went through as well.
//
// Mutations: count every reanchor; go past one that both went through; leave out what a restored one says it lacked,
// or call that unsure; name records that the log still holds, or that the others never read.
func TestWhatRowsWentOnWithoutIsBoundedByTheirReanchors(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(gen uint32, seq uint64) HeldRecord {
		return HeldRecord{StreamCreatedAt: live, Generation: gen, Seq: seq, StoredAt: live.Add(time.Duration(seq) * time.Second)}
	}
	empty := HeldRecord{StreamCreatedAt: live}
	began := reanchorRow{opened: 1, openerSeq: 5, held: empty}
	for name, tc := range map[string]struct {
		rows  reanchorRows
		held  HeldRecord
		first uint64
		maybe string
		sure  string
	}{
		"they began empty":                         {reanchorRows{began}, at(0, 3), 4, "1-3", ""},
		"the log still holds the last of those":    {reanchorRows{began}, at(0, 3), 3, "1-2", ""},
		"the log lost nothing":                     {reanchorRows{began}, at(0, 3), 1, "", ""},
		"the others had read past its record":      {reanchorRows{began}, at(0, 9), 9, "1-4", ""},
		"the others went through it too":           {reanchorRows{began}, at(1, 7), 9, "", ""},
		"an older copy":                            {reanchorRows{{opened: 1, openerSeq: 9, held: at(0, 2)}}, at(0, 6), 9, "3-6", ""},
		"a copy that had read as much":             {reanchorRows{{opened: 1, openerSeq: 9, held: at(0, 6)}}, at(0, 6), 9, "", ""},
		"a restored one says what it lacked":       {reanchorRows{{opened: 1, openerSeq: 9, held: at(0, 12), lacked: 5}}, at(0, 7), 9, "", "5-7"},
		"a restored one that a trim left a gap in": {reanchorRows{{opened: 1, openerSeq: 9, held: at(0, 2), lacked: 5}}, at(0, 7), 9, "3-4", "5-7"},
		"a restored one that lacked nothing":       {reanchorRows{{opened: 1, openerSeq: 9, held: at(0, 12), lacked: 9}}, at(0, 12), 9, "", ""},
		"each it went through counts":              {reanchorRows{{opened: 2, openerSeq: 9, held: at(1, 6)}, began}, at(0, 8), 9, "1-8", ""},
		"none that only another copy went through": {reanchorRows{{opened: 2, openerSeq: 9, held: at(0, 6)}, began}, at(0, 8), 9, "7-8", ""},
		"rows of a deleted log began here":         {reanchorRows{{opened: 1, openerSeq: 9, held: HeldRecord{StreamCreatedAt: live.Add(-time.Hour), Seq: 6}}}, at(0, 4), 9, "1-4", ""},
	} {
		if got := tc.rows.without(tc.rows[0].opened, tc.held, live, tc.first); got.maybe.String() != tc.maybe || got.sure.String() != tc.sure {
			t.Errorf("%s: %q for certain and maybe %q, want %q and %q", name, got.sure, got.maybe, tc.sure, tc.maybe)
		}
	}
}
