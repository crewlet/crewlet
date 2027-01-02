package statelog

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// ONE ANSWER GIVES UP WHAT BOTH LOST: where this node asks about the same record itself, the discard flag that
// answers names the peer too, and no force flag is asked for. A peer that had read further is asked about apart.
//
// Mutations: ask for the force flag there too; leave the peer out of that question.
func TestAFleetThatLostTheSameRecordIsAskedOnce(t *testing.T) {
	t.Parallel()
	read := func(seq uint64) HeldRecord {
		return HeldRecord{StreamCreatedAt: atHour(0), Seq: seq, StoredAt: atHour(int(seq))}
	}
	own := read(12)
	for name, c := range map[string]struct {
		peer   uint64
		asWell bool
	}{"as far": {12, true}, "less far": {9, true}, "further": {13, false}} {
		in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: atHour(0),
			KeyedTo: atHour(0), FirstSeq: 1, LastSeq: 4, Position: 4, RegisterReadable: true, ReadBefore: &own,
			PeersRead: []PeerRead{{Node: "node-b", Read: read(c.peer), Snapshot: 8}}}
		elsewhere := in.withReadElsewhere(nil)
		said, _ := Tell(in.losing(nil))
		if (elsewhere == nil) != c.asWell || strings.Contains(said, "node-b had read") != c.asWell {
			t.Errorf("%s: asked apart: %v, and beside this node's own: %s", name, elsewhere, said)
		}
		if !c.asWell && len(in.givenUp()) != 1 {
			t.Errorf("%s: forced it gives up %+v, want what node-b had read", name, in.givenUp())
		}
	}
}

// hasNothingToReanchor holds in, whose rows hold nothing, to what the verb says once the node asks nothing any more, as
// after an answer: BESIDE WHO SERVES THE LOG no flag opens a generation, and the refusal says that there is nothing to do.
// Beside nobody who does, it doesn't.
func hasNothingToReanchor(t *testing.T, name string, in ReanchorInputs, served bool) {
	t.Helper()
	in.ReadBefore = nil
	for _, force := range []bool{false, true} {
		plan, err := in.permit(ReanchorGuard{Confirm: ConfirmationOf(in.StreamCreatedAt), Discard: true, Force: force})
		said, _ := Tell(err)
		refused := errors.Is(err, ErrReanchorRefused) && strings.Contains(said, `"node-b" serves that log as it is`) &&
			strings.Contains(said, "Leave this node running") && !strings.Contains(said, "force flag")
		if refused != served {
			t.Errorf("%s, once it asks nothing (forced: %v): %+v, %q (%v), want it told that there's nothing to do: %v", name, force,
				plan, said, err, served)
		}
	}
}

// A PEER GOES ON SERVING THE LOG WHERE A TRIM TOOK THE LAST RECORD IT HAD READ, and its rows end at a barrier after that:
// nothing of it is lost, and an answer on another node opens no generation that would stop it.
//
// Mutation: take rows that went on past what was read for ones without it, where that can't be compared any more.
func TestAPeerServesTheLogPastATrimOfWhatItHadRead(t *testing.T) {
	t.Parallel()
	log := stoodLog{3: atHour(3), 4: atHour(4), 5: atHour(5)} // begins at 3
	peer := PeerStanding{GivenUp: GivenUp{Node: "node-b", Seq: 5, StoredAt: atHour(5)}, Live: true, Created: atHour(0),
		Runs: true, AsksNothing: true, Stood: coord.StoodIn{StreamCreatedAt: atHour(0), Seq: 2, StoredAt: atHour(2)}}
	nodes, err := ServedBy(t.Context(), log, LogEnds{First: 3, Last: 5}, Position{Seq: 4}, []PeerStanding{peer})
	if err != nil || !slices.Equal(nodes, []string{"node-b"}) {
		t.Errorf("%v serve the log (%v), want node-b", nodes, err)
	}
}

// A REANCHOR DECIDED WHAT WAS READ BEFORE THE GENERATION IT OPENED, on that log or one that it replaced, and nothing that was
// read in it, nor on a log that rows from before that one say nothing of.
//
// Mutations: take what was read in a generation for decided; go by the number across two logs; pass over which log the rows
// are of.
func TestAReanchorDecidesOnlyWhatWasReadBeforeItsGeneration(t *testing.T) {
	t.Parallel()
	before, live := atHour(-1), atHour(0)
	for name, c := range map[string]struct {
		stood      time.Time
		read       uint32
		keyed      time.Time
		generation uint32
		decided    bool
	}{
		"nobody re-anchored":                             {live, 0, live, 0, false},
		"read before the reanchor":                       {live, 0, live, 1, true},
		"read in the generation it opened":               {live, 1, live, 1, false},
		"read in a later one":                            {live, 2, live, 1, false},
		"of a log before, which this one replaced":       {before, 3, live, 1, true},
		"of a log before, and nobody re-anchored":        {before, 0, live, 0, false},
		"of this log, by rows re-anchored on one before": {live, 0, before, 1, false},
	} {
		stood := coord.StoodIn{StreamCreatedAt: c.stood, Generation: c.read, Seq: 7, StoredAt: atHour(1)}
		if decided := DecidedRead(stood, c.keyed, c.generation, live); decided != c.decided {
			t.Errorf("%s: decided %v, want %v", name, decided, c.decided)
		}
	}
}

// A NODE THAT ASKS TAKES THE ROWS OF ONE THAT STANDS FURTHER, and no flag opens a generation past it: not from rows below
// a trim's floor either, from which the force flag takes a node past peers that it can't evict.
//
// Mutation: let a lost reading open a generation beside a peer that already did.
func TestNoFlagTakesANodeThatAsksPastAPeer(t *testing.T) {
	t.Parallel()
	own := HeldRecord{StreamCreatedAt: atHour(0), Seq: 12, StoredAt: atHour(12)}
	for name, floor := range map[string]uint64{"rows on the log": 0, "rows below a trim's floor": 9} {
		in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: atHour(0),
			KeyedTo: atHour(0), FirstSeq: 1, LastSeq: 10, Position: 4, RegisterReadable: true, ReadBefore: &own,
			Trim: TrimmedAt{Known: floor > 0, Floor: floor}}
		all := ReanchorGuard{Confirm: ConfirmationOf(in.StreamCreatedAt), Discard: true, Force: true}
		if plan, err := in.permit(all); err != nil || plan.Case != ReanchorLost {
			t.Errorf("%s, alone: %+v (%v), want case %s, or this holds nothing", name, plan, err, ReanchorLost)
		}
		in.ReanchoredPeers = []string{"node-b"}
		plan, err := in.permit(all)
		if said, _ := Tell(err); !errors.Is(err, ErrReanchorRefused) || !strings.Contains(said, "node-b") {
			t.Errorf("%s: it opens a generation past node-b: %+v (%v)", name, plan, err)
		}
	}
}

// NO GENERATION IS OPENED WHERE ANOTHER NODE SERVES THE LOG, and only one that does is evidence: it runs, counts, holds
// a record the log holds, stands in these rows' generation and asks nothing itself.
//
// Mutations: drop any of those conditions; open one all the same, or while its rows hold nothing yet, or once such a node
// asks nothing any more; let the discard flag go past a peer that may hold more; send an evicted node back to an older
// database without its readmission, whether or not what it had read can be told.
func TestOnlyANodeThatServesTheLogSparesItAGeneration(t *testing.T) {
	t.Parallel()
	own := HeldRecord{StreamCreatedAt: atHour(0), Seq: 12, StoredAt: atHour(12)}
	log := stoodLog{1: atHour(1), 2: atHour(2), 3: atHour(3), 4: atHour(4), 5: atHour(5)}
	serves := PeerStanding{GivenUp: GivenUp{Node: "node-b", Seq: 5, StoredAt: atHour(5)}, Live: true, Created: atHour(0),
		Runs: true, AsksNothing: true}
	stood := func(seq uint64, at int) coord.StoodIn {
		return coord.StoodIn{StreamCreatedAt: atHour(0), Seq: seq, StoredAt: atHour(at)}
	}
	for name, c := range map[string]struct {
		peer func(*PeerStanding)
		want ReanchorCase
	}{
		"it serves":                          {func(*PeerStanding) {}, ReanchorServed},
		"it stopped":                         {func(p *PeerStanding) { p.Runs = false }, ReanchorLost},
		"it asks itself, or doesn't say":     {func(p *PeerStanding) { p.AsksNothing = false }, ReanchorLost},
		"it holds nothing yet":               {func(p *PeerStanding) { p.Seq = 0 }, ReanchorServed},
		"it holds nothing of a later one":    {func(p *PeerStanding) { p.Seq, p.Generation = 0, 1 }, ReanchorLost},
		"it lost its rows as well":           {func(p *PeerStanding) { p.Seq, p.Stood = 0, stood(9, 9) }, ReanchorLost},
		"it holds nothing, and asks":         {func(p *PeerStanding) { p.Seq, p.AsksNothing = 0, false }, ReanchorLost},
		"it reads again from the start":      {func(p *PeerStanding) { p.Seq, p.Stood = 0, stood(5, 5) }, ReanchorServed},
		"its rows are past the log":          {func(p *PeerStanding) { p.Seq = 6 }, ReanchorLost},
		"the log holds another record there": {func(p *PeerStanding) { p.StoredAt = atHour(9) }, ReanchorLost},
		"its rows are of a deleted log":      {func(p *PeerStanding) { p.Live = false }, ReanchorLost},
		"it stands in another generation":    {func(p *PeerStanding) { p.Generation = 1 }, ReanchorLost},
		"it says that the log diverged":      {func(p *PeerStanding) { p.Diverged = true }, ReanchorLost},
		"it had read past its rows":          {func(p *PeerStanding) { p.Stood = stood(9, 9) }, ReanchorLost},
		"it had read another record there":   {func(p *PeerStanding) { p.Stood = stood(4, 9) }, ReanchorLost},
		"it reads again what the log holds":  {func(p *PeerStanding) { p.Seq, p.StoredAt, p.Stood = 3, atHour(3), stood(5, 5) }, ReanchorServed},
		"its row came back with the log, and it stopped": {func(p *PeerStanding) {
			p.Runs, p.Seq, p.StoredAt, p.Stood = false, 3, atHour(3), stood(3, 3)
		}, ReanchorLost},
		"the log grew past its other history": {func(p *PeerStanding) { p.Seq, p.StoredAt, p.Stood = 4, atHour(9), stood(4, 9) }, ReanchorLost},
	} {
		peer := serves
		c.peer(&peer)
		in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: atHour(0),
			KeyedTo: atHour(0), FirstSeq: 1, LastSeq: 5, Position: 4, RegisterReadable: true, ReadBefore: &own,
			Elsewhere: []ReanchoredElsewhere{{Peer: "node-b", Stream: "OTHER"}}}
		if err := in.Weigh(t.Context(), log, []PeerStanding{peer}, nil, nil); err != nil {
			t.Fatal(err)
		}
		if which, _, err := in.Case(); err != nil || which != c.want {
			t.Errorf("%s: case %q (%v), want %s", name, which, err, c.want)
		}
		// ROWS THAT WERE JUST MOVED ASIDE hold nothing yet, not even which log they are of.
		empty := in
		empty.KeyedTo, empty.Position = time.Time{}, 0
		if which, _, err := empty.Case(); err != nil || (which == ReanchorServed) != (c.want == ReanchorServed) {
			t.Errorf("%s, with rows that hold nothing yet: case %q (%v), want %s where the others serve", name, which, err, ReanchorServed)
		}
		hasNothingToReanchor(t, name, empty, c.want == ReanchorServed)
		nodes, err := ServedBy(t.Context(), log, LogEnds{First: 1, Last: 5}, Position{Seq: 4}, []PeerStanding{peer})
		if err != nil || (len(nodes) == 1) != (c.want == ReanchorServed) {
			t.Errorf("%s: %v serve the log (%v), want what the case says", name, nodes, err)
		}
		if c.want != ReanchorServed {
			continue
		}
		for _, unread := range []string{"", "no space"} {
			for _, evicted := range []bool{false, true} {
				asks := in
				if asks.AsksEvicted = evicted; unread != "" {
					asks.ReadBefore, asks.ReadUnread = nil, unread
				}
				said, _ := Tell(asks.losing(nil))
				if strings.Contains(said, "readmit this node first") != evicted || strings.Contains(said, "put it back, keep the present one, and re-anchor there") == evicted {
					t.Errorf("%s, evicted: %v, what it had read unread: %q, it is told %q", name, evicted, unread, said)
				}
			}
		}
		answered := ReanchorGuard{Confirm: ConfirmationOf(in.StreamCreatedAt), Discard: true}
		plan, err := in.permit(answered)
		if err != nil || plan.Case != ReanchorServed || plan.Generation != 0 || len(plan.ServedBy) != 1 {
			t.Errorf("the answer = %+v (%v), want no new generation", plan, err)
		}
		in.PeersRead = []PeerRead{{Node: "node-c", Read: HeldRecord{StreamCreatedAt: atHour(0), Seq: 13, StoredAt: atHour(13)}}}
		_, err = in.permit(answered)
		if said, _ := Tell(err); !errors.Is(err, ErrReanchorRefused) || !strings.Contains(said, "node-c had read") {
			t.Errorf("past a peer that had read more it says %q (%v), want that one named first", said, err)
		}
		answered.Force = true
		if plan, err = in.permit(answered); err != nil || plan.Case != ReanchorServed {
			t.Errorf("forced: %+v (%v), want no new generation either", plan, err)
		}
	}
}

// ONE THAT ASKS HAS NO SNAPSHOT TO GIVE, so nobody is sent to wait for one: the node it went past, which can't go on
// without it, is sent to answer it. One whose own rows follow the log is stopped at nothing, and told so.
//
// Mutations: count one that asks as one that follows the log; call a node stopped whose rows follow it.
func TestANodeThatAsksIsAnsweredBeforeItsRowsAreTaken(t *testing.T) {
	t.Parallel()
	const answers, adopt, follows = `run the verb on "node-b"`, "Adopt its snapshot", "nothing to re-anchor"
	empty := func(in *ReanchorInputs) {
		in.KeyedTo, in.Position, in.Peers[0].Generation, in.ReanchoredPeers = time.Time{}, 0, 1, []string{"node-b"}
	}
	left := func(in *ReanchorInputs) { in.Peers[0].Generation, in.ReanchoredPeers = 1, []string{"node-b"} }
	behind := func(in *ReanchorInputs) {
		in.Peers[0].Seq, in.Highest = 9, 9
		in.Ahead = []AheadPeer{{GivenUp: in.Peers[0].GivenUp}}
	}
	for name, c := range map[string]struct {
		is   func(*ReanchorInputs)
		asks bool
		says string
	}{
		"rows that hold nothing, past which it went": {empty, true, answers},
		"the same, and it asks nothing":              {empty, false, adopt},
		"rows that it went past":                     {left, true, answers},
		"the same, and that one asks nothing":        {left, false, "dopt its snapshot"},
		"rows that follow the log":                   {behind, true, follows},
	} {
		in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: atHour(0),
			KeyedTo: atHour(0), FirstSeq: 1, LastSeq: 5, Position: 4, RegisterReadable: true,
			Running: []SeenPeer{{Node: "node-b", NodeSeen: NodeSeen{Live: true}}},
			Peers: []PeerStanding{{GivenUp: GivenUp{Node: "node-b", Seq: 5, StoredAt: atHour(5)}, Live: true,
				Created: atHour(0), Runs: true, Asks: c.asks, AsksNothing: !c.asks}}}
		c.is(&in)
		if err := in.Weigh(t.Context(), stoodLog{4: atHour(4), 5: atHour(5)}, in.Peers, nil, nil); err != nil {
			t.Fatal(err)
		}
		_, err := in.permit(ReanchorGuard{Confirm: ConfirmationOf(in.StreamCreatedAt)})
		if said, _ := Tell(err); !errors.Is(err, ErrReanchorRefused) || !strings.Contains(said, c.says) {
			t.Errorf("%s: %q (%v), want it to say %q", name, said, err, c.says)
		}
	}
}

// ROWS RIGHT BELOW A TRIMMED LOG'S FIRST RECORD, as a snapshot's are until its node reads on, read that log's next one. The
// log can't say whose they are, so they are neither from before a restore nor evidence that the node serves it.
//
// Mutation: ask the log for the record they end at.
func TestRowsRightBelowATrimAreEvidenceOfNothing(t *testing.T) {
	t.Parallel()
	peer := PeerStanding{GivenUp: GivenUp{Node: "node-b", Seq: 2, StoredAt: atHour(2)}, Live: true, Created: atHour(0),
		Runs: true, AsksNothing: true}
	log := stoodLog{3: atHour(3), 4: atHour(4)}
	if err := peer.reads(t.Context(), log, LogEnds{First: 3, Last: 4}); err != nil || !peer.Reads || peer.parted || peer.servesAt(0) {
		t.Errorf("they are weighed as %+v (%v), want them to read on and to say nothing more", peer, err)
	}
}

// AN ANSWER THAT STOPPED HALFWAY IS FINISHED OVER ITS OWN ROWS ALONE. A record of this node's own that was opened over others,
// and that these rows don't go on into either, names another database: the refusal says how to put that one back.
//
// Mutation: finish an answer over whatever rows there are.
func TestAnAnswerIsFinishedOnlyOverItsOwnRows(t *testing.T) {
	t.Parallel()
	in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: atHour(0), KeyedTo: atHour(0),
		FirstSeq: 1, LastSeq: 5, Position: 4, RegisterReadable: true, OwnOpened: 1, OwnHere: true,
		ReadBefore: &HeldRecord{StreamCreatedAt: atHour(0), Seq: 12, StoredAt: atHour(12)}}
	if which, _, err := in.Case(); err != nil || which != ReanchorLost {
		t.Errorf("over its own rows: case %q (%v), want %s", which, err, ReanchorLost)
	}
	in.OwnHere, in.OwnElsewhere = false, true
	which, _, err := in.Case()
	if said, _ := Tell(err); !errors.Is(err, ErrReanchorRefused) || !strings.Contains(said, "put the replaced database back") {
		t.Errorf("over other rows: case %q, %q (%v), want the replaced database asked for", which, said, err)
	}
}

// ON A LOG IN A LATER GENERATION ROWS THAT HOLD NOTHING WAIT FOR ITS ROWS: they say generation 0, so whoever serves it counts
// as one that re-anchored past them. No flag opens anything there, and the refusal names that node and its snapshot. With
// rows of that generation the answer is that the node serves it.
//
// Mutation: count a node as serving the log in generation 0 alone.
func TestRowsThatHoldNothingWaitForThoseOfALaterGeneration(t *testing.T) {
	t.Parallel()
	in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: atHour(0), FirstSeq: 1, LastSeq: 5,
		RegisterReadable: true, ReanchoredPeers: []string{"node-b"}, PassedAt: 1,
		ReadBefore: &HeldRecord{StreamCreatedAt: atHour(0), Generation: 1, Seq: 12, StoredAt: atHour(12)}}
	peer := PeerStanding{GivenUp: GivenUp{Node: "node-b", Generation: 1, Seq: 5, StoredAt: atHour(5)}, Live: true, Created: atHour(0),
		Runs: true, AsksNothing: true, Serves: true}
	log := stoodLog{1: atHour(1), 2: atHour(2), 3: atHour(3), 4: atHour(4), 5: atHour(5)}
	if err := in.Weigh(t.Context(), log, []PeerStanding{peer}, nil, nil); err != nil {
		t.Fatal(err)
	}
	guard := ReanchorGuard{Confirm: ConfirmationOf(in.StreamCreatedAt), Discard: true}
	for _, guard.Force = range []bool{false, true} {
		plan, err := in.permit(guard)
		if said, _ := Tell(err); !errors.Is(err, ErrReanchorRefused) || !strings.Contains(said, "node-b") || !strings.Contains(said, "snapshot") {
			t.Errorf("over empty rows, forced %v: %+v, %q (%v), want node-b's snapshot first", guard.Force, plan, said, err)
		}
	}
	in.KeyedTo, in.Generation, in.Position, in.ReanchoredPeers, in.PassedAt = atHour(0), 1, 4, nil, 0
	guard.Force = false
	if plan, err := in.permit(guard); err != nil || plan.Case != ReanchorServed || plan.Generation != 1 || plan.Opens {
		t.Errorf("once the rows are in: %+v (%v), want the log served in generation 1", plan, err)
	}
}

// A LOG THAT NEVER HELD A RECORD IS SERVED BY WHOEVER HOLDS NOTHING OF IT EITHER, where nobody does: its first record came
// after the copy, and one node alone had read it. Rows that are left somewhere may be all there is of a log that was
// built anew beside a node that lost its disk, so there it stays what it is without that node.
//
// Mutations: drop any of those conditions; count a node that holds nothing on a log that has records; take one that can't say what it has
// for one that has nothing.
func TestAnEmptyLogIsServedOnlyWhereNobodyHoldsAnyOfIt(t *testing.T) {
	t.Parallel()
	own := HeldRecord{StreamCreatedAt: atHour(0), Seq: 1, StoredAt: atHour(1)}
	nothing := PeerStanding{GivenUp: GivenUp{Node: "node-b"}, Created: atHour(0), Runs: true, AsksNothing: true}
	rows := PeerStanding{GivenUp: GivenUp{Node: "node-c", Seq: 3, StoredAt: atHour(3)}, Created: atHour(0), Runs: true, AsksNothing: true}
	none := func(*ReanchorInputs, *PeerStanding) {}
	for name, c := range map[string]struct {
		stage  func(*ReanchorInputs, *PeerStanding)
		beside []PeerStanding
		want   ReanchorCase
	}{
		"both hold nothing": {none, nil, ReanchorServed},
		"both hold nothing, and its row names the log": {func(_ *ReanchorInputs, p *PeerStanding) { p.Live = true }, nil,
			ReanchorServed},
		"this node has rows, of the log before": {func(in *ReanchorInputs, _ *PeerStanding) {
			in.KeyedTo, in.Position = atHour(-1), 7
		}, nil, ReanchorRecreated},
		"this node has rows, past the log": {func(in *ReanchorInputs, _ *PeerStanding) {
			in.KeyedTo, in.Position = atHour(0), 7
		}, nil, ReanchorRestored},
		"a third one has rows":              {none, []PeerStanding{rows}, ReanchorRecreated},
		"a third one can't say what it has": {none, []PeerStanding{{GivenUp: GivenUp{Node: "node-c"}, Unplaced: true}}, ReanchorRecreated},
		"the log's first record came since": {func(in *ReanchorInputs, p *PeerStanding) { in.LastSeq, p.Live = 1, true }, nil, ReanchorServed},
		"it had read something": {func(_ *ReanchorInputs, p *PeerStanding) {
			p.Stood = coord.StoodIn{StreamCreatedAt: atHour(0), Seq: 1, StoredAt: atHour(1)}
		}, nil, ReanchorRecreated},
		"it asks itself, or doesn't say": {func(_ *ReanchorInputs, p *PeerStanding) { p.AsksNothing = false }, nil, ReanchorRecreated},
		"it stopped":                     {func(_ *ReanchorInputs, p *PeerStanding) { p.Runs = false }, nil, ReanchorRecreated},
		"it says that the log diverged":  {func(_ *ReanchorInputs, p *PeerStanding) { p.Diverged = true }, nil, ReanchorRecreated},
	} {
		peer := nothing
		in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: atHour(0),
			FirstSeq: 1, RegisterReadable: true, ReadBefore: &own}
		c.stage(&in, &peer)
		peers, log := append([]PeerStanding{peer}, c.beside...), stoodLog{1: atHour(5)}
		if err := in.Weigh(t.Context(), log, slices.Clone(peers), nil, nil); err != nil {
			t.Fatal(err)
		}
		if which, _, err := in.Case(); err != nil || which != c.want {
			t.Errorf("%s: case %q (%v), want %s", name, which, err, c.want)
		}
		nodes, err := ServedBy(t.Context(), log, LogEnds{First: in.FirstSeq, Last: in.LastSeq}, Position{Seq: in.Position}, peers)
		if err != nil || (len(nodes) > 0) != (c.want == ReanchorServed) {
			t.Errorf("%s: %v serve the log (%v), want what the case says", name, nodes, err)
		}
		if in.KeyedTo.IsZero() {
			hasNothingToReanchor(t, name, in, c.want == ReanchorServed)
		}
	}
}

// WHO WOULD SERVE A LOG THAT NEVER HELD A RECORD, but is stopped, is started first, by the same rule, and so
// is one that hadn't read the log's first records yet. Not one that would have to take a snapshot once started, since a
// trim took what it would begin with.
//
// Mutations: name nobody at 0; name none on a log with records, or one on a trimmed one; name one while somebody's rows
// hold records of it.
func TestAStoppedNodeIsStartedFirstOnAnEmptyLogToo(t *testing.T) {
	t.Parallel()
	own := HeldRecord{StreamCreatedAt: atHour(0), Seq: 1, StoredAt: atHour(1)}
	rows := PeerStanding{GivenUp: GivenUp{Node: "node-c", Seq: 3, StoredAt: atHour(3)}, Created: atHour(0), Runs: true, AsksNothing: true}
	for name, c := range map[string]struct {
		peer   PeerStanding
		beside []PeerStanding
		first  uint64 // 1 where it isn't said
		last   uint64
		named  bool
	}{
		"its row names no log":             {peer: PeerStanding{}, named: true},
		"its row names this one":           {peer: PeerStanding{Live: true}, named: true},
		"it runs":                          {peer: PeerStanding{Runs: true}},
		"it had read something":            {peer: PeerStanding{Stood: coord.StoodIn{StreamCreatedAt: atHour(0), Seq: 1, StoredAt: atHour(1)}}},
		"it says the log diverged":         {peer: PeerStanding{Live: true, Diverged: true}},
		"a third one has rows":             {beside: []PeerStanding{rows}, named: true},
		"one stands in a later generation": {beside: []PeerStanding{{GivenUp: GivenUp{Node: "node-c", Generation: 1}, Created: atHour(0)}}},
		"the log holds a record":           {peer: PeerStanding{Live: true}, last: 1, named: true},
		"a trim took the log's beginning":  {peer: PeerStanding{Live: true}, first: 4, last: 5},
	} {
		c.peer.Node, c.peer.Created = "node-b", atHour(0)
		in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: atHour(0), FirstSeq: max(c.first, 1),
			LastSeq: c.last, RegisterReadable: true, ReadBefore: &own}
		if err := in.Weigh(t.Context(), stoodLog{max(c.first, 1): atHour(5), 5: atHour(6)}, append([]PeerStanding{c.peer}, c.beside...), nil, nil); err != nil {
			t.Fatal(err)
		}
		_, err := PermitReanchor(in, ReanchorGuard{Confirm: ConfirmationOf(in.StreamCreatedAt), Discard: true})
		said, _ := Tell(err)
		if named := errors.Is(err, ErrReanchorRefused) && strings.Contains(said, `"node-b" isn't running`); named != c.named {
			t.Errorf("%s: the answer says %q (%v), want the stopped node named: %v", name, said, err, c.named)
		}
		if _, err := PermitReanchor(in, ReanchorGuard{Confirm: ConfirmationOf(in.StreamCreatedAt), Discard: true, Force: true}); err != nil {
			t.Errorf("%s: with the force flag = %v, want it to go on", name, err)
		}
	}
}

// THE FORCE FLAG GIVES UP A PEER'S ROWS AS ITS EVICTION DOES: on a log that never held a record, whoever serves it once they
// don't count goes on, and nothing is opened. Without the flag the refusal says who that is, and sends nobody to the peer.
//
// Mutations: judge who serves the log with those rows in; give up rows of a later generation too; say to re-anchor there.
func TestForcedPastSomebodysRowsAnEmptyLogIsServedAllTheSame(t *testing.T) {
	t.Parallel()
	own := HeldRecord{StreamCreatedAt: atHour(0), Seq: 1, StoredAt: atHour(1)}
	for name, c := range map[string]struct {
		runs   bool
		silent bool
		gen    uint32
		served bool
	}{
		"beside one that serves it":     {runs: true, served: true},
		"beside one that is stopped":    {},
		"beside one that doesn't say":   {runs: true, silent: true},
		"past rows of a later reanchor": {runs: true, gen: 1},
	} {
		away := GivenUp{Node: "node-c", Generation: c.gen, Seq: 4, StoredAt: atHour(4)}
		in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: atHour(0), FirstSeq: 1,
			RegisterReadable: true, ReadBefore: &own, Ahead: []AheadPeer{{GivenUp: away}}}
		peers := []PeerStanding{{GivenUp: GivenUp{Node: "node-b"}, Created: atHour(0), Runs: c.runs, AsksNothing: !c.silent},
			{GivenUp: away, Live: true, Created: atHour(0)}}
		if err := in.Weigh(t.Context(), stoodLog{}, peers, nil, nil); err != nil {
			t.Fatal(err)
		}
		guard := ReanchorGuard{Confirm: ConfirmationOf(in.StreamCreatedAt), Discard: true}
		_, err := PermitReanchor(in, guard)
		said, _ := Tell(err)
		if beside := strings.Contains(said, `"node-b" serves PROBE without that`) && !strings.Contains(said, "re-anchor") &&
			!strings.Contains(said, "force flag") && strings.Contains(said, "no node can write to it until"); !errors.Is(err, ErrReanchorRefused) ||
			!strings.Contains(said, "node-c") || beside != c.served {
			t.Errorf("%s: without the force flag it says %q (%v), want node-c named, and node-b as serving it and no flag: %v", name, said, err, c.served)
		}
		// NOR SENT TO RE-ANCHOR ON node-c, where node-b may serve the log.
		if may := !c.served && c.gen == 0; strings.Contains(said, "this command says once another node serves the log") != may {
			t.Errorf("%s: it says %q, want what to do about node-c left until another node serves the log: %v", name, said, may)
		}
		guard.Force = true
		plan, err := PermitReanchor(in, guard)
		if err != nil || (plan.Case == ReanchorServed) != c.served || c.served != (plan.Generation == 0) ||
			c.served != slices.Equal(plan.WritesWaitOn, []string{"node-c"}) {
			t.Errorf("%s: with it = %+v (%v), want it served in the generation that is open: %v", name, plan, err, c.served)
		}
	}
}

// A NODE THAT HOLDS NOTHING YET READS THE WHOLE LOG, whatever generation was opened there since: one that is new beside a
// log somebody re-anchored spares it another generation.
//
// Mutations: hold its number against that generation.
func TestANewNodeServesALogThatWasReanchoredBefore(t *testing.T) {
	t.Parallel()
	own := HeldRecord{StreamCreatedAt: atHour(0), Generation: 1, Seq: 12, StoredAt: atHour(12)}
	in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: atHour(0), KeyedTo: atHour(0),
		Generation: 1, OwnOpened: 1, FirstSeq: 1, LastSeq: 5, Position: 5, RegisterReadable: true, ReadBefore: &own}
	log := stoodLog{1: atHour(1), 2: atHour(2), 3: atHour(3), 4: atHour(4), 5: atHour(5)}
	peer := PeerStanding{GivenUp: GivenUp{Node: "node-new"}, Live: true, Created: atHour(0), Runs: true, AsksNothing: true}
	if err := in.Weigh(t.Context(), log, []PeerStanding{peer}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if which, _, err := in.Case(); err != nil || which != ReanchorServed {
		t.Fatalf("case %q (%v), want %s", which, err, ReanchorServed)
	}
}

// ONE FROM BEFORE THE RESTORE ISN'T STARTED ON ITS OLD ROWS, on which it refuses the log and stops the writes of whoever
// serves it: they are moved aside first, or it is evicted. The force flag goes past it.
//
// Mutations: say to start it first; judge its row by the sequence alone; pass over what the row says of itself.
func TestANodeFromBeforeTheRestoreIsNotStartedOnItsRows(t *testing.T) {
	t.Parallel()
	own := HeldRecord{StreamCreatedAt: atHour(0), Seq: 12, StoredAt: atHour(12)}
	log := stoodLog{1: atHour(1), 2: atHour(2), 3: atHour(3), 4: atHour(4), 5: atHour(5)}
	for name, peer := range map[string]PeerStanding{
		"past the log's end":          {GivenUp: GivenUp{Seq: 11, StoredAt: atHour(11)}},
		"where the log holds another": {GivenUp: GivenUp{Seq: 4, StoredAt: atHour(9)}},
		"by what its row says of it":  {GivenUp: GivenUp{Seq: 4, StoredAt: atHour(4)}, Diverged: true},
	} {
		peer.Node, peer.Live, peer.Created = "node-b", true, atHour(0)
		in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: atHour(0),
			KeyedTo: atHour(0), FirstSeq: 1, LastSeq: 5, Position: 4, RegisterReadable: true, ReadBefore: &own}
		if err := in.Weigh(t.Context(), log, []PeerStanding{peer}, nil, nil); err != nil {
			t.Fatal(err)
		}
		answered := ReanchorGuard{Confirm: ConfirmationOf(in.StreamCreatedAt), Discard: true}
		_, err := in.permit(answered)
		said, _ := Tell(err)
		if !errors.Is(err, ErrReanchorRefused) || strings.Contains(said, "FIRST") ||
			!strings.Contains(said, `"node-b" isn't running, and its rows end at a record that PROBE doesn't hold`) ||
			!strings.Contains(said, MoveAside+" before it starts, or evict it, which gives up what only its rows hold (`crewlet retention evict node-b") {
			t.Errorf("%s: it says %q (%v), want its rows moved aside or its eviction", name, said, err)
		}
		answered.Force = true
		if plan, err := in.permit(answered); err != nil || plan.Generation != 1 {
			t.Errorf("%s, forced: %+v (%v), want generation 1", name, plan, err)
		}
	}
}

// A NODE THAT HOLDS WHAT THE LOG LOST COMES BEFORE THE ANSWER, though another serves the log: going on here gives up on
// this node what that one's rows still hold. The refusal names it with both ways, and the force flag goes past it.
//
// Mutations: ask about it only where a generation is opened; let the discard flag go past it.
func TestAPeerWithAnotherHistoryComesBeforeTheAnswer(t *testing.T) {
	t.Parallel()
	own := HeldRecord{StreamCreatedAt: atHour(0), Seq: 12, StoredAt: atHour(12)}
	log := stoodLog{1: atHour(1), 2: atHour(2), 3: atHour(3), 4: atHour(4), 5: atHour(5)}
	peers := []PeerStanding{
		{GivenUp: GivenUp{Node: "node-b", Seq: 5, StoredAt: atHour(5)}, Runs: true, AsksNothing: true},
		{GivenUp: GivenUp{Node: "node-c", Seq: 11, StoredAt: atHour(11)}, Runs: true, AsksNothing: true},
	}
	for i := range peers {
		peers[i].Live, peers[i].Created = true, atHour(0)
	}
	in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: atHour(0),
		KeyedTo: atHour(0), FirstSeq: 1, LastSeq: 5, Position: 5, RegisterReadable: true, ReadBefore: &own,
		Ahead: []AheadPeer{{GivenUp: peers[1].GivenUp}}}
	if err := in.Weigh(t.Context(), log, peers, nil, nil); err != nil {
		t.Fatal(err)
	}
	answered := ReanchorGuard{Confirm: ConfirmationOf(in.StreamCreatedAt), Discard: true}
	_, err := in.permit(answered)
	if said, _ := Tell(err); !errors.Is(err, ErrReanchorRefused) || !strings.Contains(said, `"node-c" reached 11`) ||
		!strings.Contains(said, `evict "node-c" on node-b (`) || !strings.Contains(said, "or stop it, "+MoveAside) {
		t.Fatalf("beside a node that serves the log it says %q (%v), want node-c named with both ways", said, err)
	}
	answered.Force = true
	if plan, err := in.permit(answered); err != nil || plan.Case != ReanchorServed || plan.Generation != 0 {
		t.Fatalf("forced: %+v (%v), want case %s and no new generation", plan, err, ReanchorServed)
	}
}

// NO EVICTION IS OFFERED TO A NODE THAT CAN'T EVICT, neither by the status nor by the refusal: one whose rows, or none, end
// below a trimmed log's first record or below the floor that a trim published, which a restore leaves standing. Whoever
// isn't running is started, or its rows are moved aside, and where it is gone for good the force flag goes on. A node whose
// rows reach both is offered it, and so is one without rows on a log that no trim touched.
//
// Mutations: name the eviction wherever a node isn't running; go by the log's first record alone; name it nowhere.
func TestANodeThatCannotEvictIsOfferedNoEviction(t *testing.T) {
	t.Parallel()
	own := HeldRecord{StreamCreatedAt: atHour(0), Seq: 12, StoredAt: atHour(12)}
	floor := func(gen uint32, at uint64) TrimmedAt { return TrimmedAt{Known: true, Generation: gen, Floor: at} }
	for name, c := range map[string]struct {
		first   uint64
		seq     uint64 // where this node's rows end, 0 for none
		trim    TrimmedAt
		evicted bool
	}{
		"no rows, on a trimmed log":              {first: 4},
		"no rows, below the floor":               {first: 1, trim: floor(0, 9)},
		"rows at the log's end, below the floor": {first: 1, seq: 5, trim: floor(0, 9)},
		"no rows, on a log from its beginning":   {first: 1, evicted: true},
		"rows that reach the floor":              {first: 1, seq: 4, trim: floor(0, 5), evicted: true},
		"rows on a trimmed log":                  {first: 4, seq: 4, trim: floor(0, 4), evicted: true},
	} {
		for which, parted := range map[string]bool{"may serve the log": false, "is from before the restore": true} {
			log := stoodLog{4: atHour(4), 5: atHour(5)}
			if c.first == 1 {
				log[1], log[2], log[3] = atHour(1), atHour(2), atHour(3)
			}
			peer := PeerStanding{GivenUp: GivenUp{Node: "node-b", Seq: 5, StoredAt: atHour(5)}, Live: true, Created: atHour(0), Diverged: parted}
			in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: atHour(0), FirstSeq: c.first,
				LastSeq: 5, Position: c.seq, RegisterReadable: true, ReadBefore: &own, Trimmed: c.seq == 0 && c.first > 1, Trim: c.trim}
			if c.seq > 0 {
				in.KeyedTo = atHour(0)
			}
			if err := in.Weigh(t.Context(), log, []PeerStanding{peer}, nil, nil); err != nil {
				t.Fatal(err)
			}
			status, _ := Tell(in.withReadElsewhere(nil))
			if !strings.Contains(status, `"node-b" isn't running`) || !strings.Contains(status, "re-run with the force flag") ||
				strings.Contains(status, "retention evict") != c.evicted {
				t.Errorf("%s, and the other %s: the status says %q, want the force flag, and the eviction offered: %v", name, which,
					status, c.evicted)
			}
			answered := ReanchorGuard{Confirm: ConfirmationOf(in.StreamCreatedAt), Discard: true}
			_, err := in.permit(answered)
			said, _ := Tell(err)
			if !errors.Is(err, ErrReanchorRefused) || !strings.Contains(said, "re-run with the force flag") ||
				strings.Contains(said, "retention evict") != c.evicted {
				t.Errorf("%s, and the other %s: it says %q (%v), want the force flag, and the eviction offered: %v", name, which, said,
					err, c.evicted)
			}
			answered.Force = true
			if plan, err := in.permit(answered); err != nil || plan.Generation != 1 || plan.Cursor != max(c.first-1, c.seq) {
				t.Errorf("%s, and the other %s, forced: %+v (%v), want generation 1 opened from where the rows end", name, which, plan, err)
			}
		}
	}
}

// WHO IS AWAY COMES FIRST, before a generation is opened that it would come back to: it may serve the log as it is, which
// nobody knows until it runs. The force flag goes past it, and so does its eviction. ONE THAT RUNS AND DOESN'T SAY whether
// it asks itself may serve the log just as well, and says it within a minute.
//
// ONE THAT ASKED as it stopped doesn't: started first, it would refuse the log as well.
//
// Mutations: open the generation past either; name one that says it, or asked, that lost the same, or whose rows are of another
// generation; ask for it once the record that opens the generation is on the log.
func TestANodeThatIsAwayIsStartedBeforeAGenerationIsOpened(t *testing.T) {
	t.Parallel()
	own := HeldRecord{StreamCreatedAt: atHour(0), Seq: 12, StoredAt: atHour(12)}
	log := stoodLog{1: atHour(1), 2: atHour(2), 3: atHour(3), 4: atHour(4), 5: atHour(5)}
	for name, c := range map[string]struct {
		peer  func(*PeerStanding)
		facts func(*ReanchorInputs)
		first bool
		again bool // it runs and says nothing yet, so the command is run again
	}{
		"it stopped at the log's end": {first: true},
		"its row is an older one":     {peer: func(p *PeerStanding) { p.Seq, p.StoredAt = 2, atHour(2) }, first: true},
		"it stopped, and asked":       {peer: func(p *PeerStanding) { p.Asks = true }},
		"it stopped, and asked the same": {peer: func(p *PeerStanding) { p.Asks = true }, facts: func(in *ReanchorInputs) {
			in.PeersRead = []PeerRead{{Node: "node-b", Read: own}}
		}},
		"it runs, and asks":              {peer: func(p *PeerStanding) { p.Runs, p.Asks = true, true }},
		"it runs, and doesn't say":       {peer: func(p *PeerStanding) { p.Runs = true }, again: true},
		"it does, and holds nothing":     {peer: func(p *PeerStanding) { p.Runs, p.Seq = true, 0 }, again: true},
		"it does, past the log's end":    {peer: func(p *PeerStanding) { p.Runs, p.Seq = true, 9 }},
		"it does, where it diverged":     {peer: func(p *PeerStanding) { p.Runs, p.Diverged = true, true }},
		"it does, in another generation": {peer: func(p *PeerStanding) { p.Runs, p.Generation = true, 1 }},
		"it does, and lost the same": {peer: func(p *PeerStanding) { p.Runs = true }, facts: func(in *ReanchorInputs) {
			in.PeersRead = []PeerRead{{Node: "node-b", Read: own}}
		}},
		"it holds nothing yet":        {peer: func(p *PeerStanding) { p.Seq = 0 }, first: true},
		"it is of another generation": {peer: func(p *PeerStanding) { p.Generation = 1 }},
		"it is of a deleted log":      {peer: func(p *PeerStanding) { p.Live = false }},
		"it lost the same": {facts: func(in *ReanchorInputs) {
			in.PeersRead = []PeerRead{{Node: "node-b", Read: own}}
		}},
		"the generation's record is on the log": {facts: func(in *ReanchorInputs) { in.OwnOpened, in.OwnHere = 1, true }},
	} {
		peer := PeerStanding{GivenUp: GivenUp{Node: "node-b", Seq: 5, StoredAt: atHour(5)}, Live: true, Created: atHour(0)}
		if c.peer != nil {
			c.peer(&peer)
		}
		in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: atHour(0),
			KeyedTo: atHour(0), FirstSeq: 1, LastSeq: 5, Position: 4, RegisterReadable: true, ReadBefore: &own}
		if c.facts != nil {
			c.facts(&in)
		}
		if err := in.Weigh(t.Context(), log, []PeerStanding{peer}, nil, nil); err != nil {
			t.Fatal(err)
		}
		answered := ReanchorGuard{Confirm: ConfirmationOf(in.StreamCreatedAt), Discard: true}
		plan, err := in.permit(answered)
		said, _ := Tell(err)
		if named := errors.Is(err, ErrReanchorRefused) && strings.Contains(said, `"node-b" isn't running`) &&
			strings.Contains(said, "start it FIRST"); named != c.first || !c.first && !c.again && (err != nil && peer.Generation == 0) {
			t.Errorf("%s: %+v, %q (%v), want it named first: %v", name, plan, said, err, c.first)
		}
		if err == nil && plan.Case == ReanchorServed {
			t.Errorf("%s: %+v, want no node taken for one that serves the log", name, plan)
		}
		if again := errors.Is(err, ErrReanchorRefused) && strings.Contains(said, `"node-b" runs, and its row doesn't say`) &&
			strings.Contains(said, "re-run in a minute") && strings.Contains(said, "taking a long snapshot") &&
			strings.Contains(said, "`statelog_read_before_unjudged`") && strings.Contains(said, "(upgrade it)"); again != c.again {
			t.Errorf("%s: %+v, %q (%v), want the command run again: %v", name, plan, said, err, c.again)
		}
		answered.Force = true
		if plan, err = in.permit(answered); (c.first || c.again) && (err != nil || plan.Case != ReanchorLost || plan.Generation != 1) {
			t.Errorf("%s, forced: %+v (%v), want generation 1", name, plan, err)
		}
	}
}

// WHOM NO NODE CAN WRITE PAST is told by the log and the row alone, however far this node's own rows reach: the peer whose
// rows end past the log or at another record than it holds, and one that says itself that the log diverged. Not one of
// another log or generation, one that lags, or one whose record a trim took.
//
// Mutations: go by these rows; pass over what the row says of itself; count one that a trim passed, or of another log or
// generation; leave whom the writes wait on out of the refusal.
func TestTheWritesWaitOnWhoseRowsTheLogLost(t *testing.T) {
	t.Parallel()
	own := HeldRecord{StreamCreatedAt: atHour(0), Seq: 12, StoredAt: atHour(12)}
	log := stoodLog{3: atHour(3), 4: atHour(4), 5: atHour(5)}
	beside := PeerStanding{GivenUp: GivenUp{Node: "node-b", Seq: 5, StoredAt: atHour(5)}, Live: true, Created: atHour(0),
		Runs: true, AsksNothing: true}
	second := beside
	second.Node = "node-d"
	for name, c := range map[string]struct {
		peer  func(*PeerStanding)
		waits bool
	}{
		"behind, on the log":                  {func(*PeerStanding) {}, false},
		"past its end":                        {func(p *PeerStanding) { p.Seq = 9 }, true},
		"at another record":                   {func(p *PeerStanding) { p.StoredAt = atHour(9) }, true},
		"on the log, diverged by its word":    {func(p *PeerStanding) { p.Diverged = true }, true},
		"with no instant":                     {func(p *PeerStanding) { p.StoredAt = time.Time{} }, false},
		"below the first record":              {func(p *PeerStanding) { p.Seq, p.StoredAt = 1, atHour(9) }, false},
		"below it, diverged by its word":      {func(p *PeerStanding) { p.Seq, p.Diverged = 1, true }, true},
		"at 0, and had read past the end":     {func(p *PeerStanding) { p.Seq, p.Stood.Seq = 0, 9 }, false},
		"past its end, of a log before it":    {func(p *PeerStanding) { p.Seq, p.Live = 9, false }, false},
		"past its end, in another generation": {func(p *PeerStanding) { p.Seq, p.Generation = 9, 1 }, false},
	} {
		peer := PeerStanding{GivenUp: GivenUp{Node: "node-c", Seq: 4, StoredAt: atHour(4)}, Live: true, Created: atHour(0)}
		c.peer(&peer)
		for rows, at := range map[string]uint64{"read to its end": 5, "still behind": 3, "empty yet": 0} {
			in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: atHour(0), FirstSeq: 3,
				LastSeq: 5, Position: at, RegisterReadable: true, ReadBefore: &own, Ahead: []AheadPeer{{GivenUp: peer.GivenUp}}}
			if at > 0 {
				in.KeyedTo = atHour(0)
			}
			if err := in.Weigh(t.Context(), log, []PeerStanding{beside, second, peer}, nil, nil); err != nil {
				t.Fatal(err)
			}
			guard := ReanchorGuard{Confirm: ConfirmationOf(in.StreamCreatedAt), Discard: true}
			_, err := in.permit(guard)
			said, _ := Tell(err)
			if err != nil && !strings.Contains(said, `"node-b" and "node-d" serve PROBE without that`) ||
				strings.Contains(said, `no node can write to it until the rows of "node-c" are given up`) != (c.waits && err != nil) {
				t.Errorf("%s, its own rows %s: it says %q (%v), want the writes waiting on it said: %v", name, rows, said, err, c.waits)
			}
			guard.Force = true
			plan, err := in.permit(guard)
			if err != nil || plan.Case != ReanchorServed || slices.Contains(plan.WritesWaitOn, "node-c") != c.waits || len(plan.WritesWaitOn) > 1 {
				t.Errorf("%s, its own rows %s: %+v (%v), want the writes waiting on it: %v", name, rows, plan, err, c.waits)
			}
		}
	}
}

// WHERE THE GENERATION THAT IS OPEN IS PASSED, for what this node had read in it, a peer that had read further there is
// looked at first, as before any other reanchor that opens one: whoever goes past it ends its question. The force flag
// accepts that, and the discard flag doesn't. Where the rows go on in the open one, nobody's question ends.
//
// Mutation: go on whatever a peer had read.
func TestGoingPastAnOpenGenerationLooksAtWhatAPeerHadRead(t *testing.T) {
	t.Parallel()
	for name, opens := range map[string]bool{"it opens the next one": true, "it goes on in it": false} {
		in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: atHour(0), KeyedTo: atHour(0),
			FirstSeq: 1, LastSeq: 9, RegisterReadable: true, Followed: &Followed{Generation: 1, From: 0, Cursor: 4},
			PeersRead: []PeerRead{{Node: "node-b", Read: HeldRecord{StreamCreatedAt: atHour(0), Generation: 1, Seq: 30, StoredAt: atHour(30)}}}}
		if opens {
			in.ReadBefore = &HeldRecord{StreamCreatedAt: atHour(0), Generation: 1, Seq: 20, StoredAt: atHour(20)}
		}
		_, err := in.permitFollowing(ReanchorGuard{Discard: true})
		said, _ := Tell(err)
		if refused := errors.Is(err, ErrReanchorRefused) && strings.Contains(said, "node-b had read PROBE"); refused != opens {
			t.Errorf("%s: it says %q (%v), want node-b looked at first: %v", name, said, err, opens)
		}
		if plan, err := in.permitFollowing(ReanchorGuard{Discard: true, Force: true}); err != nil || plan.Opens != opens {
			t.Errorf("%s: with the force flag = %+v (%v), want it to go on", name, plan, err)
		}
	}
}

// WHERE THE REGISTER CAN'T BE READ WHOLE, one that serves the log is no proof that nobody holds what this node had read: the
// answer waits for it, and with the force flag it doesn't.
//
// Mutation: answer by the rows that could be read.
func TestAServedAnswerWaitsForTheRegister(t *testing.T) {
	t.Parallel()
	own := HeldRecord{StreamCreatedAt: atHour(0), Seq: 1, StoredAt: atHour(1)}
	for _, readable := range []bool{true, false} {
		in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: atHour(0), FirstSeq: 1,
			RegisterReadable: readable, ReadBefore: &own}
		peers := []PeerStanding{{GivenUp: GivenUp{Node: "node-b"}, Created: atHour(0), Runs: true, AsksNothing: true}}
		if err := in.Weigh(t.Context(), stoodLog{}, peers, nil, nil); err != nil {
			t.Fatal(err)
		}
		guard := ReanchorGuard{Confirm: ConfirmationOf(in.StreamCreatedAt), Discard: true}
		plan, err := PermitReanchor(in, guard)
		if said, _ := Tell(err); readable != (err == nil && plan.Case == ReanchorServed) ||
			!readable && !strings.Contains(said, "whether another node still holds that is unknown") {
			t.Errorf("register read whole %v: %+v, %q (%v)", readable, plan, said, err)
		}
		guard.Force = true
		if plan, err := PermitReanchor(in, guard); err != nil || plan.Case != ReanchorServed {
			t.Errorf("with the force flag, register read whole %v: %+v (%v), want it served", readable, plan, err)
		}
	}
}
