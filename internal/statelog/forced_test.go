package statelog_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHOEVER GIVES THE FORCE FLAG HAS BEEN TOLD OF EVERYBODY IT GOES PAST: each case with every set of doubts is refused once, by all
// of them, and the flag then lets it through. What an operator is told before they run it is that same refusal.
//
// Mutations: leave out any one of them beside another; answer with the first; word the status by a list of its own; leave what a log
// lost at its beginning to the question that the flag skips, or the eviction of this node that it holds; name what the snapshot gives
// up nowhere, or where the node asks first, or where every node that counts holds it; call it gone or kept where nobody can tell;
// print the flag that stops the others.
func TestOneRefusalNamesAllThatTheForceFlagGoesPast(t *testing.T) {
	t.Parallel()
	type part struct {
		is   func(*statelog.ReanchorInputs)
		says string
	}
	same := func(in *statelog.ReanchorInputs) { in.KeyedTo, in.LastSeq = in.StreamCreatedAt, in.Position+500 }
	cases := map[string]part{
		"another log": {is: func(*statelog.ReanchorInputs) {}},
		"an empty database, and a peer that had read what the log lost": {is: func(in *statelog.ReanchorInputs) {
			in.KeyedTo, in.Generation, in.Position, in.FirstSeq = time.Time{}, 0, 0, 50
			in.OnLog = []statelog.GivenUp{{Node: "node-e", Seq: 60}}
		}, says: `"node-e" had read more of them than this node`},
		"an empty database, and nobody known to have read that": {is: func(in *statelog.ReanchorInputs) {
			in.KeyedTo, in.Generation, in.Position, in.FirstSeq = time.Time{}, 0, 0, 50
		}, says: "lost its first records, which this node's rows never had (1 to 49), and an eviction of this node can be among them"},
		"another log, which still holds an eviction of this node": {is: func(in *statelog.ReanchorInputs) {
			in.FirstSeq, in.Trimmed, in.Node, in.Unplaced = 50, true, "node-a", []string{"node-a"}
		}, says: "holds an eviction of this node, and lost its first records (1 to 49)"},
		"the same, which a peer has re-anchored since": {is: func(in *statelog.ReanchorInputs) {
			in.FirstSeq, in.Trimmed, in.Node, in.Unplaced, in.ReanchoredPeers = 50, true, "node-a", []string{"node-a"}, []string{"node-2"}
			in.Readmits = map[string]error{"node-a": ownReadmission(0, 1, 50)}
		}, says: "This node is readmitted there then (`crewlet retention readmit node-a -confirm node-a -force`, which needs the flag only " +
			"while this node's rows are of another generation of a log than the one it is at). "},
		"the same, and a restore took this node's generation, so forcing that stops the others": {is: func(in *statelog.ReanchorInputs) {
			in.FirstSeq, in.Trimmed, in.Node, in.Unplaced = 50, true, "node-a", []string{"node-a"}
			in.Readmits = map[string]error{"node-a": lostReadmission()}
		}, says: "This node is readmitted there then (`crewlet retention readmit node-a -confirm node-a`, whose answer says whether that still " +
			"takes `-force`). Don't force it before this node has that snapshot: that stops every node that follows the probe log, with all " +
			"its work, until node-a has re-anchored it. "},
		"the same, and no flag readmits this node before the snapshot": {is: func(in *statelog.ReanchorInputs) {
			in.FirstSeq, in.Trimmed, in.Node, in.Unplaced = 50, true, "node-a", []string{"node-a"}
			in.Readmits = map[string]error{"node-a": ownReadmission(0, 0, 50)}
		}, says: "This node is readmitted there then (`crewlet retention readmit node-a -confirm node-a`), and not before: node-a may not be " +
			"readmitted: its last position in probe is 4"},
		"the same, and this node is readmitted as it is": {is: func(in *statelog.ReanchorInputs) {
			in.FirstSeq, in.Trimmed, in.Node, in.Unplaced = 50, true, "node-a", []string{"node-a"}
			in.Readmits = map[string]error{"node-a": nil}
		}, says: "This node is readmitted there then (`crewlet retention readmit node-a -confirm node-a`). "},
		"an older copy, whose eviction nobody can place, and what only it holds was given up": {is: func(in *statelog.ReanchorInputs) {
			olderCopyEvicted(in, 9_250)
			in.TailGivenUp, in.Others = statelog.RowsGivenUp{Evicted: true}, []statelog.RegisterRow{{Node: "node-b"}}
		}, says: "let this one take its snapshot. That gives up 3 records up to record 9250 of generation 1, as was decided when this " +
			"node was evicted. This node is readmitted there then"},
		"the same, and nobody has a row of a node that counts": {is: func(in *statelog.ReanchorInputs) {
			olderCopyEvicted(in, 9_250)
			in.TailGivenUp = statelog.RowsGivenUp{Evicted: true}
		}, says: "let this one take its snapshot. That may give up 3 records up to record 9250 of generation 1 for good, as was decided"},
		"the same, and one of two that count may hold it": {is: func(in *statelog.ReanchorInputs) {
			olderCopyEvicted(in, 9_250)
			in.TailGivenUp = statelog.RowsGivenUp{Evicted: true}
			in.Others = []statelog.RegisterRow{{Node: "node-b"}, {Node: "node-c"}}
			in.OwnTail.Holders = []statelog.LostHolder{{RegisterRow: in.Others[1]}}
		}, says: "let this one take its snapshot. That may give up 3 records up to record 9250 of generation 1 for good, as was decided"},
		"the same, and nobody gave that up, so the node asks before it takes one": {is: func(in *statelog.ReanchorInputs) {
			olderCopyEvicted(in, 9_250)
		}, says: "let this one take its snapshot. It does so by itself only where that node's rows hold 3 records up to record 9250 of generation 1 " +
			"too: nobody gave that up. This node is readmitted there then"},
		"the same, and every node that counts is shown to hold it, so it takes one unasked": {is: func(in *statelog.ReanchorInputs) {
			olderCopyEvicted(in, 9_250)
			in.Others = []statelog.RegisterRow{{Node: "node-b"}}
			in.OwnTail.Holders = []statelog.LostHolder{{RegisterRow: in.Others[0], Proven: true}}
		}, says: "let this one take its snapshot. This node is readmitted there then"},
		"the same, and the log begins after it, by a trim alone or after a restore": {is: func(in *statelog.ReanchorInputs) {
			olderCopyEvicted(in, 40)
			in.TailGivenUp = statelog.RowsGivenUp{Evicted: true}
			in.Others = []statelog.RegisterRow{{Node: "node-b"}, {Node: "node-c"}}
			in.OwnTail.Holders = []statelog.LostHolder{{RegisterRow: in.Others[0], Proven: true}, {RegisterRow: in.Others[1]}}
		}, says: "let this one take its snapshot. That may give up 3 records up to record 40 of generation 1 for good, as was decided when " +
			"this node was evicted: nobody can tell whether the rows that come instead hold that. This node is readmitted there then"},
		"the same, and the log begins after it, and nothing says of the node that counts what it read before": {is: func(in *statelog.ReanchorInputs) {
			olderCopyEvicted(in, 40)
			in.TailGivenUp, in.Others = statelog.RowsGivenUp{Evicted: true}, []statelog.RegisterRow{{Node: "node-b"}}
		}, says: "let this one take its snapshot. That may give up 3 records up to record 40 of generation 1 for good, as was decided"},
		"the same, and the log holds later ones, and only an evicted node is shown to hold it": {is: func(in *statelog.ReanchorInputs) {
			olderCopyEvicted(in, 9_250)
			in.TailGivenUp = statelog.RowsGivenUp{Evicted: true}
			in.Others = []statelog.RegisterRow{{Node: "node-b"}, {Node: "node-c", Evicted: true}}
			in.OwnTail.Holders = []statelog.LostHolder{{RegisterRow: in.Others[1], Proven: true}}
		}, says: "let this one take its snapshot. That gives up 3 records up to record 9250 of generation 1, as was decided"},
		"the same, and every node that counts is shown to hold it": {is: func(in *statelog.ReanchorInputs) {
			olderCopyEvicted(in, 9_250)
			in.TailGivenUp = statelog.RowsGivenUp{Evicted: true}
			in.Others = []statelog.RegisterRow{{Node: "node-b"}, {Node: "node-c", Evicted: true}}
			in.OwnTail.Holders = []statelog.LostHolder{{RegisterRow: in.Others[0], Proven: true}}
		}, says: "let this one take its snapshot. This node is readmitted there then"},
		"another log without its beginning, which two peers follow and one came up empty on": {is: func(in *statelog.ReanchorInputs) {
			in.FirstSeq, in.Trimmed = 50, true
			in.Peers = []statelog.PeerStanding{{Live: true, GivenUp: statelog.GivenUp{Node: "node-e", Seq: 60}},
				{Live: true, GivenUp: statelog.GivenUp{Node: "node-f", Seq: 49}}, {Live: true, GivenUp: statelog.GivenUp{Node: "node-g"}},
				{GivenUp: statelog.GivenUp{Node: "node-h", Seq: 60}}}
		}, says: `. "node-e" and "node-f" had read more of them than this node. `},
		"another log without its beginning, which an evicted peer read on": {is: func(in *statelog.ReanchorInputs) {
			in.FirstSeq, in.Trimmed = 50, true
			in.Peers = []statelog.PeerStanding{{Live: true, Evicted: true, GivenUp: statelog.GivenUp{Node: "node-e", Seq: 60}}}
			in.Others = []statelog.RegisterRow{{Node: "node-e", Evicted: true, Held: statelog.HeldRecord{StreamCreatedAt: in.StreamCreatedAt, Seq: 60}}}
		}, says: `"node-e" is evicted, but nothing shows that this covers all it has read`},
		"an older copy that opens the next generation of such a log": {is: func(in *statelog.ReanchorInputs) {
			same(in)
			in.FirstSeq = 50
			in.Followed = &statelog.Followed{Opener: statelog.Opener{Generation: 2, Seq: 9_200}, Writer: "node-a", Cursor: 5,
				Lost: []statelog.ReanchoredRows{{Opened: 2, Held: statelog.HeldRecord{StreamCreatedAt: in.StreamCreatedAt, Generation: 1, Seq: 9_300}}}}
		}, says: "an eviction of this node can be among them"},
		"a trim passed these rows": {is: func(in *statelog.ReanchorInputs) {
			same(in)
			in.FirstSeq = in.Position + 100
		}, says: "these rows never had them"},
		"a peer past rows that can evict nobody": {is: func(in *statelog.ReanchorInputs) {
			in.ReanchoredPeers, in.Trimmed = []string{"node-2"}, true
		}, says: `"node-2"`},
		"the database was replaced": {is: func(in *statelog.ReanchorInputs) {
			same(in)
			in.Followed = &statelog.Followed{Opener: statelog.Opener{Generation: 2, Seq: 9_200}, Writer: "node-a", Cursor: 5,
				Lost: []statelog.ReanchoredRows{{Opened: 2, Held: statelog.HeldRecord{StreamCreatedAt: in.StreamCreatedAt, Generation: 1, Seq: 9_300}}}}
		}, says: "The rows it was opened over had read up to"},
	}
	doubts := []part{
		{is: func(in *statelog.ReanchorInputs) {
			in.Highest = 9_900
			in.Ahead = []statelog.AheadPeer{{GivenUp: statelog.GivenUp{Node: "node-b", Generation: 1, Seq: 9_900}}}
		}, says: "node-b reached 9900"},
		{is: func(in *statelog.ReanchorInputs) {
			in.PeersRead = []statelog.PeerRead{{Node: "node-r", Read: statelog.HeldRecord{StreamCreatedAt: in.StreamCreatedAt,
				Generation: in.Generation, Seq: 9_950}}}
		}, says: "node-r had read"},
		{is: func(in *statelog.ReanchorInputs) { in.FloorUnread = errNoAnswer }, says: "the floor that"},
		{is: func(in *statelog.ReanchorInputs) {
			in.RegisterReadable, in.UnreadRows = false, []string{"node-x"}
		}, says: "node-x's row in the positions register can't be read"},
	}
	for name, which := range cases {
		for set := range 1 << len(doubts) {
			in, want := reanchorInputs(), []string{}
			if which.is(&in); which.says != "" {
				want = append(want, which.says)
			}
			for i, doubt := range doubts {
				if set&(1<<i) != 0 {
					doubt.is(&in)
					want = append(want, doubt.says)
				}
			}
			guard := confirmed()
			guard.Discard = true
			_, err := statelog.PermitReanchor(in, guard)
			if (err != nil) != (len(want) > 0) {
				t.Errorf("%s, doubts %04b: %v, want it refused over %q", name, set, err, want)
				continue
			}
			for _, says := range want {
				if !strings.Contains(err.Error(), says) {
					t.Errorf("%s, doubts %04b: no %q in\n%v", name, set, says, err)
				}
			}
			forcing, barred := in.Asked()
			if barred != nil || (forcing == nil) != (err == nil) || err != nil && (forcing == nil || forcing.Error() != err.Error()) {
				t.Errorf("%s, doubts %04b: an operator is told %v and %v, and the reanchor says %v", name, set, forcing, barred, err)
			}
			guard.Force = true
			if _, err = statelog.PermitReanchor(in, guard); err != nil {
				t.Errorf("%s, doubts %04b: with the flag it says %v, want it to go on", name, set, err)
			}
		}
	}
}

// olderCopyEvicted is in over an older copy of node-a's database that opens the next generation of a log without its beginning, which
// holds an eviction of node-a that nobody can place. The log no longer holds the copy's last record, at tail.
func olderCopyEvicted(in *statelog.ReanchorInputs, tail uint64) {
	in.KeyedTo, in.LastSeq, in.FirstSeq = in.StreamCreatedAt, in.Position+500, 50
	in.Node, in.Unplaced, in.Readmits = "node-a", []string{"node-a"}, map[string]error{"node-a": nil}
	in.Followed = &statelog.Followed{Opener: statelog.Opener{Generation: 2, Seq: 9_200}, Writer: "node-a", Cursor: 5,
		Lost: []statelog.ReanchoredRows{{Opened: 2, Held: statelog.HeldRecord{StreamCreatedAt: in.StreamCreatedAt, Generation: 1, Seq: 9_300}}}}
	in.OwnTail = &statelog.LostRecord{Held: statelog.HeldRecord{StreamCreatedAt: in.StreamCreatedAt, Generation: 1, Seq: tail}, Records: 3}
}

// ownReadmission is how node-a's readmission is judged that had read to 4 in generation at, on a log that is at generation gen and
// begins with first.
func ownReadmission(at, gen uint32, first uint64) error {
	_, err := statelog.PermitReadmission("node-a", []coord.NodePositions{{NodeID: "node-a", Domains: map[string]coord.DomainPosition{
		"probe": {Generation: at, Seq: 4}}}}, []statelog.ReadmissionBound{{Domain: "probe", Generation: gen, First: first}}, false)
	return err
}

// lostReadmission is how node-a's readmission is judged where a restore took from the log the generation that its rows are of.
func lostReadmission(also ...string) error {
	at, bounds := map[string]coord.DomainPosition{}, []statelog.ReadmissionBound{}
	for _, log := range append([]string{"probe"}, also...) {
		at[log] = coord.DomainPosition{Generation: 2, Seq: 4}
		bounds = append(bounds, statelog.ReadmissionBound{Domain: log, Generation: 1, First: 1, Lost: true})
	}
	_, err := statelog.PermitReadmission("node-a", []coord.NodePositions{{NodeID: "node-a", Domains: at}}, bounds, false)
	return err
}

// EVERY ANSWER THAT PRINTS A READMISSION WITH THE FLAG says beside it which logs that stops for everybody, and until when: who copies the
// command never sees the refusal, which says it too.
//
// Mutations: leave it out of any one of them; name one log of two; say it of a readmission that stops nobody.
func TestAForcedReadmissionIsNeverPrintedWithoutWhatItStops(t *testing.T) {
	t.Parallel()
	const one = "stops every node that follows the probe log, with all its work, until node-a has re-anchored it"
	const two = "stops every node that follows the logs probe and other, with all its work, until node-a has re-anchored them"
	const command = "`crewlet retention readmit node-a -confirm node-a -force`"
	for name, tc := range map[string]struct {
		judged error
		stops  string
	}{
		"a restore took its generation":                 {lostReadmission(), one},
		"that of two logs":                              {lostReadmission("other"), two},
		"the log went on, and the flag stops nobody":    {ownReadmission(0, 1, 50), ""},
		"the readmission takes no flag, and stops none": {nil, ""},
	} {
		in := reanchorInputs()
		in.Node, in.Others = "node-b", []statelog.RegisterRow{{Node: "node-a", Evicted: true}, {Node: "node-c", Evicted: true}}
		in.Readmits = map[string]error{"node-a": tc.judged, "node-c": nil}
		both, _ := in.ReadmitVerb("node-a", "node-c")
		alone, _ := in.ReadmitVerb("node-a")
		for where, said := range map[string]string{"one node": alone, "two nodes": both,
			"after a reanchor": statelog.ReadmissionSaid("node-a", in.Readmits)} {
			if has := strings.Contains(said, "stops every node"); has != (tc.stops != "") || !strings.Contains(said, tc.stops) {
				t.Errorf("%s, %s: %q, want it to say %q", name, where, said, tc.stops)
			}
		}
		if refusal, is := errors.AsType[*statelog.ReadmissionRefusal](tc.judged); is != strings.HasPrefix(alone, command) ||
			is && refusal.Lost() != (tc.stops != "") {
			t.Errorf("%s: the premise: %q over %v", name, alone, tc.judged)
		}
	}
}

// AN EVICTION THAT NOBODY CAN PLACE IS ONE OF THIS NODE ALL THE SAME: its rows say nothing of it, and the answer names its readmission.
// So it does of an evicted holder that the register has no row of.
//
// Mutations: go by the rows alone; take every other node for evicted; judge those of the register alone.
func TestTheReadmissionOfANodeWhoseEvictionNobodyPlacesIsJudged(t *testing.T) {
	t.Parallel()
	others := []statelog.RegisterRow{{Node: "node-b"}, {Node: "node-c", Evicted: true}}
	for name, tc := range map[string]struct {
		evicted  bool
		unplaced []string
		holders  []string
		want     []string
	}{
		"it counts":                              {want: []string{"node-c"}},
		"it's evicted":                           {evicted: true, want: []string{"node-a", "node-c"}},
		"nobody can place its eviction":          {unplaced: []string{"node-a"}, want: []string{"node-a", "node-c"}},
		"both":                                   {evicted: true, unplaced: []string{"node-a"}, want: []string{"node-a", "node-c"}},
		"nobody can place that of somebody else": {unplaced: []string{"node-x"}, want: []string{"node-c"}},
		"a holder has no row":                    {evicted: true, holders: []string{"node-c", "node-d"}, want: []string{"node-a", "node-c", "node-d"}},
	} {
		in := statelog.ReanchorInputs{Node: "node-a", Others: others, Unplaced: tc.unplaced}
		for _, node := range tc.holders {
			in.Voids = append(in.Voids, statelog.LostRecord{Holders: []statelog.LostHolder{{RegisterRow: statelog.RegisterRow{Node: node, Evicted: true}}}})
		}
		if got := in.Readmitted(tc.evicted); !slices.Equal(got, tc.want) {
			t.Errorf("%s: judged are %q, want %q", name, got, tc.want)
		}
	}
}

// NO COMMAND IS OFFERED THAT THE NODE WOULD REFUSE: where no flag lets a reanchor through an operator is told so beforehand, and
// past a node that runs they also hear what it holds. One that needs no flag asks for none, whoever runs.
//
// Mutations: take the force flag for one that helps wherever one is asked for; leave out who runs; leave out what the first answer
// says; ask for a flag because somebody runs; leave out that one is evicted, or say it of each whose row can't be read; ask about a
// floor where no number is given out; name somebody in the record of whom nobody was told; say twice whose database is damaged.
func TestAnOperatorIsToldWhereNoFlagHelps(t *testing.T) {
	t.Parallel()
	running := func(node string) []statelog.SeenPeer {
		return []statelog.SeenPeer{{Node: node, NodeSeen: statelog.NodeSeen{Live: true}}}
	}
	further := func(in *statelog.ReanchorInputs) {
		in.Highest = 9_500
		in.Ahead = []statelog.AheadPeer{{GivenUp: statelog.GivenUp{Node: "node-b", Generation: 1, Seq: 9_500}}}
	}
	for name, tc := range map[string]struct {
		is   func(*statelog.ReanchorInputs)
		says []string // nil where it needs no flag
	}{
		"who holds more runs": {func(in *statelog.ReanchorInputs) {
			further(in)
			in.Running = running("node-b")
		}, []string{"node-b reached 9500", `THE FORCE FLAG DOESN'T HELP WHILE "node-b" runs`, `stop "node-b" first`}},
		"whose row can't be read runs": {func(in *statelog.ReanchorInputs) {
			in.RegisterReadable, in.UnreadRows, in.Running = false, []string{"node-x"}, running("node-x")
		}, []string{"node-x's row in the positions register can't be read", `WHILE "node-x" runs`}},
		"one of two whose rows can't be read is evicted, and runs": {func(in *statelog.ReanchorInputs) {
			in.RegisterReadable, in.UnreadRows, in.Running = false, []string{"node-x", "node-y"}, running("node-x")
			in.Others = []statelog.RegisterRow{{Node: "node-x", Unread: true, Evicted: true}, {Node: "node-y", Unread: true}}
		}, []string{`. "node-x" is evicted, which gives up nothing of what it read since`, `stop "node-x" first and ask again`}},
		"both whose rows can't be read are evicted, and one runs": {func(in *statelog.ReanchorInputs) {
			in.RegisterReadable, in.UnreadRows, in.Running = false, []string{"node-x", "node-y"}, running("node-x")
			in.Others = []statelog.RegisterRow{{Node: "node-x", Unread: true, Evicted: true}, {Node: "node-y", Unread: true, Evicted: true}}
		}, []string{`. "node-x" and "node-y" are evicted, which gives up nothing of what they read since`}},
		"who follows the log built again without its beginning runs": {func(in *statelog.ReanchorInputs) {
			in.FirstSeq, in.Trimmed, in.Running = 50, true, running("node-e")
			in.Peers = []statelog.PeerStanding{{Live: true, Serves: true, GivenUp: statelog.GivenUp{Node: "node-e", Seq: 60}}}
		}, []string{`"node-e" had read more of them`, "To take its snapshot then, stop this node, " + statelog.MoveAside, "gives up what only this node's rows hold of any of them", `stop "node-e" first`}},
		"a peer whose eviction counts": {func(in *statelog.ReanchorInputs) { in.ReanchoredPeers = []string{"node-2"} },
			[]string{"evict it here (`crewlet retention evict <peer> -confirm <peer>`)"}},
		"the same beside one whose database is damaged, and both run": {func(in *statelog.ReanchorInputs) {
			further(in)
			in.ReanchoredPeers, in.Running = []string{"node-2"}, append(running("node-2"), running("node-b")...)
			in.Peers = []statelog.PeerStanding{{Live: true, Serves: true, GivenUp: statelog.GivenUp{Node: "node-2", Generation: 2, Seq: 9_600}},
				{Live: true, Unplaced: true, GivenUp: statelog.GivenUp{Node: "node-b", Generation: 1, Seq: 9_500}}}
		}, []string{"evict it here (`crewlet retention evict <peer> -confirm <peer>`)", `the database of "node-b" can't say where its rows are`,
			`To go on without them instead, stop "node-b" first and re-run`}},
		"the last generation there is": {func(in *statelog.ReanchorInputs) {
			further(in)
			in.Generation = statelog.MaxGeneration
		}, []string{"the last the packed position can carry"}},
		"nothing to re-anchor": {func(in *statelog.ReanchorInputs) {
			in.KeyedTo, in.FirstSeq, in.LastSeq = in.StreamCreatedAt, 1, in.Position+1
		}, []string{"nothing to re-anchor"}},
		"somebody runs whom it doesn't go past": {func(in *statelog.ReanchorInputs) { in.Running = running("node-c") }, nil},
		"the floor can't be read, and these rows go on in the generation that is open": {func(in *statelog.ReanchorInputs) {
			in.KeyedTo, in.FirstSeq, in.LastSeq, in.FloorUnread = in.StreamCreatedAt, 1, 9_500, errNoAnswer
			in.Followed = &statelog.Followed{Opener: statelog.Opener{Generation: 2, Seq: 9_200}, Writer: "node-a", Cursor: 9_199}
		}, nil},
		"who follows the log built again runs, and that has its beginning": {func(in *statelog.ReanchorInputs) {
			in.FirstSeq, in.Running = 1, running("node-e")
			in.Peers = []statelog.PeerStanding{{Live: true, Serves: true, GivenUp: statelog.GivenUp{Node: "node-e", Seq: 60}}}
		}, nil},
	} {
		in := reanchorInputs()
		tc.is(&in)
		forcing, barred := in.Asked()
		if forcing != nil || (barred != nil) != (tc.says != nil) {
			t.Errorf("%s: an operator is told %v and %v, want only why no flag helps, if any is needed", name, forcing, barred)
			continue
		}
		for _, says := range tc.says {
			if !strings.Contains(barred.Error(), says) {
				t.Errorf("%s: no %q in\n%v", name, says, barred)
			}
		}
		if n := strings.Count(fmt.Sprint(barred), "can't say where its rows are"); n > 1 {
			t.Errorf("%s: an operator is told %d times whose database is damaged:\n%v", name, n, barred)
		}
		guard := confirmed()
		guard.Discard, guard.Force = true, tc.says != nil
		if _, err := statelog.PermitReanchor(in, guard); (err != nil) != (tc.says != nil) {
			t.Errorf("%s: the reanchor says %v", name, err)
		}
		if tc.says != nil {
			continue
		}
		// THE FLAG GIVEN ALL THE SAME, with every node stopped: the record names whom it goes past, and nobody was told of any.
		guard.Force, in.Running = true, nil
		if plan, err := statelog.PermitReanchor(in, guard); err != nil || len(plan.GivenUp)+len(plan.Unread) > 0 {
			t.Errorf("%s: with a flag that nothing asked for, its record gives up %+v and %q (%v)", name, plan.GivenUp, plan.Unread, err)
		}
	}
}

// THE FLAG GIVEN ALL THE SAME IS REFUSED WITH THE WAY TO THAT NODE'S ROWS: a node whose rows are of a deleted log takes no snapshot by
// itself, unless the other one re-anchored the log built after it.
//
// Mutation: say that it takes one.
func TestTheRefusedFlagSaysHowTheOthersRowsAreTaken(t *testing.T) {
	t.Parallel()
	for says, reanchored := range map[string][]string{
		"it takes no snapshot by itself. To go on with the rows of \"node-e\", stop this node, " + statelog.MoveAside: nil,
		"This node takes a snapshot of \"node-e\" by itself":                                                          {"node-e"},
	} {
		in := reanchorInputs()
		in.FirstSeq, in.Trimmed, in.ReanchoredPeers = 50, true, reanchored
		in.Peers = []statelog.PeerStanding{{Live: true, Serves: true, GivenUp: statelog.GivenUp{Node: "node-e", Seq: 60}}}
		in.Running = []statelog.SeenPeer{{Node: "node-e", NodeSeen: statelog.NodeSeen{Live: true}}}
		guard := confirmed()
		guard.Discard, guard.Force = true, true
		if _, err := statelog.PermitReanchor(in, guard); !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(err.Error(), says) {
			t.Errorf("beside node-e, which runs, the flag is answered %v, want it refused, and %q in it", err, says)
		}
	}
}

// WHAT THE REFUSAL SAYS LAST STANDS IN THE STATUS TOO: where nobody can tell which nodes run, the flag goes past one that does, so
// its operator makes sure first. Where no flag leads on, neither speaks of giving one.
//
// Mutations: take the status from the permission before its last words; say them where no flag helps.
func TestTheStatusHasTheLastWordsOfTheRefusal(t *testing.T) {
	t.Parallel()
	const last = "WHICH NODES RUN COULDN'T BE READ"
	for name, helps := range map[string]bool{"the flag goes past it": true, "its eviction counts": false} {
		in := reanchorInputs()
		in.ReanchoredPeers, in.Trimmed, in.RunningUnread = []string{"node-2"}, helps, errNoAnswer
		guard := confirmed()
		guard.Discard = true
		_, refused := statelog.PermitReanchor(in, guard)
		told, barred := in.Asked()
		if !helps {
			told, barred = barred, told
		}
		if refused == nil || told == nil || barred != nil || told.Error() != refused.Error() || strings.Contains(refused.Error(), last) != helps {
			t.Errorf("%s: the status says %v (and %v), the refusal %v, want one text, and %q in it: %v", name, told, barred, refused, last, helps)
		}
	}
}

// A NODE WHOSE ROW CAN'T BE READ IS PASSED ONLY ONCE IT'S STOPPED, as any other: it may serve the log, in a newer build than this
// one. Nothing says where it stands now, so nobody is sent to go on, or to take a snapshot, by what it said before.
//
// Mutations: ask only about nodes whose rows read whether they run; send each of two stopped nodes to go on by an earlier reading;
// promise the snapshot of one whose row can't be read; word a split by an earlier reading without saying so.
func TestAnUnreadRowHidesARunningNodeFromNoFlag(t *testing.T) {
	t.Parallel()
	in := reanchorInputs()
	in.RegisterReadable, in.UnreadRows = false, []string{"node-x"}
	in.Running = []statelog.SeenPeer{{Node: "node-x", NodeSeen: statelog.NodeSeen{Live: true}}}
	in.Peers = []statelog.PeerStanding{{GivenUp: statelog.GivenUp{Node: "node-x", Generation: 1, Seq: 9_000}, Live: true}}
	if past := in.Passes(); len(past) != 1 || past[0] != "node-x" {
		t.Fatalf("it goes past %q, want node-x, which is then asked whether it runs", past)
	}
	_, err := statelog.PermitReanchor(in, confirmed())
	if err == nil || !strings.Contains(err.Error(), "Start node-x, which writes it again") || strings.Contains(err.Error(), "none of them follows") {
		t.Errorf("without a flag it says %v, want how the row reads again and nothing of where node-x stands", err)
	}
	guard := confirmed()
	guard.Force, guard.Discard = true, true
	if _, err = statelog.PermitReanchor(in, guard); !errors.Is(err, statelog.ErrReanchorRefused) ||
		!strings.Contains(err.Error(), "node-x is running") || strings.Contains(err.Error(), "by itself") {
		t.Errorf("by force past a node that runs it says %v, want it refused, and no snapshot promised", err)
	}

	in.Others, in.Running = []statelog.RegisterRow{{Node: "node-x", Unread: true, Evicted: true}}, nil
	if plan, err := statelog.PermitReanchor(in, guard); err != nil || len(plan.Unread) != 1 || plan.Unread[0] != "node-x" {
		t.Errorf("by force past an evicted one that is stopped it says %v and names %q, want it to go on and name node-x", err, plan.Unread)
	}

	split := reanchorInputs()
	split.ReanchoredPeers, split.UnreadRows, split.RegisterReadable = []string{"node-2", "node-3"}, []string{"node-3", "node-x"}, false
	if err = split.Splitting(); err == nil || !strings.Contains(err.Error(), "an earlier reading of the register: node-3's row") ||
		strings.Contains(err.Error(), "node-x") {
		t.Errorf("a split seen in an earlier reading says %v, want that said of node-3 alone", err)
	}
}
