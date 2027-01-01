package statelog_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// WHOEVER GIVES THE FORCE FLAG HAS BEEN TOLD OF EVERYBODY IT GOES PAST: each case with every set of doubts is refused once, by all
// of them, and the flag then lets it through. What an operator is told before they run it is that same refusal.
//
// Mutations: leave out any one of them beside another; answer with the first; word the status by a list of its own; leave what a log
// built again lost to the question that the flag skips.
func TestOneRefusalNamesAllThatTheForceFlagGoesPast(t *testing.T) {
	t.Parallel()
	type part struct {
		is     func(*statelog.ReanchorInputs)
		says   string
		beside bool // it's asked only beside a doubt: on its own it is as the reanchor is confirmed
	}
	same := func(in *statelog.ReanchorInputs) { in.KeyedTo, in.LastSeq = in.StreamCreatedAt, in.Position+500 }
	cases := map[string]part{
		"another log": {is: func(*statelog.ReanchorInputs) {}},
		"an empty database, and a peer that had read what the log lost": {is: func(in *statelog.ReanchorInputs) {
			in.KeyedTo, in.Generation, in.Position, in.FirstSeq = time.Time{}, 0, 0, 50
			in.OnLog = []statelog.GivenUp{{Node: "node-e", Seq: 60}}
		}, says: `lost its first records (1 to 49), and "node-e" had read more of them`, beside: true},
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
			if which.is(&in); which.says != "" && (!which.beside || set > 0) {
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

// NO COMMAND IS OFFERED THAT THE NODE WOULD REFUSE: where no flag lets a reanchor through an operator is told so beforehand, and
// past a node that runs they also hear what it holds. One that needs no flag asks for none, whoever runs.
//
// Mutations: take the force flag for one that helps wherever one is asked for; leave out who runs; leave out what the first answer
// says; ask for a flag because somebody runs; leave out that one is evicted, or say it of each whose row can't be read.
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
		"a peer whose eviction counts": {func(in *statelog.ReanchorInputs) { in.ReanchoredPeers = []string{"node-2"} },
			[]string{"evict it here (`crewlet retention evict <peer> -confirm <peer>`)"}},
		"the last generation there is": {func(in *statelog.ReanchorInputs) {
			further(in)
			in.Generation = statelog.MaxGeneration
		}, []string{"the last the packed position can carry"}},
		"nothing to re-anchor": {func(in *statelog.ReanchorInputs) {
			in.KeyedTo, in.FirstSeq, in.LastSeq = in.StreamCreatedAt, 1, in.Position+1
		}, []string{"nothing to re-anchor"}},
		"somebody runs whom it doesn't go past": {func(in *statelog.ReanchorInputs) { in.Running = running("node-c") }, nil},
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
		guard := confirmed()
		guard.Discard, guard.Force = true, tc.says != nil
		if _, err := statelog.PermitReanchor(in, guard); (err != nil) != (tc.says != nil) {
			t.Errorf("%s: the reanchor says %v", name, err)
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
