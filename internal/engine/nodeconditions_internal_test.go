package engine

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/statelog"
)

// onEveryLog is node's row of the register, written d before now.
func onEveryLog(node string, d time.Duration) coord.NodePositions {
	row := coord.NodePositions{NodeID: node, Domains: map[string]coord.DomainPosition{},
		StoredAt: coord.StoredOn[coord.InPositions](time.Now().Add(-d))}
	for _, name := range registeredNames() {
		row.Domains[name] = coord.DomainPosition{Generation: 1, Seq: 1}
	}
	return row
}

// evictedOn is node-a evicted from the first n logs that carry evictions, each of which was read.
func evictedOn(n int) logEvictions {
	evicted := logEvictions{}
	for _, domain := range registeredDomains() {
		if !domain.ClaimsIdentity() {
			continue
		}
		var tombs []statelog.Tombstone
		if len(evicted) < n {
			tombs = []statelog.Tombstone{{NodeID: "node-a"}}
		}
		evicted.landed(domain.Name(), statelog.LogEvictions{Tombstones: tombs, Read: true})
	}
	return evicted
}

// WHO SHOULD RUN AND DOESN'T IS TOLD BY WHAT THE COMPANY'S STORES KEEP OF IT: a node that a log still
// counts, or that went to come back, whose engine doesn't run as far as either of them says, and that
// nobody stopped. For how long nothing has come from it is the later of its row and its word, each
// measured on its own store's clock, and the register's to when anybody last wrote there: one that
// takes no writes says of nobody that they are gone.
//
// Mutation: go by one of the two alone, or by the earlier; measure the rows to now; list one that
// runs, that every log has let go of, that starts for the first time, that was stopped or removed, or
// the node that reads; pass over one whose stop the record keeps no longer, or that somebody has back;
// take a node's word to have been
// written as it lapsed, or one that went as said by any other's term; say of one that nobody told
// that somebody did.
func TestWhoShouldRunAndDoesNot(t *testing.T) {
	t.Parallel()
	every, carry := len(registeredNames()), len(evictedOn(0))
	// wrote is what node-a said of itself last, which lapses in left from now.
	wrote := func(state coord.AwayState, left time.Duration, reason coord.AwayReason) func() coord.NodeAway {
		return func() coord.NodeAway {
			n := isAway("node-a", state)
			n.Reason, n.Until, n.Since, n.Trying = reason, clockHere().DeadlineIn(left), time.Now().Add(-time.Hour), 3*time.Minute
			n.Failed = &coord.NodeFailure{Error: "no such key", Tries: 7, Since: time.Now().Add(-50 * time.Minute)}
			return n
		}
	}
	// byItself is word of a node that nobody told.
	byItself := func(word func() coord.NodeAway) func() coord.NodeAway {
		return func() coord.NodeAway {
			n := word()
			n.By, n.ByKind, n.OperatorID = "", "", ""
			return n
		}
	}
	// stopped is word of what stood in for the engine of a node that somebody stopped.
	stopped := func(left time.Duration) func() coord.NodeAway {
		return func() coord.NodeAway {
			n := isStopped("node-a")
			n.Until = clockHere().DeadlineIn(left)
			return n
		}
	}
	const back, none, day = coord.AwayRestart, time.Duration(-1), 24 * time.Hour
	for name, tc := range map[string]struct {
		row   time.Duration // how long before the last write to the register its own was, none where it never wrote
		still time.Duration // how long ago that last write was
		holds string
		word  func() coord.NodeAway
		// forgotten is whether the record keeps that word no longer.
		forgotten bool
		evicted   int
		removals  []coord.NodeRemoval
		logs      int           // how many logs are said to count it
		silent    time.Duration // none where it isn't one of them
	}{
		"it takes work":                                     {holds: "node-a:1", silent: none},
		"it was killed at work":                             {row: 20 * time.Minute, logs: every, silent: 20 * time.Minute},
		"it runs and may not take work":                     {row: 5 * time.Second, logs: every, silent: 5 * time.Second},
		"nobody has written since":                          {row: 5 * time.Second, still: time.Hour, logs: every, silent: 5 * time.Second},
		"it drains":                                         {word: wrote(coord.AwayDraining, time.Minute, coord.AwayDrain), silent: none},
		"it went a while ago":                               {row: time.Hour, word: wrote(coord.AwayGone, 2*time.Minute, back), logs: every, silent: returnWithin - 2*time.Minute},
		"it was to be back by now":                          {row: time.Hour, word: wrote(coord.AwayGone, -2*time.Minute, back), logs: every, silent: returnWithin + 2*time.Minute},
		"it is starting":                                    {row: time.Hour, word: wrote(coord.AwayStarting, 30*time.Second, back), logs: every, silent: awayTTL - 30*time.Second},
		"it is starting and nobody told it to":              {row: time.Hour, word: byItself(wrote(coord.AwayStarting, 30*time.Second, back)), logs: every, silent: awayTTL - 30*time.Second},
		"it was killed as it started":                       {row: time.Hour, word: wrote(coord.AwayStarting, -5*time.Minute, back), logs: every, silent: 5*time.Minute + awayTTL},
		"it wrote its row after its word":                   {row: 10 * time.Second, word: wrote(coord.AwayStarting, -5*time.Minute, back), logs: every, silent: 10 * time.Second},
		"its engine can't start":                            {row: time.Hour, word: wrote(coord.AwayFailed, 30*time.Second, back), logs: every, silent: awayTTL - 30*time.Second},
		"it keeps no data and was killed at work":           {row: none, silent: none},
		"it keeps no data and was to be back by now":        {row: none, word: wrote(coord.AwayGone, -time.Minute, back), silent: returnWithin + time.Minute},
		"it starts for the first time":                      {row: none, word: wrote(coord.AwayStarting, 30*time.Second, coord.AwayStart), silent: none},
		"it starts for the first time on a new disk":        {row: time.Hour, word: wrote(coord.AwayStarting, 30*time.Second, coord.AwayStart), logs: every, silent: awayTTL - 30*time.Second},
		"it is evicted from one log":                        {row: time.Hour, evicted: 1, logs: every - 1, silent: time.Hour},
		"it is evicted from every log":                      {row: time.Hour, evicted: carry, silent: none},
		"it is evicted from every log and its engine tried": {row: time.Hour, evicted: carry, word: wrote(coord.AwayFailed, 30*time.Second, back), silent: none},
		"somebody stopped it":                               {row: time.Hour, word: stopped(30 * time.Second), silent: none},
		"somebody removes it":                               {row: time.Hour, removals: removalsAt("node-a", coord.RemovalMoves), silent: none},
		"somebody removed it":                               {row: time.Hour, removals: removalsAt("node-a", coord.RemovalOut), silent: none},
		"somebody removed another":                          {row: time.Hour, removals: removalsAt("node-c", coord.RemovalOut), logs: every, silent: time.Hour},
		"somebody has it back":                              {row: time.Hour, removals: removalsAt("node-a", coord.RemovalReturns), logs: every, silent: time.Hour},
		"and nothing answers for it":                        {row: 20 * day, word: stopped(-20 * day), silent: none},
		"and nothing has for longer than that is kept":      {row: 40 * day, word: stopped(-coord.StoppedKept - time.Minute), forgotten: true, logs: every, silent: 40 * day},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				rows := []coord.NodePositions{keptFor(onEveryLog("node-b", tc.still), 5*time.Minute)}
				if tc.row != none {
					rows = append(rows, onEveryLog("node-a", tc.still+tc.row))
				}
				// Of the node that reads nothing but this is left, and nobody judges it.
				record, leases := recordsAway(t.Context(), t, isAway("node-b", coord.AwayGone)), coordmem.New()
				if tc.holds != "" {
					holdsPresence(t, leases, "node-a", tc.holds)
				}
				want := statelog.NodeCondition{Node: "node-a", Logs: tc.logs, StartWithin: 40 * time.Minute, Silent: tc.silent,
					Listened: 5 * time.Minute}
				want.Heard = time.Now().Add(-tc.silent - tc.still)
				if tc.word != nil {
					writesAway(t.Context(), t, record, tc.word())
				}
				if tc.word != nil && !tc.forgotten {
					word := tc.word()
					want.Since, want.Told, want.Trying = time.Now().Add(-time.Hour), word.By != "", 3*time.Minute
					want.Tries, want.FailedSince = 7, time.Now().Add(-50*time.Minute)
				}
				e := &Engine{id: "node-b", backends: &Backends{Coord: leases, Fleet: record}}
				where, err := e.whereAll(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				got, err := nodesRead{self: "node-b", rows: rows, rowsRead: true, where: &where, evicted: evictedOn(tc.evicted),
					removals: tc.removals, removalsRead: true, now: clockHere(), ttl: awayTTL, startWithin: 40 * time.Minute}.conditions()
				if err != nil {
					t.Fatal(err)
				}
				for i := range got {
					got[i].Heard, got[i].Since, got[i].FailedSince = got[i].Heard.Local(), got[i].Since.Local(), got[i].FailedSince.Local()
				}
				var wanted []statelog.NodeCondition
				if tc.silent != none {
					want.Heard, want.Since, want.FailedSince = want.Heard.Local(), want.Since.Local(), want.FailedSince.Local()
					wanted = append(wanted, want)
				}
				if len(got) != len(wanted) || len(got) == 1 && !sameCondition(got[0], wanted[0]) {
					t.Errorf("the nodes that should run and don't are %+v, want %+v", got, wanted)
				}
			})
		})
	}
}

// removalsAt is the removal of node alone, at step.
func removalsAt(node string, step coord.RemovalStep) []coord.NodeRemoval {
	return []coord.NodeRemoval{{Node: node, Step: step}}
}

// sameCondition reports whether a and b say the same, wherever their instants were read.
func sameCondition(a, b statelog.NodeCondition) bool {
	same := a.Heard.Equal(b.Heard) && a.Since.Equal(b.Since) && a.FailedSince.Equal(b.FailedSince)
	a.Heard, a.Since, a.FailedSince = b.Heard, b.Since, b.FailedSince
	return same && reflect.DeepEqual(a, b)
}

// NOBODY IS JUDGED BY A PART OF WHAT IS KEPT: where the register, the leases and the record, whom one
// log has evicted, or whom somebody removed can't be read, the reading says that it gathered nobody,
// and what stood stands. WHOM A LOG HAS EVICTED IS NAMED BY ITSELF: this node's copy of the log says it, not the store that
// the rest comes from, where somebody would look in vain.
//
// Mutation: judge by what was read, or say of a failed read that it found nobody; name the nodes as unread over an eviction.
func TestNobodyIsJudgedByAPart(t *testing.T) {
	t.Parallel()
	now := time.Now()
	whole := nodesRead{self: "node-b", rows: []coord.NodePositions{onEveryLog("node-b", 0), onEveryLog("node-a", time.Hour)},
		rowsRead: true, where: &fleetWhere{}, evicted: evictedOn(0), removalsRead: true, now: clockHere(), ttl: awayTTL}
	for name, tc := range map[string]struct {
		spoil  func(*nodesRead)
		unread []statelog.Source
	}{
		"everything is read":         {func(*nodesRead) {}, nil},
		"the register isn't":         {func(n *nodesRead) { n.rows, n.rowsRead = nil, false }, []statelog.Source{statelog.SourceNodes}},
		"where the nodes are isn't":  {func(n *nodesRead) { n.where = nil }, []statelog.Source{statelog.SourceNodes}},
		"whom one log evicted isn't": {func(n *nodesRead) { n.evicted = evictedOn(0); delete(n.evicted, "iam") }, []statelog.Source{statelog.SourceEvictions}},
		"who was removed isn't":      {func(n *nodesRead) { n.removalsRead = false }, []statelog.Source{statelog.SourceNodes, statelog.SourceRemovals}},
	} {
		n := whole
		tc.spoil(&n)
		var out statelog.Reading
		n.reading(now, &out)
		judged := len(tc.unread) == 0
		if read := !out.NodesAt.IsZero(); read != judged || len(out.Nodes) != map[bool]int{true: 1}[judged] {
			t.Errorf("%s: the reading holds %+v as of %v, want them judged: %v", name, out.Nodes, out.NodesAt, judged)
		}
		var unread []statelog.Source
		for _, u := range statelog.UnreadOf(out) {
			unread = append(unread, u.Source)
		}
		if !slices.Equal(unread, tc.unread) {
			t.Errorf("%s: the reading names as unread %v, want %v", name, unread, tc.unread)
		}
	}
}

// A REMOVAL IS SAID TO WAIT ONLY WHERE SOMEBODY CAN SEE TO IT: each that isn't over is said with what it waits for itself, which is nothing for
// one that only comes after another, or that is on its way. One that is out is over, and where they can't be read nobody is said to have none.
//
// Mutation: say it of one that is out, or of the first alone; have one wait for the one before it; count from now; take a read that failed
// for one that found none.
func TestOnlyARemovalThatSomebodyCanSeeToIsSaidToWait(t *testing.T) {
	t.Parallel()
	now := time.Now()
	since := fleettime.StoredStarted(now.Add(-40 * time.Minute))
	is := func(node string, step coord.RemovalStep, waits string) coord.NodeRemoval {
		return coord.NodeRemoval{Node: node, Step: step, Waits: waits, Since: since}
	}
	after := is("node-3", coord.RemovalMoves, "")
	after.Behind = "node-2"
	read := nodesRead{self: "node-b", removalsRead: true, now: clockHere(), removals: []coord.NodeRemoval{
		is("node-0", coord.RemovalReturns, "start it"), is("node-1", coord.RemovalOut, ""), is("node-2", coord.RemovalStops, "ceo still works there"),
		after, is("node-4", coord.RemovalReturns, "")}}
	var out statelog.Reading
	read.reading(now, &out)
	var said []statelog.NodeRemovalCondition
	for _, one := range out.NodeRemovals {
		if one.For < 40*time.Minute || one.For > 41*time.Minute || !one.Since.Equal(since.Shown()) {
			t.Errorf("%s has stood like that for %v since %v, want 40 minutes since %v", one.Node, one.For, one.Since, since.Shown())
		}
		one.For, one.Since = 0, time.Time{}
		said = append(said, one)
	}
	want := []statelog.NodeRemovalCondition{{Node: "node-0", Returns: true, Waits: "start it"}, {Node: "node-2", Waits: "ceo still works there"},
		{Node: "node-3"}, {Node: "node-4", Returns: true}}
	if !slices.Equal(said, want) || !out.NodeRemovalsAt.Equal(now) {
		t.Errorf("those that aren't over are %+v as of %v, want %+v as of %v", said, out.NodeRemovalsAt, want, now)
	}
	read.removalsRead, out = false, statelog.Reading{}
	if read.reading(now, &out); len(out.NodeRemovals) != 0 || !out.NodeRemovalsAt.IsZero() {
		t.Errorf("unread, they are %+v as of %v, want nobody judged", out.NodeRemovals, out.NodeRemovalsAt)
	}
}

// FOR HOW LONG ANYBODY WAS HEARD IS IN THE REGISTER ITSELF: each data node's row says since when it has
// been kept, by the store's stamps of the rows before it, so one that has just started reads there
// what the others heard while it was down. After the whole company was down, or its store took no
// writes, that begins again; and what a node that is gone kept once says nothing of now.
//
// Mutation: write a row that goes on with none, or with one from before the break; go by the row of
// a node that is gone, or by the shortest of them.
func TestForHowLongAnybodyWasHeard(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmem.NewFleet()
		nodes := map[string]*stateLog{}
		for _, node := range []string{"node-a", "node-b", "node-c"} {
			nodes[node] = &stateLog{fleet: fleet, nodeID: node}
		}
		// heard has each of them write its row once a heartbeat, for as long as d, and is what the
		// register says after that.
		heard := func(d time.Duration, writes ...string) time.Duration {
			t.Helper()
			for range d / statelog.PositionHeartbeat {
				time.Sleep(statelog.PositionHeartbeat)
				for _, node := range writes {
					nodes[node].publishPositions(t.Context())
				}
			}
			rows, _, err := fleet.ReadablePositions(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			_, listened := registerKept(rows)
			return listened
		}
		const beat, most = statelog.PositionHeartbeat, 10 * time.Minute
		if got := heard(beat, "node-a"); got != 0 {
			t.Errorf("by the first row of all somebody was heard for %v", got)
		}
		if got := heard(most, "node-a", "node-b", "node-c"); got != most {
			t.Errorf("after %v somebody was heard for %v", most, got)
		}
		if got := heard(most, "node-a"); got != 2*most {
			t.Errorf("with one node left somebody was heard for %v, want %v", got, 2*most)
		}
		if got := heard(beat, "node-b"); got != 2*most {
			t.Errorf("as another comes back somebody was heard for %v, want what the first says, %v", got, 2*most)
		}
		time.Sleep(keptRowGap - 2*beat) // The one that stayed is as late as a node may be that runs.
		if got := heard(beat, "node-a"); got != 2*most+keptRowGap {
			t.Errorf("after some late heartbeats somebody was heard for %v, want %v", got, 2*most+keptRowGap)
		}
		time.Sleep(keptRowGap)
		if got := heard(beat, "node-a"); got != 0 {
			t.Errorf("after one more nobody can have missed them, and somebody was heard for %v", got)
		}
		time.Sleep(48 * time.Hour)
		if got := heard(beat, "node-c"); got != 0 {
			t.Errorf("as the first is back after nobody was there, somebody was heard for %v", got)
		}
		if got := heard(4*beat, "node-c"); got != 4*beat {
			t.Errorf("and then for %v, want %v", got, 4*beat)
		}
	})
}

// oneKeepsItsRow is a fleet whose register has been kept by one node, for kept, while each other's
// row is older by silent.
type oneKeepsItsRow struct {
	wholeFleet
	node         string
	kept, silent time.Duration
}

func (o oneKeepsItsRow) NodeRecords(ctx context.Context, read coord.NodeRecordsRead) (coord.NodeRecords, error) {
	nodes, err := o.wholeFleet.NodeRecords(ctx, read)
	rows := nodes.Positions
	for i, row := range rows {
		if row.NodeID == o.node {
			rows[i] = keptFor(row, o.kept)
		} else {
			rows[i].StoredAt = coord.StoredOn[coord.InPositions](row.StoredAt.Shown().Add(-o.silent))
		}
	}
	return nodes, err
}

// keptFor is row as one its node has kept for as long as d.
func keptFor(row coord.NodePositions, d time.Duration) coord.NodePositions {
	row.KeptSince, row.KeptTo = coord.StoredOn[coord.InPositions](row.StoredAt.Shown().Add(-d)), row.StoredAt
	return row
}

// A DATA NODE JUDGES THE OTHERS ON EVERY REPORT, from the register, from the record of the nodes away and
// from whom its logs have evicted: a server that nothing comes from any more is said to be gone, by
// when and with how many logs that wait for it, and one that goes on starting past its own rejoin
// window to be failing. An eviction ends either.
//
// Where nobody was heard for as long as that takes to say, it calls nobody gone ([registerKept]).
//
// Mutation: leave one of the reads out of the reading, or judge a start by another window than the
// node's own; go on judging a node that every log has let go of; call a node gone however short
// anybody was heard; leave out a node whose row can't be read, or judge nobody beside one.
func TestAReportJudgesTheOtherNodes(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	r := quietRetention(t, e)
	row := onEveryLog("node-gone", 0)
	if err := e.backends.Fleet.PutPositions(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	kept := oneKeepsItsRow{wholeFleet: r.fleet, node: e.id, silent: 11 * time.Minute}
	went, tries := isAway("node-went", coord.AwayStarting), isAway("node-tries", coord.AwayStarting)
	went.Until = e.FleetTime().DeadlineIn(-statelog.NodeGoneGrace)
	tries.Trying = r.cfg.RejoinWindow()
	writesAway(t.Context(), t, e.backends.Fleet, went, tries)

	said := func() map[string]string {
		out := map[string]string{}
		for _, alarm := range r.Report(t.Context()).Alarms {
			for _, entry := range alarm.Entries {
				if statelog.AboutOf(alarm.Kind) == statelog.AboutNode {
					out[entry.Key] = string(alarm.Kind) + ": " + entry.Detail
				}
			}
		}
		return out
	}
	kept.kept = 9 * time.Minute
	r.fleet = kept
	if got := said(); len(got) != 1 || got["node-tries"] == "" {
		t.Errorf("where nobody was heard for longer than %v the report judges %v, want node-tries alone", kept.kept, got)
	}
	kept.kept = 11 * time.Minute
	r.fleet = kept
	got := said()
	r.fleet = rowUnread{kept, "node-gone"}
	if beside := said(); len(beside) != len(got) || !strings.HasPrefix(beside["node-gone"], "node_gone: ") ||
		!strings.Contains(beside["node-gone"], fmt.Sprintf("%d of the company's logs", len(registeredNames()))) {
		t.Errorf("where node-gone's row can't be read the report judges %v, want what it does where it can: %v", beside, got)
	}
	r.fleet = kept
	for node, want := range map[string][]string{
		"node-gone":  {"node_gone: ", fmt.Sprintf("%d of the company's logs", len(registeredNames()))},
		"node-went":  {"node_gone: ", "since " + went.Until.Shown().Add(-e.LeaseTTL()).UTC().Format(time.RFC3339)},
		"node-tries": {"node_failing: ", "the rejoin window is 30m"},
	} {
		if slices.ContainsFunc(want, func(words string) bool { return !strings.Contains(got[node], words) }) {
			t.Errorf("of %s the report says %q, want all of %q", node, got[node], want)
		}
	}
	if len(got) != 3 {
		t.Errorf("the report judges %v, want the three nodes that should run", got)
	}

	res, err := e.core.Load().gate.Evict(t.Context(), GateRequest{Node: "node-gone",
		OpID: statelog.NewOpID(time.Now(), "evict"), By: gateOperator})
	if err != nil || !res.Complete() {
		t.Fatalf("evict node-gone: %v (%+v)", err, res)
	}
	for _, running := range identityLogs(t, e.core.Load().log) {
		waitApplied(t, running)
	}
	if after := said(); len(after) != 2 || after["node-gone"] != "" {
		t.Errorf("once node-gone is evicted from every log the report judges %v", after)
	}
}

// A NODE IS GONE ONCE ONE THAT WAS TOLD TO RESTART WOULD BE OVERDUE: the two are one promise, said
// to whoever ordered the restart and to whoever reads the alarm.
func TestANodeIsGoneWhenItsReturnIsOverdue(t *testing.T) {
	t.Parallel()
	if statelog.NodeGoneGrace != NodeReturnWait() {
		t.Errorf("a node is called gone after %v, and one that restarts is given %v", statelog.NodeGoneGrace, NodeReturnWait())
	}
}
