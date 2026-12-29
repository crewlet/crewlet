package statelog

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// A REANCHOR STOPS JUDGING AT THE RECORD OF A RESTORED ONE AFTER IT, for rows that read the log by what
// a generation record says as for those that went through it: a node left behind in a generation that one
// passed still has its gate counted, once the log was cut again further down.
//
// Mutation: take each reanchor as the record says it, with no end.
func TestRowsThatFollowARecordStopJudgingWhereItSaysTheLogWasCutAgain(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	f := &Followed{Opener: Opener{Generation: 3, Seq: 3}, Rows: []ReanchoredRows{
		{Opened: 3, From: 2, Restored: true, Seq: 3, StoredAt: opened.Add(time.Hour)},
		{Opened: 2, Restored: true, Seq: 9, StoredAt: opened},
	}}
	for seq, void := range map[uint64]bool{2: true, 10: false} {
		if _, got := f.stands().voids(1, seq, true); got != void {
			t.Errorf("a gate of generation 1 at %d is void: %v, want %v, by the reanchor whose log was cut again at 3", seq, got, void)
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

// A PEER ON THE LOG STILL HOLDS WHAT ITS OWN GENERATION WAS OPENED OVER, though a restore took that from the log before.
// So no reanchor goes past it while it runs, and the question names it. One that went through none of the lost ones holds
// nothing that the log lacks.
//
// Mutations: count only peers that a trim makes fuller; count every peer of an earlier generation; say that nobody holds it.
func TestAPeerOfAnEarlierGenerationHoldsWhatThatWasOpenedOver(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(gen uint32, seq uint64) HeldRecord {
		return HeldRecord{StreamCreatedAt: live, Generation: gen, Seq: seq, StoredAt: live.Add(time.Duration(seq) * time.Second)}
	}
	first := ReanchoredRows{Opened: 1, Held: at(0, 4), Restored: true, Seq: 4}
	second := ReanchoredRows{Opened: 2, From: 1, Held: at(1, 5), Restored: true, Seq: 5}
	for name, tc := range map[string]struct {
		gen     uint32
		lost    []ReanchoredRows
		holders []string
		passes  []string
		says    []string
	}{
		"it went through the first": {1, []ReanchoredRows{second, first}, nil, []string{"b"},
			[]string{`"b" stands in an earlier generation`, "hold record 4 of generation 0", "No node is known to hold record 5 of generation 1"}},
		"it went through none":        {0, []ReanchoredRows{second, first}, nil, nil, []string{"none is known to hold it"}},
		"what it holds isn't lost":    {1, []ReanchoredRows{second}, nil, nil, []string{"none is known to hold it"}},
		"another stood in the newest": {1, []ReanchoredRows{second, first}, []string{"c"}, []string{"b"}, []string{`"c" stood in that generation`}},
	} {
		in := ReanchorInputs{Node: "a", ClaimsIdentity: true, StreamCreatedAt: live, KeyedTo: live, FirstSeq: 1, LastSeq: 5,
			OnLog: []GivenUp{{Node: "b", Generation: tc.gen, Seq: 4}},
			Followed: &Followed{Opener: Opener{Generation: 2, Seq: 5}, Rows: []ReanchoredRows{second, first}, Lost: tc.lost,
				Holders: tc.holders}}
		if got := in.Passes(); !slices.Equal(got, tc.passes) {
			t.Errorf("%s: it goes past %q, want %q", name, got, tc.passes)
		}
		said := in.Followed.held(in)
		for _, want := range tc.says {
			if !strings.Contains(said, want) {
				t.Errorf("%s: it says %q, want %q in it", name, said, want)
			}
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
		if got := tc.trim.Evicts(tc.gen, tc.seq, tc.first); got != tc.want {
			t.Errorf("%s: an eviction counts %v, want %v", name, got, tc.want)
		}
	}
}
