package engine

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
	"github.com/crewlet/crewlet/internal/statelog"
)

// askedFor is node-b's ask, as its launch of t3 makes it, for the box t2 left
// on node-a.
var askedFor = keptAsk{keptOn: "node-a", baseTurn: "t2",
	asker: boxAsker{handle: "swe", turn: "t3", conversation: "chat:D1"}}

// archiveAsker is node-b as process node-b:1 runs it, on q, beside node-a's
// presence as process keeper holds it ("" for none).
func archiveAsker(t *testing.T, q queue.EventQueue, keeper string) *Engine {
	t.Helper()
	leases := coordmemory.New()
	if keeper != "" {
		lease, _, err := leases.TryAcquire(t.Context(), coord.NodeResource("node-a"),
			coord.AcquireOptions{Owner: keeper, TTL: time.Hour})
		if err != nil || lease == nil {
			t.Fatalf("claim node-a's presence: %v, %v", lease, err)
		}
	}
	asks, err := newArchiveAsks(archiveRing, "node-b", "node-b:1", func() askedSealer { return nil },
		func(context.Context, string) (string, error) { return "", nil }, signedasktest.Uncounted)
	if err != nil {
		t.Fatal(err)
	}
	return &Engine{id: "node-b", incarnation: "node-b:1", backends: &Backends{Queue: q, Coord: leases},
		archiveAsks: asks}
}

// keeps has node-a, as process runs it on q, answer every ask as keeper does.
func keeps(t *testing.T, q queue.EventQueue, process string, keeper askedSealer) {
	t.Helper()
	asks, err := newArchiveAsks(archiveRing, "node-a", process, func() askedSealer { return keeper },
		func(context.Context, string) (string, error) { return "node-b:1", nil }, signedasktest.Uncounted)
	if err != nil {
		t.Fatal(err)
	}
	a := &Engine{id: "node-a", backends: &Backends{Queue: q}, archiveAsks: asks}
	if err := a.armArchiveAsks(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.stopArchiveAsks(context.WithoutCancel(t.Context())) })
}

// A KEEPER THAT NOBODY ANSWERS FOR HAS STOPPED OR CRASHED, AND MAY BE BACK: its lease stands
// until it lapses, and its box is on its disk. The launch ends at once, for its message to
// wait, and starts in no new box while the lease or the node's entry says it may return.
//
// Mutation: take the unserved ask for a node that is gone, or wait the ask's deadline out
// (the bubble's clock moves six minutes), and this goes red.
func TestAKeeperNobodyAnswersForIsWaitedFor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := archiveAsker(t, startedQueue(t, memory.NewBroker()), "node-a:1")
		began := time.Now()
		moved := e.moveKept(t.Context(), askedFor)
		if waited := time.Since(began); waited != 0 {
			t.Errorf("the launch waited %v on a keeper that serves no ask, want no wait", waited)
		}
		if moved.unread == nil || moved.loss != "" {
			t.Fatalf("the ask ended %+v, want the launch to end and its message to wait", moved)
		}
		if why := moved.unread.Error(); !strings.Contains(why, "node-a") {
			t.Errorf("the wait says %q, want the node it waits for named", why)
		}
	})
}

// NO SILENCE HOLDS A MESSAGE FOR GOOD: once its conversation's last turn ended as long ago as
// a box is continued in, its next launch reads and asks nobody and starts in a new box, told
// that the box is too old. Until then it waits, whatever is silent: the log, the box's
// keeper, or one whose start hangs or is killed again and again, its entry standing each time.
//
// Mutations, each red: read the log, or ask the keeper, whatever the box's age; give the box
// up before it, or once a start of its keeper failed.
func TestASilentKeeperIsWaitedForNoLongerThanItsBoxLasts(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		left boxesLeftOf
		// away is what the record of the nodes away says of the keeper, "" for nothing.
		away coord.AwayState
		// failed says that a start of it before this one was killed.
		failed bool
	}{
		"the log":                               {left: boxesLeftOf{sealedErr: errSilent}},
		"its keeper":                            {},
		"its keeper, whose start hangs":         {away: coord.AwayStarting},
		"its keeper, whose engine fails":        {away: coord.AwayFailed},
		"its keeper, killed again in its start": {away: coord.AwayStarting, failed: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				keeper := "node-a:1"
				if tc.away != "" {
					keeper = ""
				}
				e := archiveAsker(t, startedQueue(t, memory.NewBroker()), keeper)
				if tc.away != "" {
					away := isAway("node-a", tc.away)
					if tc.failed {
						away.Failed = &coord.NodeFailure{Error: "it was killed", Tries: 3, Since: away.Since}
					}
					e.backends.Fleet = recordsAway(t.Context(), t, away)
				}
				lead := func(age time.Duration) (*runner.BaseBasis, int) {
					left := tc.left
					base := &runner.BaseBasis{Turn: "t2", KeptOn: "node-a", EndedAt: time.Now().Add(-age)}
					return keptBoxBasis(t.Context(), &left, e, askedFor.asker, runner.SessionBasis{Base: base}).Base,
						left.sealedRead
				}
				if got, _ := lead(sandbox.KeptBoxMaxAge - time.Hour); got.HomeUnread == nil || !got.HomeUnread.Sealed ||
					got.Unmoved != "" {
					t.Errorf("an hour before the box's age the lead is %+v, want its message to wait", got)
				}
				if got, read := lead(sandbox.KeptBoxMaxAge + time.Hour); got.HomeUnread != nil ||
					got.Unmoved != executorkeep.BoxAged || read != 0 {
					t.Errorf("an hour past the box's age the lead is %+v after %d reads of the log, want a new box "+
						"and none", got, read)
				}
			})
		})
	}
}

// cannedKeeper is node-a's coordinator answering every ask with reply,
// recording each ask it is handed; hold makes it answer only once its context
// ends, withdrawn, as a seal still running at a drain does.
type cannedKeeper struct {
	reply  sandbox.BoxArchiveReply
	hold   bool
	handed chan sandbox.ArchiveAsk
}

func (k cannedKeeper) SealAsked(ctx context.Context, ask sandbox.ArchiveAsk) sandbox.BoxArchiveReply {
	k.handed <- ask
	if k.hold {
		<-ctx.Done()
		return sandbox.BoxArchiveReply{Request: ask.Request.ID, Code: sandbox.BoxArchiveWithdrawn}
	}
	reply := k.reply
	reply.Request = ask.Request.ID
	return reply
}

// A NEXT TURN STARTS FROM ITS KEEPER'S ANSWER: the object a sealed answer names
// to restore, and otherwise why it starts in a new box; a keeper restarted
// since its presence was read is asked once more at the boot it names. A keeper
// that is busy, stops, or gives no answer within the wait, still has the box, so the
// launch ends for its message to wait, as one that ended first does. Every ask names the boot the keeper's
// presence names and comes from the launching process.
//
// Mutation: ask no more after `restarted`, ask from the node rather than its
// process, read refused as another reason, or start a new box
// where the keeper is busy, slow or stopping, and a case goes red.
func TestANextTurnStartsFromItsKeepersAnswer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		serving string
		keeper  cannedKeeper
		want    movedBox
		waited  time.Duration
		// unread says the keeper was not heard for nothing it said.
		unread bool
		// endedAt ends the launch's context that long into its wait.
		endedAt time.Duration
	}{
		"sealed": {keeper: cannedKeeper{reply: sandbox.BoxArchiveReply{Code: sandbox.BoxArchiveSealed,
			Object: "obj-1", Size: 9}}, want: movedBox{object: "obj-1"}},
		"too large": {keeper: cannedKeeper{reply: sandbox.BoxArchiveReply{Code: sandbox.BoxArchiveUnsealed,
			Loss: executorkeep.BoxTooLarge}}, want: movedBox{loss: executorkeep.BoxTooLarge}},
		"busy": {keeper: cannedKeeper{reply: sandbox.BoxArchiveReply{Code: sandbox.BoxArchiveBusy}},
			unread: true},
		"refused": {keeper: cannedKeeper{reply: sandbox.BoxArchiveReply{Code: sandbox.BoxArchiveRefused}},
			want: movedBox{loss: executorkeep.BoxKeeperRefused}},
		"the keeper met an outage": {keeper: cannedKeeper{reply: sandbox.BoxArchiveReply{Code: sandbox.BoxArchiveLater}},
			unread: true},
		"withdrawn": {keeper: cannedKeeper{reply: sandbox.BoxArchiveReply{Code: sandbox.BoxArchiveWithdrawn}},
			unread: true},
		"restarted since its presence was read": {serving: "node-a:2", keeper: cannedKeeper{
			reply: sandbox.BoxArchiveReply{Code: sandbox.BoxArchiveSealed, Object: "obj-1"}},
			want: movedBox{object: "obj-1"}},
		"no answer within the wait": {keeper: cannedKeeper{hold: true}, unread: true, waited: boxArchiveWait},
		"the launch ended while it waited": {keeper: cannedKeeper{hold: true}, endedAt: time.Minute,
			unread: true, waited: time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				q := startedQueue(t, memory.NewBroker())
				serving := tc.serving
				if serving == "" {
					serving = "node-a:1"
				}
				keeper := tc.keeper
				keeper.handed = make(chan sandbox.ArchiveAsk, 2)
				keeps(t, q, serving, keeper)

				launch, end := context.WithCancel(ctx)
				defer end()
				if tc.endedAt > 0 {
					time.AfterFunc(tc.endedAt, end)
				}
				began := time.Now()
				moved := archiveAsker(t, q, "node-a:1").moveKept(launch, askedFor)
				if unread := moved.unread != nil; unread != tc.unread || !unread && moved != tc.want {
					t.Errorf("the ask ended %+v, want %+v, or the keeper unread: %v", moved, tc.want, tc.unread)
				}
				if waited := time.Since(began); waited != tc.waited {
					t.Errorf("the launch waited %v, want %v", waited, tc.waited)
				}
				if len(keeper.handed) != 1 {
					t.Fatalf("the keeper was handed %d asks, want one", len(keeper.handed))
				}
				req := (<-keeper.handed).Request
				if req.Node != serving || req.From != "node-b:1" || req.Handle != "swe" || req.BaseTurn != "t2" ||
					req.Turn != "t3" || req.ConversationKey != "chat:D1" {
					t.Errorf("the keeper carried out %+v, want t3's ask of %s from node-b:1", req, serving)
				}
			})
		})
	}
}

// A NODE THAT DRAINS IS ASKED FOR THE BOXES IT KEEPS: its seats move because it does, their next
// turns want those boxes, and it serves them until it goes. One that is down and started again
// isn't asked and isn't taken for gone: the launch ends, for its message to wait, until the
// node is back, however many of its starts failed, or its entry has lapsed and it has been silent
// for the host grace; nor is one that stopped serving the ask on its way down. One that somebody
// stopped is gone, since nobody can say when it is started.
//
// Mutation: ask a node only while it holds its presence, or whatever process the record names;
// start a new box while the node starts or stops, once a start of it failed or its entry lapsed, or
// wait for one that is stopped.
func TestANodeThatDrainsIsAskedForItsBoxes(t *testing.T) {
	t.Parallel()
	gone := movedBox{loss: executorkeep.BoxKeeperGone}
	for name, tc := range map[string]struct {
		state   coord.AwayState
		overdue bool
		// failed says that a start of it before this one did.
		failed bool
		want   movedBox
		// waits says the launch ends, its message to wait; deaf that nobody serves the ask.
		waits, deaf bool
	}{
		"draining":                           {state: coord.AwayDraining, want: movedBox{object: "obj-1"}},
		"drained":                            {state: coord.AwayDrained, want: movedBox{object: "obj-1"}},
		"stopping":                           {state: coord.AwayDrained, deaf: true, waits: true},
		"joining":                            {state: coord.AwayJoining, want: movedBox{object: "obj-1"}},
		"down":                               {state: coord.AwayGone, waits: true},
		"starting":                           {state: coord.AwayStarting, waits: true},
		"starting after a start that failed": {state: coord.AwayStarting, failed: true, waits: true},
		"overdue":                            {state: coord.AwayStarting, overdue: true, waits: true},
		"failed":                             {state: coord.AwayFailed, waits: true},
		"stopped":                            {state: coord.AwayStopped, want: gone},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				q := startedQueue(t, memory.NewBroker())
				if !tc.deaf {
					keeps(t, q, "node-a:1", cannedKeeper{
						reply:  sandbox.BoxArchiveReply{Code: sandbox.BoxArchiveSealed, Object: "obj-1"},
						handed: make(chan sandbox.ArchiveAsk, 1)})
				}
				e := archiveAsker(t, q, "")
				away := isAway("node-a", tc.state)
				if tc.state == coord.AwayStopped {
					away = isStopped("node-a")
				}
				if tc.failed {
					away.Failed = &coord.NodeFailure{Error: "it was killed", Tries: 1, Since: away.Since}
				}
				if tc.overdue {
					away.Until = clockHere().DeadlineIn(-time.Second)
				}
				e.backends.Fleet = recordsAway(t.Context(), t, away)
				moved := e.moveKept(t.Context(), askedFor)
				if waits := moved.unread != nil; waits != tc.waits || !waits && moved != tc.want {
					t.Errorf("the ask ended %+v, want %+v, or the launch to wait: %v", moved, tc.want, tc.waits)
				}
			})
		})
	}
}

// WHETHER A MESSAGE WAITS DOESN'T HANG ON WHEN SOMEBODY LOOKS: a keeper whose engine fails at each
// start is starting, failed or gone by turns, and is waited for in each, told as what it is. Once
// nothing answers for it any more, it is gone after the host grace.
//
// Mutations, each red: take a node whose engine failed for gone, one that starts after that, or one
// whose entry has just lapsed.
func TestAKeeperWhoseStartsFailIsWaitedForAtEveryLook(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := into(newToldFleet())
		w.leaves(t, goneFor(returnWithin))
		e := archiveAsker(t, startedQueue(t, memory.NewBroker()), "")
		e.backends.Fleet = w.Fleet
		look := func(state coord.AwayState, failed int) {
			t.Helper()
			if entry, _ := standsAs(t, w, "node-a"); entry.State != state {
				t.Fatalf("the record says %+v, want the node %s", entry, state)
			}
			why := "is starting again"
			if failed > 0 {
				why = fmt.Sprintf("has yet to get its engine started (failed starts in a row: %d)", failed)
			}
			want := "node node-a, which keeps the box, " + why + " (evicting it ends the wait, without the box)"
			if moved := e.moveKept(t.Context(), askedFor); moved.unread == nil || moved.unread.Error() != want {
				t.Errorf("%s after %d failed starts, the ask ended %+v, want its message to wait: %s", state, failed, moved, want)
			}
		}
		for try, failed := range []int{0, 3, 4} {
			start := startsAs(t, w, fmt.Sprintf("start-%d", try), true)
			look(coord.AwayStarting, failed)
			start.fails(t)
			n := w.failing(t, fmt.Sprintf("stand-in-%d", try))
			n.follows = start.boot
			n.Start(t.Context())
			look(coord.AwayFailed, try+3)
			if try < 2 {
				n.Leave(t.Context(), true)
				look(coord.AwayGone, try+3)
				continue
			}
			n.end()
			<-n.ended
		}
		time.Sleep(awayTTL + time.Second)
		if moved := e.moveKept(t.Context(), askedFor); moved.unread == nil {
			t.Errorf("as its entry has lapsed, the ask ended %+v, want its message to wait", moved)
		}
		// Another node is heard meanwhile, for the grace from its first row on.
		peer := &stateLog{fleet: w.Fleet, nodeID: "node-b"}
		for range sandbox.DefaultHostGrace/statelog.PositionHeartbeat + 1 {
			time.Sleep(statelog.PositionHeartbeat)
			peer.publishPositions(t.Context())
		}
		if moved := e.moveKept(t.Context(), askedFor); moved != (movedBox{loss: executorkeep.BoxKeeperGone}) {
			t.Errorf("once nothing answers for the node, the ask ended %+v, want its keeper gone", moved)
		}
	})
}

// A NODE SOMEBODY GAVE UP HOLDS NO MESSAGE: evicted, it is gone, though it still says that its
// engine is started again, or runs on. Until then its box is waited for.
//
// Mutation: go by the record of the nodes away alone.
func TestAnEvictedKeeperIsWaitedForNoLonger(t *testing.T) {
	t.Parallel()
	node, _ := aRunningNode(t)
	e := archiveAsker(t, startedQueue(t, memory.NewBroker()), "")
	e.backends.Store = node.backends.Store
	asks := func(state coord.AwayState) movedBox {
		e.backends.Fleet = recordsAway(t.Context(), t, isAway("node-a", state))
		return e.moveKept(t.Context(), askedFor)
	}
	if moved := asks(coord.AwayFailed); moved.unread == nil {
		t.Fatalf("before the eviction the ask ended %+v, want its message to wait", moved)
	}
	evictsUnseen(t, node, "node-a")
	for _, state := range []coord.AwayState{coord.AwayFailed, coord.AwayStarting, coord.AwayDrained} {
		if moved := asks(state); moved != (movedBox{loss: executorkeep.BoxKeeperGone}) {
			t.Errorf("evicted and %s, the ask ended %+v, want its keeper gone", state, moved)
		}
	}
}

// returningKeeper answers as [cannedKeeper] once returning, which waits for the give-back
// or the ask's end, says the box is back, and until then that it is still being given back.
type returningKeeper struct {
	cannedKeeper
	returning func(answerBy time.Time) bool
}

func (k returningKeeper) SealAsked(ctx context.Context, ask sandbox.ArchiveAsk) sandbox.BoxArchiveReply {
	if k.returning(ask.AnswerBy) {
		return sandbox.BoxArchiveReply{Request: ask.Request.ID, Code: sandbox.BoxArchiveReturning}
	}
	return k.cannedKeeper.SealAsked(ctx, ask)
}

// A BOX STILL BEING GIVEN BACK IS ASKED FOR AGAIN, for as long as the turn may wait for a
// held box, what it waited here before counted: then the launch ends, for its message to wait.
//
// Mutations: ask once; ask without counting the wait.
func TestABoxStillGivenBackIsAskedForAgain(t *testing.T) {
	t.Parallel()
	const bound = 15 * time.Minute
	for name, tc := range map[string]struct {
		back, before time.Duration
		want         movedBox
		unread       bool
	}{
		"given back within its time": {back: 10 * time.Minute, want: movedBox{object: "obj-1"}},
		"given back too late":        {back: time.Hour, unread: true},
		"waited here before":         {back: 10 * time.Minute, before: 8 * time.Minute, unread: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				q := startedQueue(t, memory.NewBroker())
				back := time.Now().Add(tc.back)
				keeper := returningKeeper{cannedKeeper: cannedKeeper{
					reply:  sandbox.BoxArchiveReply{Code: sandbox.BoxArchiveSealed, Object: "obj-1"},
					handed: make(chan sandbox.ArchiveAsk, 1)}, returning: func(answerBy time.Time) bool {
					if answerBy.Before(back) {
						time.Sleep(time.Until(answerBy))
						return true
					}
					time.Sleep(time.Until(back))
					return false
				}}
				keeps(t, q, "node-a:1", keeper)
				ask := askedFor
				ask.held = &sandbox.HeldWait{}
				ask.held.Waited(time.Now().Add(-tc.before))
				began := time.Now()
				moved := archiveAsker(t, q, "node-a:1").moveKept(t.Context(), ask)
				unread := moved.unread != nil
				if waited := time.Since(began); unread != tc.unread || !unread && moved != tc.want ||
					tc.before+waited > bound {
					t.Errorf("the ask ended %+v after %s, %s waited before; want %+v, or unread %v, within %s", moved,
						waited, tc.before, tc.want, tc.unread, bound)
				}
			})
		})
	}
}

// THE LAUNCH IS HANDED WHY ITS BOX WAS NOT MOVED: the reason the probe's ask
// ended with reaches the sandbox's take, which counts it and hands the lead
// saying so ([sandbox.SessionContinuation.Unmoved]).
//
// Mutation: leave Unmoved off the continuation, and this goes red.
func TestTheLaunchIsHandedWhyItsBoxWasNotMoved(t *testing.T) {
	t.Parallel()
	basis := runner.SessionBasis{Base: &runner.BaseBasis{Turn: "t2", KeptOn: "node-a",
		Unmoved: executorkeep.BoxKeeperRefused}}
	got := sandboxSession(&runner.SessionContinuation{Basis: basis, Replaced: "r", Elsewhere: "e"})
	if got == nil || got.Unmoved != executorkeep.BoxKeeperRefused || got.Elsewhere != "e" {
		t.Errorf("the sandbox was handed %+v, want the ask's reason and the lead saying it", got)
	}
}
