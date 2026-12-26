package statelog

import (
	"slices"
	"testing"
)

// RANGES THAT ROWS WENT ON WITHOUT STAY FEW AND NAME NO LATER RECORD: those that touch are one, and none reaches past
// where the log was cut, since what stands there now is another record.
//
// What rows may hold some of is said apart from what they lack for certain, which goes first.
//
// Mutations: append each as it comes; keep what lies past the cut; join both kinds.
func TestTheRangesRowsWentOnWithoutAreJoinedAndCut(t *testing.T) {
	t.Parallel()
	had := missedRecords{{From: 1, To: 4}, {From: 8, To: 9}}
	for name, tc := range map[string]struct {
		more []MissedRecords
		last uint64
		want missedRecords
	}{
		"nothing more":              {nil, 20, had},
		"one apart from them":       {[]MissedRecords{{From: 12, To: 14}}, 20, missedRecords{{From: 1, To: 4}, {From: 8, To: 9}, {From: 12, To: 14}}},
		"one that touches":          {[]MissedRecords{{From: 5, To: 6}}, 20, missedRecords{{From: 1, To: 6}, {From: 8, To: 9}}},
		"one between that joins":    {[]MissedRecords{{From: 5, To: 7}}, 20, missedRecords{{From: 1, To: 9}}},
		"one inside another":        {[]MissedRecords{{From: 2, To: 3}}, 20, had},
		"the log was cut in one":    {nil, 8, missedRecords{{From: 1, To: 4}, {From: 8, To: 8}}},
		"some that rows may hold":   {[]MissedRecords{{From: 3, To: 7, May: true}}, 20, missedRecords{{From: 1, To: 4}, {From: 5, To: 7, May: true}, {From: 8, To: 9}}},
		"the log was cut before it": {[]MissedRecords{{From: 12, To: 14}}, 7, missedRecords{{From: 1, To: 4}}},
	} {
		if got := had.with(tc.last, tc.more...); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	for seq, want := range map[uint64]bool{1: true, 4: true, 5: false, 7: false, 8: true, 9: true, 10: false} {
		if had.holds(seq) != want {
			t.Errorf("%d is among %v: %v, want %v", seq, had, !want, want)
		}
	}
}

// A MISSED RECORD IS VOID ONLY BELOW THE REANCHOR THAT SAYS SO, and only until a restored log's gives its sequence out
// again. A node gate stays taken.
//
// Mutations: judge a later record by it; judge past a restored log's record; drop a gate with it.
func TestAMissedRecordIsVoidOnlyWhereItsReanchorJudges(t *testing.T) {
	t.Parallel()
	first := reanchorRow{opened: 1, openerSeq: 7, missed: missedRecords{{From: 1, To: 4}, {From: 9, To: 9}}}
	restored := reanchorRow{opened: 2, from: 1, staleAfter: 3, openerSeq: 3}
	for name, tc := range map[string]struct {
		rows reanchorRows
		seq  uint64
		gate bool
		want bool
	}{
		"in the range":                    {reanchorRows{first}, 4, false, true},
		"past the range":                  {reanchorRows{first}, 5, false, false},
		"past its own record":             {reanchorRows{first}, 9, false, false},
		"a gate in the range":             {reanchorRows{first}, 4, true, false},
		"below a restored log's record":   {reanchorRows{restored, first}, 2, false, true},
		"past it, in the next generation": {reanchorRows{restored, first}, 4, false, false},
	} {
		gen := uint32(0)
		if tc.seq > 3 && len(tc.rows) > 1 {
			gen = 2
		}
		if _, void := tc.rows.bounded().voids(gen, tc.seq, tc.gate); void != tc.want {
			t.Errorf("%s: void %v, want %v", name, void, tc.want)
		}
	}
}

// WHAT ONE SIDE ALONE WENT ON WITHOUT is told apart, range by range, from what the others lacked as well: a trim's by
// what each generation record says, a restored log's by whether the others went through that reanchor too.
//
// Mutations: name what both lacked; keep the range whole where the others lacked its middle; leave out a restored
// log's; count one that the others went through.
func TestWhatOneSideWentOnWithoutIsToldApart(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		rows   reanchorRows
		others ReanchoredRows
		want   string
	}{
		"they alone":            {reanchorRows{{opened: 1, missed: missedRecords{{From: 1, To: 3}}}}, ReanchoredRows{}, "1 to 3"},
		"both":                  {reanchorRows{{opened: 1, missed: missedRecords{{From: 1, To: 3}}}}, ReanchoredRows{Missed: missedRecords{{From: 1, To: 5}}}, ""},
		"the others less":       {reanchorRows{{opened: 1, missed: missedRecords{{From: 1, To: 5}}}}, ReanchoredRows{Missed: missedRecords{{From: 1, To: 3}}}, "4 to 5"},
		"the others a middle":   {reanchorRows{{opened: 1, missed: missedRecords{{From: 1, To: 9}}}}, ReanchoredRows{Missed: missedRecords{{From: 3, To: 4}}}, "1 to 2, 5 to 9"},
		"a restored log's":      {reanchorRows{{opened: 2, lacked: 6, openerSeq: 9}}, ReanchoredRows{Held: HeldRecord{Generation: 1, Seq: 8}}, "6 to 8"},
		"what the others may":   {reanchorRows{{opened: 1, missed: missedRecords{{From: 4, To: 5}}}}, ReanchoredRows{Missed: missedRecords{{From: 1, To: 5, May: true}}}, "4 to 5"},
		"one both went through": {reanchorRows{{opened: 2, lacked: 6, openerSeq: 9}}, ReanchoredRows{Held: HeldRecord{Generation: 2, Seq: 12}}, ""},
	} {
		if got := tc.rows.without(tc.others).String(); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}
