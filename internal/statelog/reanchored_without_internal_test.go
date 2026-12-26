package statelog

import (
	"slices"
	"testing"
	"time"
)

// WHAT ROWS WENT ON WITHOUT IS BOUNDED BY THEIR OWN REANCHORS: from where the rows of each had read, or from the first
// record it says they lacked, up to its record, what the others had read and the log's beginning. Only the reanchors
// these rows went through count, and none that the others went through as well.
//
// Mutations: count every reanchor; go past one that both went through; leave out what a restored one says it lacked,
// or call that unsure; call it lacked where both read the tail that a restore took, or certain where they may have; name
// records that the log still holds, or that the others never read.
func TestWhatRowsWentOnWithoutIsBoundedByTheirReanchors(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(gen uint32, seq uint64) HeldRecord {
		return HeldRecord{StreamCreatedAt: live, Generation: gen, Seq: seq, StoredAt: live.Add(time.Duration(seq) * time.Second)}
	}
	since := func(seq uint64) HeldRecord { // landed after a restore
		h := at(0, seq)
		h.StoredAt = h.StoredAt.Add(time.Hour)
		return h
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
		"a restored one says what it lacked":       {reanchorRows{{opened: 1, openerSeq: 9, held: at(0, 12), lacked: 5}}, since(7), 9, "", "5-7"},
		"both read the tail that a restore took":   {reanchorRows{{opened: 1, openerSeq: 9, held: at(0, 12), lacked: 5}}, at(0, 7), 9, "", ""},
		"the others further along that tail":       {reanchorRows{{opened: 1, openerSeq: 9, held: at(0, 7), lacked: 5}}, at(0, 10), 11, "", ""},
		"further along it, or on what landed":      {reanchorRows{{opened: 1, openerSeq: 9, held: at(0, 6), lacked: 5}}, at(0, 8), 9, "5-8", ""},
		"a restored one that a trim left a gap in": {reanchorRows{{opened: 1, openerSeq: 9, held: at(0, 2), lacked: 5}}, at(0, 7), 9, "3-7", ""},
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

// TWO COPIES WENT APART ONLY WHERE ONE ALONE WENT THROUGH A REANCHOR, and each went through those its rows did, not all
// with a lower number: here generation 3 was opened over rows of generation 0, past 1 and 2. Where nobody was seen in
// it, what 2 was opened over counts as well, but neither what is older than these rows nor over the very same ones:
// their operator has answered for those.
//
// Mutations: go by the numbers; ask over the same rows again; count what both went through.
func TestTwoCopiesWentApartWhereOneAloneWentThroughAReanchor(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(gen uint32, seq uint64) HeldRecord {
		return HeldRecord{StreamCreatedAt: live, Generation: gen, Seq: seq, StoredAt: live.Add(time.Duration(seq) * time.Second)}
	}
	first := ReanchoredRows{Opened: 1, Held: at(0, 3), Seq: 4}
	second := ReanchoredRows{Opened: 2, From: 1, Held: at(1, 6), Seq: 7}
	past := ReanchoredRows{Opened: 3, From: 2, Held: at(0, 3), Seq: 9}
	for name, tc := range map[string]struct {
		rows   []ReanchoredRows
		own    reanchorRows
		mine   HeldRecord
		unseen bool
		want   []uint32
	}{
		"rows of before either":               {[]ReanchoredRows{second, first}, nil, at(0, 2), false, []uint32{2, 1}},
		"both went through the first":         {[]ReanchoredRows{second, first}, reanchorRows{first.row()}, at(1, 5), false, []uint32{2}},
		"it was opened past two":              {[]ReanchoredRows{past, second, first}, nil, at(0, 2), false, []uint32{3}},
		"past two, and nobody was seen":       {[]ReanchoredRows{past, second, first}, nil, at(0, 2), true, []uint32{3, 2, 1}},
		"nobody was seen, over the same":      {[]ReanchoredRows{past, second, first}, nil, at(0, 3), true, []uint32{3}},
		"nobody was seen, these are of one":   {[]ReanchoredRows{past, second, first}, reanchorRows{first.row()}, at(1, 5), true, []uint32{3, 2}},
		"these went through one it wasn't of": {[]ReanchoredRows{past, second, first}, reanchorRows{first.row()}, at(1, 5), false, []uint32{3}},
	} {
		gen := uint32(0)
		if len(tc.own) > 0 {
			gen = tc.own[0].opened
		}
		f := &Followed{Generation: tc.rows[0].Opened, Rows: tc.rows, Unseen: tc.unseen}
		var got []uint32
		for _, r := range f.apart(tc.own, gen, tc.mine, live) {
			got = append(got, r.Opened)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: they went apart in %v, want %v", name, got, tc.want)
		}
	}
}

// A FLOOR REFUSES AN EVICTION ONLY FROM ROWS OF ITS OWN GENERATION: its number says nothing in another one.
//
// Mutations: go by the log's first record alone; take a floor of another generation.
func TestAFloorRefusesAnEvictionFromRowsOfItsOwnGeneration(t *testing.T) {
	t.Parallel()
	floor := TrimmedAt{Known: true, Generation: 1, Floor: 9}
	for name, tc := range map[string]struct {
		trim       TrimmedAt
		gen        uint32
		seq, first uint64
		want       bool
	}{
		"below it":                    {floor, 1, 5, 1, false},
		"up to it":                    {floor, 1, 8, 1, true},
		"rows of a later generation":  {floor, 2, 5, 1, true},
		"rows of an older generation": {floor, 0, 5, 1, true},
		"of another log":              {TrimmedAt{Generation: 1, Floor: 9}, 1, 5, 1, true},
		"below the log's own":         {floor, 2, 5, 7, false},
	} {
		if got := tc.trim.evicts(tc.gen, tc.seq, tc.first); got != tc.want {
			t.Errorf("%s: an eviction counts %v, want %v", name, got, tc.want)
		}
	}
}
