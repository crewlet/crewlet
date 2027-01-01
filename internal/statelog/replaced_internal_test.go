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

// ROWS OF A DELETED LOG WENT THROUGH NO REANCHOR OF THIS ONE: a generation opened over them has an older number beside it that is
// another log's, or a loser's here, and what that was opened over isn't theirs. Of this log's own rows each is followed down.
//
// Mutation: go on below a deleted log's rows.
func TestRowsOfADeletedLogWentThroughNoneOfThisOnes(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	held := func(created time.Time, gen uint32) HeldRecord {
		return HeldRecord{StreamCreatedAt: created, Generation: gen, Seq: 7, StoredAt: created.Add(time.Hour)}
	}
	first := ReanchoredRows{Opened: 1, Held: held(live, 0)}
	for name, tc := range map[string]struct {
		over HeldRecord
		want []uint32
	}{
		"over this log's":    {over: held(live, 1), want: []uint32{2, 1}},
		"over a deleted one": {over: held(live.Add(-time.Hour*48), 1), want: []uint32{2}},
	} {
		if went := wentThrough([]ReanchoredRows{{Opened: 2, From: 1, Held: tc.over}, first}, 2, live); !slices.Equal(went, tc.want) {
			t.Errorf("%s: rows at generation 2 went through %d, want %d", name, went, tc.want)
		}
	}
}

// A NODE THAT HOLDS WHAT THE LOG LOST ISN'T PASSED, in whatever generation it stands: no reanchor goes past it while it
// runs. One that is evicted, or whose row nobody read, isn't counted among those: the question names it.
//
// Mutations: count only peers that a trim makes fuller; count the evicted, or the unread.
func TestWhoHoldsWhatTheLogLostIsNotPassed(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	record := HeldRecord{StreamCreatedAt: live, Seq: 4, StoredAt: live.Add(4 * time.Second)}
	rows := []ReanchoredRows{{Opened: 1, Held: record, Restored: true, Seq: 4}}
	stands := func(gen uint32) HeldRecord { return HeldRecord{StreamCreatedAt: live, Generation: gen, Seq: 4} }
	for name, tc := range map[string]struct {
		holders []LostHolder
		passes  []string
	}{
		"in an earlier generation": {[]LostHolder{{RegisterRow: RegisterRow{Node: "b", Held: stands(1)}, Proven: true}}, []string{"b"}},
		"in a later one":           {[]LostHolder{{RegisterRow: RegisterRow{Node: "b", Held: stands(3)}, Proven: true}}, []string{"b"}},
		"evicted":                  {[]LostHolder{{RegisterRow: RegisterRow{Node: "b", Held: stands(1), Evicted: true}, Proven: true}}, nil},
		"its row isn't read":       {[]LostHolder{{RegisterRow: RegisterRow{Node: "b", Unread: true}}}, nil},
		"nobody":                   {nil, nil},
	} {
		in := ReanchorInputs{Node: "a", ClaimsIdentity: true, StreamCreatedAt: live, KeyedTo: live, FirstSeq: 1, LastSeq: 5,
			Followed: &Followed{Opener: Opener{Generation: 2, Seq: 5}, Rows: rows, Lost: rows,
				Held: []LostRecord{{Held: record, Holders: tc.holders}}}}
		if got := in.Passes(); !slices.Equal(got, tc.passes) {
			t.Errorf("%s: it goes past %q, want %q", name, got, tc.passes)
		}
	}
}

// WHOEVER MAY HOLD IT IS NAMED WITH THE STEP THAT BRINGS IT BACK, by whether it runs and whether it's evicted: nobody is told to
// start a node that runs, nor to go on with rows that the fleet evicted.
//
// Mutations: take an evicted node that runs for one that doesn't, or for one that isn't evicted; say of any that runs, or of one that
// doesn't, that the log shows more than its row; don't say it.
func TestAHolderIsNamedWithTheStepThatFitsIt(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	record := HeldRecord{StreamCreatedAt: live, Seq: 4, StoredAt: live.Add(4 * time.Second)}
	const start, readmit, later = "start it FIRST", "readmit b", "it may hold more than its row in the positions register says. Re-run in a minute, before you give a " +
		"flag: its row is newer then. If the answer is still this one, its row won't say more"
	for name, tc := range map[string]struct {
		evicted, runs, seen bool
		says, never         []string
	}{
		"it runs": {runs: true, never: []string{start, readmit, later}},
		"it runs, and the log shows more than its row": {runs: true, seen: true, says: []string{`"b" runs`, later},
			never: []string{start, readmit}},
		"it doesn't run, and the log shows more than its row": {seen: true, says: []string{start}, never: []string{readmit, later}},
		"it doesn't run":    {says: []string{start}, never: []string{readmit}},
		"evicted, and runs": {evicted: true, runs: true, says: []string{"Evicted and running", readmit}, never: []string{start}},
		"evicted, and doesn't run": {evicted: true, says: []string{"is evicted", start, readmit},
			never: []string{"Evicted and running"}},
	} {
		row := RegisterRow{Node: "b", Held: HeldRecord{StreamCreatedAt: live, Generation: 1, Seq: 4}, Evicted: tc.evicted, Runs: tc.runs}
		if tc.seen {
			row.Seen = HeldRecord{StreamCreatedAt: live, Generation: 2, Seq: 5, StoredAt: live.Add(5 * time.Second)}
		}
		f := &Followed{Opener: Opener{Generation: 2, Seq: 5},
			Held: []LostRecord{{Held: record, Records: 1, Holders: []LostHolder{{RegisterRow: row, Proven: true}}}}}
		said := f.held(ReanchorInputs{Node: "a", ClaimsIdentity: true, StreamCreatedAt: live, KeyedTo: live, FirstSeq: 1, LastSeq: 5,
			RegisterReadable: true, Others: []RegisterRow{row}, Followed: f})
		for _, part := range append([]string{`"b" may still hold`}, tc.says...) {
			if !strings.Contains(said, part) {
				t.Errorf("%s: the answer doesn't say %q: %s", name, part, said)
			}
		}
		for _, part := range tc.never {
			if strings.Contains(said, part) {
				t.Errorf("%s: the answer says %q: %s", name, part, said)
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
