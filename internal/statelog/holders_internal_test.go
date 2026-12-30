package statelog

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// A NODE IS LEFT OUT OF THOSE WHO MAY HOLD A LOST RECORD ONLY WHERE THE LOG PROVES THAT IT LACKS IT, and each record has
// its own names: a node of a later generation that was opened from an older backup holds nothing of it, and one of an
// earlier generation can hold it still.
//
// Mutations: go by the generation's number; leave out a node whose generation's record is gone, or whose row can't be read;
// count one that holds nothing; take a record of the same number for the lost one; count what stands on the log.
func TestWhoMayHoldALostRecord(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	before, since := live.Add(-24*time.Hour), live.Add(24*time.Hour)
	at := func(created time.Time, gen uint32, seq uint64) HeldRecord {
		return HeldRecord{StreamCreatedAt: created, Generation: gen, Seq: seq, StoredAt: created.Add(time.Duration(seq) * time.Second)}
	}
	// Generation 1 was opened over record 6 of generation 0, which the log had lost from 5 on; 2 from a backup that ended at
	// 3; 3 over the rows of 1; the record of 4 is gone; 5 says no rows; 7 was opened over another tail of generation 0.
	lost := ReanchoredRows{Opened: 1, Held: at(live, 0, 6), Restored: true, Lacked: 5, Seq: 5, StoredAt: live.Add(time.Hour)}
	alone := lost
	alone.Lacked = 6
	older := ReanchoredRows{Opened: 2, Held: at(live, 0, 3), Restored: true, Seq: 8}
	lines := openedLines{live: live, of: map[uint32]openedLine{
		1: {Opener{Generation: 1, Seq: 5, StoredAt: lost.StoredAt}, []ReanchoredRows{lost}},
		2: {rows: []ReanchoredRows{older, lost}},
		3: {rows: []ReanchoredRows{{Opened: 3, From: 1, Held: at(live, 1, 9)}, lost}},
		5: {},
		6: {rows: []ReanchoredRows{{Opened: 6, From: 2, Held: at(live, 2, 12)}, older, lost}},
		7: {rows: []ReanchoredRows{{Opened: 7, Held: HeldRecord{StreamCreatedAt: live, Seq: 7, StoredAt: live.Add(time.Minute)}}}},
	}}
	deleted := ReanchoredRows{Opened: 1, Held: at(before, 0, 6)}
	anew := openedLines{live: live, of: map[uint32]openedLine{1: {rows: []ReanchoredRows{deleted}}}}
	onLog := func(_ context.Context, held HeldRecord) (bool, error) { return held.Seq == 8, nil }
	for name, tc := range map[string]struct {
		row   RegisterRow
		lost  ReanchoredRows
		lines openedLines
		keeps keeping
	}{
		"in the generation that was opened over it":   {RegisterRow{Held: at(live, 1, 7)}, lost, lines, keepsIt},
		"by the record that opened that generation":   {RegisterRow{Held: at(live, 1, 7), Opener: Opener{Seq: 5, StoredAt: lost.StoredAt}}, lost, lines, keepsIt},
		"by another record of that generation":        {RegisterRow{Held: at(live, 1, 7), Opener: Opener{Seq: 6, StoredAt: lost.StoredAt}}, lost, lines, mayKeep},
		"in one opened over that one's rows":          {RegisterRow{Held: at(live, 3, 11)}, lost, lines, keepsIt},
		"in a later one, opened from an older backup": {RegisterRow{Held: at(live, 2, 9)}, lost, lines, keepsNot},
		"in one opened over that one's":               {RegisterRow{Held: at(live, 6, 14)}, lost, lines, keepsNot},
		"in one whose record is gone":                 {RegisterRow{Held: at(live, 4, 12)}, lost, lines, mayKeep},
		"in one that says nothing of its rows":        {RegisterRow{Held: at(live, 5, 13)}, lost, lines, mayKeep},
		"in one opened over a tail that the log lost": {RegisterRow{Held: at(live, 7, 15)}, lost, lines, mayKeep},
		"at the very record":                          {RegisterRow{Held: at(live, 0, 6)}, lost, lines, keepsIt},
		"at another record of its number":             {RegisterRow{Held: HeldRecord{StreamCreatedAt: live, Seq: 6, StoredAt: live.Add(time.Minute)}}, lost, lines, mayKeep},
		"at another record of its number, and nothing before it was lost": {
			RegisterRow{Held: HeldRecord{StreamCreatedAt: live, Seq: 6, StoredAt: live.Add(time.Minute)}}, alone, lines, keepsNot},
		"past the number of the only one lost": {RegisterRow{Held: at(live, 0, 7)}, alone, lines, mayKeep},
		"at its number, and nobody knows when that was stored": {RegisterRow{Held: HeldRecord{StreamCreatedAt: live, Seq: 6}},
			alone, lines, mayKeep},
		"between where the loss begins and the record": {RegisterRow{Held: at(live, 0, 5)}, lost, lines, mayKeep},
		"below where the loss begins":                  {RegisterRow{Held: at(live, 0, 4)}, lost, lines, keepsNot},
		"past it, at a record that the log holds":      {RegisterRow{Held: at(live, 0, 8)}, lost, lines, keepsNot},
		"at nothing":                                        {RegisterRow{Held: HeldRecord{StreamCreatedAt: live}}, lost, lines, keepsNot},
		"with a row that can't be read":                     {RegisterRow{Unread: true}, lost, lines, mayKeep},
		"with a row that names no log":                      {RegisterRow{Held: HeldRecord{Generation: 1, Seq: 7}}, lost, lines, mayKeep},
		"in an earlier generation than the record's":        {RegisterRow{Held: at(live, 0, 9)}, ReanchoredRows{Opened: 2, From: 1, Held: at(live, 1, 7)}, lines, keepsNot},
		"on a log deleted before the record's":              {RegisterRow{Held: at(before, 3, 40)}, lost, lines, keepsNot},
		"on a log built again since, by no reanchor":        {RegisterRow{Held: at(live, 0, 4)}, deleted, anew, keepsNot},
		"on a log built again since, with the older rows":   {RegisterRow{Held: at(live, 1, 4)}, deleted, anew, keepsIt},
		"on the deleted log, at the very record":            {RegisterRow{Held: at(before, 0, 6)}, deleted, anew, keepsIt},
		"on another log than the one that is there now":     {RegisterRow{Held: at(since, 0, 4)}, deleted, anew, mayKeep},
		"on a log built again since, its generation's gone": {RegisterRow{Held: at(live, 2, 4)}, deleted, anew, mayKeep},
	} {
		keeps, err := tc.row.keeps(t.Context(), tc.lost, tc.lines, onLog)
		if err != nil || keeps != tc.keeps {
			t.Errorf("a node %s: %d (%v), want %d", name, keeps, err, tc.keeps)
		}
	}
	broken := errors.New("the log didn't answer")
	if _, err := lostRecords(t.Context(), []ReanchoredRows{lost}, []RegisterRow{{Node: "b", Held: at(live, 0, 7)}}, lines,
		func(context.Context, HeldRecord) (bool, error) { return false, broken }); !errors.Is(err, broken) {
		t.Errorf("a log that can't be read is answered with %v, want its error", err)
	}
	found, err := lostRecords(t.Context(), []ReanchoredRows{lost, deleted}, []RegisterRow{{Node: "a", Held: at(live, 1, 7)},
		{Node: "b", Held: at(live, 2, 9)}, {Node: "c", Unread: true}}, lines, onLog)
	if err != nil || len(found) != 2 || len(found[0].Holders) != 2 || found[0].Holders[0].Node != "a" || !found[0].Holders[0].Proven ||
		found[0].Holders[1].Node != "c" || found[0].Holders[1].Proven {
		t.Errorf("who holds each of two records: %+v (%v), want a proven and c unread for the first", found, err)
	}
}

// TWO NODES THAT LACK DIFFERENT RECORDS SEND THEIR OPERATOR TO THE SAME ONE, since who holds most goes by what the newest
// generation was opened over. Were each to go by what it lacks itself, a would name b, and b would name a.
//
// Mutation: go by what the node asked lacks.
func TestTwoNodesThatLackDifferentRecordsNameTheSameOne(t *testing.T) {
	t.Parallel()
	of := func(seq uint64, node string) LostRecord {
		return LostRecord{Held: HeldRecord{Seq: seq}, Holders: []LostHolder{{RegisterRow: RegisterRow{Node: node}, Proven: true}}}
	}
	kept := []LostRecord{of(6, "a"), of(4, "b")}
	for asked, lacks := range map[string]LostRecord{"a": kept[1], "b": kept[0]} {
		in := ReanchorInputs{Node: asked, Kept: kept, Followed: &Followed{Held: []LostRecord{lacks}}}
		other := map[string]string{"a": "b", "b": "a"}[asked]
		if most := in.keepMost([]string{other}); len(most) != 1 || most[0] != "a" {
			t.Errorf("asked on %s, %q hold most, want a alone, which holds the newest record", asked, most)
		}
	}
}

// A NODE BEHIND A LATER GENERATION SAYS WHAT ITS OWN ROWS END AT where the log lost that and the other's rows lack it, or may.
// Where they hold it, or both stand in one generation, the other one simply holds more.
//
// Mutations: say it whatever the other holds; say a loss where nobody can tell; say it within one generation; take what a trim
// may have removed for lost.
func TestANodeSentToALaterGenerationNamesItsOwnTail(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tail := HeldRecord{StreamCreatedAt: live, Generation: 1, Seq: 6, StoredAt: live.Add(time.Minute)}
	by := func(proven bool) []LostHolder {
		return []LostHolder{{RegisterRow: RegisterRow{Node: "node-b"}, Proven: proven}}
	}
	const more, sure, may = `"node-b" holds more than this node`, "which the log lost and those rows lack. Each way loses something",
		"nobody can tell whether those rows hold it. Each way may lose something"
	for name, tc := range map[string]struct {
		own   *LostRecord
		gen   uint32 // node-b's
		first uint64
		says  string
	}{
		"the log holds its last record":               {nil, 2, 1, more},
		"the other's rows hold it":                    {&LostRecord{Held: tail, Holders: by(true)}, 2, 1, more},
		"the other's rows lack it":                    {&LostRecord{Held: tail}, 2, 1, sure},
		"nobody can tell":                             {&LostRecord{Held: tail, Holders: by(false)}, 2, 1, may},
		"they lack it, or a trim took it":             {&LostRecord{Held: tail}, 2, 7, may},
		"the other is further in the same generation": {&LostRecord{Held: tail, Holders: by(false)}, 1, 1, more},
	} {
		peer := GivenUp{Node: "node-b", Generation: tc.gen, Seq: 9, StoredAt: live.Add(time.Hour)}
		in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: live, KeyedTo: live,
			Generation: 1, Position: 6, FirstSeq: tc.first, LastSeq: 5, RegisterReadable: true, OwnTail: tc.own,
			Running: []SeenPeer{{Node: "node-b", NodeSeen: NodeSeen{Live: true}}}, Peers: []PeerStanding{{GivenUp: peer, Live: true}}}
		if tc.gen == in.Generation {
			in.Ahead = []AheadPeer{{GivenUp: peer, Held: HeldUntold}}
		}
		err := in.apart()
		if err == nil || !strings.Contains(err.Error(), tc.says) || tc.says != more && !strings.Contains(err.Error(), tail.String()) {
			t.Errorf("where %s: %v, want it to say %q", name, err, tc.says)
		}
	}
}

// WHAT GOES WITH A LOST RECORD IS COUNTED FROM WHERE THE LOG PARTED FROM ITS ROWS, by the instants the records were stored at, and
// isn't known where a trim took that place, or where the record was of another log.
//
// Mutations: count from the first data record they lacked alone; count that record alone; count from the log's first record after a
// trim; stop at a place that was erased; take another log's records for this one's.
func TestALossIsCountedFromWhereTheLogParted(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	was := func(seq uint64) time.Time { return live.Add(time.Duration(seq) * time.Second) }
	// The log holds the records before parted as they were, and later ones from there on.
	log := func(first, parted, last uint64, erased ...uint64) placesLog {
		holds := map[uint64]time.Time{}
		for seq := first; seq <= last; seq++ {
			if holds[seq] = was(seq); seq >= parted {
				holds[seq] = was(seq).Add(time.Hour)
			}
		}
		for _, seq := range erased {
			delete(holds, seq)
		}
		return placesLog{holds: holds}
	}
	for name, tc := range map[string]struct {
		log         placesLog
		first, last uint64
		created     time.Time
		lacked      uint64
		want        uint64
		says        string
	}{
		"the last one alone":                  {log(1, 7, 6), 1, 6, live, 7, 1, "record 7 of generation 0"},
		"six, and nothing written since":      {log(1, 2, 1), 1, 1, live, 2, 6, "6 records up to record 7 of generation 0"},
		"six, with a barrier written over it": {log(1, 2, 9), 1, 9, live, 5, 6, "6 records up to record 7"},
		"all seven":                           {log(1, 1, 0), 1, 0, live, 0, 7, "7 records up to record 7"},
		"the place before it was erased":      {log(1, 4, 9, 2, 3, 5), 1, 9, live, 0, 6, "6 records up to record 7"},
		"a broker's clock that went back":     {log(1, 9, 8), 1, 8, live, 3, 5, "5 records up to record 7"},
		"a trim took what is older":           {log(3, 5, 9), 3, 9, live, 0, 3, "3 records up to record 7"},
		"a trim took where they parted":       {log(4, 2, 9), 4, 9, live, 4, 0, "what the log lost up to record 7 of generation 0"},
		"a log built again":                   {log(1, 1, 9), 1, 9, live.Add(-time.Hour), 0, 0, "how many records that is isn't known"},
	} {
		held := HeldRecord{StreamCreatedAt: tc.created, Seq: 7, StoredAt: was(7)}
		in := ReanchorInputs{StreamCreatedAt: live, FirstSeq: tc.first, LastSeq: tc.last}
		got, err := ReanchoredRows{Held: held, Lacked: tc.lacked}.lostOff(t.Context(), tc.log, in)
		if err != nil || got != tc.want {
			t.Errorf("%s: %d records (%v), want %d", name, got, err, tc.want)
		}
		if said := (LostRecord{Held: held, Records: got}).String(); !strings.Contains(said, tc.says) {
			t.Errorf("%s: it says %q, want %q in it", name, said, tc.says)
		}
	}
}
