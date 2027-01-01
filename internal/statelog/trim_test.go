package statelog_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/statelog"
)

func baseInputs() statelog.TrimInputs {
	now := time.Now()
	return statelog.TrimInputs{
		Generation:      1,
		FleetTime:       fleetAt(now),
		CountedReadable: true,
		Counted: []statelog.NodePosition{
			{NodeID: "a", Generation: 1, Seq: 9_000, SnapshotSeq: 7_500,
				HasSnapshot: true, SnapshotGeneration: 1, At: now},
			{NodeID: "b", Generation: 1, Seq: 8_500, SnapshotSeq: 7_300,
				HasSnapshot: true, SnapshotGeneration: 1, At: now},
			{NodeID: "c", Generation: 1, Seq: 8_800, SnapshotSeq: 7_400,
				HasSnapshot: true, SnapshotGeneration: 1, At: now},
		},
		HoldsReadable:  true,
		BackupFloor:    7_000,
		BackupAt:       provedAt(now),
		BackupFloorGen: 1,
		HasBackupFloor: true,
		BackupMaxAge:   24 * time.Hour,
		FeedAckFloor:   8_900,
		HasFeed:        true,
		FeedReadable:   true,
		AgeFloor:       6_000,
		HoldStale:      statelog.TrimHoldStale,
	}
}

// THE SIX TERMS ENTER A MINIMUM, so every term can only move the trim point
// DOWN, and the age term is a LOWER bound on how long the log keeps a record.
func TestTheTrimTakesTheLowestTermAndNothingElse(t *testing.T) {
	t.Parallel()
	in := baseInputs()
	d := statelog.Trim(in.Terms())
	if d.Blocked() {
		t.Fatalf("the trim is blocked by %s: %s", d.BlockedBy, d.Detail)
	}
	// The age floor at 6 000 is the lowest of the six.
	if d.To != 6_000 {
		t.Fatalf("the trim would remove up to %d, want 6000 — the age floor is "+
			"the lowest term and every term enters a minimum", d.To)
	}
}

// A COUNTED NODE WHOSE ROW CAN'T BE READ BLOCKS THE TRIM, wherever the others stand, and the reason names the node and what ends that: it
// isn't one that has applied nothing, which somebody would wait for.
//
// Mutations: count it at zero; leave it out; name no way out.
func TestANodeWhoseRowCantBeReadBlocksTheTrimAndIsNamed(t *testing.T) {
	t.Parallel()
	in := baseInputs()
	in.Counted = append(in.Counted, statelog.NodePosition{NodeID: "x", Unread: true})
	d := statelog.Trim(in.Terms())
	if d.BlockedBy != statelog.TermApplied || d.To != 0 {
		t.Fatalf("beside x's row that can't be read the trim is blocked by %q and removes up to %d, want the applied term and nothing",
			d.BlockedBy, d.To)
	}
	for _, said := range []string{"x's row in the positions register can't be read", "Start it once", "upgrade this node",
		"crewlet retention evict x -confirm x"} {
		if !strings.Contains(d.Detail, said) {
			t.Errorf("the reason is %q, want it to say %q", d.Detail, said)
		}
	}
}

// NOR DOES A COUNTED NODE THAT CAN'T SAY ITSELF LET THE TRIM GO ON, in the log's first generation too, where the zeros on its row
// would read as a node that has applied nothing yet.
//
// Mutations: count it at zero; leave it out; name no way out.
func TestANodeThatCantSayWhereItIsBlocksTheTrimAndIsNamed(t *testing.T) {
	t.Parallel()
	for _, generation := range []uint32{0, 1} {
		in := baseInputs()
		in.Generation = generation
		in.Counted = append(in.Counted, statelog.NodePosition{NodeID: "x", Unplaced: true})
		for i := range in.Counted[:len(in.Counted)-1] {
			in.Counted[i].Generation = generation
		}
		term := statelog.Trim(in.Terms()[:1])
		if term.BlockedBy != statelog.TermApplied || term.To != 0 {
			t.Fatalf("in generation %d the term permits up to %d, blocked by %q; want nothing, and itself", generation, term.To, term.BlockedBy)
		}
		for _, said := range []string{"x can't say how far", "takes another data node's snapshot by itself", "`log_stopped`",
			"crewlet retention evict x -confirm x"} {
			if !strings.Contains(term.Detail, said) {
				t.Errorf("in generation %d the reason is %q, want it to say %q", generation, term.Detail, said)
			}
		}
	}
}

// RAISING THE AGE FLOOR CAN ONLY MOVE THE TRIM POINT DOWN: the age is a LOWER
// bound on how long the log keeps a record, never a ceiling on retention.
func TestMinAgeOnlyLowersTheTrimPoint(t *testing.T) {
	t.Parallel()
	last := ^uint64(0)
	for _, age := range []uint64{9_000, 6_000, 3_000, 0} {
		in := baseInputs()
		in.AgeFloor = age
		d := statelog.Trim(in.Terms())
		if d.Blocked() && age != 0 {
			t.Fatalf("age floor %d blocked the trim: %s", age, d.Detail)
		}
		if d.To > last {
			t.Fatalf("a LOWER age floor (%d) moved the trim point UP, from %d to "+
				"%d — the terms enter a minimum, so every one of them can only "+
				"move it down", age, last, d.To)
		}
		last = d.To
	}

	// AND A HIGHER ONE NEVER RAISES IT PAST ANOTHER TERM: above them all,
	// the lowest of the others holds the trim.
	in := baseInputs()
	in.AgeFloor = 1_000_000
	d := statelog.Trim(in.Terms())
	if d.To != in.BackupFloor {
		t.Fatalf("with an age floor above every other term the trim is at %d, "+
			"want the backup floor's %d", d.To, in.BackupFloor)
	}
}

// A COUNTED NODE'S OWN POSITION IS THE `applied` TERM, so the trim never passes
// it while the node stays counted, however long offline and whatever the age
// setting: only an eviction frees it.
//
// AND THE RECORD AT THE POSITION ITSELF IS KEPT, the bound being exclusive: a
// node whose log diverged from its rows is judged by it, and every other term
// here licenses removing it.
func TestACountedNodesPositionIsNeverTrimmedPast(t *testing.T) {
	t.Parallel()
	in := baseInputs()
	// One node far behind, reporting long ago. It is still counted.
	in.Counted = append(in.Counted, statelog.NodePosition{
		NodeID: "offline", Generation: 1, Seq: 100,
		At: time.Now().Add(-30 * 24 * time.Hour),
	})
	in.AgeFloor = 1_000_000
	in.BackupFloor = 1_000_000

	d := statelog.Trim(in.Terms())
	if d.Blocked() {
		t.Fatalf("the trim is blocked by %s: %s", d.BlockedBy, d.Detail)
	}
	if d.To > 100 {
		t.Fatalf("the trim would remove up to %d, past the offline node's own "+
			"position of 100 — an offline counted node pins the floor "+
			"indefinitely, and the only exit is an eviction", d.To)
	}
}

// A TERM THAT CANNOT BE READ BLOCKS, on the same rule the read path uses for
// an unreadable floor: the third value is not the optimistic one.
func TestAnUnreadableTermBlocksTheTrim(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		breaks func(*statelog.TrimInputs)
		want   statelog.TermName
	}{
		"the register could not be listed": {
			breaks: func(in *statelog.TrimInputs) { in.CountedReadable = false },
			want:   statelog.TermApplied,
		},
		"the holds could not be listed": {
			breaks: func(in *statelog.TrimInputs) { in.HoldsReadable = false },
			want:   statelog.TermMinHold,
		},
		"nothing has ever been backed up": {
			breaks: func(in *statelog.TrimInputs) { in.HasBackupFloor = false },
			want:   statelog.TermBackupFloor,
		},
		"the newest backup is too old": {
			breaks: func(in *statelog.TrimInputs) {
				in.BackupAt = in.FleetTime.ProvedAgo(48 * time.Hour)
			},
			want: statelog.TermBackupFloor,
		},
		"too few nodes hold a snapshot": {
			breaks: func(in *statelog.TrimInputs) {
				for i := range in.Counted {
					in.Counted[i].HasSnapshot = false
				}
			},
			want: statelog.TermSnapshotFloor,
		},
		"the wake consumer could not be read": {
			breaks: func(in *statelog.TrimInputs) { in.FeedReadable = false },
			want:   statelog.TermFeedAckFloor,
		},
		"a node reports from a dead generation": {
			breaks: func(in *statelog.TrimInputs) { in.Counted[1].Generation = 0 },
			want:   statelog.TermApplied,
		},
		"the backup is from a dead generation": {
			breaks: func(in *statelog.TrimInputs) { in.BackupFloorGen = 0 },
			want:   statelog.TermBackupFloor,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := baseInputs()
			tc.breaks(&in)
			d := statelog.Trim(in.Terms())
			if !d.Blocked() {
				t.Fatalf("the trim advanced to %d with %s", d.To, name)
			}
			if d.BlockedBy != tc.want {
				t.Fatalf("blocked by %q, want %q", d.BlockedBy, tc.want)
			}
			if d.Detail == "" {
				t.Error("the block says nothing an operator could act on")
			}
			if d.To != 0 {
				t.Errorf("a blocked trim reports removing up to %d", d.To)
			}
		})
	}
}

// A BACKUP IS JUDGED ON THE FLEET'S TIME, NEVER FRESH LATE: its taker stamps
// the copy's start on its fleet time and the trim judges it on its own, so a
// taker or a trimming node hours off the fleet's clock, as each measured,
// trims on a copy exactly as old as it is: fresh a nanosecond short of
// backup_max_age, refused at it. On raw clocks a taker three hours ahead
// stamped a copy three hours young, and one behind three hours old.
//
// Mutation: count a copy fresh at its window's end, and the edge goes red.
func TestABackupIsJudgedOnTheFleetsTimeNeverFreshLate(t *testing.T) {
	t.Parallel()
	start := time.Date(2031, 4, 1, 3, 0, 0, 0, time.UTC)
	const policy = 24 * time.Hour
	// node is a clock skew off the fleet's, which its beat measured exactly.
	node := func(skew time.Duration, at time.Time) fleettime.Clock {
		return fleettime.New(func() time.Time { return at.Add(skew) },
			func() (time.Duration, time.Duration, bool) { return skew, 0, true })
	}
	for _, c := range []struct {
		name           string
		taker, trimmer time.Duration
	}{
		{"a taker three hours ahead", 3 * time.Hour, 0},
		{"a taker three hours behind", -3 * time.Hour, 0},
		{"a trimming node three hours behind a taker three ahead", 3 * time.Hour, -3 * time.Hour},
	} {
		for _, at := range []struct {
			age   time.Duration
			fresh bool
		}{{policy - time.Nanosecond, true}, {policy, false}} {
			in := baseInputs()
			in.BackupMaxAge = policy
			in.BackupAt = node(c.taker, start).Proved()
			in.FleetTime = node(c.trimmer, start.Add(at.age))
			d := statelog.Trim(in.Terms())
			if fresh := d.BlockedBy != statelog.TermBackupFloor; fresh != at.fresh {
				t.Errorf("%s: a copy %s old reads fresh %v (%s), want %v",
					c.name, at.age, fresh, d.Detail, at.fresh)
			}
		}
	}
}

// AN ABSENT TERM IS `n/a`, NOT ZERO: zero would block a domain with no wake
// feed for ever on a term it does not have.
func TestADomainWithNoWakeFeedIsNotBlockedByOne(t *testing.T) {
	t.Parallel()
	in := baseInputs()
	in.HasFeed = false
	in.FeedAckFloor = 0
	in.FeedReadable = false

	d := statelog.Trim(in.Terms())
	if d.Blocked() {
		t.Fatalf("a domain with no wake feed is blocked by %s: %s — an absent "+
			"term is not a zero one", d.BlockedBy, d.Detail)
	}
	if d.To != 6_000 {
		t.Fatalf("the trim would remove up to %d, want 6000", d.To)
	}
	for _, term := range d.Terms {
		if term.Name == statelog.TermFeedAckFloor && !term.Absent {
			t.Error("the wake feed term is reported as present on a domain that " +
				"has none")
		}
	}
}

// THE SNAPSHOT TERM IS THE k-TH HIGHEST, not the maximum, so losing any single
// donor still leaves a usable artefact ([statelog.TermSnapshotFloor]).
func TestTheSnapshotTermSurvivesLosingOneDonor(t *testing.T) {
	t.Parallel()
	in := baseInputs()
	in.AgeFloor = 1_000_000
	in.BackupFloor = 1_000_000
	in.FeedAckFloor = 1_000_000

	d := statelog.Trim(in.Terms())
	if d.Blocked() {
		t.Fatalf("blocked by %s: %s", d.BlockedBy, d.Detail)
	}
	// Snapshots at 7 500, 7 400 and 7 300: the trim may reach one past the
	// second highest. The MAXIMUM's donor might be the one lost.
	if d.To != 7_401 {
		t.Fatalf("the trim would remove up to %d, want 7401 — the second-highest "+
			"snapshot is at 7400, and taking the highest would make one donor's "+
			"disk the whole fleet's recovery plan", d.To)
	}

	// A SOLO FLEET IS SATISFIED BY CONSTRUCTION: no snapshot loop runs, and
	// it recovers from a backup.
	solo := baseInputs()
	solo.Counted = solo.Counted[:1]
	solo.Counted[0].HasSnapshot = false
	if d := statelog.Trim(solo.Terms()); d.BlockedBy == statelog.TermSnapshotFloor {
		t.Fatal("a single node is blocked by the snapshot term — its loop does " +
			"not run, and concluding otherwise deadlocks one node for ever")
	}
	// AND IT SAYS SO IN THE DASHBOARD'S WORDS: Settings › Backups draws this
	// sentence beside the product's Artifacts, so it never says "artefact".
	for _, term := range solo.Terms() {
		if term.Name != statelog.TermSnapshotFloor {
			continue
		}
		if want := "a single node takes no snapshots; it is recovered from a " +
			"backup, which the backup term gates"; term.Detail != want {
			t.Errorf("the solo snapshot term reads %q, want %q", term.Detail, want)
		}
	}
}

// A SNAPSHOT FROM ANOTHER GENERATION IS NOT A DONOR. After a reanchor a node's
// row moves to the NEW generation at its next position heartbeat but carries
// an artefact naming the OLD one until its next daily snapshot. Counted, it
// licenses removing records no adoptable artefact covers, which a bare
// sequence could not detect.
func TestASnapshotFromAnEarlierGenerationIsNotCounted(t *testing.T) {
	t.Parallel()
	in := baseInputs()
	in.Counted[0].SnapshotGeneration = 0
	in.Counted[1].SnapshotGeneration = 0
	in.AgeFloor = 1_000_000
	in.BackupFloor = 1_000_000
	in.FeedAckFloor = 1_000_000

	d := statelog.Trim(in.Terms())
	if !d.Blocked() {
		t.Fatalf("the trim advanced to %d with one adoptable artefact in the "+
			"fleet — two are needed, and a snapshot on a dead generation names "+
			"a sequence space this log no longer has", d.To)
	}
	if d.BlockedBy != statelog.TermSnapshotFloor {
		t.Fatalf("blocked by %q, want %q", d.BlockedBy, statelog.TermSnapshotFloor)
	}
	if !strings.Contains(d.Detail, "earlier generation") {
		t.Errorf("the block reads %q — an operator seeing three nodes with "+
			"snapshots and a term saying one holds none needs the reason named",
			d.Detail)
	}

	// AND IT IS NOT A BLOCK BY ITSELF: two current artefacts beside a stale
	// one is a fleet that can recover.
	in.Counted[1].SnapshotGeneration = 1
	if d := statelog.Trim(in.Terms()); d.Blocked() {
		t.Fatalf("two current artefacts beside one stale one blocked the trim: "+
			"%s: %s", d.BlockedBy, d.Detail)
	}
}

// NOTHING FROM BEFORE A RESTORE LICENSES A TRIM of what was written since, below it: a backup holds
// none of that, a node past the end applied none of it, and what a hold there pins is unknown.
//
// Mutations: go by the generation alone; or judge a log that ends at zero, which has nothing to trim.
func TestATrimGoesByNothingPastTheLogsEnd(t *testing.T) {
	t.Parallel()
	for name, c := range map[statelog.TermName]func(in *statelog.TrimInputs, seq uint64){
		statelog.TermApplied:     func(in *statelog.TrimInputs, seq uint64) { in.Counted[0].Seq = seq },
		statelog.TermBackupFloor: func(in *statelog.TrimInputs, seq uint64) { in.BackupFloor = seq },
		statelog.TermMinHold: func(in *statelog.TrimInputs, seq uint64) {
			in.Holds = []statelog.Hold{{Owner: "n0/join", Generation: 1, Seq: seq}}
		},
	} {
		in := baseInputs()
		in.LogEnd = 9_000
		c(&in, in.LogEnd)
		if d := statelog.Trim(in.Terms()); d.Blocked() {
			t.Errorf("%s AT the end blocks the trim: %+v", name, d)
		}
		c(&in, in.LogEnd+1)
		if d := statelog.Trim(in.Terms()); d.BlockedBy != name || !strings.Contains(d.Detail, "past this log's end") {
			t.Errorf("%s past the end leaves the trim at %+v, want it blocked and the reason said", name, d)
		} else if name == statelog.TermBackupFloor && (!strings.Contains(d.Detail, "take a new backup") ||
			!strings.Contains(d.Detail, in.BackupAt.Shown().UTC().Format(time.RFC3339))) {
			t.Errorf("a backup from before the restore is told as %q, want which one and what to do", d.Detail)
		} else if name == statelog.TermBackupFloor {
			in.BackupAcked = true
			if told := statelog.Trim(in.Terms()).Detail; strings.Contains(d.Detail, "retention ack") ||
				!strings.Contains(told, "crewlet retention ack") {
				t.Errorf("a copy a person acknowledged is told as %q and one that nobody has to as %q, want the first alone to "+
					"ask for another acknowledgement", told, d.Detail)
			}
		}
		if in.LogEnd = 0; statelog.Trim(in.Terms()).Blocked() {
			t.Errorf("%s blocks the trim of a log that holds nothing", name)
		}
	}
}

// A SNAPSHOT PAST THE LOG'S END IS NO DONOR: every joiner refuses it, so records trimmed on its
// account would be in no snapshot anybody can adopt. Nor is it a block while enough others are.
//
// Mutation: count it by its generation alone.
func TestATrimCountsNoSnapshotPastTheLogsEnd(t *testing.T) {
	t.Parallel()
	in := baseInputs()
	in.LogEnd = 9_000
	if d := statelog.Trim(in.Terms()); d.Blocked() {
		t.Fatalf("the control, a log that reaches past every snapshot: %+v", d)
	}
	for i := range in.Counted[1:] {
		in.Counted[1+i].SnapshotSeq = in.LogEnd + 1
	}
	if d := statelog.Trim(in.Terms()); d.BlockedBy != statelog.TermSnapshotFloor || !strings.Contains(d.Detail, "past its end") {
		t.Errorf("with one snapshot left that a node could adopt the trim is %+v, want it blocked and the reason said", d)
	}
	in.Counted[1].SnapshotSeq = in.LogEnd
	if d := statelog.Trim(in.Terms()); d.Blocked() {
		t.Errorf("one AT the end is refused by nobody, and the trim is %+v", d)
	}
}

// ON A LOG EACH NODE RE-ANCHORS FOR ITSELF, two generations number one stream, so
// every term counts across them: judged by the generation, that log's trim stayed
// blocked for as long as the nodes stood at two. A sequence past the log's end is
// from before a restore and still blocks, whatever its generation.
func TestATrimCountsAcrossTheGenerationsOfOneStream(t *testing.T) {
	t.Parallel()
	mixed := func(own bool, end uint64) statelog.TrimInputs {
		in := baseInputs()
		in.EachOwn, in.LogEnd = own, end
		in.Counted[0].Generation, in.Counted[0].SnapshotGeneration = 0, 0
		in.Counted[1].SnapshotGeneration = 2
		in.BackupFloorGen = 0
		in.Holds = []statelog.Hold{{Owner: "n0/join", Generation: 0, Seq: 6_900}}
		return in
	}
	of := func(in statelog.TrimInputs, name statelog.TermName) statelog.Term {
		terms := in.Terms()
		return terms[slices.IndexFunc(terms, func(t statelog.Term) bool { return t.Name == name })]
	}
	names := []statelog.TermName{statelog.TermApplied, statelog.TermMinHold, statelog.TermBackupFloor, statelog.TermSnapshotFloor}
	for _, name := range names {
		if got := of(mixed(true, 9_000), name); !got.Known {
			t.Errorf("%s is unknown (%s) over two generations of one stream", name, got.Detail)
		}
		if got := of(mixed(false, 9_000), name); got.Known {
			t.Errorf("%s answers %d over two generations of a log that claims identity", name, got.Seq)
		}
		if got := of(mixed(true, 6_000), name); got.Known || !strings.Contains(got.Detail, "past") {
			t.Errorf("%s answers %+v from past the log's end, want it unknown and said", name, got)
		}
	}
	if d := statelog.Trim(mixed(true, 9_000).Terms()); d.Blocked() || d.To != 6_000 {
		t.Errorf("the trim over two generations of one stream = %+v, want it up to the age floor", d)
	}
}

// A POSITION ON ANOTHER HISTORY IS UNKNOWN, NOT LOW: a node that was down while its log
// was built anew left a number the new log has grown past, and counted as real it lets
// the trim remove what that node has yet to read. The row says so by its stream's
// instant, or by the divergence it found, on every log alike.
//
// Mutation: judge the number and the generation alone, and the trim advances to 300.
func TestAPositionOnAnotherHistoryBlocksTheTrim(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 3, 1, 9, 0, 0, 1_500, time.UTC)
	for name, tc := range map[string]struct {
		node  statelog.NodePosition
		knows bool
	}{
		"on the deleted stream":              {node: statelog.NodePosition{StreamCreatedAt: live.Add(-time.Hour)}},
		"on another record than the log's":   {node: statelog.NodePosition{StreamCreatedAt: live, LogDiverged: true}},
		"on this stream, to the microsecond": {node: statelog.NodePosition{StreamCreatedAt: live.Truncate(time.Microsecond)}, knows: true},
		"counted before its first report":    {node: statelog.NodePosition{}, knows: true},
	} {
		for _, own := range []bool{true, false} {
			in := baseInputs()
			in.EachOwn, in.LogEnd, in.StreamCreatedAt = own, 9_000, live
			for i := range in.Counted {
				in.Counted[i].StreamCreatedAt = live
			}
			tc.node.NodeID, tc.node.Generation = "down", in.Generation
			if name != "counted before its first report" {
				tc.node.Seq = 300
			}
			in.Counted = append(in.Counted, tc.node)
			terms := in.Terms()
			applied := terms[slices.IndexFunc(terms, func(t statelog.Term) bool { return t.Name == statelog.TermApplied })]
			if applied.Known != tc.knows || !tc.knows && !strings.Contains(applied.Detail, "down's last reported position is at 300") {
				t.Errorf("%s (each node's own copy: %t): %+v, want known: %t", name, own, applied, tc.knows)
			}
			if tc.node.LogDiverged && !strings.Contains(applied.Detail, "holds, or held until it was trimmed, another record") {
				t.Errorf("%s (each node's own copy: %t): it says %q, and a trim can have taken that record", name, own,
					applied.Detail)
			}
			if d := statelog.Trim(terms); !tc.knows && !d.Blocked() {
				t.Errorf("%s (each node's own copy: %t): the trim goes to %d, want it blocked", name, own, d.To)
			}
		}
	}
}

// A HOLD WATCHED UNRENEWED PAST ITS BOUND IS IGNORED, because a crashed
// adopter must not pin the log for the life of the deployment.
func TestACrashedAdoptersHoldDoesNotPinTheLogForEver(t *testing.T) {
	t.Parallel()
	in := baseInputs()
	in.Holds = []statelog.Hold{
		{Owner: "adopt-dead", Generation: 1, Seq: 10, Silent: time.Hour},
		{Owner: "adopt-live", Generation: 1, Seq: 6_500},
	}
	d := statelog.Trim(in.Terms())
	if d.Blocked() {
		t.Fatalf("blocked by %s: %s", d.BlockedBy, d.Detail)
	}
	if d.To <= 10 {
		t.Fatalf("the trim is held at %d by a hold watched unrenewed for an hour — a "+
			"single failed join would stop the fleet trimming for ever", d.To)
	}
}

// THE TRIM NAMES THE HOLDS IT READ PAST: an operator whose log was trimmed
// past a pin reads which holder the trim judged crashed, and for how long it
// watched it, beside a live hold or with none.
func TestTheTrimNamesTheHoldsItReadPast(t *testing.T) {
	t.Parallel()
	dead := statelog.Hold{Owner: "n0/backup", Generation: 1, Seq: 10, Silent: 15 * time.Minute}
	for name, tc := range map[string]struct {
		holds []statelog.Hold
		want  []string
	}{
		"with no live hold": {
			holds: []statelog.Hold{dead},
			want:  []string{"nothing else pins the log", "n0/backup", "15m0s"},
		},
		"beside a live hold": {
			holds: []statelog.Hold{dead, {Owner: "n1/join", Generation: 1, Seq: 6_500}},
			want:  []string{"n1/join pins the log at 6500", "n0/backup", "15m0s"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := baseInputs()
			in.Holds = tc.holds
			var term statelog.Term
			for _, got := range in.Terms() {
				if got.Name == statelog.TermMinHold {
					term = got
				}
			}
			for _, want := range tc.want {
				if !strings.Contains(term.Detail, want) {
					t.Fatalf("the min_hold term says %q, which lacks %q: a pin the "+
						"trim read past goes unnamed", term.Detail, want)
				}
			}
		})
	}
}

// EVERY TERM NAME IS ONE THIS BUILD KNOWS, and the set is closed.
func TestTheTrimTermsAreAClosedSet(t *testing.T) {
	t.Parallel()
	if len(statelog.TermNames) != 6 {
		t.Fatalf("%d terms, want 6", len(statelog.TermNames))
	}
	seen := map[statelog.TermName]struct{}{}
	for _, name := range statelog.TermNames {
		if !name.Valid() {
			t.Errorf("%q is in the set and reports itself invalid", name)
		}
		if _, dup := seen[name]; dup {
			t.Errorf("%q appears twice", name)
		}
		seen[name] = struct{}{}
	}
	if statelog.TermName("whatever").Valid() {
		t.Error("an unknown term reports itself valid")
	}
	// AND EVERY ONE IS EVALUATED, so a term nobody computes cannot hide.
	in := baseInputs()
	for _, name := range statelog.TermNames {
		var found bool
		for _, term := range in.Terms() {
			if term.Name == name {
				found = true
			}
		}
		if !found {
			t.Errorf("%q is a term and nothing evaluates it", name)
		}
	}
}

// THE TRIM AND A TRANSFER RACE, AND THE HOLD DECIDES IT. A joining node replays
// the tail its artefact stops at, the tail the trim deletes. One arm per state
// of the hold, each with its own correct answer; any wrong one looks the same
// to the joiner: the records between the artefact and the live stream are gone.
func TestTrimRacesATransfer(t *testing.T) {
	t.Parallel()

	// ARM 1 — THE HOLD IS TAKEN BEFORE THE TICK READS IT: the adopter pins
	// the tail before a byte is fetched, so no later tick's minimum passes it.
	t.Run("a hold taken before the tick pins the tail", func(t *testing.T) {
		t.Parallel()
		in := baseInputs()
		in.AgeFloor = 9_000
		in.Holds = []statelog.Hold{{Owner: "joiner", Generation: 1, Seq: 4_000}}
		d := statelog.Trim(in.Terms())
		if d.Blocked() {
			t.Fatalf("blocked by %s: %s", d.BlockedBy, d.Detail)
		}
		if d.To != 4_000 {
			t.Fatalf("the trim would remove up to %d while a transfer holds "+
				"4000 — the hold is the whole mechanism, not a hint", d.To)
		}
	})

	// ARM 2 — THE HOLD IS RENEWED FOR THE WHOLE TRANSFER, which outlives many
	// ticks. It renews through the engine's one holder ([statelog.HoldTail]),
	// never by hand, so the case certifies the holder that runs, and the trim
	// reads it through its watch. The watch's clock runs through five stale
	// bounds, the trim asked after every renewal.
	t.Run("a renewed hold pins the tail for as long as the copy runs", func(t *testing.T) {
		t.Parallel()
		clock := &stepClock{now: time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)}
		register := memory.NewFleet()
		pinAt(t.Context(), t, register, time.Millisecond, 4_000, nil)
		watch := &statelog.HoldWatch{Now: clock.Now}
		var last uint64
		for tick := range 5 * 4 {
			last = renewedPast(t, register, last).Revision
			clock.advance(statelog.TrimHoldStale / 4)
			holds, silent, err := watch.Read(t.Context(), register)
			if err != nil {
				t.Fatalf("read the holds: %v", err)
			}
			in := baseInputs()
			in.AgeFloor = 9_000
			for _, h := range holds {
				last = max(last, h.Revision)
				pos := h.Streams[heldStream]
				in.Holds = append(in.Holds, statelog.Hold{Owner: h.Owner,
					Generation: pos.Generation, Seq: pos.Seq, Silent: silent[h.Owner]})
			}
			if d := statelog.Trim(in.Terms()); d.To != 4_000 {
				t.Fatalf("tick %d, %s into the copy, would remove up to %d (%s), "+
					"want 4000", tick, time.Duration(tick+1)*statelog.TrimHoldStale/4,
					d.To, d.Detail)
			}
		}
	})

	// ARM 3 — THE HOLDER CRASHED: a hold nothing renews cannot pin the log
	// for ever.
	t.Run("a crashed holder stops pinning the tail", func(t *testing.T) {
		t.Parallel()
		in := baseInputs()
		in.AgeFloor = 9_000
		in.Holds = []statelog.Hold{{
			Owner: "joiner", Generation: 1, Seq: 4_000,
			Silent: statelog.TrimHoldStale + time.Second,
		}}
		d := statelog.Trim(in.Terms())
		if d.Blocked() {
			t.Fatalf("blocked by %s: %s", d.BlockedBy, d.Detail)
		}
		if d.To == 4_000 {
			t.Fatal("a hold watched unrenewed for longer than the stale bound " +
				"still pins the log, which is a crashed joiner holding a " +
				"company's retention open indefinitely")
		}
	})

	// ARM 4 — THE TRIM WON ANYWAY (an operator's purge, a hold never taken,
	// a floor that moved under a retry): the snapshot is not installed, or
	// the joiner would come up on a replay tail that no longer exists.
	t.Run("an artefact the fleet trimmed past is not installed", func(t *testing.T) {
		t.Parallel()
		h := newJoinHarness(t)
		h.stillUsable = func(context.Context, statelog.Manifest) (map[string]statelog.Placement, error) {
			return nil, errors.New("the trim floor is 6000 and this artefact stops at 4000")
		}
		_, err := h.adopter(t).Join(t.Context())
		if err == nil {
			t.Fatal("an artefact the fleet trimmed past during the transfer was " +
				"installed: the node comes up with a checkpoint below the log's " +
				"first surviving sequence and nothing to replay from")
		}
		if !strings.Contains(err.Error(), "stopped being usable") {
			t.Fatalf("the refusal is %q and does not say the artefact went stale "+
				"during the transfer", err)
		}
		// AND THE LIVE DATABASE SURVIVED. Step 7 is before step 9, which
		// is the one place the engine replaces a database.
		if h.closes.Load() != 0 {
			t.Errorf("the live database was closed %d time(s) for an install "+
				"that must never have started", h.closes.Load())
		}
		if h.held.Load() != 1 || h.released.Load() != 1 {
			t.Errorf("held=%d released=%d: a refused join must not leave the log "+
				"pinned", h.held.Load(), h.released.Load())
		}
	})
}

// TestANodeWhoseArtefactOmitsADomainIsNotCountedInThatDomainsFloor: a node
// holding no usable artefact is not a donor, since counting it licenses
// removing records no adoptable artefact covers. The engine's own case proves
// a node whose artefact is short of a domain stamps nothing, which arrives here
// as HasSnapshot false.
func TestANodeWhoseArtefactOmitsADomainIsNotCountedInThatDomainsFloor(t *testing.T) {
	t.Parallel()
	in := baseInputs()
	// node-c's newest artefact predates a domain this build registers, so
	// it stamped nothing and reaches the trim holding none.
	in.Counted[2].HasSnapshot = false
	in.Counted[2].SnapshotSeq = 0

	d := statelog.Trim(in.Terms())
	if d.Blocked() {
		t.Fatalf("two donors out of three blocked the trim on %s: %s", d.BlockedBy, d.Detail)
	}

	// CONTROL: with one donor left, the floor must stop being known —
	// losing any single donor still has to leave a usable artefact.
	in.Counted[1].HasSnapshot = false
	in.Counted[1].SnapshotSeq = 0
	if d := statelog.Trim(in.Terms()); !d.Blocked() {
		t.Errorf("one donor and two nodes holding nothing trimmed to %d — a node "+
			"whose artefact no joiner can adopt must not count as a donor", d.To)
	} else if d.BlockedBy != statelog.TermSnapshotFloor {
		t.Errorf("blocked by %s, want %s", d.BlockedBy, statelog.TermSnapshotFloor)
	}
}

// ONE COUNTED NODE IS NOBODY'S STRAGGLER: a healthy single-node company's
// applied term must not read as a fleet member behind, to bring back or evict.
func TestTheAppliedTermOnASingleNodeNamesNoStraggler(t *testing.T) {
	t.Parallel()
	in := baseInputs()
	in.Counted = in.Counted[:1]
	terms := in.Terms()
	applied := terms[0]
	if applied.Name != statelog.TermApplied {
		t.Fatalf("the first term is %q, want applied", applied.Name)
	}
	if strings.Contains(applied.Detail, "behind") || strings.Contains(applied.Detail, "(s)") {
		t.Errorf("the applied term on one node reads %q", applied.Detail)
	}
	if !strings.Contains(applied.Detail, "only counted node") {
		t.Errorf("the applied term on one node reads %q, want it to say the node is the only one", applied.Detail)
	}
}
