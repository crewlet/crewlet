package statelog

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// RANGES THAT ROWS WENT ON WITHOUT STAY FEW AND NAME NO LATER RECORD: those that touch are one, and none reaches past
// where the log was cut, since what stands there now is another record.
//
// What rows may hold some of is said apart from what they lack for certain, which goes first.
//
// Mutations: append each as it comes; keep what lies past the cut; join both kinds; keep the one that lacks less.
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
		"one that lacks more":       {[]MissedRecords{{From: 5, To: 7, May: true, Held: 2}, {From: 5, To: 6, May: true, Held: 1}}, 20, missedRecords{{From: 1, To: 4}, {From: 5, To: 6, May: true, Held: 1}, {From: 7, To: 7, May: true, Held: 2}, {From: 8, To: 9}}},
		"the log was cut before it": {[]MissedRecords{{From: 12, To: 14}}, 7, missedRecords{{From: 1, To: 4}}},
	} {
		if got := had.with(tc.last, tc.more...); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	for seq, want := range map[uint64]bool{1: true, 4: true, 5: false, 7: false, 8: true, 9: true, 10: false} {
		if had.lacks(0, seq) != want {
			t.Errorf("%d is among %v: %v, want %v", seq, had, !want, want)
		}
	}
}

// A MISSED RECORD IS VOID ONLY BELOW THE REANCHOR THAT SAYS SO, and only until a restored log's gives its sequence out
// again. A node gate stays taken, and so does what those rows held: the record's own generation says it.
//
// Mutations: void what an earlier generation wrote; judge a later record by it; judge past a restored log's record; drop a gate with it.
func TestAMissedRecordIsVoidOnlyWhereItsReanchorJudges(t *testing.T) {
	t.Parallel()
	first := reanchorRow{opened: 1, openerSeq: 7, missed: missedRecords{{From: 1, To: 4}, {From: 9, To: 9}}}
	unsure := reanchorRow{opened: 2, from: 1, openerSeq: 7, missed: missedRecords{{From: 1, To: 4, May: true}}}
	restored := reanchorRow{opened: 2, from: 1, staleAfter: 3, openerSeq: 3}
	for name, tc := range map[string]struct {
		rows reanchorRows
		gen  uint32
		seq  uint64
		gate bool
		want bool
	}{
		"in the range":                    {reanchorRows{first}, 0, 4, false, true},
		"past the range":                  {reanchorRows{first}, 0, 5, false, false},
		"one that they held":              {reanchorRows{unsure}, 0, 4, false, false},
		"one that they didn't":            {reanchorRows{unsure}, 1, 4, false, true},
		"past its own record":             {reanchorRows{first}, 0, 9, false, false},
		"a gate in the range":             {reanchorRows{first}, 0, 4, true, false},
		"below a restored log's record":   {reanchorRows{restored, first}, 0, 2, false, true},
		"past it, in the next generation": {reanchorRows{restored, first}, 2, 4, false, false},
	} {
		if _, void := tc.rows.bounded().voids(tc.gen, tc.seq, tc.gate); void != tc.want {
			t.Errorf("%s: void %v, want %v", name, void, tc.want)
		}
	}
}

// WHAT ONE SIDE ALONE WENT ON WITHOUT is told apart, range by range, from what the others lacked as well: a trim's by
// what each generation record says, a restored log's by whether the others went through that reanchor too.
//
// Mutations: name what both lacked; keep the range whole where the others lacked its middle; leave out a restored
// log's; count one that the others went through; count a tail that both read, or call it certain past where these had.
func TestWhatOneSideWentOnWithoutIsToldApart(t *testing.T) {
	t.Parallel()
	at := func(gen uint32, seq uint64, stored int64) HeldRecord {
		return HeldRecord{Generation: gen, Seq: seq, StoredAt: time.Unix(stored, 0)}
	}
	cut := func(held HeldRecord) reanchorRows {
		return reanchorRows{{opened: 2, held: held, lacked: 6, openerSeq: 9}}
	}
	for name, tc := range map[string]struct {
		rows   reanchorRows
		others ReanchoredRows
		want   string
		may    bool
	}{
		"they alone":                    {reanchorRows{{opened: 1, missed: missedRecords{{From: 1, To: 3}}}}, ReanchoredRows{}, "1 to 3", false},
		"both":                          {reanchorRows{{opened: 1, missed: missedRecords{{From: 1, To: 3}}}}, ReanchoredRows{Missed: missedRecords{{From: 1, To: 5}}}, "", false},
		"the others less":               {reanchorRows{{opened: 1, missed: missedRecords{{From: 1, To: 5}}}}, ReanchoredRows{Missed: missedRecords{{From: 1, To: 3}}}, "4 to 5", false},
		"the others a middle":           {reanchorRows{{opened: 1, missed: missedRecords{{From: 1, To: 9}}}}, ReanchoredRows{Missed: missedRecords{{From: 3, To: 4}}}, "1 to 2, 5 to 9", false},
		"a restored log's":              {cut(at(1, 12, 12)), ReanchoredRows{Held: at(1, 8, 60)}, "6 to 8", false},
		"both read what a restore took": {cut(at(1, 12, 12)), ReanchoredRows{Held: at(1, 8, 8)}, "", false},
		"the others further along that": {cut(at(1, 8, 8)), ReanchoredRows{Held: at(1, 12, 12)}, "", false},
		"further, or on what landed":    {cut(at(1, 7, 7)), ReanchoredRows{Held: at(1, 8, 60)}, "6 to 8", true},
		"what the others may":           {reanchorRows{{opened: 1, missed: missedRecords{{From: 4, To: 5}}}}, ReanchoredRows{Missed: missedRecords{{From: 1, To: 5, May: true}}}, "4 to 5", false},
		"both may":                      {reanchorRows{{opened: 1, missed: missedRecords{{From: 1, To: 5, May: true}}}}, ReanchoredRows{Missed: missedRecords{{From: 1, To: 3, May: true}}}, "4 to 5", true},
		"the others may less":           {reanchorRows{{opened: 1, missed: missedRecords{{From: 1, To: 5, May: true}}}}, ReanchoredRows{Missed: missedRecords{{From: 1, To: 5, May: true, Held: 1}}}, "1 to 5", true},
		"one both went through":         {cut(at(1, 7, 7)), ReanchoredRows{Held: at(2, 12, 60)}, "", false},
		"that, on a log cut since":      {cut(at(1, 7, 7)), ReanchoredRows{Held: at(3, 8, 60)}, "", false},
	} {
		got := tc.rows.without(tc.others)
		if got.String() != tc.want || len(got.only(true)) > 0 != tc.may {
			t.Errorf("%s: %q, some of them unsure %v, want %q and %v", name, got, len(got.only(true)) > 0, tc.want, tc.may)
		}
	}
}

// WHAT A TRIM TOOK AGAIN IS SAID ONLY OF A RESTORED LOG, and only as far as that log has lost it: one that was never cut
// lost it once, which was asked about then.
//
// Mutations: say it on any log; name what the log holds.
func TestWhatATrimTookAgainIsOnlyARestoredLogs(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	missed := missedRecords{{From: 1, To: 3}, {From: 6, To: 7}}
	for name, tc := range map[string]struct {
		seq, first uint64
		want       string
	}{
		"below the first of a restored one": {9, 5, "1-3"},
		"some of it is there again":         {9, 3, "1-2"},
		"all of it is":                      {9, 1, ""},
		"a log that was never cut":          {8, 5, ""},
	} {
		in := ReanchorInputs{ClaimsIdentity: true, KeyedTo: live, StreamCreatedAt: live, Position: tc.seq, FirstSeq: tc.first,
			LastSeq: 8, Generation: 1}
		if got := in.relost(missed).String(); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

// WHAT A SECOND TRIM TOOK AGAIN IS ALREADY AMONG WHAT THESE ROWS LACK, AS UNSURE AS IT WAS: the answer names it as gone, and
// the next generation record doesn't say for certain what nobody can tell.
//
// Mutation: record it once more, as records that these rows never read.
func TestWhatASecondTrimTookStaysAsUnsureAsItWas(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	unsure := missedRecords{{From: 1, To: 2, May: true, Held: 1}}
	in := ReanchorInputs{KeyedTo: created, StreamCreatedAt: created, ClaimsIdentity: true, Position: 5, FirstSeq: 3, LastSeq: 5,
		Relost: &GoneRecords{From: 1, To: 2}}
	got := missing(reanchorRows{{opened: 2, openerSeq: 5, missed: unsure}}, in, ReanchorPlan{Gone: in.Relost})
	if !slices.Equal(got, unsure) {
		t.Errorf("the rows are said to lack %v, want %v", got, unsure)
	}
}

// WHAT THE ROWS LACK AND WHAT THEY MAY LACK ARE SAID APART: only where a trim took the record that would tell does the
// answer say that it isn't certain.
//
// Mutations: say only what is certain; say only what isn't.
func TestWhatRowsMayLackIsSaidApart(t *testing.T) {
	t.Parallel()
	const certain = "records 1 to 2 from the log, and the rows this node has now went on without them in"
	const unsure = "records 4 to 5 from the log, and the rows this node has now went on without some of them in an earlier " +
		"generation, or may have"
	for name, tc := range map[string]struct {
		without missedRecords
		says    []string
	}{
		"nothing": {},
		"certain": {missedRecords{{From: 1, To: 2}}, []string{certain}},
		"unsure":  {missedRecords{{From: 4, To: 5, May: true}}, []string{unsure}},
		"both":    {missedRecords{{From: 1, To: 2}, {From: 4, To: 5, May: true}}, []string{certain, unsure}},
	} {
		got := (&Followed{without: tc.without}).missing(ReanchorInputs{FirstSeq: 7})
		for _, sentence := range []string{certain, unsure} {
			if want := slices.Contains(tc.says, sentence); strings.Contains(got, sentence) != want {
				t.Errorf("%s: %q, want %q in it: %v", name, got, sentence, want)
			}
		}
	}
}
