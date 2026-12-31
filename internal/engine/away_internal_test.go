package engine

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

const awayTTL = 45 * time.Second

// clockHere is a fleet's clock in a case where every node's is the same.
func clockHere() fleettime.Clock {
	return fleettime.New(time.Now, func() (time.Duration, time.Duration, bool) { return 0, 0, true })
}

// awayOn keeps node's entry on fleet, for the process called boot.
func awayOn(t *testing.T, fleet coord.NodesAwayRecords, node, boot string) *awayKept {
	t.Helper()
	a := newAwayKept(node, node+":"+boot, fleet, clockHere, awayTTL, func() int { return 2 },
		func() bool { return true })
	a.start(t.Context())
	t.Cleanup(a.halt)
	return a
}

// ordered is node's entry once it was told to do what reason says.
func ordered(node, boot string, reason coord.AwayReason) coord.NodeAway {
	return coord.NodeAway{Node: node, Boot: node + ":" + boot, Reason: reason, State: coord.AwayDraining,
		By: "ada", ByKind: iam.ActorHuman, OperatorID: "op-1", Since: time.Now().UTC()}
}

// standsAs is node's entry on the record as it stands now, false where the node holds
// nobody up.
func standsAs(t *testing.T, fleet coord.NodesAwayRecords, node string) (coord.NodeAway, bool) {
	t.Helper()
	synctest.Wait()
	away, err := fleet.NodesAway(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	entry, on := away.Of(node)
	return entry, on && entry.Standing(clockHere())
}

// A NODE HOLDS THE OTHERS UP FOR AS LONG AS ITS PROCESS ANSWERS FOR IT, and no longer:
// however long its drain takes, and not once the process is gone without a word.
//
// Mutation: don't renew the entry, or renew one nobody answers for.
func TestANodeIsAwayForAsLongAsItsProcessSaysSo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmem.NewFleet()
		a := awayOn(t, fleet, "node-a", "1")
		a.put(ordered("node-a", "1", coord.AwayDrain))
		for range 5 {
			time.Sleep(awayTTL)
			entry, away := standsAs(t, fleet, "node-a")
			if !away || entry.State != coord.AwayDraining || entry.InFlight != 2 {
				t.Fatalf("after another %v the record says %+v (standing: %v), want a drain waiting for 2 turns",
					awayTTL, entry, away)
			}
		}
		a.halt()
		time.Sleep(awayTTL + time.Second)
		if entry, away := standsAs(t, fleet, "node-a"); away {
			t.Errorf("a node whose process is gone still holds the others up: %+v", entry)
		}
	})
}

// WHAT A NODE OWES AS ITS PROCESS ENDS: its return, where it was told to restart or its engine
// can't go on, and any other nothing, one of those included that was stopped on the way.
//
// Mutation: leave a stop on the record, or take a restart off it; say of an engine that can't
// go on that it was stopped, or of a stop by what runs the node that whoever had it restart asked
// for it.
func TestOnlyANodeThatRestartsIsOwedBack(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		does func(*awayKept)
		// owed is how long the node is given to come back, zero for none.
		owed time.Duration
	}{
		"told to restart": {func(a *awayKept) { a.put(ordered("node-a", "1", coord.AwayRestart)) }, returnWithin},
		"told to drain":   {func(a *awayKept) { a.put(ordered("node-a", "1", coord.AwayDrain)) }, 0},
		"told nothing":    {func(a *awayKept) { a.drains(coord.AwayStop, time.Now().UTC()) }, 0},
		"it can't go on":  {func(a *awayKept) { a.drains(coord.AwayRestart, time.Now().UTC()) }, returnWithin},
		"it can't go on, and is stopped": {func(a *awayKept) {
			a.drains(coord.AwayRestart, time.Now().UTC())
			a.stop()
		}, 0},
		"told to restart and then stopped": {func(a *awayKept) {
			a.put(ordered("node-a", "1", coord.AwayRestart))
			a.stop()
		}, 0},
		"stopped and then told to restart": {func(a *awayKept) {
			a.stop()
			a.put(ordered("node-a", "1", coord.AwayRestart))
		}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fleet := coordmem.NewFleet()
				a := awayOn(t, fleet, "node-a", "1")
				tc.does(a)
				entry, away := standsAs(t, fleet, "node-a")
				if !away {
					t.Fatal("the premise: the node isn't on the record while it drains")
				}
				if entry.Reason == coord.AwayStop && entry.Ordered() {
					t.Errorf("a stop by what runs the node is said to be what %s asked for", entry.By)
				}
				a.at(coord.AwayDrained, "")
				a.halt()
				if err := a.leave(t.Context()); err != nil {
					t.Fatal(err)
				}
				entry, away = standsAs(t, fleet, "node-a")
				if tc.owed == 0 {
					if away {
						t.Fatalf("a node that owes no return is on the record: %+v", entry)
					}
					return
				}
				if !away || entry.State != coord.AwayGone || entry.InFlight != 0 {
					t.Fatalf("the record says %+v (standing: %v), want a node that is gone and comes back", entry, away)
				}
				time.Sleep(tc.owed - time.Second)
				if _, away := standsAs(t, fleet, "node-a"); !away {
					t.Errorf("it was given less than %v to come back", tc.owed)
				}
				time.Sleep(2 * time.Second)
				if _, away := standsAs(t, fleet, "node-a"); away {
					t.Errorf("it holds the others up past the %v it was given", tc.owed)
				}
			})
		})
	}
}

// WHAT IS LEFT OF A NODE THAT SOMEBODY STOPPED IS WHO DID, AND WHEN, and nothing of what it did on
// its way down: for as long as what stands in for its engine needs to take the word over, and as
// the word of nobody where what runs the node stops that as well. It holds nobody up.
//
// Mutation: take the entry off, or leave it as it was; have it stand where nothing answers for the
// node any longer, or lapse where something is about to.
func TestWhatIsLeftOfANodeThatSomebodyStopped(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		does func(a *awayKept, says coord.NodeAway)
		// answered is whether something is to answer for the node from here on.
		answered bool
	}{
		"told to stop":                {func(a *awayKept, says coord.NodeAway) { a.put(says) }, true},
		"and stopped by its machine":  {func(a *awayKept, says coord.NodeAway) { a.put(says); a.stop() }, false},
		"its machine stopped it then": {func(a *awayKept, says coord.NodeAway) { a.stop(); a.put(says) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fleet := coordmem.NewFleet()
				a, says := awayOn(t, fleet, "node-a", "1"), ordered("node-a", "1", coord.AwayStop)
				tc.does(a, says)
				a.at(coord.AwayWaiting, "a copy of 1 stream is still being made")
				if entry, away := standsAs(t, fleet, "node-a"); !away || entry.State != coord.AwayWaiting || entry.By != "ada" {
					t.Fatalf("the premise: the record says %+v (standing: %v) while the node goes", entry, away)
				}
				a.halt()
				if err := a.leave(t.Context()); err != nil {
					t.Fatal(err)
				}
				entry, stands := standsAs(t, fleet, "node-a")
				want := coord.NodeAway{Node: "node-a", Reason: coord.AwayStop, State: coord.AwayStopped, By: "ada",
					ByKind: iam.ActorHuman, OperatorID: "op-1", Since: says.Since, Until: entry.Until}
				if !reflect.DeepEqual(entry, want) || stands != tc.answered {
					t.Errorf("the record says %+v (standing: %v), want %+v (%v)", entry, stands, want, tc.answered)
				}
				if others, err := awayOn(t, fleet, "node-b", "1").others(t.Context(), standsAway); err != nil || len(others) > 0 {
					t.Errorf("a node that was stopped holds another up: %+v (%v)", others, err)
				}
				time.Sleep(awayTTL + time.Second)
				if entry, stands = standsAs(t, fleet, "node-a"); entry.State != coord.AwayStopped || stands {
					t.Errorf("the record says %+v (standing: %v) once nothing has answered for it for a while", entry, stands)
				}
			})
		})
	}
}

// A NODE IS STOPPED ONLY WHERE THE RECORD HAS ROOM TO GO ON SAYING SO, which is judged before it
// goes: once it is down, nobody could tell it from one that is gone.
//
// Mutation: look for room among the nodes on their way alone.
func TestANodeIsNotStoppedWithoutRoomToSaySo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet, stopped := coordmem.NewFleet(), make([]coord.NodeAway, coord.MaxNodesStopped)
		for i := range stopped {
			stopped[i] = isStopped("down-" + strconv.Itoa(i))
		}
		writesAway(t.Context(), t, fleet, stopped...)
		a := awayOn(t, fleet, "node-a", "1")
		if err := a.claim(t.Context(), ordered("node-a", "1", coord.AwayStop), standsAway); !errors.Is(err, coord.ErrNodesAwayFull) {
			t.Errorf("a stop with no room to say so is answered %v", err)
		}
		if entry, says := a.current(); says {
			t.Errorf("the node says %+v of itself after a stop that was refused", entry)
		}
		if err := a.claim(t.Context(), ordered("node-a", "1", coord.AwayRestart), standsAway); err != nil {
			t.Errorf("a restart, which needs none of it, is refused: %v", err)
		}
	})
}

// startsAs is node-a's process called boot as it begins to start, whatever records says of the
// node, which ran before or never did.
func startsAs(t *testing.T, records coord.NodesAwayRecords, boot string, ran bool) *awayKept {
	t.Helper()
	next := newAwayKept("node-a", "node-a:"+boot, records, clockHere, awayTTL, func() int { return 0 },
		func() bool { return true })
	if err := next.takeOver(t.Context(), time.Now().UTC(), ran); err != nil && !errors.Is(err, errStoreDown) {
		t.Fatal(err)
	}
	next.start(t.Context())
	t.Cleanup(next.halt)
	return next
}

// startsOn is node-a's next process as it begins to start, after one that ran.
func startsOn(t *testing.T, records coord.NodesAwayRecords) *awayKept {
	t.Helper()
	return startsAs(t, records, "2", true)
}

// fails ends a, whose engine couldn't start, as [Engine.Stop] ends one.
func (a *awayKept) fails(t *testing.T) {
	t.Helper()
	a.drains(coord.AwayStop, time.Now().UTC())
	a.at(coord.AwayDrained, "")
	a.halt()
	if err := a.leave(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// THE NEXT PROCESS ANSWERS FOR THE RETURN, however long its start takes, and has paid it
// once it has started. One that fails gives nobody more time than the node had, which is all
// of it from the start on where the one before was killed and couldn't say: as it went where
// somebody had told it to, or at work, where nobody had.
//
// Mutation: don't take the entry over, or count a failed start's return from its end; give the
// node of one that was killed what its last beat left; have one that crashed at work owe none.
func TestAStartAnswersForTheReturnItsNodeOwes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ killed, crashed, starts bool }{
		"it starts": {starts: true}, "it fails": {}, "it fails after one that was killed": {killed: true},
		"it starts after a crash": {killed: true, crashed: true, starts: true},
		"it fails after a crash":  {killed: true, crashed: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fleet := coordmem.NewFleet()
				before, by := awayOn(t, fleet, "node-a", "1"), ""
				if !tc.crashed {
					by = "ada"
					before.put(ordered("node-a", "1", coord.AwayRestart))
				}
				synctest.Wait()
				before.halt()
				if !tc.killed {
					if err := before.leave(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				owed := time.Now().Add(returnWithin)
				time.Sleep(time.Minute)
				if tc.killed {
					owed = time.Now().Add(returnWithin)
				}

				next := startsOn(t, fleet)
				time.Sleep(5 * time.Minute)
				entry, away := standsAs(t, fleet, "node-a")
				if !away || entry.Reason != coord.AwayRestart || entry.State != coord.AwayStarting ||
					entry.Boot != "node-a:2" || entry.By != by || entry.Failed != nil {
					t.Fatalf("the record says %+v (standing: %v), want the new process starting for %q", entry, away, by)
				}

				if tc.starts {
					next.started()
					if entry, away := standsAs(t, fleet, "node-a"); away {
						t.Fatalf("a node that has started is on the record: %+v", entry)
					}
					return
				}
				next.fails(t)
				if entry, away = standsAs(t, fleet, "node-a"); !away || entry.State != coord.AwayGone {
					t.Fatalf("the record says %+v (standing: %v), want a node still owed back", entry, away)
				}
				time.Sleep(time.Until(owed) - time.Second)
				if _, away := standsAs(t, fleet, "node-a"); !away {
					t.Errorf("a failed start left the node less than the %v it had", returnWithin)
				}
				time.Sleep(2 * time.Second)
				if _, away := standsAs(t, fleet, "node-a"); away {
					t.Errorf("a failed start gave the node more than the %v it had", returnWithin)
				}
			})
		})
	}
}

// A NODE THAT HAS STARTED IS AWAY UNTIL IT HOLDS ITS PRESENCE, under which it takes work: where the
// process before it was killed, that one's lease keeps it away for a while yet, with an engine that
// runs, and nothing said any more of the tries that failed. Where it is refused for longer than a
// lease can outlast its holder, a second process runs under the node's name, and what this one says
// would hide that. A presence it holds before its start is over ends nothing.
//
// Mutation: take it off the record as its start ends, or as it gets its presence; go on saying that
// it starts, or what failed before; leave it there for as long as it has none, or until its next
// beat once it has one.
func TestAStartedNodeIsAwayUntilItHoldsItsPresence(t *testing.T) {
	t.Parallel()
	for name, gets := range map[string]bool{"once the dead one's lapsed": true, "never": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var holds atomic.Bool
				fleet := coordmem.NewFleet()
				next := startsOn(t, fleet)
				next.present = holds.Load
				next.set(func(says *coord.NodeAway) *coord.NodeAway {
					says.Failed = &coord.NodeFailure{Error: "no such key", Tries: 1, Since: says.Since}
					return says
				})
				is := func(want coord.AwayState, when string) {
					t.Helper()
					entry, away := standsAs(t, fleet, "node-a")
					if entry.State != want || away != (want != "") || (entry.Failed != nil) != (want == coord.AwayStarting) {
						t.Errorf("%s the record says %+v (standing: %v), want it %q", when, entry, away, want)
					}
				}
				holds.Store(true)
				next.joined()
				is(coord.AwayStarting, "with its presence, and its start not over,")
				holds.Store(false)
				next.started()
				is(coord.AwayJoining, "once it has started, without its presence,")
				if gets {
					time.Sleep(awayTTL)
					is(coord.AwayJoining, "a term later")
					holds.Store(true)
					next.joined()
					is("", "with its presence")
					return
				}
				time.Sleep(2*awayTTL - time.Second)
				is(coord.AwayJoining, "just before two terms are over")
				time.Sleep(awayTTL / 3)
				is("", "a beat after they are")
			})
		})
	}
}

// WHAT SENDS A NODE AWAY THAT JOINS THE OTHERS IS WHAT THE RECORD SAYS FROM THEN ON, as of any that
// has started: whoever stops it, or an engine that can't go on. As long as the start isn't over, it
// is that start which didn't come off.
//
// Mutation: leave a drain to the entry of the start that is over, or take it from one that isn't.
func TestAStartedNodeThatGoesSaysThatItGoes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		started bool
		goes    coord.AwayReason
		says    coord.AwayReason
		state   coord.AwayState
	}{
		"stopped":                  {true, coord.AwayStop, coord.AwayStop, coord.AwayDraining},
		"its engine can't go on":   {true, coord.AwayRestart, coord.AwayRestart, coord.AwayDraining},
		"stopped before it is up":  {false, coord.AwayStop, coord.AwayRestart, coord.AwayStarting},
		"it fails before it is up": {false, coord.AwayRestart, coord.AwayRestart, coord.AwayStarting},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fleet := coordmem.NewFleet()
				next := startsOn(t, fleet)
				next.present = func() bool { return false }
				if tc.started {
					next.started()
				}
				next.drains(tc.goes, time.Now().UTC())
				if entry, away := standsAs(t, fleet, "node-a"); !away || entry.Reason != tc.says || entry.State != tc.state {
					t.Errorf("the record says %+v (standing: %v), want %s and %s", entry, away, tc.says, tc.state)
				}
			})
		})
	}
}

// WHAT A NODE DOES IS ON THE RECORD FOR AS LONG AS IT HOLDS NO PRESENCE THAT SAYS SO: as it starts, as it
// takes no work any more and once it is gone to come back. One that was stopped does nothing. How far it is
// with where the files are is there while its engine runs, and they go through it, and so is which of the
// fleet's keys it has, under which it seals and signs.
//
// Mutation: say it of none, or only as it starts; keep what the process before it did; say it of one that
// was stopped; say of the files that a node is anywhere with them before its engine runs, or after; the same
// of the keys.
func TestWhatANodeDoesIsOnTheRecordWhileItIsAway(t *testing.T) {
	t.Parallel()
	boot := testBootstrap(t)
	for name, tc := range map[string]struct {
		order NodeOrder
		does  string
	}{"restarts": {restart, "seats"}, "is stopped": {stop, ""}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				f.files, f.keys = filesIn(t, f.record, aStore{onBroker, memobj.New()}), fleetKeysOn(t, f.record, &boot)
				writesAway(t.Context(), t, f.record, func() coord.NodeAway {
					before := isAway("node-a", coord.AwayGone)
					before.Roles = "data,mail"
					return before
				}())
				says := func(when, does string, runs bool) {
					t.Helper()
					entry, stands := f.says(t, "node-a")
					if !stands || entry.Roles != does {
						t.Errorf("as it %s the record says %+v (standing: %v), want that it does %q", when, entry, stands, does)
					}
					if is := entry.Files; (is != nil) != runs || runs && is.Version != f.files.State().Version {
						t.Errorf("as it %s it is said to be this far with the files: %+v; does its engine run: %v", when, is, runs)
					}
					if has := entry.Keys; (has != nil) != runs || runs && has.Newest != f.keys.Says().Newest {
						t.Errorf("as it %s it is said to have these keys: %+v; does its engine run: %v", when, has, runs)
					}
				}
				f.started(t, "node-b", nil) // So that the company can do without it.
				e := f.node(t, "node-a", "1", nil)
				synctest.Wait()
				says("starts", "seats", false)
				e.takeOrders(t.Context())
				synctest.Wait()
				if _, err := e.FleetNodes().Order(t.Context(), "node-a", drain); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				says("takes no work", "seats", true)
				if _, err := e.FleetNodes().Order(t.Context(), "node-a", tc.order); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				e.leaveAway(t.Context()) // As its process ends.
				says(name, tc.does, false)
			})
		})
	}
}

// A START THAT NOBODY ORDERED IS ON THE RECORD AS WELL, for as long as it takes: until it has
// started, a node that crashed works no more than one that was told to restart, and one that ran
// before is taken for one that restarts. It is nobody's but its own, whatever the process before it
// was doing, and whether or not that can be read.
//
// Mutation: say nothing of it, or not where the record can't be read; take the drain over that
// it ended; say of a node that never ran that it restarts, or of one that did that it doesn't.
func TestAStartNobodyOrderedIsOnTheRecord(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		killed coord.AwayReason // what the process before it was away for as it was killed, if it was
		down   time.Duration    // for how long the record can't be read
		ran    bool
	}{
		"after nothing":                        {},
		"after another first start":            {killed: coord.AwayStart},
		"after nobody can tell":                {down: time.Second},
		"of one that ran, after a crash":       {ran: true},
		"of one that ran, after a drain":       {ran: true, killed: coord.AwayDrain},
		"of one that ran, after a stop":        {ran: true, killed: coord.AwayStop},
		"of one that ran, and nobody can tell": {ran: true, down: time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fleet := coordmem.NewFleet()
				if c.killed != "" {
					killed := awayOn(t, fleet, "node-a", "1")
					killed.put(ordered("node-a", "1", c.killed))
					synctest.Wait()
					killed.halt()
				}
				began := time.Now()
				back := began.Add(c.down)
				next := startsAs(t, unreachableFor{fleet, func() bool { return time.Now().Before(back) }}, "2", c.ran)
				reason := coord.AwayStart
				if c.ran {
					reason = coord.AwayRestart
				}
				for range 5 {
					time.Sleep(awayTTL)
					entry, away := standsAs(t, fleet, "node-a")
					if !away || entry.Reason != reason || entry.State != coord.AwayStarting || entry.Failed != nil ||
						entry.Boot != "node-a:2" || entry.By != "" || !entry.Since.Equal(began) {
						t.Fatalf("the record says %+v (standing: %v), want the new process's %s, for nobody, since %v",
							entry, away, reason, began)
					}
				}
				next.started()
				if entry, away := standsAs(t, fleet, "node-a"); away {
					t.Errorf("a node that has started is on the record: %+v", entry)
				}
			})
		})
	}
}

// NOBODY WAITS FOR A NODE THAT NEVER RAN, however its first start ends: somebody is adding it, and
// nothing that stands in for its engine says more of it.
//
// Mutation: have it owe its return, or leave its last word on the record until that lapses.
func TestAFirstStartOwesNoReturn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ started, stopped bool }{
		"it fails":                     {},
		"it is stopped":                {stopped: true},
		"it ends before it has joined": {started: true},
		"it is stopped before it has":  {started: true, stopped: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fleet := coordmem.NewFleet()
				next := startsAs(t, fleet, "1", false)
				next.present = func() bool { return false }
				if tc.started {
					next.started()
				}
				if entry, away := standsAs(t, fleet, "node-a"); !away || entry.Reason != coord.AwayStart {
					t.Fatalf("the premise: the record says %+v (standing: %v) as the node starts", entry, away)
				}
				if tc.stopped {
					next.stop()
				} else {
					next.fails(t)
				}
				synctest.Wait()
				record, err := fleet.NodesAway(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if len(record.Nodes) != 0 {
					t.Errorf("the record still says %+v", record.Nodes)
				}
			})
		})
	}
}

// EACH START COUNTS THE ONE BEFORE IT THAT WAS KILLED, which could say nothing of that itself: how
// many in a row, since when, and for how long the node has been starting in all. However long
// it takes to be started again, and whatever another node writes meanwhile, it goes on, and a
// restart that somebody ordered stays theirs. A start that comes off ends the row.
//
// Mutation: don't count one, or count it as the first; date the row by the latest, or by the start
// that finds it; let each start tell its own time alone; keep the row, or the time, of a node that
// has started.
func TestEachStartCountsTheOneKilledBeforeIt(t *testing.T) {
	t.Parallel()
	const beat = awayTTL / 3
	for name, tc := range map[string]struct {
		by    string
		joins bool // the start that comes off doesn't hold its presence at once
	}{
		"after a crash":                   {},
		"told to restart":                 {by: "ada"},
		"and joins the others in the end": {joins: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fleet := coordmem.NewFleet()
				if tc.by != "" {
					before := awayOn(t, fleet, "node-a", "0")
					before.put(ordered("node-a", "0", coord.AwayRestart))
					before.halt()
					if err := before.leave(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				first := time.Now().Add(beat) // The last word of the first that is killed.
				says := func(tries int, trying time.Duration) {
					t.Helper()
					entry, away := standsAs(t, fleet, "node-a")
					if !away || entry.Reason != coord.AwayRestart || entry.By != tc.by || entry.Trying != trying ||
						(entry.Failed != nil) != (tries > 0) {
						t.Fatalf("the record says %+v (standing: %v), want a restart for %q, tried for %v, after %d that failed",
							entry, away, tc.by, trying, tries)
					}
					if f := entry.Failed; f != nil && (f.Tries != tries || !f.Since.Equal(first) || f.Error == "") {
						t.Fatalf("the record says that it failed as %+v, want %d tries since %v", *f, tries, first)
					}
				}
				starts := func(n int) *awayKept { return startsAs(t, fleet, strconv.Itoa(n), true) }
				for n := range 4 {
					next := starts(n + 1)
					says(n, time.Duration(n)*beat)
					time.Sleep(beat + time.Second)
					says(n, time.Duration(n+1)*beat)
					next.halt()
					time.Sleep(3 * awayTTL)
					if _, away := standsAs(t, fleet, "node-a"); away {
						t.Fatal("the premise: the word of the one that was killed still stands")
					}
					other := awayOn(t, fleet, "node-b", strconv.Itoa(n))
					other.put(ordered("node-b", "1", coord.AwayDrain))
					synctest.Wait()
					other.stop()
					other.halt()
				}
				up := starts(5)
				says(4, 4*beat)
				up.present = func() bool { return !tc.joins }
				up.started()
				entry, away := standsAs(t, fleet, "node-a")
				if away != tc.joins || entry.Failed != nil || entry.Trying != 0 {
					t.Errorf("once it has started the record says %+v (standing: %v)", entry, away)
				}
				up.halt() // It crashes, and is started again.
				tc.by = ""
				starts(6)
				says(0, 0)
			})
		})
	}
}

// A NODE THAT NEVER RAN HAS NO ROW OF FAILED STARTS: nobody waits for it, so nobody has to be told how
// often it was tried.
//
// Mutation: count a first start that was killed.
func TestAFirstStartCountsNone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmem.NewFleet()
		first := startsAs(t, fleet, "1", false)
		if entry, away := standsAs(t, fleet, "node-a"); !away || entry.State != coord.AwayStarting {
			t.Fatalf("the premise: the record says %+v (standing: %v) as the node starts", entry, away)
		}
		first.halt() // Its process is killed.
		startsAs(t, fleet, "2", false)
		if entry, away := standsAs(t, fleet, "node-a"); !away || entry.Reason != coord.AwayStart || entry.Failed != nil {
			t.Errorf("the record says %+v (standing: %v), want a first start and nothing that failed", entry, away)
		}
	})
}

// OF NODES TOLD AT ONCE, ONE GOES, and who isn't told why by the one that does.
//
// Mutation: judge the others before the record is read for the write.
func TestOfNodesToldAtOnceOneGoes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmem.NewFleet()
		nodes := []string{"node-a", "node-b", "node-c"}
		answers := make(chan error, len(nodes))
		for _, node := range nodes {
			a := awayOn(t, fleet, node, "1")
			go func() { answers <- a.claim(t.Context(), ordered(node, "1", coord.AwayRestart), standsAway) }()
		}
		went := 0
		for range nodes {
			err := <-answers
			away, refused := errors.AsType[*OthersAway](err)
			switch {
			case err == nil:
				went++
			case !refused || len(away.Nodes) != 1:
				t.Errorf("a node that stays says %v, want the one that goes", err)
			}
		}
		if went != 1 {
			t.Errorf("%d of %d nodes went", went, len(nodes))
		}
	})
}

// readBefore is a record whose first reading is one from before the last write.
type readBefore struct {
	coord.NodesAwayRecords
	old   coord.NodesAway
	reads atomic.Int32
}

func (r *readBefore) NodesAway(ctx context.Context) (coord.NodesAway, error) {
	if r.reads.Add(1) == 1 {
		return r.old, nil
	}
	return r.NodesAwayRecords.NodesAway(ctx)
}

// AN OLD READING LETS NOBODY GO: a claim is taken only at the version it was judged by, so a node
// that was shown nobody away, though one is, reads again and stays.
//
// Mutation: go once the others were judged, whatever became of the write.
func TestAnOldReadingLetsNobodyGo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmem.NewFleet()
		old, _, err := fleet.SetNodesAway(t.Context(), coord.NodesAway{})
		if err != nil {
			t.Fatal(err)
		}
		if err := awayOn(t, fleet, "node-a", "1").claim(t.Context(), ordered("node-a", "1", coord.AwayRestart), standsAway); err != nil {
			t.Fatal(err)
		}
		late := &readBefore{NodesAwayRecords: fleet, old: old}
		err = awayOn(t, late, "node-b", "1").claim(t.Context(), ordered("node-b", "1", coord.AwayRestart), standsAway)
		if away, refused := errors.AsType[*OthersAway](err); !refused || len(away.Nodes) != 1 || away.Nodes[0].Node != "node-a" {
			t.Errorf("a claim judged by an old reading = %v, want it refused for node-a", err)
		}
		if _, away := standsAs(t, fleet, "node-b"); away {
			t.Error("node-b is on the record too")
		}
	})
}

// writeUnheard is a record that takes a write and loses its answer, for as many as lost says.
type writeUnheard struct {
	coord.NodesAwayRecords
	lost atomic.Int32
}

func (r *writeUnheard) SetNodesAway(ctx context.Context, away coord.NodesAway) (coord.NodesAway, bool, error) {
	set, landed, err := r.NodesAwayRecords.SetNodesAway(ctx, away)
	if r.lost.Add(-1) >= 0 {
		return coord.NodesAway{}, false, coord.ErrUnavailable
	}
	return set, landed, err
}

// A CLAIM WHOSE ANSWER IS LOST IS READ BACK, once: the node goes on it, and one whose second
// answer is lost too doesn't, and takes what the store wrote all the same off the record: it goes on
// working, and nobody is to wait for it.
//
// Mutation: give the claim up at the first lost answer, or never; or leave the entry to lapse.
func TestAClaimWhoseAnswerIsLostIsReadBack(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		lost int32
		goes bool
	}{"one answer": {1, true}, "both answers": {2, false}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fleet := &writeUnheard{NodesAwayRecords: coordmem.NewFleet()}
				a := awayOn(t, fleet, "node-a", "1")
				fleet.lost.Store(c.lost)
				err := a.claim(t.Context(), ordered("node-a", "1", coord.AwayRestart), standsAway)
				if (err == nil) != c.goes || err != nil && !errors.Is(err, coord.ErrUnavailable) {
					t.Fatalf("the claim = %v, want it to stand: %t", err, c.goes)
				}
				if entry, away := standsAs(t, fleet, "node-a"); !away || entry.Boot != "node-a:1" {
					t.Errorf("the record says %+v (standing: %t), want node-a on it", entry, away)
				}
				time.Sleep(awayTTL/3 + time.Second)
				if entry, away := standsAs(t, fleet, "node-a"); away != c.goes {
					t.Errorf("a beat later the record says %+v (standing: %t), want it on it: %t", entry, away, c.goes)
				}
			})
		})
	}
}

// ONE THAT WAITED CLAIMS ITS TURN AS ONE THAT GOES, in the one write: another may go past whom the record
// calls waiting ([Engine.holdsGoing]), and both would be down.
//
// Mutation: claim the turn as one that waits, and say after it that the node goes.
func TestAClaimedTurnIsNotOneThatWaits(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmem.NewFleet()
		e := &Engine{id: "node-a", orders: newNodeOrders(), away: awayOn(t, fleet, "node-a", "1"), backends: &Backends{}}
		waits := ordered("node-a", "1", coord.AwayRestart)
		waits.State, waits.Waits = coord.AwayWaiting, "node-b is restarting"
		e.away.put(waits)
		goes := &goesFor{reason: coord.AwayRestart, replaced: make(chan struct{})}
		e.orders.goes.Store(goes)
		if err := e.goesNow(t.Context(), goes, judgement{holds: standsAway}); err != nil {
			t.Fatal(err)
		}
		if entry, on := standsAs(t, fleet, "node-a"); !on || entry.State != coord.AwayDrained || entry.Waits != "" {
			t.Errorf("the record says %+v (standing: %t), want it drained and waiting for nothing", entry, on)
		}
	})
}

// OF TWO THAT WAIT AND CLAIM THEIR TURN AT ONCE, ONE GOES, whatever the other one waited for: neither holds the
// other as it waits, so all that is left between them is the one write, and the second finds the first as
// drained and going, though it was read as waiting before.
//
// Mutation: go once the others were judged, whatever became of the write; or claim the turn as one that waits.
func TestOfTwoThatWaitOneClaimsItsTurn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		reason coord.AwayReason
		queue  *comparedQueue
	}{
		"to restart, and well":           {coord.AwayRestart, &comparedQueue{}},
		"to stop, and well":              {coord.AwayStop, &comparedQueue{}},
		"with a copy that stopped":       {coord.AwayRestart, &comparedQueue{stopped: []stoppedwrites.Stop{{Scope: stoppedwrites.Stream, Stream: "S"}}}},
		"with a stopped list":            {coord.AwayRestart, &comparedQueue{stopped: []stoppedwrites.Stop{{Scope: stoppedwrites.Metadata}}}},
		"with its streams off":           {coord.AwayRestart, &comparedQueue{stopped: []stoppedwrites.Stop{{Scope: stoppedwrites.Broker}}}},
		"with a short copy to be filled": {coord.AwayRestart, &comparedQueue{unlisted: []string{"node-c"}, fuller: []string{"node-c"}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fleet := coordmem.NewFleet()
				waits := func(records coord.NodesAwayRecords, node string, reason coord.AwayReason) *Engine {
					e := &Engine{id: node, orders: newNodeOrders(), away: awayOn(t, records, node, "1"), backends: &Backends{Queue: tc.queue}}
					entry := ordered(node, "1", reason)
					entry.State, entry.Waits = coord.AwayWaiting, "node-c is restarting"
					e.away.put(entry)
					return e
				}
				goes := func(e *Engine, reason coord.AwayReason) error {
					goes := &goesFor{reason: reason, replaced: make(chan struct{})}
					e.orders.goes.Store(goes)
					return e.goesNow(t.Context(), goes, judgement{holds: e.holdsGoing(t.Context(), reason, true)})
				}
				tc.queue.heard = map[string]string{raftpeer.IDOf("node-a"): "node-a:1", raftpeer.IDOf("node-b"): "node-b:1"}
				first, late := waits(fleet, "node-a", coord.AwayRestart), &readBefore{NodesAwayRecords: fleet}
				late.reads.Store(1) // It reads what is there until it is given the old one.
				second := waits(late, "node-b", tc.reason)
				synctest.Wait()
				old, err := fleet.NodesAway(t.Context())
				if err != nil || len(old.Nodes) != 2 {
					t.Fatalf("the record says %+v (%v), want both waiting", old.Nodes, err)
				}
				if err := goes(first, coord.AwayRestart); err != nil {
					t.Fatalf("the first one = %v, want it to go past one that only waits", err)
				}
				late.old = old
				late.reads.Store(0)
				if err := goes(second, tc.reason); !heldFor(err, "node-a") {
					t.Errorf("the second one = %v, want it held for the first, which goes", err)
				}
			})
		})
	}
}

// unreachableFor is a store whose record of the nodes away can't be read, nor so written,
// for as long as down says. Like any store it answers nobody whose context has ended.
type unreachableFor struct {
	wholeFleet
	down func() bool
}

func (u unreachableFor) NodesAway(ctx context.Context) (coord.NodesAway, error) {
	if err := ctx.Err(); err != nil {
		return coord.NodesAway{}, err
	}
	if u.down() {
		return coord.NodesAway{}, errStoreDown
	}
	return u.wholeFleet.NodesAway(ctx)
}

// NOTHING IS CLAIMED OF A STORE THAT CAN'T SAY WHO IS AWAY, and what a node says of
// itself anyway is on the record once the store is back.
//
// Mutation: read a failed read as nobody away, or give a failed write up.
func TestAStoreThatCannotBeReadHoldsAClaimAndNotADrain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet, back := coordmem.NewFleet(), time.Now().Add(3*awayTTL)
		a := awayOn(t, unreachableFor{fleet, func() bool { return time.Now().Before(back) }}, "node-a", "1")
		if err := a.claim(t.Context(), ordered("node-a", "1", coord.AwayRestart), standsAway); !errors.Is(err, errStoreDown) {
			t.Fatalf("a claim nobody could judge = %v, want the store's failure", err)
		}
		if entry, says := a.current(); says {
			t.Fatalf("the node says %+v of itself after a claim that failed", entry)
		}
		a.drains(coord.AwayStop, time.Now().UTC())
		time.Sleep(time.Until(back) + awayTTL)
		if entry, away := standsAs(t, fleet, "node-a"); !away || entry.Reason != coord.AwayStop {
			t.Errorf("the record says %+v (standing: %v) once the store is back, want the stop", entry, away)
		}
	})
}
