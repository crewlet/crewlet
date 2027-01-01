package statelog

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// THE FORCE FLAG GOES PAST A NODE THAT RUNS ONLY WHERE THE ANSWER WITHOUT IT NAMED THE CHOICE, whatever else that answer has to
// say first: a node further along, evicted ones that still run, one that went on elsewhere. Where it can't be said, as with a
// register that can't be read, the node counts among those that no flag goes past.
//
// WHAT COUNTS IS THE WHOLE SENTENCE: a name can be part of another one's, or stand there for another reason.
//
// Mutations: look for the node's name alone; say who is further along, or who runs evicted, or who went on elsewhere, and leave the choice out; go by the facts of
// the choice alone, and not by what was said; promise that nothing is lost by the rows of one that lacks some of it; take an
// evicted node whose row can't be read for one that is gone.
func TestAFlagGoesPastARunningNodeOnlyByTheAnswerThatNamedIt(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(gen uint32, seq uint64) HeldRecord {
		return HeldRecord{StreamCreatedAt: live, Generation: gen, Seq: seq, StoredAt: live.Add(time.Duration(seq) * time.Second)}
	}
	base := func() ReanchorInputs {
		b := RegisterRow{Node: "node-b", Held: at(1, 4), Runs: true}
		lost := ReanchoredRows{Opened: 1, Held: at(0, 3), Seq: 3, StoredAt: live.Add(time.Hour)}
		return ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: live, KeyedTo: live,
			FirstSeq: 1, LastSeq: 8, RegisterReadable: true, Others: []RegisterRow{b},
			Followed: &Followed{Opener: Opener{Generation: 2, Seq: 6, StoredAt: live.Add(2 * time.Hour)}, Writer: "node-a", Cursor: 5,
				Lost: []ReanchoredRows{lost}, Held: []LostRecord{{Held: lost.Held, Holders: []LostHolder{{RegisterRow: b}}}}},
			EachWay: map[string]VoidedBy{"node-b": {SkippedRecords: SkippedRecords{Records: 2, Writers: []string{"node-a"},
				Newest: &TailRecord{Seq: 8, Writer: "node-a", StoredAt: live.Add(3 * time.Hour)}}}}}
	}
	for name, tc := range map[string]struct {
		also func(*ReanchorInputs)
		says []string
		held bool // back by every flag, since the answer can't name the choice
	}{
		"nothing else": {func(*ReanchorInputs) {}, nil, false},
		"one that is further along": {func(in *ReanchorInputs) {
			in.Ahead = []AheadPeer{{GivenUp: GivenUp{Node: "node-c", Seq: 7, StoredAt: live.Add(time.Minute)}, Held: HeldAnother}}
		}, []string{"node-c reached 7 in generation 0", "TO KEEP WHAT THEY HOLD, evict this node"}, false},
		"an evicted one that runs": {func(in *ReanchorInputs) {
			in.Others = append(in.Others, RegisterRow{Node: "node-d", Runs: true, Evicted: true})
			in.Skipped = SkippedRecords{Evicted: 1, EvictedWriters: []string{"node-d"},
				NewestEvicted: &TailRecord{Seq: 7, Writer: "node-d", StoredAt: live.Add(time.Minute)}}
		}, []string{`"node-d" is evicted and may still run`, "discard flag"}, false},
		"an evicted one that runs and that no flag readmits": {func(in *ReanchorInputs) {
			in.Others = append(in.Others, RegisterRow{Node: "node-d", Runs: true, Evicted: true})
			in.Skipped = SkippedRecords{Evicted: 1, EvictedWriters: []string{"node-d"},
				NewestEvicted: &TailRecord{Seq: 7, Writer: "node-d", StoredAt: live.Add(time.Minute)}}
			in.Readmits = map[string]error{"node-d": &ReadmissionRefusal{NodeID: "node-d", Domain: "probe", Published: true, Seq: 1,
				Bound: ReadmissionBound{Domain: "probe", Floor: 9, First: 8}}}
		}, []string{`"node-d" is evicted and may still run, but can't be readmitted. Re-run with the discard flag`}, false},
		"an evicted one whose row can't be read": {func(in *ReanchorInputs) {
			in.Others = append(in.Others, RegisterRow{Node: "node-d", Unread: true, Evicted: true})
			in.Skipped = SkippedRecords{Evicted: 1, EvictedWriters: []string{"node-d"},
				NewestEvicted: &TailRecord{Seq: 7, Writer: "node-d", StoredAt: live.Add(time.Minute)}}
		}, []string{`"node-d" is evicted and may still run`, "discard flag"}, false},
		"one that went on elsewhere": {func(in *ReanchorInputs) {
			in.Elsewhere = []ReanchoredElsewhere{{Peer: "node-e", OffLog: true}}
		}, []string{"node-e already re-anchored"}, false},
		"one of a longer name, which holds more than is named": {func(in *ReanchorInputs) {
			longer := RegisterRow{Node: "node-b2", Held: at(1, 4), Runs: true}
			in.Others = append(in.Others, longer)
			in.Followed.Held[0].Holders = append(in.Followed.Held[0].Holders, LostHolder{RegisterRow: longer})
			in.EachWay["node-b2"] = in.EachWay["node-b"]
			in.Ahead = []AheadPeer{{GivenUp: GivenUp{Node: "node-b2", Seq: 7, StoredAt: live.Add(time.Minute)}, Held: HeldAnother}}
		}, []string{`"node-b2" runs, and its rows hold more than what is named here`}, false},
		"a register that can't be read, and one of a longer name is named": {func(in *ReanchorInputs) {
			in.Followed.Unread, in.Followed.Writer = true, "node-b2"
		}, []string{"the positions register couldn't be read", "node-b2"}, true},
	} {
		in := base()
		tc.also(&in)
		confirm := ConfirmationOf(in.StreamCreatedAt)
		_, err := PermitReanchor(in, ReanchorGuard{Confirm: confirm})
		said, told := Tell(err)
		if !told {
			t.Errorf("beside %s, the answer without a flag is %v, want a refusal", name, err)
			continue
		}
		for _, want := range tc.says {
			if !strings.Contains(said, want) {
				t.Errorf("beside %s, the answer is %q, want %q in it", name, said, want)
			}
		}
		if names := strings.Contains(said, in.choice("node-b")); names == tc.held {
			t.Errorf("beside %s, the answer names the choice beside node-b: %v, want %v: %s", name, names, !tc.held, said)
		}
		if past := in.Passes(); slices.Contains(past, "node-b") != tc.held {
			t.Errorf("beside %s, no flag goes past %q, want node-b among them: %v", name, past, tc.held)
		}
		if _, err = PermitReanchor(in, ReanchorGuard{Confirm: confirm, Force: true, Discard: true}); err != nil {
			t.Errorf("beside %s, the flags don't go on where nobody else runs: %v", name, err)
		}
	}
}

// NO WAY THAT GIVES SOMETHING UP IS OFFERED BESIDE A NODE THAT SERVES THE LOG AND HOLDS ALL THAT IS NAMED: the answer is to take its
// rows, and nothing else. Where it doesn't serve, isn't seen running or may lack some of it, the answer names the rest too.
//
// Mutations: take any node of the later generation for one that has it all; for one that serves; for one that runs; take what a trim
// took for held by whoever serves; say that a database was replaced which may be the one it had.
func TestOnlyTheAdoptionIsOfferedBesideANodeThatHasItAll(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(gen uint32, seq uint64) HeldRecord {
		return HeldRecord{StreamCreatedAt: live, Generation: gen, Seq: seq, StoredAt: live.Add(time.Duration(seq) * time.Second)}
	}
	const replaced, passed = "this node's database was replaced since that was opened", `"node-c" has already re-anchored PROBE past`
	for name, tc := range map[string]struct {
		but   func(in *ReanchorInputs)
		adopt string // what the answer begins with, "" where it isn't the adoption alone
	}{
		"it has it all":     {func(*ReanchorInputs) {}, replaced},
		"it lacks a record": {func(in *ReanchorInputs) { in.Followed.Held[0].Holders = in.Followed.Held[0].Holders[:1] }, ""},
		"it doesn't serve":  {func(in *ReanchorInputs) { in.Peers[0].Serves = false }, ""},
		"nobody saw it run": {func(in *ReanchorInputs) { in.Others[1].Runs = false }, ""},
		"the usage log's":   {func(in *ReanchorInputs) { in.ClaimsIdentity = false }, ""},
		"a trim took some":  {func(in *ReanchorInputs) { in.Followed.Gone = &GoneRecords{From: 1, To: 2} }, ""},
		"which it had read": {func(in *ReanchorInputs) {
			in.Followed.Gone, in.Followed.Holders = &GoneRecords{From: 1, To: 2}, []string{"node-c"}
		}, replaced},
		"it may be the database it had": {func(in *ReanchorInputs) { in.Followed.Another, in.Followed.Writer = true, "node-c" }, passed},
	} {
		b := RegisterRow{Node: "node-b", Held: at(1, 4), Runs: true}
		c := RegisterRow{Node: "node-c", Held: at(3, 8), Runs: true}
		lost := ReanchoredRows{Opened: 1, Held: at(0, 3), Seq: 3, StoredAt: live.Add(time.Hour)}
		in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: live, KeyedTo: live,
			FirstSeq: 1, LastSeq: 8, RegisterReadable: true, Others: []RegisterRow{b, c}, ReanchoredPeers: []string{"node-c"},
			Peers:         []PeerStanding{{GivenUp: GivenUp{Node: "node-c", Generation: 3, Seq: 8}, Live: true, Serves: true, Runs: true}},
			AfterEviction: VoidedBy{Uncounted: true},
			Followed: &Followed{Opener: Opener{Generation: 3, Seq: 6, StoredAt: live.Add(2 * time.Hour)}, Writer: "node-a", Cursor: 5,
				Lost: []ReanchoredRows{lost}, Held: []LostRecord{{Held: lost.Held, Holders: []LostHolder{{RegisterRow: b}, {RegisterRow: c}}}}},
			EachWay: map[string]VoidedBy{"node-b": {Uncounted: true}}}
		tc.but(&in)
		_, err := PermitReanchor(in, ReanchorGuard{Confirm: ConfirmationOf(live)})
		said, _ := Tell(err)
		if alone := strings.HasSuffix(said, `there's nothing to re-anchor here. If this node can't adopt it, or "node-c" is to go for good, stop it first and re-run`); alone != (tc.adopt != "") {
			t.Errorf("where %s, the adoption alone is offered: %v, want %v: %s", name, alone, !alone, said)
		}
		if !strings.Contains(said, tc.adopt) {
			t.Errorf("where %s, the answer is %q, want %q in it", name, said, tc.adopt)
		}
		if in.EvictingGivesUp() == (tc.adopt != "") {
			t.Errorf("where %s, the answer sends the operator to an eviction with a cost: %v", name, in.EvictingGivesUp())
		}
	}
}
