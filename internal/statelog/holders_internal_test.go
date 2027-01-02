package statelog

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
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
		1: {opener: Opener{Generation: 1, Seq: 5, StoredAt: lost.StoredAt}, rows: []ReanchoredRows{lost}},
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
		"where it's seen after an older row":                {RegisterRow{Held: at(live, 0, 4), Seen: at(live, 1, 7)}, lost, lines, keepsIt},
		"where it stopped behind its record":                {RegisterRow{Held: at(live, 0, 6), Seen: at(live, 2, 9)}, lost, lines, keepsIt},
		"with a row that can't be read":                     {RegisterRow{Unread: true}, lost, lines, mayKeep},
		"with a row that names no log":                      {RegisterRow{Held: HeldRecord{Generation: 1, Seq: 7}}, lost, lines, mayKeep},
		"in an earlier generation than the record's":        {RegisterRow{Held: at(live, 0, 9)}, ReanchoredRows{Opened: 2, From: 1, Held: at(live, 1, 7)}, lines, keepsNot},
		"on a log deleted before the record's":              {RegisterRow{Held: at(before, 3, 40)}, lost, lines, keepsNot},
		"on a log built again since, by no reanchor":        {RegisterRow{Held: at(live, 0, 4)}, deleted, anew, keepsNot},
		"on a log built again since, with the older rows":   {RegisterRow{Held: at(live, 1, 4)}, deleted, anew, keepsIt},
		"on the deleted log, at the very record":            {RegisterRow{Held: at(before, 0, 6)}, deleted, anew, keepsIt},
		"on another log than the one that is there now":     {RegisterRow{Held: at(since, 0, 4)}, deleted, anew, mayKeep},
		"on a log built again since, its generation's gone": {RegisterRow{Held: at(live, 2, 4)}, deleted, anew, mayKeep},
		"on the deleted log, below the record":              {RegisterRow{Held: at(before, 0, 5)}, deleted, anew, keepsNot},
		"damaged, and it last read below the record":        {RegisterRow{Held: at(before, 0, 5), Unplaced: true}, deleted, anew, mayKeep},
		"damaged, and it last read below the loss":          {RegisterRow{Held: at(live, 0, 4), Unplaced: true}, lost, lines, keepsNot},
		"damaged, and nothing says what it had read":        {RegisterRow{Unplaced: true}, lost, lines, mayKeep},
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
// may have removed for lost; compare a deleted log's numbers with where the live one begins.
func TestANodeSentToALaterGenerationNamesItsOwnTail(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tail := HeldRecord{StreamCreatedAt: live, Generation: 1, Seq: 6, StoredAt: live.Add(time.Minute)}
	gone := tail
	gone.StreamCreatedAt = live.Add(-time.Hour)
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
		"it is a deleted log's, wherever this begins": {&LostRecord{Held: gone}, 2, 7, sure},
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

// OF TWO EVICTED NODES EACH IS NAMED WITH ITS OWN WAY: behind a trim's floor these rows readmit only the one of which the log still
// holds a word. The same goes for two that read on after their evictions.
//
// Mutations: let one decide for all; send all to another node; name a new data node though the log lost its beginning; say it again
// where it's said already.
func TestEachEvictedNodeIsReadmittedWhereThatLands(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	held := HeldRecord{StreamCreatedAt: live, Generation: 1, Seq: 9, StoredAt: live.Add(time.Hour)}
	row := func(node string, runs bool) RegisterRow {
		return RegisterRow{Node: node, Held: held, Evicted: true, Runs: runs}
	}
	counted := map[string]error{"node-b": nil, "node-c": nil} // each readmission is allowed as it stands
	for name, tc := range map[string]struct {
		runs  bool
		first uint64
		here  string
	}{
		"they run":      {true, 1, "readmit it here (`crewlet retention readmit node-b -confirm node-b`), and re-run."},
		"they are away": {false, 1, "and readmit it (`crewlet retention readmit node-b -confirm node-b`), and re-run."},
	} {
		rows := []RegisterRow{row("node-b", tc.runs), row("node-c", tc.runs)}
		lost := LostRecord{Held: held, Holders: []LostHolder{{RegisterRow: rows[0]}, {RegisterRow: rows[1]}}}
		in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: live, KeyedTo: live, Generation: 1,
			Position: 6, FirstSeq: tc.first, LastSeq: 20, RegisterReadable: true, Others: rows, ReanchoredPeers: []string{"node-d"},
			Gated: []string{"node-b"}, Trim: TrimmedAt{Known: true, Generation: 1, Floor: 8}, Readmits: counted}
		if !in.belowFloor() || !in.evicts("node-b") || in.evicts("node-c") {
			t.Fatalf("the premise: below the floor %v, a gate of node-b lands %v, of node-c %v", in.belowFloor(), in.evicts("node-b"), in.evicts("node-c"))
		}
		f := &Followed{Generation: 1, Lost: []ReanchoredRows{{Held: held}}, Held: []LostRecord{lost}}
		said := f.held(in)
		for _, want := range []string{tc.here, "(`crewlet retention readmit node-c -confirm node-c`) on another node that isn't evicted"} {
			if !strings.Contains(said, want) {
				t.Errorf("where %s: %s, want it to say %q", name, said, want)
			}
		}
	}
	ahead := []AheadPeer{{GivenUp: GivenUp{Node: "node-b", Generation: 1, Seq: 9, StoredAt: held.StoredAt}, Held: HeldUntold},
		{GivenUp: GivenUp{Node: "node-c", Generation: 1, Seq: 9, StoredAt: held.StoredAt}, Held: HeldUntold}}
	for first, none := range map[uint64]string{1: "start a data node under another id", 5: "run the verb on it all the same"} {
		in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: live, KeyedTo: live, Generation: 1,
			Position: 6, FirstSeq: first, LastSeq: 20, RegisterReadable: true, Others: []RegisterRow{row("node-b", true), row("node-c", true)},
			Ahead: ahead, ReanchoredPeers: []string{"node-d"}, Gated: []string{"node-b"}, Trim: TrimmedAt{Known: true, Generation: 1, Floor: 8},
			Readmits: counted}
		once := in.evictedBefore(refuseReanchor("node-b holds more"))
		said := once.Error()
		// As where the same answer asks for the discard flag because of what the two hold.
		if twice := in.evictedBefore(once, "node-b", "node-c").Error(); twice != said {
			t.Errorf("where the log begins at %d what is said of the two is said again: %s", first, twice)
		}
		for _, want := range []string{`"node-b" is evicted, but nothing shows that this covers all it has read`, "stop it and evict it again", `"node-c" is evicted, but nothing shows that this covers all it has read`,
			"follows the log, which this one doesn't. If there's none, " + none, "stop it and re-run with the force flag"} {
			if !strings.Contains(said, want) {
				t.Errorf("where the log begins at %d: %s, want it to say %q", first, said, want)
			}
		}
	}
}

// WHAT ANOTHER NODE'S ROWS LACK OF THESE IS SURE ONLY WHERE SOMETHING SHOWS IT: a node without a row in the register, which the log
// alone shows, may hold the record.
//
// Mutations: be sure of a node nobody has a row of; of one that may hold it; of a record that a trim can have taken.
func TestOnlyALossThatIsShownIsSure(t *testing.T) {
	t.Parallel()
	held := HeldRecord{StreamCreatedAt: time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC), Generation: 1, Seq: 9}
	holds := func(proven bool) []LostHolder {
		return []LostHolder{{RegisterRow: RegisterRow{Node: "node-b"}, Proven: proven}}
	}
	at := func(gen uint32) []PeerStanding {
		return []PeerStanding{{GivenUp: GivenUp{Node: "node-b", Generation: gen}}}
	}
	for name, tc := range map[string]struct {
		peers       []PeerStanding
		holders     []LostHolder
		first       uint64
		lacks, sure bool
	}{
		"its rows are of a later generation, without it": {at(2), nil, 1, true, true},
		"nobody has a row of it":                         {nil, nil, 1, true, false},
		"it may hold it":                                 {at(2), holds(false), 1, true, false},
		"a trim can have taken it":                       {at(2), nil, 10, true, false},
		"it holds it":                                    {at(2), holds(true), 1, false, false},
		"its rows are of this generation":                {at(1), nil, 1, false, false},
	} {
		in := ReanchorInputs{Node: "node-a", StreamCreatedAt: held.StreamCreatedAt, Generation: 1, FirstSeq: tc.first,
			ReanchoredPeers: []string{"node-b"}, Peers: tc.peers,
			OwnTail: &LostRecord{Held: held, Holders: tc.holders}}
		if own, sure := in.tailLostTo("node-b"); (own != nil) != tc.lacks || sure != tc.sure {
			t.Errorf("where %s: lost %v, for sure %v, want %v and %v", name, own != nil, sure, tc.lacks, tc.sure)
		}
		// A snapshot that either of two can give is no surer than the less sure of them. Mutation: be sure by one of them.
		if own, sure := in.tailBeside([]string{"node-b", "node-without-a-row"}); (own != nil) != tc.lacks || sure {
			t.Errorf("where %s, and beside a node without a row: lost %v, for sure %v, want %v and not sure", name, own != nil, sure, tc.lacks)
		}
		// WHO GOES ON FROM THESE ROWS IS TOLD THE SAME OF THE OTHER WAY. Mutations: say nothing where it isn't sure; say it for sure;
		// say nothing of one whose row is of this generation.
		in.AfterEviction = VoidedBy{Uncounted: true}
		want, lacks, sure := "", tc.lacks, tc.sure
		if len(tc.peers) > 0 && tc.peers[0].Generation == 1 {
			lacks, sure = true, true // it re-anchored, and its row is of this generation again, as with a new database: it isn't among the holders
		}
		if lacks {
			want = "which then may give up "
			if sure {
				want = "which then gives up "
			}
		}
		if said := in.instead([]string{"node-b"}); strings.Contains(said, "re-anchor on") != (want != "") || !strings.Contains(said, want) {
			t.Errorf("where %s, the other way is told as %q, want %q", name, said, want)
		}
		// Beside another record that it surely lacks, each is told as sure as it is. Mutations: tell both as sure; leave the second out.
		other := LostRecord{Held: HeldRecord{StreamCreatedAt: held.StreamCreatedAt, Generation: 1, Seq: 5},
			Holders: []LostHolder{{RegisterRow: RegisterRow{Node: "node-a"}, Proven: true}}}
		in.Kept, want = []LostRecord{other}, "which then gives up "+other.String()+"."
		switch {
		case lacks && sure:
			want = "which then gives up " + lostSaid([]LostRecord{other, *in.OwnTail}) + "."
		case lacks:
			want += " It may also give up " + in.OwnTail.String() + "."
		}
		if said := in.instead([]string{"node-b"}); !strings.HasSuffix(said, want) {
			t.Errorf("where %s, and it lacks another one: told as %q, want %q", name, said, want)
		}
	}
}

// A NODE THAT IS EVICTED SAYS SO BEFORE ANYTHING ELSE, and who readmits it: whoever follows an answer that has it evict another node
// first has two that are. Nothing is said where its rows needn't be readmitted, or where the rest says how.
//
// Mutations: say it last; say it twice; send to a node whose readmission doesn't count; say it of one that isn't evicted; of a log that is
// followed, or that another node serves to it; of one that only gives up what its own database asks about; send to an empty node that
// can't read on; to one that is evicted as well; to the force flag where that is refused; to a readmission that is refused, or to one
// without the flag it takes; leave out the force flag of the verb beside a refused one.
func TestAnEvictedNodeIsToldFirstWhoReadmitsIt(t *testing.T) {
	t.Parallel()
	live := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)
	const readmits = "`crewlet retention readmit node-a -confirm node-a`"
	peer := func(node string, serves, evicts, runs bool) PeerStanding {
		return PeerStanding{GivenUp: GivenUp{Node: node}, Serves: serves, Evicts: evicts, Runs: runs}
	}
	out := func(p PeerStanding) PeerStanding { p.Evicted = true; return p }
	back := &ReadmissionRefusal{NodeID: "node-a", Domain: "probe", Published: true, Seq: 9, Generation: 1, Bound: ReadmissionBound{Domain: "probe", Generation: 2, First: 1}}
	below := &ReadmissionRefusal{NodeID: "node-a", Domain: "probe", Published: true, Seq: 9, Generation: 1,
		Bound: ReadmissionBound{Domain: "probe", Generation: 1, Floor: 12, First: 11}}
	for name, tc := range map[string]struct {
		alters func(*ReanchorInputs)
		says   string // "" where nothing is said
	}{
		"one that runs readmits it": {func(in *ReanchorInputs) {
			in.Peers = []PeerStanding{peer("node-b", false, false, true), peer("node-c", false, true, true), peer("node-d", false, true, false)}
		}, `readmit it FIRST on "node-c" (` + readmits + "), and ask here again"},
		"so does one that serves the log": {func(in *ReanchorInputs) { in.Peers = []PeerStanding{peer("node-c", true, false, true)} }, `FIRST on "node-c" (`},
		"one has to be started for it": {func(in *ReanchorInputs) {
			in.Peers = []PeerStanding{peer("node-c", false, true, false), peer("node-d", true, false, false)}
		}, `start "node-c" or "node-d" and readmit it there FIRST (` + readmits},
		"nobody is known to": {func(*ReanchorInputs) {}, "The register shows no such node. If there's none, start a data node under another id"},
		"nor can a new one": {func(in *ReanchorInputs) { in.FirstSeq = 4 },
			"The register shows no such node. If there's none, the force flag takes them on all the same"},
		"nor does the flag": {func(in *ReanchorInputs) {
			in.FirstSeq, in.Elsewhere = 4, []ReanchoredElsewhere{{Stream: "OTHER", Peer: "node-c"}}
		}, "The register shows no such node. An empty node can't follow a log without its beginning. Keep a copy of this node's database and of the `-wal` file beside it before anything else"},
		"one that is evicted too can't": {func(in *ReanchorInputs) {
			in.Peers = []PeerStanding{out(peer("node-b", true, false, true)), out(peer("node-c", true, false, false)), peer("node-d", false, true, false)}
		}, `start "node-d" and readmit it there FIRST (`},
		"all that serve it are": {func(in *ReanchorInputs) {
			in.Peers = []PeerStanding{out(peer("node-b", true, false, true)), out(peer("node-c", true, false, false))}
		}, "The register shows no such node. If there's none, start a data node under another id"},
		"the flag wouldn't go through on this log": {func(in *ReanchorInputs) {
			in.FirstSeq, in.LastSeq, in.ReadBefore = 4, 20, &HeldRecord{StreamCreatedAt: live, Generation: 1, Seq: 12}
		}, "The register shows no such node. An empty node can't follow a log without its beginning. Keep a copy of this node's database and of the `-wal` file beside it before anything else"},
		"its readmission takes the flag": {func(in *ReanchorInputs) {
			in.Peers, in.Readmits = []PeerStanding{peer("node-c", false, true, true)}, map[string]error{"node-a": back}
		}, "readmit it FIRST on \"node-c\" (`crewlet retention readmit node-a -confirm node-a -force`), and ask here again"},
		"its readmission is refused": {func(in *ReanchorInputs) {
			in.Peers, in.Readmits = []PeerStanding{peer("node-c", false, true, true)}, map[string]error{"node-a": below}
		}, "It can't go on from its rows: " + below.Tell() + ". It takes the snapshot of a node that has one to give by itself"},
		"so it is, and the flag goes past that": {func(in *ReanchorInputs) {
			in.FirstSeq, in.Readmits = 4, map[string]error{"node-a": below}
		}, "Keep a copy of its database and of the `-wal` file beside it before that. " + flagAlone},
		"it isn't evicted":   {func(in *ReanchorInputs) { in.OwnEvicted = false }, ""},
		"it follows the log": {func(in *ReanchorInputs) { in.LastSeq = 20 }, ""},
		"another node serves the log": {func(in *ReanchorInputs) {
			in.Generation, in.Position, in.ReadBefore = 0, 3, &HeldRecord{StreamCreatedAt: live, Seq: 12, StoredAt: live}
			in.Peers = []PeerStanding{{GivenUp: GivenUp{Node: "node-b", Seq: 5, StoredAt: live}, Live: true, Created: live, Runs: true,
				AsksNothing: true, Serves: true, Evicts: true, Reads: true, onLog: true}}
		}, ""},
		"it asks about its own database's loss": {func(in *ReanchorInputs) { in.KeyedTo, in.Followed = time.Time{}, &Followed{Generation: 1} }, ""},
	} {
		in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: live, KeyedTo: live, Generation: 1,
			Position: 9, FirstSeq: 1, LastSeq: 5, RegisterReadable: true, OwnEvicted: true, Readmits: map[string]error{"node-a": nil}}
		tc.alters(&in)
		const rest = `Evict "node-b" here`
		fault := errors.New("the broker is gone")
		refused := in.told(refuseReanchor(rest))
		said, _ := Tell(refused)
		if !errors.Is(refused, ErrReanchorRefused) || said == "" || !strings.HasPrefix(refused.Error(), said) || !errors.Is(in.told(fault), fault) {
			t.Errorf("where %s it loses what the refusal stands on: %v", name, refused)
		}
		if tc.says == "" {
			if !strings.HasPrefix(said, rest) || in.OutFirst() != "" {
				t.Errorf("where %s it says %q, want nothing of an eviction", name, said)
			}
			continue
		}
		if !strings.HasPrefix(said, "This node is evicted, so no node applies what it writes") || !strings.Contains(said, tc.says) ||
			strings.Index(said, tc.says) > strings.Index(said, rest) {
			t.Errorf("where %s it says %q, want %q before %q", name, said, tc.says, rest)
		}
		if told := in.OutFirst("Readmit it first (" + readmits + ")"); told != "" {
			t.Errorf("where %s it says %q beside an answer that says how", name, told)
		}
	}
}

// WHATEVER ELSE AN EVICTED NODE IS TOLD, it hears that its rows keep it from a snapshot while nobody gave up all they hold, and what ends
// that. Once, where the answer says so itself.
//
// Mutations: say it only where the answer names no readmission; say it of rows that were given up; say it beside an answer that does.
func TestAnEvictedNodeIsToldWhatItKeepsBeforeEveryAnswer(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tail := HeldRecord{StreamCreatedAt: live, Seq: 9, StoredAt: live.Add(time.Minute)}
	const keeps, readmit = "adopts no snapshot by itself", "`crewlet retention readmit node-a -confirm node-a"
	for name, tc := range map[string]struct {
		gone    RowsGivenUp
		holders []LostHolder
		peers   []string
		shown   string
		want    bool
	}{
		"it read on, on a log that was restored":         {gone: RowsGivenUp{Since: true}, shown: "The log was restored", want: true},
		"it read on, and the answer names a readmission": {gone: RowsGivenUp{Since: true}, peers: []string{"node-b"}, shown: readmit, want: true},
		"it read on, and the answer says so itself":      {gone: RowsGivenUp{Since: true}, peers: []string{"node-b"}, shown: "To give that up, evict it once more"},
		"it read on, and the other one holds that": {gone: RowsGivenUp{Since: true}, peers: []string{"node-b"}, shown: readmit,
			holders: []LostHolder{{RegisterRow: RegisterRow{Node: "node-b"}, Proven: true}}},
		"its eviction gave all of it up": {gone: RowsGivenUp{Evicted: true}, shown: "The log was restored"},
	} {
		in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: live, KeyedTo: live, Position: 9, FirstSeq: 1,
			LastSeq: 5, RegisterReadable: true, OwnEvicted: true, ReanchoredPeers: tc.peers, TailGivenUp: tc.gone,
			OwnTail: &LostRecord{Held: tail, Holders: tc.holders}, Readmits: map[string]error{"node-a": nil},
			Peers: []PeerStanding{{GivenUp: GivenUp{Node: "node-b", Generation: 1, Seq: 5, StoredAt: live.Add(time.Hour)}, Live: true}}}
		if said := in.OutFirst(tc.shown); strings.Contains(said, keeps) != tc.want || tc.want && !strings.Contains(said, tail.String()) {
			t.Errorf("where %s it says %q before the answer, want it to say what it keeps: %v", name, said, tc.want)
		}
	}
}

// A TAIL THAT ONLY A TRIM TOOK KEEPS NO NODE FROM A SNAPSHOT, since whoever serves the log went through it: an evicted node isn't told to be
// evicted once more there, nor any that its rows keep it out. Where the log went on in a later generation its nodes are asked for it.
//
// Mutations: go by the tail alone; leave out a later generation; leave out what the log holds in its place.
func TestATailThatATrimTookKeepsNobodyOut(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		first uint64
		is    func(*ReanchorInputs)
		keeps bool
	}{
		"the log lost it":                                 {1, func(in *ReanchorInputs) { in.LastSeq = 5 }, true},
		"a trim took it":                                  {20, func(*ReanchorInputs) {}, false},
		"a trim took what stood in its place":             {20, func(in *ReanchorInputs) { in.Diverged = true }, true},
		"a trim took it, in a generation before this one": {20, func(in *ReanchorInputs) { in.Followed = &Followed{Opener: Opener{Generation: 1, Seq: 22}, More: true} }, true},
	} {
		in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: live, KeyedTo: live, Position: 9, FirstSeq: tc.first,
			LastSeq: 30, RegisterReadable: true, OwnEvicted: true, TailGivenUp: RowsGivenUp{Since: true}, Readmits: map[string]error{"node-a": nil},
			OwnTail: &LostRecord{Held: HeldRecord{StreamCreatedAt: live, Seq: 9, StoredAt: live.Add(time.Minute)}}}
		tc.is(&in)
		if said := in.OutFirst("its rows go on"); said == "" || strings.Contains(said, "adopts no snapshot by itself") != tc.keeps {
			t.Errorf("where %s an evicted node is told %q first, want its readmission, and that its rows keep it out: %v", name, said, tc.keeps)
		}
		if said := in.takesOver(); strings.Contains(said, "by itself only where") != tc.keeps {
			t.Errorf("where %s it's told %q of another's snapshot, want it to say that its rows keep it out: %v", name, said, tc.keeps)
		}
	}
}

// AN ANSWER THAT HAS THIS NODE TAKE A SNAPSHOT, and doesn't go into what its own rows hold, says that they can keep it out, and where that
// shows.
//
// Mutation, one for each answer: leave it out.
func TestAnAnswerThatSendsToASnapshotSaysThatItCanBeKeptOut(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	skips := SkippedRecords{Newest: &TailRecord{StoredAt: live}, Records: 1, Writers: []string{"node-b"}}
	opened := skips
	opened.Unstood = 2
	for name, asks := range map[string]func(ReanchorInputs) error{
		"the peer re-anchors this log too": func(in ReanchorInputs) error {
			in.Elsewhere = []ReanchoredElsewhere{{Stream: "PAGES", Peer: "node-b", Needs: true}}
			return in.splittingElsewhere()
		},
		"another one wrote in between": func(in ReanchorInputs) error { in.Skipped = skips; return in.skipping() },
		"and who opened it is unknown": func(in ReanchorInputs) error { in.Skipped = opened; return in.skipping() },
	} {
		err := asks(ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: live, KeyedTo: live, Position: 9,
			FirstSeq: 1, LastSeq: 30, RegisterReadable: true})
		if err == nil || !strings.Contains(err.Error(), "its snapshot") || strings.Count(err.Error(), unlessKept) != 1 {
			t.Errorf("where %s: %v, want it to say once that this node's rows can keep the snapshot out", name, err)
		}
	}
}

// NO GATE OF AN EVICTED NODE LANDS, though it runs, follows the log and has a snapshot to give. So nobody is told to evict another there.
// Nor on one that can't say where its rows are, which writes none.
//
// Mutations: take the last for any other; take an evicted node's gate for one that counts, on the live log or one built again; name whoever serves first.
func TestNoGateIsAskedOfAnEvictedNode(t *testing.T) {
	t.Parallel()
	live := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)
	peer := func(node string, of time.Time, evicted bool) PeerStanding {
		return PeerStanding{GivenUp: GivenUp{Node: node, Seq: 5, StoredAt: live}, Live: of.Equal(live), Created: live, Evicted: evicted,
			Runs: true, AsksNothing: true}
	}
	for name, of := range map[string]time.Time{"the live log": live, "a deleted one": live.Add(-time.Hour)} {
		in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: live, KeyedTo: live, FirstSeq: 1, LastSeq: 5}
		peers := []PeerStanding{peer("node-b", of, true), peer("node-c", of, false)}
		if err := in.Weigh(t.Context(), stoodLog{5: live}, peers, nil, nil); err != nil {
			t.Fatal(err)
		}
		if in.Peers[0].Evicts || !in.Peers[1].Evicts || in.Peers[0].Serves != in.Peers[1].Serves {
			t.Errorf("with rows of %s an evicted node is weighed as %+v beside %+v, want no gate of it to count, and all else alike", name,
				in.Peers[0], in.Peers[1])
		}
	}
	in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: live, KeyedTo: live, FirstSeq: 1, LastSeq: 5, Position: 5}
	for _, of := range []time.Time{live, live.Add(-time.Hour)} {
		damaged := peer("node-b", of, false)
		damaged.Unplaced, damaged.AsksNothing = true, false
		if err := in.Weigh(t.Context(), stoodLog{5: live}, []PeerStanding{damaged}, nil, nil); err != nil || in.Peers[0].Evicts || in.Peers[0].Serves {
			t.Errorf("one that can't say where its rows are, of the log made %s, is weighed as %+v (%v), want no gate and no snapshot of it", of, in.Peers, err)
		}
	}
	for _, tc := range []struct {
		peers []PeerStanding
		on    string
	}{
		{[]PeerStanding{peer("node-b", live, true), peer("node-c", live, false)}, `on node-c (`},
		{[]PeerStanding{peer("node-b", live, true)}, "on a node that isn't evicted and follows the log ("},
	} {
		if err := in.Weigh(t.Context(), stoodLog{5: live}, tc.peers, nil, nil); err != nil {
			t.Fatal(err)
		}
		if said, _ := Tell(in.beside([]string{"node-d"}, nil, "node-d holds more")); !strings.Contains(said, `evict "node-d" `+tc.on) {
			t.Errorf("beside %+v it says %q, want node-d evicted %q", tc.peers, said, tc.on)
		}
	}
}

// ON A LOG THAT WAS BUILT AGAIN a node keeps rows of the old one that nobody is known to have, and the answer beside a node that
// re-anchored the new one says so. Whoever is told that it takes that one's snapshot by itself waits for what never comes.
//
// Mutation: send it to the snapshot whatever its rows hold.
func TestANodeWithRowsOfADeletedLogIsToldThatItKeepsThem(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tail := HeldRecord{StreamCreatedAt: live.Add(-time.Hour), Seq: 6, StoredAt: live.Add(-time.Minute)}
	const adopts, keeps = "does so by itself", "doesn't adopt"
	for name, tc := range map[string]struct {
		holders []LostHolder
		gone    RowsGivenUp
		says    string
	}{
		"nobody has them":               {nil, RowsGivenUp{}, keeps},
		"nobody can tell":               {[]LostHolder{{RegisterRow: RegisterRow{Node: "node-b"}}}, RowsGivenUp{}, keeps},
		"the other has them":            {[]LostHolder{{RegisterRow: RegisterRow{Node: "node-b"}, Proven: true}}, RowsGivenUp{}, adopts},
		"somebody gave these rows up":   {nil, RowsGivenUp{By: []string{"node-b"}}, adopts},
		"an eviction of it is in force": {nil, RowsGivenUp{Evicted: true}, adopts},
	} {
		in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: live, KeyedTo: tail.StreamCreatedAt,
			Position: 6, FirstSeq: 1, LastSeq: 9, RegisterReadable: true, ReanchoredPeers: []string{"node-b"},
			OwnTail: &LostRecord{Held: tail, Holders: tc.holders}, TailGivenUp: tc.gone,
			Peers: []PeerStanding{{GivenUp: GivenUp{Node: "node-b", Generation: 1, Seq: 9, StoredAt: live.Add(time.Hour)}, Live: true}}}
		said := in.splittingPassed(ReanchorRecreated).Error()
		if kept := strings.Contains(said, keeps) && strings.Contains(said, tail.String()); kept != (tc.says == keeps) ||
			strings.Contains(said, adopts) == kept {
			t.Errorf("where %s: %s, want it to say %q", name, said, tc.says)
		}
	}
}

// EVERY ANSWER THAT NAMES A PEER'S SNAPSHOT TO THIS NODE asks first whether its rows keep it out, whichever branch gives it, and says to
// one that is evicted what ends that. Evicted means given up only for what it held by then.
//
// Mutations, one for each answer: name the snapshot there without asking; leave out what goes with it once that was given up.
func TestEveryAnswerThatNamesASnapshotSaysWhatKeepsThisNodeOut(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	passed := func(in ReanchorInputs, which ReanchorCase) error { return in.splittingPassed(which) }
	refused := func(in ReanchorInputs, _ ReanchorCase) error { _, _, err := in.Case(); return err }
	beginning := func(in ReanchorInputs, _ ReanchorCase) error { return in.lostBeginning(false) }
	for name, tc := range map[string]struct {
		which ReanchorCase
		with  func(*ReanchorInputs)
		asks  func(ReanchorInputs, ReanchorCase) error
	}{
		"evicted on a log that was built again": {ReanchorRecreated, func(in *ReanchorInputs) {
			in.KeyedTo, in.Out = live.Add(-time.Hour), "node-b evicted it"
			in.OwnTail.Held.StreamCreatedAt = in.KeyedTo
		}, passed},
		"on a log that a restore left behind it": {ReanchorRestored, func(in *ReanchorInputs) { in.LastSeq = 4 }, passed},
		"on a log that it could follow":          {"", func(*ReanchorInputs) {}, refused},
		"over an older copy of its database":     {"", func(in *ReanchorInputs) { in.OwnOpened = 1 }, refused},
		"below the trim's floor":                 {"", func(in *ReanchorInputs) { in.Trim = TrimmedAt{Known: true, Floor: 9} }, refused},
		"on a log without its beginning":         {"", func(in *ReanchorInputs) { in.FirstSeq = 3 }, beginning},
	} {
		for said, gone := range map[string]RowsGivenUp{"nobody gave them up": {}, "it read on since its eviction": {Since: true},
			"its eviction gave them up": {Evicted: true}} {
			in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: live, KeyedTo: live, Position: 6,
				FirstSeq: 1, LastSeq: 9, RegisterReadable: true, ReanchoredPeers: []string{"node-b"}, TailGivenUp: gone,
				OwnTail: &LostRecord{Held: HeldRecord{StreamCreatedAt: live, Seq: 6, StoredAt: live.Add(time.Minute)}},
				Peers:   []PeerStanding{{GivenUp: GivenUp{Node: "node-b", Generation: 1, Seq: 9, StoredAt: live.Add(time.Hour)}, Live: true}}}
			tc.with(&in)
			err := tc.asks(in, tc.which)
			if err == nil {
				t.Errorf("%s, where %s, it refuses nothing", name, said)
				continue
			}
			kept := strings.Contains(err.Error(), "by itself: that would give it up") || strings.Contains(err.Error(), "by itself only where")
			if kept == gone.Made() || strings.Contains(err.Error(), "evict it once more") != gone.Since ||
				strings.Contains(err.Error(), "as was decided") != gone.Made() || !strings.Contains(err.Error(), in.OwnTail.String()) {
				t.Errorf("%s, where %s: %v", name, said, err)
			}
			// AND NEVER BOTH WAYS IN ONE ANSWER, with what stands before it for a node that its own rows hold evicted.
			in.OwnEvicted, in.Readmits = gone.Made() || gone.Since, map[string]error{"node-a": nil}
			whole := in.told(err).Error()
			if refuses := strings.Contains(whole, "adopts no snapshot by itself") || strings.Contains(whole, "by itself: that would give it up") ||
				strings.Contains(whole, "by itself only where"); refuses && strings.Contains(whole, "as was decided") || refuses == gone.Made() ||
				strings.Count(whole, "evict it once more") > 1 {
				t.Errorf("%s, where %s, the whole answer: %v", name, said, whole)
			}
		}
	}
}

// WHAT GOES WITH A LOST RECORD IS COUNTED FROM THE FIRST THAT ANYTHING SHOWS TO BE LOST, isn't known where a trim took that place or
// the record was of another log, and is "at least" that many where nothing shows that the one before it was the rows' own.
//
// Mutations: count from the first data record they lacked alone; count that record alone; count from the log's first record after a
// trim; stop at a place that was erased; take another log's records for this one's; go by the instants alone where an earlier
// reanchor's record is gone; take one a trim took, or a deleted log's, for gone; take every one below the log's first record for trimmed; stop at an erased
// one; trust what a reanchor lacked on a log that is gone;
// take a barrier for the rows' own.
func TestALossIsCountedFromWhereTheLogParted(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	was := func(seq uint64) time.Time { return live.Add(time.Duration(seq) * time.Second) }
	const opened = 20 // where the log holds the record of the reanchor that went on without them
	// The log holds the records before parted as they were, and later ones from there on.
	log := func(parted, last uint64, erased ...uint64) generationsLog {
		holds := generationsLog{opened: {StoredAt: was(opened)}}
		for seq := uint64(1); seq <= last; seq++ {
			at := was(seq)
			if seq >= parted {
				at = at.Add(time.Hour)
			}
			holds[seq] = HeldRecord{StoredAt: at}
		}
		for _, seq := range erased {
			delete(holds, seq)
		}
		return holds
	}
	barrierAt := func(log generationsLog, seq uint64) generationsLog {
		log[seq] = HeldRecord{StoredAt: log[seq].StoredAt, Generation: 1} // which is how [kindsDomain] tells it
		return log
	}
	gone := ReanchoredRows{Opened: 1, Seq: 3, StoredAt: was(3).Add(time.Minute)} // younger than all that the log holds
	trimmed := ReanchoredRows{Opened: 1, Seq: 3, StoredAt: was(3)}
	since := ReanchoredRows{Opened: 2, From: 1, Held: HeldRecord{StreamCreatedAt: live.Add(-time.Hour), Generation: 1, Seq: 9}, Seq: 1, StoredAt: was(1)}
	for name, tc := range map[string]struct {
		log         generationsLog
		first, last uint64
		created     time.Time
		lacked      uint64
		before      []ReanchoredRows // the reanchors its rows stood after, the newest first
		openerGone  bool
		want        uint64
		says        string
	}{
		"the last one alone":                  {log: log(7, 6), last: 6, lacked: 7, want: 1, says: "record 7 of generation"},
		"six, and nothing written since":      {log: log(2, 1), last: 1, lacked: 2, want: 6, says: "6 records up to record 7 of generation"},
		"six, with a barrier written over it": {log: log(2, 9), last: 9, lacked: 5, want: 6, says: "6 records up to record 7"},
		"all seven":                           {log: log(1, 0), lacked: 1, want: 7, says: "7 records up to record 7"},
		"the place before it was erased":      {log: log(4, 9, 2, 3, 5), last: 9, lacked: 4, want: 6, says: "6 records up to record 7"},
		"a broker's clock that went back":     {log: log(9, 8), last: 8, lacked: 3, want: 5, says: "5 records up to record 7"},
		"a trim took what is older":           {log: log(5, 9, 1, 2), first: 3, last: 9, lacked: 5, want: 3, says: "3 records up to record 7"},
		"a trim took where they parted": {log: log(2, 9, 1, 2, 3), first: 4, last: 9, lacked: 4,
			says: "what the log lost up to record 7 of generation"},
		"a log built again": {log: log(1, 9), last: 9, created: live.Add(-time.Hour), says: "how many records that is isn't known"},
		"a longer copy came back over the record of an earlier reanchor": {log: log(7, 6), last: 6, lacked: 7,
			before: []ReanchoredRows{gone}, want: 5, says: "at least 5 records up to record 7"},
		"a trim took the record of an earlier reanchor": {log: log(7, 6, 1, 2, 3), first: 4, last: 6, lacked: 7,
			before: []ReanchoredRows{trimmed}, want: 1, says: "record 7 of generation"},
		"a longer copy that begins past the record of an earlier reanchor": {log: log(7, 6, 1, 2, 3), first: 4, last: 6, lacked: 7,
			before: []ReanchoredRows{gone}, want: 5, says: "at least 5 records up to record 7"},
		"the same, and its first record was erased": {log: log(7, 6, 1, 2, 3, 4), first: 4, last: 6, lacked: 7,
			before: []ReanchoredRows{gone}, want: 5, says: "at least 5 records up to record 7"},
		"a trim took it, and the next record was erased": {log: log(7, 6, 1, 2, 3, 4), first: 4, last: 6, lacked: 7,
			before: []ReanchoredRows{trimmed}, want: 1, says: "record 7 of generation"},
		"an earlier reanchor was of a deleted log": {log: log(7, 6), last: 6, lacked: 7,
			before: []ReanchoredRows{since, gone}, want: 1, says: "record 7 of generation"},
		"what they lacked was read off a log that is gone": {log: log(7, 6), last: 6, lacked: 2, openerGone: true, want: 1,
			says: "at least 1 record up to record 7"},
		"nobody said what they lacked":  {log: log(7, 6), last: 6, want: 1, says: "at least 1 record up to record 7"},
		"a barrier stands before it":    {log: barrierAt(log(7, 6), 6), last: 6, lacked: 7, want: 1, says: "at least 1 record up to record 7"},
		"a barrier stands further back": {log: barrierAt(log(7, 6), 4), last: 6, lacked: 7, want: 1, says: "record 7 of generation"},
	} {
		if tc.created.IsZero() {
			tc.created = live
		}
		gen := uint32(0)
		if len(tc.before) > 0 {
			gen = tc.before[0].Opened
		}
		lost := ReanchoredRows{Opened: gen + 1, Held: HeldRecord{StreamCreatedAt: tc.created, Generation: gen, Seq: 7, StoredAt: was(7)},
			Lacked: tc.lacked, Seq: opened, StoredAt: was(opened)}
		if tc.openerGone {
			delete(tc.log, opened)
		}
		in := ReanchorInputs{StreamCreatedAt: live, FirstSeq: max(tc.first, 1), LastSeq: tc.last}
		of := []LostRecord{{Held: lost.Held}}
		err := (&lostCount{d: kindsDomain{}, log: tc.log, in: &in}).each(t.Context(), []ReanchoredRows{lost},
			append([]ReanchoredRows{lost}, tc.before...), of)
		if err != nil || of[0].Records != tc.want {
			t.Errorf("%s: %d records (%v), want %d", name, of[0].Records, err, tc.want)
		}
		if said := of[0].String(); !strings.Contains(said, tc.says) || strings.Contains(said, "at least") != strings.Contains(tc.says, "at least") {
			t.Errorf("%s: it says %q, want %q in it", name, said, tc.says)
		}
	}
}

// THE LOG'S FIRST RECORD THAT CAN BE READ IS LOOKED FOR ONCE, however many reanchors lie below it: a thousand before it can't be read.
//
// Mutation: look for it for each of them.
func TestWhereTheLogBeginsIsLookedForOnce(t *testing.T) {
	t.Parallel()
	live, reads := time.Unix(1, 0), 0
	log := countedLog{generationsLog{}, &reads}
	for seq := uint64(1100); seq <= 3000; seq++ {
		log.generationsLog[seq] = HeldRecord{StoredAt: live.Add(time.Duration(seq) * time.Second)}
	}
	held := HeldRecord{StreamCreatedAt: live, Generation: 5, Seq: 3001, StoredAt: live.Add(3001 * time.Second)}
	rows := []ReanchoredRows{{Opened: 6, From: 5, Held: held}}
	for gen := uint32(5); gen > 0; gen-- {
		over := HeldRecord{StreamCreatedAt: live, Generation: gen - 1, Seq: uint64(gen), StoredAt: live.Add(time.Duration(gen) * time.Second)}
		rows = append(rows, ReanchoredRows{Opened: gen, From: gen - 1, Held: over, Seq: over.Seq, StoredAt: over.StoredAt})
	}
	of := []LostRecord{{Held: held}}
	in := ReanchorInputs{StreamCreatedAt: live, FirstSeq: 100, LastSeq: 3000}
	if err := (&lostCount{d: kindsDomain{}, log: log, in: &in}).each(t.Context(), rows[:1], rows, of); err != nil || of[0].Records != 1 {
		t.Fatalf("%d records (%v), want 1", of[0].Records, err)
	}
	if reads < 1000 || reads > 1100 {
		t.Errorf("counting them took %d reads, want the thousand that can't be read once, and a few", reads)
	}
}

// kindsDomain reads a [generationsLog] whose number tells a barrier, 1, from a record that writes rows.
type kindsDomain struct{ Domain }

func (kindsDomain) Envelope(body []byte) (env Envelope, err error) {
	if body[0] == 1 {
		env.Subject.Kind = BarrierKind
	}
	return env, nil
}

// SOME OF WHAT GOES WITH A RECORD MAY BE AMONG WHAT THESE ROWS HAD READ only where a run of theirs reaches the first that goes, in its
// generation or in one that the loss goes back to. Where nobody knows the first, nobody can rule it out.
//
// Mutations: go by the place alone; by the generation alone; take a first that isn't known for one that is.
func TestWhatGoesIsJudgedByHowFarTheseRowsHadRead(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	at := func(created time.Time, gen uint32, seq uint64) HeldRecord {
		return HeldRecord{StreamCreatedAt: created, Generation: gen, Seq: seq, StoredAt: live.Add(time.Minute)}
	}
	line := []ReanchoredRows{{Opened: 2, From: 1, Seq: 11}, {Opened: 1, Seq: 6}}
	for name, tc := range map[string]struct {
		records uint64 // that go with record 10 of generation 1
		atLeast bool
		last    HeldRecord
		want    bool
	}{
		"it reaches the first":                      {records: 3, last: at(live, 1, 8), want: true},
		"it ends before the first":                  {records: 3, last: at(live, 1, 7)},
		"an earlier generation's, which reaches it": {records: 3, last: at(live, 0, 9)},
		"and the loss goes back to that":            {records: 5, last: at(live, 0, 9), want: true},
		"an earlier one's, which ends before":       {records: 5, last: at(live, 0, 5)},
		"a later one's":                             {records: 5, last: at(live, 2, 9)},
		"that record alone goes":                    {records: 1, last: at(live, 1, 10)},
		"at least that one goes":                    {records: 1, atLeast: true, last: at(live, 1, 7), want: true},
		"nobody knows how many":                     {last: at(live, 0, 3), want: true},
		"nor of which log theirs is":                {records: 3, last: at(time.Time{}, 1, 9), want: true},
		"theirs is another log's":                   {records: 3, atLeast: true, last: at(live.Add(-time.Hour), 1, 9)},
	} {
		r := LostRecord{Held: at(live, 1, 10), Records: tc.records, AtLeast: tc.atLeast}
		if got := r.among(tc.last, line); got != tc.want {
			t.Errorf("%s: some of it may be among what these rows had read: %v, want %v", name, got, tc.want)
		}
	}
	if r := (LostRecord{Held: at(live, 1, 10), Records: 3}); !r.among(at(live, 0, 9), line[:1]) {
		t.Error("nothing says where generation 1 began, and its records are told from the earlier ones")
	}
}

// A ROW FROM BEFORE THE NEWEST GENERATION THAT ITS NODE OPENED OR WROTE IN SAYS THAT ONE TOO, also where its record is gone, and a younger
// one stands alone. So does one that says it had read that far, whatever it has now. One that nobody can read stays unread.
//
// ONE THAT RUNS AND OPENED A GENERATION BELOW THE ASKED NODE'S IS HELD HERE ALONE: in the fleet it was evicted before that node went past
// it and isn't taken back, or that node stands after its generation and was asked then.
//
// Mutations: take every row as that generation has it; go by what its rows end at alone, or by the number of what it had read; take one
// that runs and that no flag goes past, or none that runs; leave a row of a deleted log; go by the openers alone, or by the lowest.
func TestARowFromBeforeItsNodesGenerationIsCaughtUp(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	opener := Opener{Generation: 2, Seq: 9, StoredAt: live.Add(time.Hour)}
	lines := openedLines{live: live, of: map[uint32]openedLine{
		1: {opener: Opener{Generation: 1, Seq: 4, StoredAt: live.Add(time.Minute)}, writer: "node-b"},
		2: {opener: opener, writer: "node-b"},
	}, wrote: Stamps{1: {"node-d"}, 2: {"node-b", "node-d"}, 3: {"node-e"}}}
	row := func(created time.Time, gen uint32, seq uint64) RegisterRow {
		return RegisterRow{Node: "node-b", Evicted: true, Held: HeldRecord{StreamCreatedAt: created, Generation: gen, Seq: seq}}
	}
	putBack := row(live, 0, 3)
	putBack.Stood = coord.StoodIn{StreamCreatedAt: live, Generation: 2, Seq: 12, StoredAt: live.Add(2 * time.Hour)}
	again := putBack // it read the generation that had the number before a restore
	again.Stood.StoredAt = live.Add(time.Minute)
	opens := putBack // and nothing past the record yet
	opens.Stood.StoredAt = opener.StoredAt
	runs := row(live, 1, 30)
	runs.Runs, runs.Evicted = true, false
	leased := row(live, 1, 30)
	leased.Runs = true
	elsewhere := putBack
	elsewhere.Stood.StreamCreatedAt = live.Add(-time.Hour)
	const beside = "of one that runs, and opened one that the node asked stands in"
	for name, tc := range map[string]struct {
		row  RegisterRow
		want Position // that it's seen at besides, zero for nowhere
	}{
		"of the generation before":                            {row(live, 1, 30), Position{Generation: 2, Seq: 9}},
		"of a deleted log":                                    {row(live.Add(-time.Hour), 3, 30), Position{Generation: 2, Seq: 9}},
		"from before it read a log":                           {RegisterRow{Node: "node-b", Evicted: true}, Position{Generation: 2, Seq: 9}},
		"where it read on since":                              {row(live, 2, 12), Position{}},
		"where an older copy of its database was put back":    {putBack, Position{}},
		"where it had read another generation of that number": {again, Position{Generation: 2, Seq: 9}},
		"where it had read the record that opened it":         {opens, Position{}},
		"of one that runs":                                    {runs, Position{}},
		beside:                                                {runs, Position{Generation: 2, Seq: 9}},
		"of an evicted one that runs":                         {leased, Position{Generation: 2, Seq: 9}},
		"where it had read that far on a deleted log":         {elsewhere, Position{Generation: 2, Seq: 9}},
		"where it opened it":                                  {row(live, 2, 8), Position{}},
		"unread":                                              {RegisterRow{Node: "node-b", Evicted: true, Unread: true}, Position{}},
	} {
		other := RegisterRow{Node: "node-c", Held: HeldRecord{StreamCreatedAt: live, Seq: 3}}
		ahead := []string{"node-b"}
		if tc.row.Evicted || name == beside {
			ahead = nil
		}
		got := lines.caughtUp([]RegisterRow{other, tc.row}, ahead)
		at := Position{Generation: got[1].Seen.Generation, Seq: got[1].Seen.Seq}
		if got[1].Seen, got[1].SeenBy = (HeldRecord{}), (Opener{}); at != tc.want || got[1] != tc.row || got[0] != other {
			t.Errorf("%s: it's seen at %+v, want %+v, and the rows are %+v, want them as they were", name, at, tc.want, got)
		}
	}
	for node, want := range map[string]Position{"node-d": {Generation: 2, Seq: 9}, "node-e": {Generation: 3}} { // no flag stops at them
		got := lines.caughtUp([]RegisterRow{{Node: node, Runs: true, Held: HeldRecord{StreamCreatedAt: live, Seq: 3}}}, []string{"node-b"})[0].Seen
		if at := (Position{Generation: got.Generation, Seq: got.Seq}); at != want {
			t.Errorf("%s wrote in generation %d, and the register has it at %+v, want %+v", node, want.Generation, at, want)
		}
	}
}

// WHAT THE OPEN GENERATION NAMES ISN'T LISTED ONCE MORE where a later one was opened over that very record. Two nodes that had read the
// same go on in one generation, so no history of the fleet comes to this. The rule stays, since nothing proves that none can.
//
// Mutations: list it among what goes void all the same; leave out each record of a later generation.
func TestALaterGenerationOverTheSameRecordIsListedOnce(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	over := func(opened uint32, seq uint64) LostRecord {
		return LostRecord{Opened: opened, Records: 1, Held: HeldRecord{StreamCreatedAt: live, Seq: seq, StoredAt: live.Add(time.Duration(seq) * time.Second)}}
	}
	in := ReanchorInputs{Node: "a", ClaimsIdentity: true, RegisterReadable: true, StreamCreatedAt: live, KeyedTo: live, FirstSeq: 1, LastSeq: 9,
		Followed: &Followed{Opener: Opener{Generation: 1, Seq: 3}, Held: []LostRecord{over(1, 4)}},
		Kept:     []LostRecord{over(3, 7), over(2, 4), over(1, 4)}}
	voids, err := in.voids(t.Context(), ownRows{}, nil, nil)
	if err != nil || len(voids) != 1 || voids[0].Opened != 3 {
		t.Errorf("%+v goes void (%v), want only what generation 3 was opened over: the open one names the other", voids, err)
	}
}
