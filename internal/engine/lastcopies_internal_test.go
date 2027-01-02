package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

var (
	// lastKnown is a copy of node-a's that it no longer writes and that is known to be the last whole one, and
	// lastUntold one of which that can't be told, for node-c's was whole and that node is down.
	lastKnown  = []shortcopy.Last{{Stream: "A", Lacking: []string{"node-b", "node-c"}}}
	lastUntold = []shortcopy.Last{{Stream: "A", Lacking: []string{"node-b"}, Untold: []string{"node-c"}, Down: []string{"node-c"}}}
)

// unwrittenOnA is what a broker says that no longer writes its copy of stream A.
var unwrittenOnA = []stoppedwrites.Stop{{Scope: stoppedwrites.Stream, Stream: "A"}}

// NOTHING THAT STARTS A NODE AGAIN BY ITSELF GOES WHILE A COPY IT NO LONGER WRITES MAY BE THE LAST WHOLE ONE: that start
// cuts it down to what the others hold. A STOP GOES, whether that is known or not, and leaves word of it for whoever
// starts the node. Nobody's haste gets past it, and a person's force does, who is told as whoever has it stop.
//
// Mutation: have a restart go for one of which it can't be told, or a hurried one; hold a stop, or have it or a forced restart
// leave no word; hold a forced restart; or hold any where a whole copy is up elsewhere.
func TestNothingStartsTheLastWholeCopiesAgainByItself(t *testing.T) {
	t.Parallel()
	hurried, forced, stopNow := restart, restart, stop
	hurried.Now, forced.Force, stopNow.Now = true, true, true
	for name, tc := range map[string]struct {
		order NodeOrder
		last  []shortcopy.Last
		// stays is that the node does, and leaves what whoever starts it is told.
		stays  bool
		leaves coord.LastCopies
	}{
		"a restart of the last ones":        {order: restart, last: lastKnown, stays: true},
		"a restart of what may be":          {order: restart, last: lastUntold, stays: true},
		"a restart while whole ones are up": {order: restart},
		"a restart that waits for nothing":  {order: hurried, last: lastUntold, stays: true},
		"a restart by force":                {order: forced, last: lastKnown, leaves: coord.LastCopies{Streams: 1, Known: true}},
		"a restart by force of what may be": {order: forced, last: lastUntold, leaves: coord.LastCopies{Streams: 1}},
		"a restart by force of whole ones":  {order: forced},
		"a stop of the last ones":           {order: stop, last: lastKnown, leaves: coord.LastCopies{Streams: 1, Known: true}},
		"a stop of what may be":             {order: stop, last: lastUntold, leaves: coord.LastCopies{Streams: 1}},
		"a stop that waits for nothing":     {order: stopNow, last: lastKnown, leaves: coord.LastCopies{Streams: 1, Known: true}},
		"a stop while whole ones are up":    {order: stop},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f, e := besideItsLast(t, tc.last)
				_, err := e.orderSelf(t.Context(), tc.order, "node-a")
				synctest.Wait()
				last, is := errors.AsType[*LastCopies](err)
				if is != tc.stays || !is && err != nil || e.orders.down.is() == tc.stays {
					t.Fatalf("answered %v and going: %v, want it to stay for its copies: %v", err, e.orders.down.is(), tc.stays)
				}
				if tc.stays {
					if want := len(tc.last[0].Untold) == 0; last.Known() != want || last.Streams != 1 {
						t.Errorf("it stays for %+v, want that they are known to be the last: %v", last, want)
					}
					return
				}
				entry, _ := f.says(t, "node-a")
				stays, _ := f.goes("node-a")
				kept := tc.leaves // Its parent keeps nothing of one that comes back at once.
				if stays != nil {
					kept = coord.LastCopies{Streams: stays.LastCopies, Known: stays.LastKnown}
				}
				if entry.LastCopies != tc.leaves || kept != tc.leaves || (stays != nil) != (tc.order.Op == NodeStop) {
					t.Errorf("the record says %+v and its parent keeps %+v for whoever starts it, want %+v", entry.LastCopies, kept, tc.leaves)
				}
				if warned := awayNode(entry, clockHere()).Warning != ""; warned != (tc.leaves.Streams > 0) {
					t.Errorf("whoever stops it is warned: %v (%q)", warned, awayNode(entry, clockHere()).Warning)
				}
			})
		})
	}
}

// besideItsLast is node-a beside two others, whose broker no longer writes its copy of stream A, last being what may be lost
// by its next start.
func besideItsLast(t *testing.T, last []shortcopy.Last) (*toldFleet, *Engine) {
	t.Helper()
	f := newToldFleet()
	e := f.started(t, "node-a", nil)
	besideOthers(t, f, e, last)
	return f, e
}

// besideOthers has e be that node, and is what its broker says from now on.
func besideOthers(t *testing.T, f *toldFleet, e *Engine, last []shortcopy.Last) *comparedQueue {
	t.Helper()
	group := groupOf("node-a", "node-b", "node-c")
	group.Peers[0].Self = true
	f.started(t, "node-b", nil)
	f.started(t, "node-c", nil)
	queue := &comparedQueue{EventQueue: e.backends.Queue, heard: heardFrom(group), stopped: unwrittenOnA, last: last}
	e.backends.broker, e.backends.Queue = &fakeMember{group: group}, queue
	return queue
}

// A NODE TOLD TO RESTART THAT DRAINS FIRST STAYS where the copy stops meanwhile: nobody was asked about that as it was told. It
// says what it stays for, and stops all the same once somebody has it stop. FORCE IS NO WORD ON IT EITHER where it was given
// before that, for another node that was away say; given again it is.
//
// Mutation: judge the copies as the order is taken alone, or by a force that was given before; hold what is forced for a copy
// that whoever forced it was told of; or hold the stop for them too.
func TestANodeStaysForACopyThatStopsWhileItDrains(t *testing.T) {
	t.Parallel()
	forced, stopNow := restart, stop
	forced.Force, stopNow.Now = true, true
	before := []shortcopy.Last{{Stream: "B", Lacking: []string{"node-b", "node-c"}}}
	for name, tc := range map[string]struct {
		// first is the order it drains for, given while its broker says before of its copies, and ends the one that has it go.
		first, ends NodeOrder
		before      []shortcopy.Last
		leaves      coord.LastCopies
	}{
		"told to restart, then to stop":      {first: restart, ends: stop, leaves: coord.LastCopies{Streams: 1, Known: true}},
		"told to restart, then to stop now":  {first: restart, ends: stopNow, leaves: coord.LastCopies{Streams: 1, Known: true}},
		"forced to restart, then to stop":    {first: forced, ends: stop, leaves: coord.LastCopies{Streams: 1, Known: true}},
		"told to restart, then forced to":    {first: restart, ends: forced, leaves: coord.LastCopies{Streams: 1, Known: true}},
		"forced to restart, and forced anew": {first: forced, ends: forced, leaves: coord.LastCopies{Streams: 1, Known: true}},
		"forced past another copy, and anew": {first: forced, before: before, ends: forced, leaves: coord.LastCopies{Streams: 2, Known: true}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				e, _ := f.working(t, "node-a")
				queue := besideOthers(t, f, e, tc.before)
				if tc.before == nil {
					queue.stopped = nil
				}
				mustTake(t, e, tc.first)
				if entry, _ := f.says(t, "node-a"); entry.State != coord.AwayDraining || entry.LastCopies.Streams != len(tc.before) {
					t.Fatalf("it is %q and warns of %+v, want it to wait for its turn", entry.State, entry.LastCopies)
				}
				queue.stopped, queue.last = unwrittenOnA, slices.Concat(tc.before, lastKnown)
				ends := tc.first
				ends.Now = true // Which ends the turn.
				ends.Force = false
				mustTake(t, e, ends)
				gone := newSaid()
				go func() {
					e.Drain(t.Context())
					e.AwaitSpared(t.Context())
					gone.say()
				}()
				time.Sleep(time.Hour)
				if entry, _ := f.says(t, "node-a"); gone.is() || !strings.Contains(entry.Waits, "no longer writes its copy of 1 stream") {
					t.Fatalf("it goes: %v, and it says that it waits for %q, want for its copy", gone.is(), entry.Waits)
				}
				mustTake(t, e, tc.ends)
				time.Sleep(time.Hour)
				if entry, _ := f.says(t, "node-a"); !gone.is() || entry.LastCopies != tc.leaves {
					t.Errorf("told by %+v it goes: %v, and leaves %+v, want %+v", tc.ends, gone.is(), entry.LastCopies, tc.leaves)
				}
			})
		})
	}
}

// A NODE THAT GOES BACK TO ITS SETTINGS FROM BEFORE ISN'T HELD ANY MORE by a copy that stops as it goes, whether it waited for
// that or went when it first asked: nobody may get in to say a word on that, and it would stand drained for good.
//
// Mutation: hold it for that copy as one that somebody forced, in either case or in the one that never waited.
func TestANodeThatGoesBackIsNotHeldOnItsWayDown(t *testing.T) {
	t.Parallel()
	another := []shortcopy.Last{{Stream: "B", Untold: []string{"node-c"}}}
	for name, tc := range map[string]struct {
		// before is what its copies are as it asks, nil where it writes them all, and then what they are as it goes.
		before, then []shortcopy.Last
	}{
		"having waited, by one more that may be the last":      {before: lastUntold, then: slices.Concat(lastUntold, another)},
		"having waited, by one that turns out to be the last":  {before: lastUntold, then: lastKnown},
		"at the first asking, by one that may be the last":     {then: lastUntold},
		"at the first asking, by one that is known to be that": {then: lastKnown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				_, e := besideItsLast(t, tc.before)
				queue := e.backends.Queue.(*comparedQueue)
				if tc.before == nil {
					queue.stopped = nil
				}
				onTrial(t, e, "api.port")
				began := time.Now()
				e.GoBack(t.Context())
				synctest.Wait()
				if waited := time.Since(began) >= returnWithin; !e.orders.down.is() || waited != (tc.before != nil) {
					t.Fatalf("it goes: %v, after %v", e.orders.down.is(), time.Since(began))
				}
				queue.stopped, queue.last = unwrittenOnA, tc.then
				gone := newSaid()
				go func() {
					e.Drain(t.Context())
					e.AwaitSpared(t.Context())
					gone.say()
				}()
				if time.Sleep(time.Hour); !gone.is() {
					t.Error("it waits for a copy that stopped as it went")
				}
			})
		})
	}
}

// WHAT A FORCED RESTART OR A STOP CAN COST IS IN THE NODE'S LOG, for whoever looks there once it is down. NOT PARALLEL, for
// the process's log.
//
// Mutation: leave either line out, or what it says of the copies and of the store; or write one where nothing can be lost.
func TestTheLogSaysWhatTheLastWholeCopiesMayCost(t *testing.T) {
	const restarts, stops = "node_restart_takes_last_copies", "node_stop_leaves_last_copies"
	forced := restart
	forced.Force = true
	for name, tc := range map[string]struct {
		order NodeOrder
		// last is what may be lost as the order is given, and then as the node goes.
		last, then []shortcopy.Last
		line       string
	}{
		"a restart by force":                          {order: forced, last: lastUntold, then: lastUntold, line: restarts},
		"a restart by force, with whole ones up":      {order: forced},
		"a stop, whose last whole copy went after it": {order: stop, then: lastUntold, line: stops},
		"a stop, with whole ones up":                  {order: stop},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			synctest.Test(t, func(t *testing.T) {
				_, e := besideItsLast(t, tc.last)
				mustTake(t, e, tc.order)
				synctest.Wait()
				e.backends.Queue.(*comparedQueue).last = tc.then
				e.Drain(t.Context())
				e.AwaitSpared(t.Context())
			})
			var said []string
			for _, line := range logs.records(t) {
				msg, _ := line["msg"].(string)
				if msg != restarts && msg != stops {
					continue
				}
				said = append(said, msg)
				detail, _ := line["detail"].(string)
				hint, _ := line["hint"].(string)
				if line["streams"] != 1.0 || line["known"] != false || !strings.Contains(detail, "it may be the last whole one") ||
					!strings.Contains(hint, "copy its stream.store_dir") {
					t.Errorf("%s says %v", msg, line)
				}
			}
			want := []string{tc.line}
			if tc.line == "" {
				want = nil
			}
			if !slices.Equal(said, want) {
				t.Errorf("the log has %q, want %q", said, want)
			}
		})
	}
}

// WHAT THE START AFTER A STOP CAN COST IS JUDGED ONCE MORE AS THE NODE GOES: the whole copy elsewhere may go down while it
// finishes its work.
//
// Mutation: leave word of what was so when the node was told to stop.
func TestAStopLeavesWordOfWhatIsSoAsTheNodeGoes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f, e := besideItsLast(t, nil)
		mustTake(t, e, stop)
		synctest.Wait()
		if entry, _ := f.says(t, "node-a"); entry.LastCopies.Streams > 0 {
			t.Fatalf("it leaves %+v as it is told to stop, while a whole copy is up elsewhere", entry.LastCopies)
		}
		e.backends.Queue.(*comparedQueue).last = lastUntold
		e.Drain(t.Context())
		e.AwaitSpared(t.Context())
		if entry, _ := f.says(t, "node-a"); entry.LastCopies != (coord.LastCopies{Streams: 1}) {
			t.Errorf("it leaves %+v, want that its copy may be the last whole one", entry.LastCopies)
		}
	})
}

// AN ORDER THAT NOBODY COULD JUDGE IN TIME SAYS WHAT FORCING IT MAY LOSE, as no copy was compared for it either: another one
// was judged for all that time. Of a node's own last whole copies it says what it heard last. A drain costs no copy.
//
// Mutation: answer that it couldn't be judged and no more; say of a drain that it may lose messages; or say nothing of the
// last whole ones where the others can't be asked, or of a stop that a start would cost them.
func TestAnOrderThatWasntJudgedInTimeSaysWhatForceMayLose(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		order func(context.Context, *Engine) error
		risks bool
		last  bool
	}{
		"a restart": {order: orders(restart), risks: true, last: true},
		"a stop":    {order: orders(stop), risks: true},
		"a drain":   {order: orders(drain)},
		"a change of its settings": {risks: true, last: true, order: func(ctx context.Context, e *Engine) error {
			_, err := e.changeSettings(ctx, SettingsChange{By: ada}, "node-a")
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				_, e := besideItsLast(t, lastKnown)
				e.backends.Queue.(*comparedQueue).fail = context.DeadlineExceeded // As for an asker whose time is up.
				if _, err := e.orders.taking.take(t.Context()); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(t.Context(), nodeJudgeWait)
				defer cancel()
				err := tc.order(ctx, e)
				more, risks := errors.AsType[*HoldsMore](err)
				if !errors.Is(err, ErrNodeUndecided) || risks != tc.risks {
					t.Fatalf("it is answered with %v, which says that force may lose messages: %v, want %v", err, risks, tc.risks)
				}
				if last := risks && more.Last != nil && more.Last.Known(); last != tc.last {
					t.Errorf("it says that the node's copies are the last whole ones: %v, want %v", last, tc.last)
				}
			})
		})
	}
}

// orders is a node being given order.
func orders(order NodeOrder) func(context.Context, *Engine) error {
	return func(ctx context.Context, e *Engine) error {
		_, err := e.orderSelf(ctx, order, "node-a")
		return err
	}
}

// A NODE THAT WOULD GO BACK TO ITS SETTINGS FROM BEFORE STAYS ON THE CHANGED ONES FOR GOOD where that is known to lose
// messages, and where it can't be told goes once it has waited as long as for anybody else. Its log and its alarm say
// so before it does, for that is when somebody can still do something about it. NOT PARALLEL, for the process's log.
//
// Mutation: go back past the last whole ones; wait for good where that can't be told, or go at once; say neither when it goes
// nor that it may lose messages; go while another is on its first start, name force by then, or say nothing of the time that
// takes; or stay once a whole copy is up elsewhere.
func TestANodeThatGoesBackStaysForItsLastWholeCopies(t *testing.T) {
	const never, pause = -time.Second, 5 * time.Second
	for name, tc := range map[string]struct {
		last []shortcopy.Last
		// crashed is when another member comes back from a crash. until is when a whole copy is up elsewhere, zero for
		// never, and goes when the node does.
		crashed, until, goes time.Duration
		says                 string
		stays                bool
	}{
		"known to be the last ones": {last: lastKnown, goes: never, stays: true, says: "It stays on the changed settings. Keep them with"},
		"it can't be told":          {last: lastUntold, goes: returnWithin, says: MayLose + ". Before that, start "},
		"it can't be told, and another has just crashed": {last: lastUntold, crashed: 9 * time.Minute, goes: 9*time.Minute + shortcopy.SettlesWithin(),
			says: MayLose + ". Before that, start "},
		"a whole one comes up": {last: lastKnown, until: 3 * time.Minute, goes: 3 * time.Minute, stays: true, says: "It stays on the changed settings"},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			synctest.Test(t, func(t *testing.T) {
				_, e := besideItsLast(t, tc.last)
				queue := e.backends.Queue.(*comparedQueue)
				e.orders.pause = func() time.Duration { return pause }
				onTrial(t, e, "api.port")
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				began := time.Now()
				queue.during = func() {
					queue.settling = nil
					if up := time.Since(began) - tc.crashed; tc.crashed > 0 && up >= 0 && up < shortcopy.SettlesWithin() {
						queue.settling = []shortcopy.Settling{{Member: "node-c", Up: up, Until: began.Add(tc.crashed + shortcopy.SettlesWithin()), Starts: 1}}
					}
				}
				queue.lastNow = func() []shortcopy.Last {
					if tc.until > 0 && time.Since(began) >= tc.until {
						return nil
					}
					return tc.last
				}
				go e.GoBack(ctx)
				at := func(after time.Duration) {
					time.Sleep(time.Until(began.Add(after)))
					synctest.Wait()
				}
				at(time.Minute)
				var out statelog.Reading
				if e.stoppedWritesReading(&out); out.StoppedWritesStays != tc.stays || out.StoppedWritesBackBy.IsZero() || out.StoppedWritesLast != 1 {
					t.Errorf("its alarm reads %+v, want that it stays: %v", out, tc.stays)
				}
				// forces is whether what it says now has a person force it.
				forces := func() (does bool) {
					for _, line := range logs.records(t) {
						if detail, _ := line["detail"].(string); line["msg"] == "settings_change_not_taken_back" {
							does = strings.Contains(detail, "Then restart it with crewlet fleet restart node-a -force")
						}
					}
					return does
				}
				if !forces() {
					t.Error("it names no way back that is a person's to take")
				}
				if tc.crashed > 0 {
					if at(tc.crashed + 2*pause); forces() {
						t.Error("it has a person force it while a minute tells what else that costs")
					}
					if e.stoppedWritesReading(&out); !out.StoppedWritesBackBy.Equal(began.Add(tc.goes)) {
						t.Errorf("while that can't be told it says that it goes back by %v, begun at %v", out.StoppedWritesBackBy, began)
					}
				}
				if tc.goes == never {
					if at(3 * returnWithin); e.orders.down.is() {
						t.Error("it goes")
					}
				} else {
					if at(tc.goes - 2*pause); e.orders.down.is() {
						t.Errorf("it goes before %v", tc.goes)
					}
					if at(tc.goes + 2*pause); !e.orders.down.is() {
						t.Errorf("it still waits after %v", tc.goes)
					}
				}
				before, loses := false, false
				for _, line := range logs.records(t) {
					detail, _ := line["detail"].(string)
					switch line["msg"] {
					case "settings_change_not_taken_back":
						before = before || strings.Contains(detail, tc.says)
					case "settings_change_taken_back_unspared":
						loses = strings.Contains(detail, MayLose)
					}
				}
				if !before || loses != (tc.goes >= returnWithin) {
					t.Errorf("it says %q before: %v, and that it goes though it may lose messages: %v", tc.says, before, loses)
				}
			})
		})
	}
}

// WHOEVER STARTS A NODE THAT LEFT SUCH COPIES IS TOLD ONCE MORE, by what stands in for its engine too, and has it started
// all the same: that is their decision.
//
// Mutation: keep it from the record that stands while the node is stopped, or from the answer to its start; or refuse that.
func TestWhoeverStartsTheLastCopiesIsToldOnceMore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := into(newToldFleet())
		by := whoStopped(ordered("node-a", "1", coord.AwayStop))
		by.LastCopies, by.LastKnown = 2, true
		n := w.down(t, "stand-in", "", coord.NodeFailure{}).stoppedBy(*by)
		n.Start(t.Context())
		synctest.Wait()
		const said = "it no longer writes its copies of 2 streams, and they are the last whole ones. What only this node "
		if entry, _ := standsAs(t, w, "node-a"); !strings.HasPrefix(awayNode(entry, clockHere()).Warning, said+"holds can be lost as soon as it starts") {
			t.Errorf("while it is stopped the fleet reads %q", awayNode(entry, clockHere()).Warning)
		}
		startsWhenAsked(t, n)
		if says, err := n.Order(t.Context(), start); err != nil || !strings.HasPrefix(says.Warning, said+"held can be lost with this start") {
			t.Errorf("whoever starts it is told %q (%v)", says.Warning, err)
		}
	})
}

// WHAT A PERSON READS OF EACH is what was agreed: whose copies lack messages, or whose can't be told of; what a restart would
// do; and what to do, which is to start a node that is down before anything else, and has a way for one that won't come back.
//
// Mutation: say of one that may be the last that it is, or the other way round; have a store copied first where a node that is
// down may show that nothing is lost, or name no way but that one; leave out why it is copied; or name force without it.
func TestWhatIsSaidOfTheLastWholeCopies(t *testing.T) {
	t.Parallel()
	const (
		copied  = "copy node-b's stream.store_dir (/var/lib/crewlet/stream) now, while it runs, to be able to read afterwards what only it holds. Then "
		forced  = copied + "restart it with crewlet fleet restart node-b -force, which can lose that"
		changed = copied + "make the change with crewlet fleet set node-b … -force, which can lose that"
	)
	for name, tc := range map[string]struct {
		last           LastCopies
		why, restarts  string
		hint, onChange string
	}{
		"known, of two streams": {last: LastCopies{Streams: 2, Lacking: []string{"node-a", "node-c"}},
			why:      "node-b no longer writes its copies of 2 streams, and they are the last whole ones: those on \"node-a\" and \"node-c\" lack messages",
			restarts: "A restart would start them again at once",
			hint:     forced, onChange: changed},
		"known, of one stream and one other": {last: LastCopies{Streams: 1, Lacking: []string{"node-c"}},
			why:      "node-b no longer writes its copy of 1 stream, and it is the last whole one: the one on \"node-c\" lacks messages",
			restarts: "A restart would start it again at once"},
		"a node is down": {last: LastCopies{Streams: 2, Lacking: []string{"node-a"}, Untold: []string{"node-c"}, Down: []string{"node-c"}},
			why: "node-b no longer writes its copies of 2 streams, and they may be the last whole ones: whether those on \"node-c\" hold as much " +
				"can't be told",
			hint:     `start "node-c" and ask again once it is up. If it won't come back, ` + forced,
			onChange: `start "node-c" and ask again once it is up. If it won't come back, ` + changed},
		"one that isn't up for long": {last: LastCopies{Streams: 1, Untold: []string{"node-c"}, New: []string{"node-c"}},
			hint: `ask again once "node-c" has been up for two minutes`},
		"nothing tells more": {last: LastCopies{Streams: 1, Untold: []string{"node-c"}},
			why:  "node-b no longer writes its copy of 1 stream, and it may be the last whole one: whether the one on \"node-c\" holds as much can't be told",
			hint: forced},
		"nothing tells more of two": {last: LastCopies{Streams: 1, Untold: []string{"node-a", "node-c"}},
			why: "node-b no longer writes its copy of 1 stream, and it may be the last whole one: whether those on \"node-a\" and \"node-c\" hold " +
				"as much can't be told",
			restarts: "A restart would start it again at once",
			hint:     forced, onChange: changed},
	} {
		tc.last.Node, tc.last.StoreDir = "node-b", "/var/lib/crewlet/stream"
		for what, said := range map[string][2]string{"why": {tc.last.Why(), tc.why}, "a restart": {tc.last.Restarts("A restart"), tc.restarts},
			"the hint": {tc.last.Hint(), tc.hint}, "the hint for a change": {tc.last.HintForChange(), tc.onChange}} {
			if said[1] != "" && said[0] != said[1] {
				t.Errorf("%s, %s:\n%q, want\n%q", name, what, said[0], said[1])
			}
		}
	}
}
