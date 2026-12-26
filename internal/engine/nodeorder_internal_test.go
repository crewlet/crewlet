package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/brokerleave"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/nodestart"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/version"
)

// toldFleet is a fleet of engines on the in-memory twins, each with only what being
// told something and draining for it take.
type toldFleet struct {
	broker *memory.Broker
	leases *coordmem.Backend
	record *coordmem.Fleet
	// unread says while the record can't be read, by any of its nodes.
	unread atomic.Pointer[func() bool]
	// seats is every seat of the company its nodes run.
	seats   []placement.Seat
	engines map[string]*Engine

	mu sync.Mutex
	// wentDown is what each node that was told to go down told whoever runs its engine, the last
	// time: who has it stay down, nil for one that comes back.
	wentDown map[string]*engineparent.Stopped
}

func newToldFleet() *toldFleet {
	return &toldFleet{broker: memory.NewBroker(), leases: coordmem.New(), record: coordmem.NewFleet(),
		engines: map[string]*Engine{}, wentDown: map[string]*engineparent.Stopped{}}
}

// goes is what id told whoever runs its engine as it was told to go down ([toldFleet.wentDown]),
// and whether it was.
func (f *toldFleet) goes(id string) (stays *engineparent.Stopped, told bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	stays, told = f.wentDown[id]
	return stays, told
}

// unreadWhile has none of its nodes read who is away for as long as down says.
func (f *toldFleet) unreadWhile(down func() bool) { f.unread.Store(&down) }

// orderRing is the keyring every node of an order case's fleet holds.
var orderRing = recordseal.OneKey("k1", "the node order cases' fleet key material")

// node is one node as its process called boot runs it, with its presence claimed, whose
// embedded broker says member (nil for a node that runs none). A later process of a node finds
// what the one before it left beside its store.
func (f *toldFleet) node(t *testing.T, id, boot string, member brokerMembership) *Engine {
	t.Helper()
	ctx := t.Context()
	q := f.broker.Client()
	if err := q.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(ctx)) })
	wire, err := newNodeOrderWire(orderRing)
	if err != nil {
		t.Fatal(err)
	}
	profile := placement.NodeProfile{ID: id, Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerMember}
	record := unreachableFor{f.record, func() bool { down := f.unread.Load(); return down != nil && (*down)() }}
	starts := nodestart.Beside(filepath.Join(t.TempDir(), "crewlet.db"))
	if before := f.engines[id]; before != nil {
		starts = before.starts
	}
	e := &Engine{id: id, incarnation: id + ":" + boot, profile: profile, nodeWire: wire, orders: newNodeOrders(),
		leaseTTL: awayTTL, starts: starts, hasParent: true, goesDown: func(stays *engineparent.Stopped) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.wentDown[id] = stays
		},
		backends: &Backends{Queue: hearsAll{q}, Coord: f.leases, Fleet: record, broker: member, streams: &listedStreams{}}}
	n, err := node.New(node.Config{Queue: q, Coord: f.leases, NodeID: id, Owner: e.incarnation, Profile: profile,
		Seats:           func() []placement.Seat { return f.seats },
		Turn:            func(context.Context, string, []*events.Event) queue.Result { return queue.Ack() },
		PresenceClaimed: e.presenceClaimed, LeaseTTL: awayTTL})
	if err != nil {
		t.Fatal(err)
	}
	e.node, f.engines[id] = n, e
	if err := e.answerForNode(ctx); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.Stop(context.WithoutCancel(ctx)) })
	t.Cleanup(func() { e.away.halt() })
	t.Cleanup(func() { e.stopServingNodeOrders(context.WithoutCancel(ctx)) })
	// A case that failed may leave a drain that waits for a turn nobody ends.
	t.Cleanup(e.orders.hurry.say)
	return e
}

// hearsAll is a node's queue whose embedded broker hears every other member, each run by its
// node's first process, and finds that none lacks anything.
type hearsAll struct{ queue.EventQueue }

func (hearsAll) OthersLack(context.Context) (shortcopy.Others, error) {
	return shortcopy.Others{Heard: heardFrom(groupOf("node-a", "node-b", "node-c"))}, nil
}

// started is [toldFleet.node] once its engine has started, which the record says no more of.
func (f *toldFleet) started(t *testing.T, id string, member brokerMembership) *Engine {
	t.Helper()
	e := f.node(t, id, "1", member)
	e.takeOrders(t.Context())
	synctest.Wait()
	return e
}

// working is a node that has started with a turn running on the company's one seat, which ends
// once it is cut.
func (f *toldFleet) working(t *testing.T, id string) (*Engine, context.Context) {
	t.Helper()
	f.seats = []placement.Seat{{ID: uuid.New(), Handle: "ceo"}}
	e := f.node(t, id, "1", nil)
	e.takeOrders(t.Context())
	turn, release, err := e.node.AdmitTurn(t.Context(), "ceo", "")
	for errors.Is(err, node.ErrSeatNotOwned) { // until the node has taken the seat
		time.Sleep(time.Millisecond) //fixedwait:liveness
		turn, release, err = e.node.AdmitTurn(t.Context(), "ceo", "")
	}
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		<-turn.Done()
		release()
	}()
	return e, turn
}

// says is what the record says of node, false where it holds nobody up.
func (f *toldFleet) says(t *testing.T, node string) (coord.NodeAway, bool) {
	t.Helper()
	return standsAs(t, f.record, node)
}

// needed is the embedded broker of node-a, which can't spare any of its members: node-b's
// runs, and node-c's doesn't.
func (f *toldFleet) needed(t *testing.T) *fakeMember {
	t.Helper()
	holdsPresence(t, f.leases, "node-b", "node-b:1")
	group := groupOf("node-a", "node-b", "node-c")
	for i, p := range group.Peers {
		group.Peers[i].Self, group.Peers[i].Offline = p.Name == "node-a", p.Name == "node-c"
	}
	return &fakeMember{group: group}
}

// checkedBy has check say whether e would start again ([SettingsFile.CheckStart]), beside a settings file of its own where e
// goes by none.
func checkedBy(t *testing.T, e *Engine, check func(ctx context.Context, file string) error) {
	t.Helper()
	if e.settingsFile == nil {
		goesBy(t, e, "")
	}
	e.settingsFile.CheckStart = check
}

// wouldFail is a next start that fails at why ([SettingsFile.CheckStart]).
func wouldFail(why string) func(context.Context, string) error {
	return func(context.Context, string) error {
		return &engineparent.WouldFail{Reason: why, Version: version.String()}
	}
}

var (
	ada     = iam.Actor{Name: "ada", Kind: iam.ActorHuman, OperatorID: "op-1"}
	restart = NodeOrder{Op: NodeRestart, By: ada}
	drain   = NodeOrder{Op: NodeDrain, By: ada}
	stop    = NodeOrder{Op: NodeStop, By: ada}
	start   = NodeOrder{Op: NodeStart, By: ada}
)

// gone has id be stopped by what runs it: it gives up its presence, and says no more.
func (f *toldFleet) gone(t *testing.T, id string) {
	t.Helper()
	e := f.engines[id]
	e.StopInstead()
	e.Drain(t.Context())
	e.stopServingNodeOrders(t.Context())
	e.node.Stop(t.Context())
	e.leaveAway(t.Context())
}

// A NODE JUDGES WHAT IT IS TOLD BY WHAT IT IS DOING: a restart or a stop takes over a drain, and each
// the other, no order has a node that goes stay, one node goes at a time unless it is forced, and a
// start does nothing to an engine that runs. Whoever starts a drained node reads that it goes on
// taking no work. A stop is judged by who does the node's work once it stays down, and refused
// whatever holds where what runs the engine would start it again. What runs it is told as each order
// is taken what becomes of the node, the last time as it holds.
//
// Mutation: take any of these orders, refuse the ones a node takes, or judge one it does already; have
// a drain or a stop judged by the next start, or say who is away before what is wrong; take a start
// for a restart, or a stop for one; say of a drained node only that it runs; tell its parent nothing
// where a restart takes the place of a stop; have one that goes already do otherwise.
func TestANodeTakesAnOrderByWhatItIsDoing(t *testing.T) {
	t.Parallel()
	with := func(o NodeOrder, change func(*NodeOrder)) NodeOrder {
		change(&o)
		return o
	}
	forced := func(o NodeOrder) NodeOrder { return with(o, func(o *NodeOrder) { o.Force = true }) }
	otherAway := func(t *testing.T, f *toldFleet, _ *Engine) {
		f.started(t, "node-b", nil).DrainAtOnce(t.Context(), ada)
		synctest.Wait()
	}
	otherStarts := func(t *testing.T, f *toldFleet, _ *Engine) {
		f.node(t, "node-b", "1", nil)
		synctest.Wait()
	}
	broken := func(t *testing.T, _ *toldFleet, e *Engine) { checkedBy(t, e, wouldFail("no such key")) }
	// besideOne has another node take work, and this one be told each of orders.
	besideOne := func(orders ...NodeOrder) func(*testing.T, *toldFleet, *Engine) {
		return func(t *testing.T, f *toldFleet, e *Engine) {
			f.started(t, "node-b", nil)
			for _, order := range orders {
				mustTake(t, e, order)
			}
		}
	}
	// onceItGoes is besideOne once this one has waited for everything and goes as it was told last.
	onceItGoes := func(orders ...NodeOrder) func(*testing.T, *toldFleet, *Engine) {
		return func(t *testing.T, f *toldFleet, e *Engine) {
			besideOne(orders...)(t, f, e)
			e.Drain(t.Context())
			e.AwaitSpared(t.Context())
		}
	}
	joins := func(t *testing.T, _ *toldFleet, e *Engine) {
		e.away.present = func() bool { return false }
		if err := e.away.takeOver(t.Context(), time.Now().UTC(), true); err != nil {
			t.Fatal(err)
		}
		e.away.started()
	}
	for name, tc := range map[string]struct {
		first func(*testing.T, *toldFleet, *Engine)
		order NodeOrder
		// refused is the error the order is answered with, nil where the node does it.
		refused error
		// doing is what the node says it does once it has answered.
		doing coord.AwayReason
	}{
		"a restart of a node at work": {nil, restart, nil, coord.AwayRestart},
		"a drain of a node at work":   {nil, drain, nil, coord.AwayDrain},
		"a restart of a drained node": {func(t *testing.T, _ *toldFleet, e *Engine) { mustTake(t, e, drain) }, restart, nil, coord.AwayRestart},
		"a drain of a node that restarts": {func(t *testing.T, _ *toldFleet, e *Engine) { mustTake(t, e, restart) }, drain,
			ErrNodeRestarting, coord.AwayRestart},
		"a restart told again": {func(t *testing.T, _ *toldFleet, e *Engine) { mustTake(t, e, restart) }, restart, nil,
			coord.AwayRestart},
		// It goes already, so nobody has to spare it a second time.
		"a forced restart told again beside one": {func(t *testing.T, f *toldFleet, e *Engine) {
			otherAway(t, f, e)
			mustTake(t, e, forced(restart))
		}, restart, nil, coord.AwayRestart},
		"a restart of a node that is stopped": {func(_ *testing.T, _ *toldFleet, e *Engine) { e.StopInstead() }, restart,
			ErrNodeStopping, ""},
		"a restart of a node that drains for a stop": {func(t *testing.T, _ *toldFleet, e *Engine) { e.Drain(t.Context()) },
			restart, ErrNodeStopping, coord.AwayStop},
		"a restart beside a drained node": {otherAway, restart, &OthersAway{}, ""},
		"a drain beside a drained node":   {otherAway, drain, &OthersAway{}, ""},
		"a forced restart beside one":     {otherAway, forced(restart), nil, coord.AwayRestart},
		// Though nobody told that one to: it was started by what runs it.
		"a restart beside a node that starts": {otherStarts, restart, &OthersAway{}, ""},
		// What somebody has to put right is said, not what will pass by itself.
		"a restart it wouldn't come back from, beside a drained node": {func(t *testing.T, f *toldFleet, e *Engine) {
			otherAway(t, f, e)
			broken(t, f, e)
		}, restart, &WouldNotStart{}, ""},
		"a forced restart it wouldn't come back from": {broken, forced(restart), nil, coord.AwayRestart},
		"a drain of a node that wouldn't start again": {broken, drain, nil, coord.AwayDrain},
		"a start of a node at work":                   {nil, start, ErrNodeRunning, ""},
		"a start of a drained node": {func(t *testing.T, _ *toldFleet, e *Engine) { mustTake(t, e, drain) }, start,
			ErrNodeDrained, coord.AwayDrain},
		"a start of a node that restarts": {func(t *testing.T, _ *toldFleet, e *Engine) { mustTake(t, e, restart) }, start,
			ErrNodeRestarting, coord.AwayRestart},
		"a start of a node that is stopped": {func(_ *testing.T, _ *toldFleet, e *Engine) { e.StopInstead() }, start,
			ErrNodeStopping, ""},
		"a start beside a drained node": {otherAway, start, ErrNodeRunning, ""},
		"a start in a mode, of a node at work": {nil, with(start, func(o *NodeOrder) { o.Mode = statelog.ModeSeal }),
			ErrNodeRunning, ""},
		// Which stays on the record until it holds its presence, and runs.
		"a restart of one that joins": {joins, restart, nil, coord.AwayRestart},
		"a drain of one that joins":   {joins, drain, nil, coord.AwayDrain},
		"a start of one that joins":   {joins, start, ErrNodeRunning, coord.AwayRestart},
		"a hurried start":             {nil, with(start, func(o *NodeOrder) { o.Now = true }), ErrInvalidNodeOrder, ""},
		"a forced start":              {nil, forced(start), ErrInvalidNodeOrder, ""},
		"a stop of a node at work":    {besideOne(), stop, nil, coord.AwayStop},
		"a stop of a drained node":    {besideOne(drain), stop, nil, coord.AwayStop},
		"a stop told again":           {besideOne(stop), stop, nil, coord.AwayStop},
		// On its way down a node can be told otherwise.
		"a stop of a node that restarts":           {besideOne(restart), stop, nil, coord.AwayStop},
		"a restart of a node that is told to stop": {besideOne(stop), restart, nil, coord.AwayRestart},
		"a drain of a node that is told to stop":   {besideOne(stop), drain, ErrNodeStopping, coord.AwayStop},
		"a start of a node that is told to stop":   {besideOne(stop), start, ErrNodeStopping, coord.AwayStop},
		// But not once nothing holds it any longer: what runs its engine may have been told already.
		"a stop of a node that goes to come back":          {onceItGoes(restart), stop, ErrNodeRestarting, coord.AwayRestart},
		"a forced stop of a node that goes to come back":   {onceItGoes(restart), forced(stop), ErrNodeRestarting, coord.AwayRestart},
		"a restart of a node that goes to stay down":       {onceItGoes(stop), restart, ErrNodeStopping, coord.AwayStop},
		"a restart told again of a node that goes for one": {onceItGoes(restart), restart, nil, coord.AwayRestart},
		"a stop of the only node":                          {nil, stop, &RolesNeedNode{}, ""},
		"a forced stop of the only node":                   {nil, forced(stop), nil, coord.AwayStop},
		// What another node that is away did, it does again soon, and then this one may go.
		"a stop beside a drained node": {otherAway, stop, &OthersAway{}, ""},
		"a stop of a node that wouldn't start again": {func(t *testing.T, f *toldFleet, e *Engine) {
			besideOne()(t, f, e)
			broken(t, f, e)
		}, stop, nil, coord.AwayStop},
		"a stop of one that joins": {func(t *testing.T, f *toldFleet, e *Engine) {
			besideOne()(t, f, e)
			joins(t, f, e)
		}, stop, nil, coord.AwayStop},
		"a stop of a node that is stopped": {func(_ *testing.T, _ *toldFleet, e *Engine) { e.StopInstead() }, stop,
			ErrNodeStopping, ""},
		"a forced stop where nothing leaves it down": {func(t *testing.T, f *toldFleet, e *Engine) {
			besideOne()(t, f, e)
			e.hasParent = false
		}, forced(stop), ErrNodeKeptRunning, ""},
		"a stop in a mode":    {nil, with(stop, func(o *NodeOrder) { o.Mode = statelog.ModeSeal }), ErrInvalidNodeOrder, ""},
		"a mode nobody knows": {nil, with(restart, func(o *NodeOrder) { o.Mode = "asleep" }), ErrInvalidNodeOrder, ""},
		"a drain in a mode":   {nil, with(drain, func(o *NodeOrder) { o.Mode = statelog.ModeSeal }), ErrInvalidNodeOrder, ""},
		"no order at all":     {nil, NodeOrder{Op: "explode"}, ErrInvalidNodeOrder, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				e := f.started(t, "node-a", nil)
				if tc.first != nil {
					tc.first(t, f, e)
				}
				_, err := e.orderSelf(t.Context(), tc.order, "node-a")
				_, wantsAway := errors.AsType[*OthersAway](tc.refused)
				away, isAway := errors.AsType[*OthersAway](err)
				_, wantsFailing := errors.AsType[*WouldNotStart](tc.refused)
				fails, isFailing := errors.AsType[*WouldNotStart](err)
				_, wantsNeeded := errors.AsType[*RolesNeedNode](tc.refused)
				needs, isNeeded := errors.AsType[*RolesNeedNode](err)
				switch {
				case wantsAway && (!isAway || away.Nodes[0].Node != "node-b"):
					t.Errorf("answered %v, want node-b named as away", err)
				case wantsFailing && (!isFailing || fails.Reason != "no such key"):
					t.Errorf("answered %v, want what the next start would fail at", err)
				case wantsNeeded && (!isNeeded || !needs.Alone || needs.Node != "node-a"):
					t.Errorf("answered %v, want that no other node takes work", err)
				case !wantsAway && !wantsFailing && !wantsNeeded && !errors.Is(err, tc.refused):
					t.Errorf("answered %v, want %v", err, tc.refused)
				}
				entry, on := f.says(t, "node-a")
				if on != (tc.doing != "") || entry.Reason != tc.doing {
					t.Errorf("the node says %+v (standing: %v), want it to %q", entry, on, tc.doing)
				}
				// One that joins pays the return it owes, one its machine stops nobody ordered to,
				// and neither was told to go down.
				goes := entry.Ordered() && entry.Reason != coord.AwayDrain
				if told := e.orders.down.is(); told != goes {
					t.Errorf("the node is to go down: %v, want %v", told, goes)
				}
				stays, told := f.goes("node-a")
				var want *engineparent.Stopped
				if goes && entry.Reason == coord.AwayStop {
					want = &engineparent.Stopped{By: ada.Name, ByKind: ada.Kind, OperatorID: ada.OperatorID, Since: entry.Since,
						Process: e.incarnation}
				}
				if told != goes || !reflect.DeepEqual(stays, want) {
					t.Errorf("whoever runs its engine was told (%v) that it stays down for %+v, want %v for %+v", told, stays,
						goes, want)
				}
			})
		})
	}
}

// WHOEVER HAS TO WAIT FOR ANOTHER NODE READS WHAT THAT ONE IS DOING: one whose engine can't run
// isn't back in a moment, as one that restarts is, and the one that is starting may be.
//
// Mutation: say of every node that owes a return that it is restarting, of one that nobody told
// to that it stands drained, or of one whose start is over that it starts.
func TestANodeThatIsAwayIsSaidToDoWhatItDoes(t *testing.T) {
	t.Parallel()
	failed := &coord.NodeFailure{Error: "no such key", Tries: 1}
	for _, tc := range []struct {
		away coord.NodeAway
		want string
	}{
		{coord.NodeAway{Reason: coord.AwayRestart, State: coord.AwayWaiting}, "is restarting"},
		{coord.NodeAway{Reason: coord.AwayRestart, State: coord.AwayFailed, Failed: failed}, "can't run its engine"},
		{coord.NodeAway{Reason: coord.AwayRestart, State: coord.AwayGone, Failed: failed}, "can't run its engine"},
		{coord.NodeAway{Reason: coord.AwayRestart, State: coord.AwayStarting, Failed: failed}, "is starting"},
		{coord.NodeAway{Reason: coord.AwayStart, State: coord.AwayStarting}, "is starting"},
		{coord.NodeAway{Reason: coord.AwayStart, State: coord.AwayGone}, "is starting"},
		{coord.NodeAway{Reason: coord.AwayStart, State: coord.AwayJoining}, "is about to take work again"},
		{coord.NodeAway{Reason: coord.AwayRestart, State: coord.AwayJoining}, "is about to take work again"},
		{coord.NodeAway{Reason: coord.AwayDrain, State: coord.AwayDraining}, "is draining"},
		{coord.NodeAway{Reason: coord.AwayDrain, State: coord.AwayDrained}, "is drained"},
		{coord.NodeAway{Reason: coord.AwayStop, State: coord.AwayDraining}, "is stopping"},
		{coord.NodeAway{Reason: coord.AwayStop, State: coord.AwayStopped}, "is stopped"},
	} {
		tc.away.Node = "node-b"
		if got := (&OthersAway{Nodes: []coord.NodeAway{tc.away}}).Why(); got != "node-b "+tc.want {
			t.Errorf("%s and %s, its engine failed: %t, reads %q, want that it %s", tc.away.Reason, tc.away.State,
				tc.away.Failed != nil, got, tc.want)
		}
	}
}

// mustTake has e take order, once what was said before it is on the record.
func mustTake(t *testing.T, e *Engine, order NodeOrder) {
	t.Helper()
	synctest.Wait()
	if _, err := e.orderSelf(t.Context(), order, "node-a"); err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
}

// A NODE THAT HASN'T STARTED IS TOLD NOTHING, or the start would take the order for its
// own: its mode is forgotten and its entry ended as the node comes up. To start is what it
// does already, unless it is to be in another mode or is being stopped.
//
// Mutation: take orders from the first moment; refuse a start, or take one in any mode; say
// that a node which is being stopped starts.
func TestANodeThatStartsTakesNoOrder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		before := awayOn(t, f.record, "node-a", "0")
		before.put(ordered("node-a", "0", coord.AwayRestart))
		synctest.Wait()
		before.halt()
		if err := before.leave(t.Context()); err != nil {
			t.Fatal(err)
		}
		e := f.node(t, "node-a", "1", nil)
		for _, order := range []NodeOrder{restart, drain, {Op: NodeStart, Mode: statelog.ModeSeal, By: ada}} {
			if _, err := e.orderSelf(t.Context(), order, "node-a"); !errors.Is(err, ErrNodeStarting) {
				t.Errorf("a node that is starting answered %+v with %v", order, err)
			}
		}
		if entry, err := e.orderSelf(t.Context(), start, "node-a"); err != nil || entry.State != coord.AwayStarting ||
			entry.Boot != "node-a:1" {
			t.Errorf("a node that is starting answered a start with %+v (%v), want that it does", entry, err)
		}
		stopped := f.node(t, "node-b", "1", nil)
		stopped.StopInstead()
		if _, err := stopped.orderSelf(t.Context(), start, "node-b"); !errors.Is(err, ErrNodeStopping) {
			t.Errorf("one that is stopped as it starts answered a start with %v", err)
		}
		e.takeOrders(t.Context())
		mustTake(t, e, restart)
	})
}

// A DRAIN BY WHAT RUNS THE NODE IS WHAT THE RECORD SAYS, of one that comes back as of one at
// work: what its start left there doesn't say who drained it, whether or not that is over.
//
// Mutation: leave the entry of its start there, before it is over or after.
func TestADrainByWhatRunsTheNodeIsWhatTheRecordSays(t *testing.T) {
	t.Parallel()
	for name, started := range map[string]bool{"as it starts": false, "as it joins the others": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				e := f.node(t, "node-a", "1", nil)
				e.away.present = func() bool { return false }
				if started {
					e.takeOrders(t.Context())
				}
				e.DrainAtOnce(t.Context(), ada)
				if entry, away := f.says(t, "node-a"); !away || entry.Reason != coord.AwayDrain || entry.By != ada.Name {
					t.Errorf("the record says %+v (standing: %v), want that %s drained it", entry, away, ada.Name)
				}
			})
		})
	}
}

// A NODE HAS RUN ONCE AN ENGINE OF IT HAS STARTED, and not as that one begins: a node that
// has run goes on trying where its engine can't start, and a new one ends. And from then on
// each start of it owes the node's return, whoever began it.
//
// Mutation: don't record it, or record it as the engine is built; or have a start say of every
// node that it never ran, or of none.
func TestANodeThatStartedIsOneThatHasRun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		e := f.node(t, "node-a", "1", nil)
		if ran, err := e.starts.HasRun(); err != nil || ran {
			t.Errorf("before it has started, it says that it has run: %t (%v)", ran, err)
		}
		if first, away := f.says(t, "node-a"); !away || first.Reason != coord.AwayStart {
			t.Errorf("its first start is on the record as %+v (standing: %v)", first, away)
		}
		e.takeOrders(t.Context())
		if ran, err := e.starts.HasRun(); err != nil || !ran {
			t.Errorf("once it has started, it says that it has run: %t (%v)", ran, err)
		}
		synctest.Wait()
		e.away.halt() // its process is killed at its work
		e.stopServingNodeOrders(t.Context())
		f.node(t, "node-a", "2", nil)
		if next, away := f.says(t, "node-a"); !away || next.Boot != "node-a:2" || next.Reason != coord.AwayRestart {
			t.Errorf("its next start is on the record as %+v (standing: %v)", next, away)
		}
	})
}

// A NODE IS AT WORK ONCE ITS START IS OVER AND THE OTHERS COUNT ON IT, whichever of the two comes last. One that
// never gets its presence isn't, though the record of the nodes away lets go of it in the end.
//
// Mutations: say it once the start is over; once it holds its presence; as it comes off the record; or ask at one
// of the two alone.
func TestANodeIsAtWorkOnceTheOthersCountOnIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		is := func(when string, e *Engine, want bool) {
			t.Helper()
			synctest.Wait()
			atWork := false
			select {
			case <-e.AtWork():
				atWork = true
			default:
			}
			if atWork != want {
				t.Errorf("%s, a node that holds its presence (%t) is at work: %t, want %t", when, e.HoldsPresence(), atWork, want)
			}
		}
		first := f.node(t, "node-a", "1", nil)
		synctest.Wait()
		if !first.HoldsPresence() {
			t.Fatal("a node doesn't hold its presence as it starts")
		}
		is("before its start is over", first, false)
		first.takeOrders(t.Context())
		is("once its start is over", first, true)

		next := f.node(t, "node-a", "2", nil)
		next.takeOrders(t.Context())
		time.Sleep(3 * awayTTL)
		is("while another process has its presence", next, false)
		if entry, away := f.says(t, "node-a"); away {
			t.Errorf("the record still has it as %+v", entry)
		}
		first.node.Stop(t.Context())
		time.Sleep(awayTTL)
		is("once it has its presence", next, true)
	})
}

// A RESTART THE BROKER CAN'T SPARE THE NODE FOR IS REFUSED, NOTHING DONE, and forced it
// goes. A drain takes nothing from the broker, so it is never judged by it.
//
// Mutation: put the node on the record before the broker is asked, or ask it for a drain.
func TestARestartTheBrokerCannotSpareIsRefused(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		e := f.started(t, "node-a", f.needed(t))
		_, err := e.orderSelf(t.Context(), NodeOrder{Op: NodeRestart, Mode: statelog.ModeSeal, By: ada}, "node-a")
		if needs, is := errors.AsType[*BrokerNeedsNode](err); !is || needs.Down[0] != "node-c" {
			t.Fatalf("answered %v, want node-c named as down", err)
		}
		if entry, on := f.says(t, "node-a"); on || e.orders.down.is() {
			t.Fatalf("a refused order left %+v (standing: %v) and a node to restart: %v", entry, on, e.orders.down.is())
		}
		if mode, err := e.starts.AskedMode(); err != nil || mode != "" {
			t.Fatalf("a refused order left the next start the mode %q (%v)", mode, err)
		}
		mustTake(t, e, drain)
		mustTake(t, e, NodeOrder{Op: NodeRestart, Force: true, By: ada})
		// And what forced it is what it goes by: it doesn't wait for the broker either.
		e.AwaitSpared(t.Context())
	})
}

// A BROKER OF TWO MEMBERS SPARES EITHER FOR A RESTART AND NEITHER FOR A STOP, which is refused, with
// nothing done, until it is forced: for as long as one of them is left down the other writes nothing.
//
// Mutation: judge a stop by what a restart is judged by, or a restart by what a stop is.
func TestABrokerOfTwoMembersSparesNeitherForAStop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		group := groupOf("node-a", "node-b")
		group.Peers[0].Self = true
		e := f.started(t, "node-a", &fakeMember{group: group})
		f.started(t, "node-b", nil)
		_, err := e.orderSelf(t.Context(), stop, "node-a")
		if needs, is := errors.AsType[*BrokerNeedsNode](err); !is || !needs.TooFew() {
			t.Fatalf("answered %v, want that the broker has too few members", err)
		}
		if entry, on := f.says(t, "node-a"); on || e.orders.down.is() {
			t.Fatalf("a refused order left %+v (standing: %v) and a node to stop: %v", entry, on, e.orders.down.is())
		}
		mustTake(t, e, restart)
		mustTake(t, e, NodeOrder{Op: NodeStop, Force: true, By: ada})
	})
}

// NOBODY GOES ON A GUESS: where who is away, what the broker needs or whether the node would
// start again can't be told, the order is refused as undecided, never as spared.
//
// Mutation: go on a failed read.
func TestAnOrderNobodyCouldJudgeIsUndecided(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		breaks func(*testing.T, *toldFleet, *Engine)
		order  NodeOrder
	}{
		"who is away": {func(_ *testing.T, f *toldFleet, _ *Engine) {
			f.unreadWhile(func() bool { return true })
		}, drain},
		"what the broker needs": {func(_ *testing.T, _ *toldFleet, e *Engine) {
			e.backends.broker = &fakeMember{group: groupOf("node-a", "node-b", "node-c")}
			e.backends.streams = &listedStreams{fail: errStoreDown}
		}, restart},
		"whether it would start again": {func(t *testing.T, _ *toldFleet, e *Engine) {
			checkedBy(t, e, func(context.Context, string) error { return errStoreDown })
		}, restart},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				e := f.started(t, "node-a", nil)
				tc.breaks(t, f, e)
				if _, err := e.orderSelf(t.Context(), tc.order, "node-a"); !errors.Is(err, ErrNodeUndecided) ||
					!errors.Is(err, errStoreDown) {
					t.Errorf("answered %v, want undecided, naming what failed", err)
				}
				if e.ShuttingDown() || e.orders.down.is() {
					t.Error("the node goes all the same")
				}
			})
		})
	}
}

// NO TWO ORDERS ARE JUDGED AT ONCE: the second waits, and goes by what the first made of the node. Nothing is done for whoever
// can't wait that long, and they hear why.
//
// Mutation: give the turn back as it is taken.
func TestTheSecondOrderGoesByWhatTheFirstMadeOfTheNode(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		e := f.started(t, "node-a", nil)
		var judged atomic.Int32
		checkedBy(t, e, func(context.Context, string) error {
			judged.Add(1)
			time.Sleep(time.Second)
			return nil
		})
		first := make(chan error, 1)
		go func() {
			_, err := e.orderSelf(t.Context(), restart, "node-a")
			first <- err
		}()
		synctest.Wait()
		hurried, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		if _, err := e.orderSelf(hurried, drain, "node-a"); !errors.Is(err, ErrNodeUndecided) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("an order that can't wait for the one before is answered %v, want undecided", err)
		}
		mustTake(t, e, restart)
		if err := <-first; err != nil || judged.Load() != 1 {
			t.Errorf("the first of two restarts is answered %v, and %d were judged, want the second to join it", err, judged.Load())
		}
	})
}

// unlistedFor is a broker whose streams can't be listed for as long as down says.
type unlistedFor struct {
	streamLister
	down func() bool
}

func (u unlistedFor) Streams(ctx context.Context, visit func(jsapi.Stream) error) error {
	if u.down() {
		return errStoreDown
	}
	return u.streamLister.Streams(ctx, visit)
}

// lostForGood is a queue whose connection NATS closed for good.
type lostForGood struct{ queue.EventQueue }

func (lostForGood) Lost() <-chan struct{}      { return nil }
func (lostForGood) LostCause() error           { return errStoreDown }
func (lostForGood) AcksLost() <-chan struct{}  { return nil }
func (lostForGood) LostDuring(err error) error { return err }

// AN ENGINE THAT CAN'T GO ON IS STARTED AGAIN, so its node is owed back from its drain on, and
// nobody else goes meanwhile. What runs the node may stop it on the way, and has the last word.
//
// Mutation: say of every drain that nobody ordered that the node is stopped.
func TestANodeWhoseEngineCannotGoOnIsOwedBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		e := f.started(t, "node-a", nil)
		e.backends.Queue = lostForGood{e.backends.Queue}
		e.Drain(t.Context())
		if entry, on := f.says(t, "node-a"); !on || entry.Reason != coord.AwayRestart || entry.State != coord.AwayDrained ||
			entry.By != "" {
			t.Errorf("the record says %+v (standing: %v), want a node that is started again", entry, on)
		}
		e.StopInstead()
		if entry, on := f.says(t, "node-a"); !on || entry.Reason != coord.AwayStop {
			t.Errorf("once it is stopped, the record says %+v (standing: %v)", entry, on)
		}
	})
}

// NOR DOES A DRAINED NODE GO ON A GUESS: while any of that can't be told it waits, and goes
// once all of it can and nothing holds it.
//
// Mutation: read a failed read as nobody away, or go on one.
func TestADrainedNodeWaitsWhileNobodyCouldJudge(t *testing.T) {
	t.Parallel()
	for name, breaks := range map[string]func(*testing.T, *toldFleet, *Engine, func() bool){
		"who is away": func(_ *testing.T, f *toldFleet, e *Engine, down func() bool) {
			e.backends.broker = nil // Its needs are judged by the same record.
			f.unreadWhile(down)
		},
		"what the broker needs": func(_ *testing.T, _ *toldFleet, e *Engine, down func() bool) {
			e.backends.streams = unlistedFor{e.backends.streams, down}
		},
		"whether it would start again": func(t *testing.T, _ *toldFleet, e *Engine, down func() bool) {
			checkedBy(t, e, func(context.Context, string) error {
				if down() {
					return errStoreDown
				}
				return nil
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				e := f.started(t, "node-a", &fakeMember{group: groupOf("node-a", "node-b", "node-c")})
				from := time.Now().Add(time.Minute)
				back := from.Add(10 * time.Minute)
				breaks(t, f, e, func() bool { return !time.Now().Before(from) && time.Now().Before(back) })
				mustTake(t, e, restart)
				e.Drain(t.Context())
				time.Sleep(time.Until(from))
				e.AwaitSpared(t.Context())
				if went := time.Since(back); went < 0 || went > time.Minute {
					t.Errorf("the node went %v after it could be judged again", went)
				}
			})
		})
	}
}

// THE NEXT START'S MODE IS KEPT BEFORE THE NODE IS TOLD TO GO, and where it can't be
// kept the node stays as it was: gone without it, it would come back at work where
// somebody asked for maintenance.
//
// Mutation: say the restart first, or go on without the mode; keep it through a stop.
func TestARestartGoesOnlyWithItsModeKept(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		e := f.started(t, "node-a", nil)
		dir := t.TempDir()
		sealed := NodeOrder{Op: NodeRestart, Mode: statelog.ModeSeal, By: ada}

		// A FOLDER THAT IS A FILE, which refuses root's write too.
		file := filepath.Join(dir, "file")
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		e.starts = nodestart.Beside(filepath.Join(file, "crewlet.db"))
		if _, err := e.orderSelf(t.Context(), sealed, "node-a"); err == nil {
			t.Fatal("a restart whose mode couldn't be kept was taken")
		}
		if entry, on := f.says(t, "node-a"); on || e.orders.down.is() {
			t.Fatalf("it left %+v (standing: %v) and a node to restart: %v", entry, on, e.orders.down.is())
		}
		e.starts = nodestart.Beside(filepath.Join(dir, "crewlet.db"))

		asked := func(want statelog.MaintenanceMode) {
			t.Helper()
			if mode, err := e.starts.AskedMode(); err != nil || mode != want {
				t.Errorf("the next start was asked for %q (%v), want %q", mode, err, want)
			}
			if entry, _ := f.says(t, "node-a"); entry.Mode != string(want) {
				t.Errorf("the record says the next start runs as %q, want %q", entry.Mode, want)
			}
		}
		mustTake(t, e, sealed)
		asked(statelog.ModeSeal)
		// THE NEWEST ORDER'S MODE, a restart as usual included, and a stop, which has none: the
		// node is started as its command line says.
		mustTake(t, e, restart)
		asked("")
		mustTake(t, e, sealed)
		mustTake(t, e, NodeOrder{Op: NodeStop, Force: true, By: ada})
		asked("")
	})
}

// A DRAINED NODE GOES ONCE THE FLEET CAN SPARE IT and it would start again, judged again
// as it goes: a drain can take longer than whatever was well at the order stays well. It
// is told not to wait by a person, by whatever runs it, and by an order that is forced; a
// node that only drained holds nobody up. One that is to stay down waits for another to do its
// work, and not for its own next start. It goes by the order it was given last.
//
// Mutation: judge at the order alone; wait for a drained node; wait through a stop; go by the
// order it was given first, or by one that was replaced as it was judged; judge a stop as a restart.
func TestADrainedNodeGoesOnceTheFleetCanSpareIt(t *testing.T) {
	t.Parallel()
	var right atomic.Bool // the file of the case that breaks it
	alone := func(t *testing.T, f *toldFleet, _ *Engine) { f.gone(t, "node-b") }
	fails := func(t *testing.T, _ *toldFleet, e *Engine) { checkedBy(t, e, wouldFail("no such key")) }
	for name, tc := range map[string]struct {
		// order is what it is told, a restart where that isn't given. A stop is told beside node-b,
		// which takes work.
		order NodeOrder
		// meanwhile is what happens while the node drains, and ends what ends its wait,
		// nil where there is none.
		meanwhile, ends func(*testing.T, *toldFleet, *Engine)
		// waits is what the record says it waits for.
		waits string
	}{
		"nothing changed": {},
		"another node stops": {
			meanwhile: func(t *testing.T, f *toldFleet, _ *Engine) { f.started(t, "node-b", nil).Drain(t.Context()) },
			ends:      func(t *testing.T, f *toldFleet, _ *Engine) { f.engines["node-b"].leaveAway(t.Context()) },
			waits:     "node-b is stopping"},
		"another node drains": {
			meanwhile: func(t *testing.T, f *toldFleet, _ *Engine) {
				f.started(t, "node-b", nil).DrainAtOnce(t.Context(), ada)
			}},
		"a member goes down and comes back": {
			meanwhile: func(t *testing.T, f *toldFleet, e *Engine) { e.backends.broker = f.needed(t) },
			ends: func(t *testing.T, f *toldFleet, e *Engine) {
				holdsPresence(t, f.leases, "node-c", "node-c:1")
				broker := e.backends.broker.(*fakeMember)
				broker.mu.Lock()
				defer broker.mu.Unlock()
				broker.group.Peers = slices.Clone(broker.group.Peers)
				broker.group.Peers[2].Offline = false
			},
			waits: `"node-c" isn't running`},
		"its file is broken and put right": {
			meanwhile: func(t *testing.T, _ *toldFleet, e *Engine) {
				fails := wouldFail("no such key")
				checkedBy(t, e, func(ctx context.Context, file string) error {
					if right.Load() {
						return nil
					}
					return fails(ctx, file)
				})
			},
			ends:  func(*testing.T, *toldFleet, *Engine) { right.Store(true) },
			waits: "node-a wouldn't start again: no such key"},
		"told not to wait": {
			meanwhile: func(t *testing.T, f *toldFleet, e *Engine) { e.backends.broker = f.needed(t) },
			ends: func(t *testing.T, _ *toldFleet, e *Engine) {
				mustTake(t, e, NodeOrder{Op: NodeRestart, Now: true, By: ada})
			},
			waits: `"node-c" isn't running`},
		"forced after all": {
			meanwhile: func(t *testing.T, f *toldFleet, e *Engine) { e.backends.broker = f.needed(t) },
			ends: func(t *testing.T, _ *toldFleet, e *Engine) {
				mustTake(t, e, NodeOrder{Op: NodeRestart, Force: true, By: ada})
			},
			waits: `"node-c" isn't running`},
		"stopped by what runs it": {
			meanwhile: func(t *testing.T, f *toldFleet, e *Engine) { e.backends.broker = f.needed(t) },
			ends:      func(_ *testing.T, _ *toldFleet, e *Engine) { e.StopInstead() },
			waits:     `"node-c" isn't running`},
		"to stay down beside another":               {order: stop},
		"to stay down, and it wouldn't start again": {order: stop, meanwhile: fails},
		"to stay down, and the other goes and comes back": {
			order: stop, meanwhile: alone,
			ends:  func(t *testing.T, f *toldFleet, _ *Engine) { f.started(t, "node-b", nil) },
			waits: "no other node takes work"},
		"to stay down, the other gone, and told to come back": {
			order: stop, meanwhile: alone,
			ends:  func(t *testing.T, _ *toldFleet, e *Engine) { mustTake(t, e, restart) },
			waits: "no other node takes work"},
		"to stay down, the other gone, and forced": {
			order: stop, meanwhile: alone,
			ends: func(t *testing.T, _ *toldFleet, e *Engine) {
				mustTake(t, e, NodeOrder{Op: NodeStop, Force: true, By: ada})
			},
			waits: "no other node takes work"},
		"to stay down, the other gone, and stopped by what runs it": {
			order: stop, meanwhile: alone,
			ends:  func(_ *testing.T, _ *toldFleet, e *Engine) { e.StopInstead() },
			waits: "no other node takes work"},
		"to come back, which it wouldn't, and told to stay down": {
			meanwhile: func(t *testing.T, f *toldFleet, e *Engine) {
				f.started(t, "node-b", nil)
				fails(t, f, e)
			},
			ends:  func(t *testing.T, _ *toldFleet, e *Engine) { mustTake(t, e, stop) },
			waits: "node-a wouldn't start again: no such key"},
		// The last thing a restart is judged by says yes to an order that holds no more.
		"to come back, and told to stay down as it goes": {
			meanwhile: func(t *testing.T, f *toldFleet, e *Engine) {
				f.started(t, "node-b", nil)
				checkedBy(t, e, func(ctx context.Context, _ string) error {
					e.settingsFile.CheckStart = nil
					if _, err := e.orderSelf(ctx, stop, "node-a"); err != nil {
						t.Error(err)
					}
					alone(t, f, e)
					return nil
				})
			},
			ends:  func(t *testing.T, f *toldFleet, _ *Engine) { f.started(t, "node-b", nil) },
			waits: "no other node takes work"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				e := f.started(t, "node-a", &fakeMember{group: groupOf("node-a", "node-b", "node-c")})
				if tc.order.Op == "" {
					tc.order = restart
				} else {
					f.started(t, "node-b", nil)
				}
				mustTake(t, e, tc.order)
				if tc.meanwhile != nil {
					tc.meanwhile(t, f, e)
					synctest.Wait() // a node goes on the record beside what it does
				}
				e.Drain(t.Context())
				goes := make(chan struct{})
				go func() {
					defer close(goes)
					e.AwaitSpared(t.Context())
				}()
				time.Sleep(10 * time.Minute)
				select {
				case <-goes:
					if tc.waits != "" {
						t.Fatalf("the node went although %s", tc.waits)
					}
					return
				default:
				}
				if tc.waits == "" {
					t.Fatal("the node waits with nothing to wait for")
				}
				if entry, _ := f.says(t, "node-a"); entry.State != coord.AwayWaiting || entry.Waits != tc.waits {
					t.Errorf("the record says %q, waiting for %q, want it waiting: %s", entry.State, entry.Waits, tc.waits)
				}
				tc.ends(t, f, e)
				select {
				case <-goes:
				case <-time.After(time.Minute):
					t.Error("the node still waits")
				}
			})
		})
	}
}

// A STOP THAT NOBODY TOLD THE FLEET ABOUT WAITS FOR NOBODY: a node its machine stops
// comes down whatever the broker needs.
//
// Mutation: have every stop wait to be spared.
func TestAStopIsNotHeldUpByTheFleet(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		e := f.started(t, "node-a", f.needed(t))
		e.Drain(t.Context())
		before := time.Now()
		bound, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		e.AwaitSpared(bound)
		if waited := time.Since(before); waited != 0 {
			t.Errorf("a stop waited %v for the fleet to spare the node", waited)
		}
	})
}

// A NODE TOLD NOT TO WAIT ENDS THE WORK IT RUNS, whether it is told so with the order or
// once it drains, and waits for it as long as nobody says so.
//
// Mutation: leave the drain to the context it began on, or cut every ordered drain.
func TestANodeToldNotToWaitEndsTheWorkItRuns(t *testing.T) {
	t.Parallel()
	hurried := drain
	hurried.Now = true
	for name, orders := range map[string][]NodeOrder{
		"with the order":  {hurried},
		"while it drains": {drain, hurried},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				e, turn := f.working(t, "node-a")
				for _, order := range orders[:len(orders)-1] {
					mustTake(t, e, order)
					time.Sleep(time.Hour)
					entry, _ := f.says(t, "node-a")
					if entry.State != coord.AwayDraining || entry.InFlight != 1 || turn.Err() != nil {
						t.Fatalf("an hour on the record says %+v and the turn ended with %v, want it waited for",
							entry, turn.Err())
					}
				}
				mustTake(t, e, orders[len(orders)-1])
				if entry, _ := f.says(t, "node-a"); entry.State != coord.AwayDrained || turn.Err() == nil {
					t.Errorf("the record says %q and the turn ended with %v, want it ended and the node drained",
						entry.State, turn.Err())
				}
			})
		})
	}
}

// WHOEVER STOPS A NODE THAT DRAINS BY AN ORDER BOUNDS THAT DRAIN TOO: an ordered drain has
// no bound of its own, and a stop that waited for it beyond its own would never end.
//
// ON THE MACHINE'S CLOCK: the stop waits for the drain that runs in a [sync.Once], and a
// bubble's clock stands still while anything waits on a lock.
//
// Mutation: wait for the drain that runs without giving it this call's end.
func TestAStopBoundsTheDrainItFindsRunning(t *testing.T) {
	t.Parallel()
	e, turn := newToldFleet().working(t, "node-a")
	if _, err := e.orderSelf(t.Context(), drain, "node-a"); err != nil {
		t.Fatal(err)
	}
	for !e.ShuttingDown() { // until the drain runs, or the stop's own would
		time.Sleep(time.Millisecond) //fixedwait:liveness
	}
	if turn.Err() != nil {
		t.Fatalf("the drain ended the turn it was to wait for: %v", context.Cause(turn))
	}
	over, end := context.WithCancel(t.Context())
	end()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		e.Drain(over)
	}()
	select {
	case <-stopped:
	case <-time.After(time.Minute): //fixedwait:liveness
		t.Fatal("a stop whose time is up still waits for the drain it found running")
	}
	if turn.Err() == nil {
		t.Error("the stop went on with the turn still running")
	}
}

// leavingQueue is an embedded broker whose other members spare this one from the asking after keeps
// of them on, and what it was asked: "asks", or "goes" where nobody else was; and "back". asked is
// when it asked.
type leavingQueue struct {
	hearsAll
	keeps  int
	spared func()
	said   []string
	asked  []time.Time
}

func (*leavingQueue) SteppedAside() jetstream.StepAside { return jetstream.StepAside{} }

func (q *leavingQueue) LeaveCluster(_ context.Context, forced bool) (func(), error) {
	back := func() { q.said = append(q.said, "back") }
	if forced {
		q.said = append(q.said, "goes")
		return back, nil
	}
	q.said, q.asked = append(q.said, "asks"), append(q.asked, time.Now())
	if q.keeps--; q.keeps >= 0 {
		return nil, &brokerleave.NotSpared{Voters: 3, Staying: 1, Leaving: []string{"node-c"}}
	}
	if q.spared != nil {
		q.spared()
	}
	return back, nil
}

// A NODE THAT IS KEPT ASKS AGAIN AFTER A PAUSE THAT IS DRAWN EACH TIME: another that is told to go, or
// whose broker member steps aside, asks beside it, and two that pause equally long can meet every time.
//
// Mutations: five seconds each time; one draw for good.
func TestAKeptNodePausesAsItIsDrawn(t *testing.T) {
	t.Parallel()
	draws := map[time.Duration]bool{}
	for range 100 {
		pause := newNodeOrders().pause()
		if draws[pause] = true; pause < 3*time.Second || pause >= 7*time.Second {
			t.Fatalf("a pause of %v, want one between three seconds and seven", pause)
		}
	}
	if len(draws) < 50 {
		t.Errorf("%d different pauses of 100, want each drawn", len(draws))
	}
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		e := f.started(t, "node-a", nil)
		f.started(t, "node-b", nil)
		q := &leavingQueue{hearsAll: e.backends.Queue.(hearsAll), keeps: 3}
		e.backends.Queue = q
		drawn, given := []time.Duration{6 * time.Second, 4 * time.Second, 3 * time.Second}, 0
		e.orders.pause = func() time.Duration { given++; return drawn[given-1] }
		mustTake(t, e, restart)
		e.Drain(t.Context())
		e.AwaitSpared(t.Context())
		var paused []time.Duration
		for i := 1; i < len(q.asked); i++ {
			paused = append(paused, q.asked[i].Sub(q.asked[i-1]))
		}
		if !slices.Equal(paused, drawn) {
			t.Errorf("it paused for %v between its askings, want %v", paused, drawn)
		}
	})
}

// A NODE ASKS ITS BROKER'S OTHER MEMBERS LAST OF ALL, waits for as long as they keep it, saying for
// whom, and takes its leave back where it doesn't go by that order after all. However it goes in the
// end, they have been told; one that asks nobody else's leave tells them at once.
//
// Mutations: go without asking; a leave that isn't taken back; a node its machine stops that tells
// nobody.
func TestANodeLeavesTheBrokersMembersAsItGoes(t *testing.T) {
	t.Parallel()
	forced := NodeOrder{Op: NodeRestart, Force: true, By: ada}
	for name, tc := range map[string]struct {
		order *NodeOrder
		keeps int
		// forcedAs has the node forced in the moment in which the others spare it.
		forcedAs bool
		waits    string
		said     []string
	}{
		"spared at once":          {order: &restart, said: []string{"asks", "goes"}},
		"kept, then spared":       {order: &restart, keeps: 2, waits: `"node-c" is about to leave the broker's cluster itself`, said: []string{"asks", "asks", "asks", "goes"}},
		"told otherwise as it is": {order: &restart, forcedAs: true, said: []string{"asks", "back", "goes", "goes"}},
		"forced":                  {order: &forced, said: []string{"goes", "goes"}},
		"stopped by its machine":  {said: []string{"goes"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				e := f.started(t, "node-a", nil)
				f.started(t, "node-b", nil)
				q := &leavingQueue{hearsAll: e.backends.Queue.(hearsAll), keeps: tc.keeps}
				if tc.forcedAs {
					q.spared = func() {
						if _, err := e.orderSelf(t.Context(), forced, "node-a"); err != nil {
							t.Error(err)
						}
					}
				}
				e.backends.Queue = q
				if tc.order != nil {
					mustTake(t, e, *tc.order)
				}
				e.Drain(t.Context())
				goes := make(chan struct{})
				go func() { defer close(goes); e.AwaitSpared(t.Context()) }()
				synctest.Wait()
				if entry, _ := f.says(t, "node-a"); entry.Waits != tc.waits {
					t.Errorf("the record says it waits for %q, want %q", entry.Waits, tc.waits)
				}
				<-goes
				if !slices.Equal(q.said, tc.said) {
					t.Errorf("the other members heard %v, want %v", q.said, tc.said)
				}
			})
		})
	}
}
