package engine

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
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
	"github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/nodelog"
	"github.com/crewlet/crewlet/internal/nodestart"
	objwhereabouts "github.com/crewlet/crewlet/internal/objstore/whereabouts"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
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
	// files is where its company's files are as each of its nodes has it, nil for a fleet without any.
	files *objwhereabouts.Whereabouts
	// seats is every seat of the company its nodes run.
	seats   []placement.Seat
	engines map[string]*Engine
	// logs is what each of them logged, for a node that keeps any of it.
	logs map[string]*nodelog.Log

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
		leaseTTL: awayTTL, starts: starts, nodeLog: f.logs[id], hasParent: true, goesDown: func(stays *engineparent.Stopped) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.wentDown[id] = stays
		},
		backends: &Backends{Queue: hearsAll{q}, Coord: f.leases, Fleet: record, Objects: f.files, broker: member}}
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

func (hearsAll) StreamCopies(context.Context) ([]shortcopy.Stream, error) { return nil, nil }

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
// where a restart takes the place of a stop; have one that goes already do otherwise; judge a stop for good
// no more once it is forced or hurried, or by its roles once it is to go without them.
func TestANodeTakesAnOrderByWhatItIsDoing(t *testing.T) {
	t.Parallel()
	with := func(o NodeOrder, change func(*NodeOrder)) NodeOrder {
		change(&o)
		return o
	}
	forced := func(o NodeOrder) NodeOrder { return with(o, func(o *NodeOrder) { o.Force = true }) }
	removes := func(o NodeOrder) NodeOrder { return with(o, func(o *NodeOrder) { o.Removes = true }) }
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
	givenUp := func(t *testing.T, f *toldFleet, _ *Engine) {
		asksFor(t, f.record, func(is *coord.NodeRemoval) { is.WithoutRoles = string(placement.RoleSeats) }, "node-a")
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
		"a start in a mode, of a node at work": {nil, with(start, func(o *NodeOrder) { o.Mode = statelog.ModeMaintenance }),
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
		"a stop for good where nothing leaves it down": {func(t *testing.T, f *toldFleet, e *Engine) {
			besideOne()(t, f, e)
			e.hasParent = false
		}, removes(stop), nil, coord.AwayStop},
		"a stop for good of the only node":                          {nil, removes(stop), &RolesNeedNode{}, ""},
		"a stop for good beside a drained node":                     {otherAway, removes(stop), &OthersAway{}, ""},
		"a stop for good without its roles":                         {givenUp, removes(stop), nil, coord.AwayStop},
		"a stop without its roles, which only its removal gives up": {givenUp, stop, &RolesNeedNode{}, ""},
		"a stop for good without its roles, beside one drained": {func(t *testing.T, f *toldFleet, e *Engine) {
			givenUp(t, f, e)
			otherAway(t, f, e)
		}, removes(stop), &OthersAway{}, ""},
		"a hurried stop for good beside a drained node": {otherAway, with(removes(stop), func(o *NodeOrder) { o.Now = true }),
			&OthersAway{}, ""},
		"a stop for good of a node that is told to stop already": {besideOne(stop), removes(stop), nil, coord.AwayStop},
		"a restart for good":  {nil, removes(restart), ErrInvalidNodeOrder, ""},
		"a forced one":        {nil, forced(removes(stop)), ErrInvalidNodeOrder, ""},
		"a stop in a mode":    {nil, with(stop, func(o *NodeOrder) { o.Mode = statelog.ModeMaintenance }), ErrInvalidNodeOrder, ""},
		"a mode nobody knows": {nil, with(restart, func(o *NodeOrder) { o.Mode = "asleep" }), ErrInvalidNodeOrder, ""},
		"a drain in a mode":   {nil, with(drain, func(o *NodeOrder) { o.Mode = statelog.ModeMaintenance }), ErrInvalidNodeOrder, ""},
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
		for _, order := range []NodeOrder{restart, drain, {Op: NodeStart, Mode: statelog.ModeMaintenance, By: ada}} {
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
		_, err := e.orderSelf(t.Context(), NodeOrder{Op: NodeRestart, Mode: statelog.ModeMaintenance, By: ada}, "node-a")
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

// OF TWO NODES THAT EACH STOPPED WRITING A COPY, ONE GOES, told at the same moment: neither waits
// for the other's copy, and the other waits for the first to be back. The one that goes names the
// streams that take no writes until it is.
//
// Mutation: hold each for the other's copy; say it of the stream that it no longer writes itself; or
// say it before it is on the record.
func TestOfTwoNodesWithACopyThatStandsStillOneGoes(t *testing.T) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		var streams []shortcopy.Stream
		still := map[string]string{"node-a": "A", "node-b": "B"}
		for _, name := range []string{"A", "B"} {
			s := shortcopy.Stream{Name: name, Replicas: 3, Leader: "node-c"}
			for _, node := range []string{"node-a", "node-b"} {
				s.Peers = append(s.Peers, shortcopy.StreamPeer{Node: node, ID: raftpeer.IDOf(node), Current: still[node] != name})
			}
			streams = append(streams, s)
		}
		f.started(t, "node-c", nil)
		answers := make(chan error, len(still))
		// Each is judged before either goes on the record.
		var both sync.WaitGroup
		both.Add(len(still))
		for node, other := range map[string]string{"node-a": "node-b", "node-b": "node-a"} {
			group := groupOf("node-a", "node-b", "node-c")
			for i, p := range group.Peers {
				group.Peers[i].Self = p.Name == node
			}
			e := f.started(t, node, &fakeMember{group: group})
			e.backends.Queue = &comparedQueue{EventQueue: e.backends.Queue, readings: [][]shortcopy.Stream{streams}, still: map[string][]string{still[other]: {other}},
				heard: heardFrom(group), stopped: []stoppedwrites.Stop{{Scope: stoppedwrites.Stream, Stream: still[node]}},
				during: sync.OnceFunc(func() { both.Done(); both.Wait() })}
		}
		for node := range still {
			go func() {
				_, err := f.engines[node].orderSelf(t.Context(), restart, node)
				answers <- err
			}()
		}
		var stays *OthersAway
		for range still {
			if err := <-answers; err != nil && (stays != nil || !errors.As(err, &stays)) {
				t.Errorf("a node that is told to restart says %v, want one to go and the other to wait for it", err)
			}
		}
		if stays == nil || len(stays.Nodes) != 1 {
			t.Fatalf("the node that stays says %v, want the one that goes", stays)
		}
		goes := stays.Nodes[0].Node
		other := map[string]string{"node-a": "node-b", "node-b": "node-a"}[goes]
		var said []any
		for _, line := range logs.records(t) {
			if line["msg"] == "node_restart_leaves_one_copy" {
				said = append(said, line["node"], line["streams"])
			}
		}
		if want := []any{goes, []any{still[other]}}; !reflect.DeepEqual(said, want) {
			t.Errorf("the log says %v, want %v", said, want)
		}
	})
}

// A NODE WHOSE COPY STOPPED GOES PAST ONE THAT ONLY WAITS, which waits for just that node: else
// neither would ever go. Still one goes at a time: the waiting one goes once the other is back,
// one whose copies are all written goes past nobody, and one that waited and may go claims its
// turn, which another can have taken while it asked.
//
// Mutation: hold the first for the second, told or drained, or let it past one that drains; let
// anybody past; or have the one that waited go by what it read.
func TestANodeWhoseCopyStoppedGoesPastOneThatWaitsForIt(t *testing.T) {
	t.Parallel()
	for name, meanwhile := range map[string]bool{"told while the other waits": false, "told as the other may go": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				node := func(id string) (*Engine, *comparedQueue) {
					group := groupOf("node-a", "node-b", "node-c")
					for i, p := range group.Peers {
						group.Peers[i].Self = p.Name == id
					}
					e := f.started(t, id, &fakeMember{group: group})
					s := shortcopy.Stream{Name: "S", Replicas: 3, Leader: "node-c"}
					for _, other := range []string{"node-a", "node-b"} {
						s.Peers = append(s.Peers, shortcopy.StreamPeer{Node: other, ID: raftpeer.IDOf(other), Current: true})
					}
					q := &comparedQueue{EventQueue: e.backends.Queue, readings: [][]shortcopy.Stream{{s}}, heard: heardFrom(group)}
					e.backends.Queue = q
					return e, q
				}
				waits, asks := node("node-a")
				stopped, its := node("node-b")
				well, _ := node("node-c")
				mustTake(t, waits, restart)
				if err := orderOf(t, stopped); !heldFor(err, "node-a") {
					t.Fatalf("told while the other drains, the node says %v, want it held", err)
				}
				its.stopped = []stoppedwrites.Stop{{Scope: stoppedwrites.Stream, Stream: "S"}}
				if err := orderOf(t, stopped); !heldFor(err, "node-a") {
					t.Fatalf("with a copy that stopped, told while the other drains, the node says %v, want it held", err)
				}
				var wait, back atomic.Bool
				wait.Store(true)
				goesPast := sync.OnceFunc(func() { mustTake(t, stopped, restart) })
				asks.during = func() {
					if back.Load() {
						asks.heard[raftpeer.IDOf("node-b")] = "node-b:2"
					}
					asks.still = nil
					if wait.Load() {
						asks.still = map[string][]string{"S": {"node-b"}}
					} else if meanwhile {
						goesPast()
					}
				}
				waits.Drain(t.Context())
				goes := make(chan struct{})
				go func() {
					defer close(goes)
					waits.AwaitSpared(t.Context())
				}()
				time.Sleep(time.Minute)
				if entry, _ := f.says(t, "node-a"); entry.State != coord.AwayWaiting {
					t.Fatalf("the first node is %q, want it waiting", entry.State)
				}
				if err := orderOf(t, well); !heldFor(err, "node-a") {
					t.Fatalf("a node whose copies are written says %v, want it held", err)
				}
				if !meanwhile {
					mustTake(t, stopped, restart)
					stopped.Drain(t.Context())
					ctx, done := context.WithTimeout(t.Context(), time.Minute)
					stopped.AwaitSpared(ctx)
					if ctx.Err() != nil {
						t.Fatal("the node whose copy stopped, once drained, waits for the one that waits for it")
					}
					done()
				}
				wait.Store(false)
				time.Sleep(time.Minute)
				select {
				case <-goes:
					t.Fatal("both went")
				default:
				}
				if entry, _ := f.says(t, "node-a"); entry.State != coord.AwayWaiting || !strings.Contains(entry.Waits, "node-b") {
					t.Errorf("the first node is %q for %q, want it waiting for the other", entry.State, entry.Waits)
				}
				stopped.leaveAway(t.Context())
				stopped.node.Stop(t.Context())
				f.node(t, "node-b", "2", nil).takeOrders(t.Context())
				back.Store(true)
				time.Sleep(time.Minute)
				select {
				case <-goes:
				default:
					t.Fatal("the first node still waits, with the other back")
				}
				if entry, _ := f.says(t, "node-a"); entry.State != coord.AwayDrained || entry.Waits != "" {
					t.Errorf("the node that goes is %q for %q, want it drained", entry.State, entry.Waits)
				}
			})
		})
	}
}

// A NODE WHOSE LIST OF STREAMS STOPPED IS ONE ENTRY FROM THE ORDER TO ITS RETURN: the process that
// comes back takes over what the one before it said, so its own word never holds it, and holds the
// others until it takes work again.
//
// ONE GOES AT A TIME, THOUGH NOBODY TOLD THE OTHER TO: one that was started again after a crash
// holds even a node whose list stopped, from its start on and until it holds its presence, which
// the process that was killed can keep from it for a while.
//
// Mutation: have the next process say what it does beside what the one before it said, or lose who
// told it; let a node with a stopped list past every node that is away, or past one that joins.
func TestANodeWhoseListStoppedGoesAndComesBackAlone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		group := func(self string) *fakeMember {
			g := groupOf("node-a", "node-b", "node-c")
			for i, p := range g.Peers {
				g.Peers[i].Self = p.Name == self
			}
			return &fakeMember{group: g}
		}
		heard := heardFrom(groupOf("node-a", "node-b", "node-c"))
		started := func(id string, stopped ...stoppedwrites.Stop) *Engine {
			e := f.started(t, id, group(id))
			e.backends.Queue = &comparedQueue{EventQueue: e.backends.Queue, heard: heard, stopped: stopped}
			return e
		}
		broken := started("node-a", stoppedwrites.Stop{Scope: stoppedwrites.Metadata})
		well := started("node-b")

		// The process that was killed gave its presence back to nobody.
		if held, _, err := f.leases.TryAcquire(t.Context(), coord.NodeResource("node-c"), coord.AcquireOptions{Owner: "node-c:1", TTL: awayTTL}); err != nil || held == nil {
			t.Fatalf("take node-c's presence up: %v, %v", held, err)
		}
		starting := f.node(t, "node-c", "2", group("node-c"))
		heard[raftpeer.IDOf("node-c")] = "node-c:2"
		only := func(state coord.AwayState, node string, reason coord.AwayReason) coord.NodeAway {
			t.Helper()
			synctest.Wait()
			away, err := f.record.NodesAway(t.Context())
			if err != nil || len(away.Nodes) != 1 || away.Nodes[0].Node != node || away.Nodes[0].State != state || away.Nodes[0].Reason != reason {
				t.Fatalf("the record says %+v (%v), want %s alone, %s for a %s", away.Nodes, err, node, state, reason)
			}
			return away.Nodes[0]
		}
		only(coord.AwayStarting, "node-c", coord.AwayStart)
		if err := orderOf(t, well); !heldFor(err, "node-c") {
			t.Fatalf("beside a node that starts, nobody having told it to, one that is well says %v, want it held", err)
		}
		stop := func(scope stoppedwrites.Scope) {
			broken.backends.Queue.(*comparedQueue).stopped = []stoppedwrites.Stop{{Scope: scope, Stream: "S"}}
		}
		stop(stoppedwrites.Stream)
		if err := orderOf(t, broken); !heldFor(err, "node-c") {
			t.Fatalf("beside a node that starts, one that no longer writes a stream says %v, want it held", err)
		}
		stop(stoppedwrites.Metadata)
		starting.takeOrders(t.Context())
		only(coord.AwayJoining, "node-c", coord.AwayStart)
		time.Sleep(3 * awayTTL)

		mustTake(t, broken, restart)
		broken.Drain(t.Context())
		only(coord.AwayDrained, "node-a", coord.AwayRestart)
		broken.leaveAway(t.Context())
		broken.node.Stop(t.Context())
		only(coord.AwayGone, "node-a", coord.AwayRestart)
		back := f.node(t, "node-a", "2", group("node-a"))
		heard[raftpeer.IDOf("node-a")] = "node-a:2"
		if entry := only(coord.AwayStarting, "node-a", coord.AwayRestart); entry.Boot != "node-a:2" || entry.By != ada.Name {
			t.Errorf("the process that comes back says %+v, want itself, for who told the one before it", entry)
		}
		if err := orderOf(t, well); !heldFor(err, "node-a") {
			t.Errorf("beside the one that comes back, a node says %v, want it held", err)
		}
		back.takeOrders(t.Context())
		synctest.Wait()
		if away, err := f.record.NodesAway(t.Context()); err != nil || len(away.Nodes) != 0 {
			t.Errorf("with the node back, the record says %+v (%v), want nobody", away.Nodes, err)
		}
		mustTake(t, well, restart)
	})
}

// A NODE WHOSE LIST OF STREAMS STOPPED WAITS FOR A NODE THAT COMES BACK UNTIL ITS BROKER IS HEARD, so that
// never both are down, and no longer: that node can't get up before. It waits ten minutes at most,
// also where the record has only what that node said before it went. For one that went for good, or
// is only being added, it doesn't wait, and for one that goes on running it does. Whose list
// goes on waits for whoever stands on the record, unless its short copy waits for its own start.
//
// Mutation: go once the entry says it is gone, or has lapsed; take the process that goes for the next one,
// or who couldn't be asked for heard; wait on once its broker is back; take one that is stopped for one
// that comes back or runs; hold one whose copy only its own start fills for one that can't get up; have two
// that somebody drained, or that both wait, hold each other; or hold one with its streams off alike whatever
// another's list is.
func TestANodeWithAStoppedListWaitsForABrokerToComeBack(t *testing.T) {
	t.Parallel()
	const lapsed, over = -time.Second, -returnWithin - time.Second
	for name, tc := range map[string]struct {
		reason coord.AwayReason // [coord.AwayRestart] where empty
		state  coord.AwayState
		left   time.Duration // until the entry lapses, a minute where zero
		trying time.Duration
		hears  string           // the process its broker names
		unread bool             // nobody could be asked
		listed bool             // this node's own list goes on
		stays  bool             // this node is told to stop, and not to restart
		told   coord.AwayReason // what this node was told before, empty for nothing
		short  bool             // only this node's own start fills its copy, and its own list goes on
		aside  string           // this node's streams are off, and this one's list stopped, or nobody's: "-"
		waited bool             // this node has drained and waits itself
		holds  bool
	}{
		"it drains":                                                  {state: coord.AwayDraining, hears: "node-b:1", holds: true},
		"it is drained":                                              {state: coord.AwayDrained, hears: "node-b:1", holds: true},
		"it is drained and isn't heard":                              {state: coord.AwayDrained, holds: true},
		"it only waits":                                              {state: coord.AwayWaiting, hears: "node-b:1"},
		"it only waited, and isn't heard":                            {state: coord.AwayWaiting, holds: true},
		"it went":                                                    {state: coord.AwayGone, holds: true},
		"it goes down still":                                         {state: coord.AwayGone, hears: "node-b:1", holds: true},
		"it went, and its next process is there":                     {state: coord.AwayGone, hears: "node-b:2"},
		"it went, and nobody could be asked":                         {state: coord.AwayGone, hears: "node-b:2", unread: true, holds: true},
		"it went and didn't come back":                               {state: coord.AwayGone, left: lapsed},
		"it went, its last word refused":                             {state: coord.AwayDrained, left: lapsed, holds: true},
		"it is back, its last word refused":                          {state: coord.AwayDrained, hears: "node-b:2"},
		"it went long ago, its last word refused":                    {state: coord.AwayDrained, left: over},
		"it waited and crashed":                                      {state: coord.AwayWaiting, left: lapsed, holds: true},
		"it starts":                                                  {state: coord.AwayStarting, hears: "node-b:1"},
		"it starts and isn't heard":                                  {state: coord.AwayStarting, holds: true},
		"it has been starting for long, unheard":                     {state: coord.AwayStarting, trying: returnWithin},
		"it crashed as it started":                                   {state: coord.AwayStarting, left: lapsed, holds: true},
		"it is about to take work":                                   {state: coord.AwayJoining, hears: "node-b:1"},
		"it can't run its engine":                                    {state: coord.AwayFailed},
		"it is being added":                                          {reason: coord.AwayStart, state: coord.AwayStarting},
		"it was added and is about to take work":                     {reason: coord.AwayStart, state: coord.AwayJoining},
		"it is drained for somebody":                                 {reason: coord.AwayDrain, state: coord.AwayDrained, hears: "node-b:1"},
		"it is drained for somebody, and isn't heard":                {reason: coord.AwayDrain, state: coord.AwayDrained},
		"it still drains for somebody":                               {reason: coord.AwayDrain, state: coord.AwayDraining, hears: "node-b:1", holds: true},
		"beside a list that goes on, it is drained for somebody":     {reason: coord.AwayDrain, state: coord.AwayDrained, hears: "node-b:1", listed: true, holds: true},
		"it is drained for somebody, as this one is":                 {reason: coord.AwayDrain, state: coord.AwayDrained, hears: "node-b:1", listed: true, told: coord.AwayDrain},
		"it is drained for somebody, as this one goes on waiting":    {reason: coord.AwayDrain, state: coord.AwayDrained, hears: "node-b:1", listed: true, told: coord.AwayRestart, holds: true},
		"it only waits, for one that is drained":                     {state: coord.AwayWaiting, hears: "node-b:1", listed: true, told: coord.AwayDrain, holds: true},
		"it is being stopped":                                        {reason: coord.AwayStop, state: coord.AwayDraining, holds: true},
		"it was stopped, its last word refused":                      {reason: coord.AwayStop, state: coord.AwayDraining, left: lapsed},
		"it is to stay down and hasn't gone yet":                     {reason: coord.AwayStop, state: coord.AwayDrained, hears: "node-b:1", holds: true},
		"it is to stay down and only waits":                          {reason: coord.AwayStop, state: coord.AwayWaiting, hears: "node-b:1"},
		"it is to stay down, only waits, and isn't heard":            {reason: coord.AwayStop, state: coord.AwayWaiting, holds: true},
		"it is stopped":                                              {reason: coord.AwayStop, state: coord.AwayStopped},
		"beside a list that goes on, it is back":                     {state: coord.AwayGone, hears: "node-b:2", listed: true, holds: true},
		"beside a list that goes on, it only waits":                  {state: coord.AwayWaiting, hears: "node-b:1", listed: true, holds: true},
		"beside a list that goes on, it went, its last word refused": {state: coord.AwayDrained, left: lapsed, listed: true},
		"beside a list that goes on, it is stopped":                  {reason: coord.AwayStop, state: coord.AwayStopped, listed: true},
		// Of two that wait, neither waits for the other: what each waited for may be over by now.
		"as this one waits too, it only waits":                           {state: coord.AwayWaiting, hears: "node-b:1", listed: true, waited: true},
		"as this one waits too, it only waits to stay down":              {reason: coord.AwayStop, state: coord.AwayWaiting, hears: "node-b:1", listed: true, waited: true},
		"as this one waits too, it only waits and isn't heard":           {state: coord.AwayWaiting, listed: true, waited: true},
		"as this one waits too, to stay down, it only waits":             {state: coord.AwayWaiting, hears: "node-b:1", stays: true, waited: true},
		"as this one waits too, it goes":                                 {state: coord.AwayDrained, hears: "node-b:1", listed: true, waited: true, holds: true},
		"as this one waits too, to stay down, it goes":                   {state: coord.AwayDrained, hears: "node-b:1", stays: true, waited: true, holds: true},
		"as this one waits too, to stay down, it starts":                 {state: coord.AwayStarting, hears: "node-b:1", stays: true, waited: true, holds: true},
		"as this one waits too, its list stopped, it only waits":         {state: coord.AwayWaiting, hears: "node-b:1", waited: true},
		"as this one waits too, its list stopped, that one isn't heard":  {state: coord.AwayWaiting, waited: true, holds: true},
		"as this one waits too, its list stopped, that stop isn't heard": {reason: coord.AwayStop, state: coord.AwayWaiting, waited: true, holds: true},
		// A stop ends nothing here, so it goes past nobody that a restart would go past.
		"it only waits for one that is to stay down":  {state: coord.AwayWaiting, hears: "node-b:1", stays: true, holds: true},
		"it starts, for one that is to stay down":     {state: coord.AwayStarting, hears: "node-b:1", stays: true, holds: true},
		"it is stopped, for one that is to stay down": {reason: coord.AwayStop, state: coord.AwayStopped, stays: true},
		// One whose copy only its own start fills, with another's list stopped, goes past whoever doesn't get
		// up before that one restarts, once its broker is there to be of the majority.
		"beside a short copy, it starts":                      {state: coord.AwayStarting, hears: "node-b:1", short: true},
		"beside a short copy, it starts and isn't heard":      {state: coord.AwayStarting, short: true, holds: true},
		"beside a short copy, it has been starting for hours": {state: coord.AwayStarting, trying: 5 * time.Hour, short: true, holds: true},
		"beside a short copy, it is being added":              {reason: coord.AwayStart, state: coord.AwayStarting, hears: "node-b:1", short: true},
		"beside a short copy, it is about to take work":       {state: coord.AwayJoining, hears: "node-b:1", short: true},
		"beside a short copy, it can't run its engine":        {state: coord.AwayFailed, short: true, holds: true},
		"beside a short copy, its failed engine still ends":   {state: coord.AwayFailed, hears: "node-b:1", short: true, holds: true},
		"beside a short copy, its engine is tried again":      {state: coord.AwayFailed, hears: "node-b:2", short: true},
		"beside a short copy, it went":                        {state: coord.AwayGone, short: true, holds: true},
		"beside a short copy, it is back":                     {state: coord.AwayGone, hears: "node-b:2", short: true},
		"beside a short copy, it goes down still":             {state: coord.AwayDrained, hears: "node-b:1", short: true, holds: true},
		"beside a short copy, it only waits":                  {state: coord.AwayWaiting, hears: "node-b:1", short: true},
		"beside a short copy, it is drained for somebody":     {reason: coord.AwayDrain, state: coord.AwayDrained, hears: "node-b:1", short: true},
		"beside a short copy, it still drains for somebody":   {reason: coord.AwayDrain, state: coord.AwayDraining, hears: "node-b:1", short: true, holds: true},
		"beside a short copy, for one that is to stay down":   {state: coord.AwayStarting, hears: "node-b:1", short: true, stays: true, holds: true},
		// One that is aside is waited for by the node whose list stopped, before which nobody gets up.
		"with its streams off, it starts":                                 {state: coord.AwayStarting, hears: "node-b:1", aside: "-", holds: true},
		"with its streams off, it can't run its engine":                   {state: coord.AwayFailed, aside: "-", holds: true},
		"with its streams off, it only waits":                             {state: coord.AwayWaiting, aside: "-"},
		"with its streams off beside a stopped list, it starts":           {state: coord.AwayStarting, hears: "node-b:1", aside: "node-c"},
		"with its streams off beside a stopped list, it isn't heard yet":  {state: coord.AwayStarting, aside: "node-c", holds: true},
		"with its streams off beside a stopped list, it can't run":        {state: coord.AwayFailed, aside: "node-c"},
		"with its streams off beside a stopped list, it is about to work": {state: coord.AwayJoining, hears: "node-b:1", aside: "node-c"},
		"with its streams off beside a stopped list, it goes down still":  {state: coord.AwayDrained, hears: "node-b:1", aside: "node-c", holds: true},
		"with its streams off beside a stopped list, it only waits":       {state: coord.AwayWaiting, aside: "node-c"},
		"with its streams off beside a stopped list, for one that is to stay down": {state: coord.AwayStarting, hears: "node-b:1", aside: "node-c",
			stays: true, holds: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q := &comparedQueue{heard: map[string]string{raftpeer.IDOf("node-b"): tc.hears}}
			if tc.hears == "" {
				q.heard = nil
			}
			if tc.unread {
				q.fail = errStoreDown
			}
			if tc.short {
				q.unlisted, q.fuller = []string{"node-c"}, []string{"node-c"}
			}
			switch {
			case tc.aside != "":
				q.stopped = []stoppedwrites.Stop{{Scope: stoppedwrites.Broker}}
				if tc.aside != "-" {
					q.unlisted = []string{tc.aside}
				}
			case !tc.listed && !tc.short:
				q.stopped = []stoppedwrites.Stop{{Scope: stoppedwrites.Metadata}}
			}
			e := &Engine{id: "node-a", backends: &Backends{Queue: q},
				away: newAwayKept("node-a", "node-a:1", nil, clockHere, awayTTL, nil, nil)}
			if tc.told != "" {
				says := ordered("node-a", "1", tc.told)
				says.State = coord.AwayDrained
				e.away.put(says)
			}
			now := clockHere()
			entry := coord.NodeAway{Node: "node-b", Boot: "node-b:1", Reason: cmp.Or(tc.reason, coord.AwayRestart), State: tc.state,
				Trying: tc.trying, Until: now.DeadlineIn(cmp.Or(tc.left, time.Minute))}
			reason := coord.AwayRestart
			if tc.stays {
				reason = coord.AwayStop
			}
			if holds := e.holdsGoing(t.Context(), reason, tc.waited)(entry, now); holds != tc.holds {
				t.Errorf("it holds the node: %t, want %t", holds, tc.holds)
			}
		})
	}
}

// orderOf is what e answers one who tells it to restart.
func orderOf(t *testing.T, e *Engine) error {
	t.Helper()
	_, err := e.orderSelf(t.Context(), restart, e.id)
	return err
}

// heldFor is whether err is that node alone is away.
func heldFor(err error, node string) bool {
	away, held := errors.AsType[*OthersAway](err)
	return held && len(away.Nodes) == 1 && away.Nodes[0].Node == node
}

// NOBODY GOES ON A GUESS: where who is away, what the broker needs or whether the node would
// start again can't be told, the order is refused as undecided, never as spared, and says so once.
//
// Mutation: go on a failed read, or wrap an answer that says it already.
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
			unreadWhile(e, func() bool { return true })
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
					!errors.Is(err, errStoreDown) || strings.Count(err.Error(), ErrNodeUndecided.Error()) != 1 {
					t.Errorf("answered %v, want undecided, said once, naming what failed", err)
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

// unreadWhile has nobody say how the copies on e's broker stand for as long as down says.
func unreadWhile(e *Engine, down func() bool) {
	e.backends.Queue = &comparedQueue{EventQueue: e.backends.Queue, heard: heardFrom(groupOf("node-a", "node-b", "node-c")), unread: func() error {
		if down() {
			return errStoreDown
		}
		return nil
	}}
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
		"what the broker needs": func(_ *testing.T, _ *toldFleet, e *Engine, down func() bool) { unreadWhile(e, down) },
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
		moving := NodeOrder{Op: NodeRestart, Mode: statelog.ModeMaintenance, By: ada}

		// A FOLDER THAT IS A FILE, which refuses root's write too.
		file := filepath.Join(dir, "file")
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		e.starts = nodestart.Beside(filepath.Join(file, "crewlet.db"))
		if _, err := e.orderSelf(t.Context(), moving, "node-a"); err == nil {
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
		mustTake(t, e, moving)
		asked(statelog.ModeMaintenance)
		// THE NEWEST ORDER'S MODE, a restart as usual included, and a stop, which has none: the
		// node is started as its command line says.
		mustTake(t, e, restart)
		asked("")
		mustTake(t, e, moving)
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

// comparing is a node's queue beside an embedded broker that compares its copies.
type comparing interface {
	queue.EventQueue
	copyComparer
}

// leavingQueue is an embedded broker whose other members spare this one from the asking after keeps
// of them on, and what it was asked: "asks" or "asks alone", or "goes" where nobody else was; and
// "back". asked is when it asked. hears runs before each asking is answered, and ends it with what it
// gives; spared runs as the others first spare this one.
type leavingQueue struct {
	comparing
	keeps  int
	hears  func(ctx context.Context) error
	spared func()
	said   []string
	asked  []time.Time
}

func (*leavingQueue) SteppedAside() jetstream.StepAside { return jetstream.StepAside{} }

func (q *leavingQueue) StoppedWrites() []stoppedwrites.Stop {
	if writes, ok := q.comparing.(brokerWrites); ok {
		return writes.StoppedWrites()
	}
	return nil
}

func (q *leavingQueue) LeaveCluster(ctx context.Context, terms brokerleave.Terms) (func(), error) {
	back := func() { q.said = append(q.said, "back") }
	says := map[brokerleave.Terms]string{brokerleave.Unasked: "goes", brokerleave.Spared: "asks", brokerleave.Alone: "asks alone"}[terms]
	q.said = append(q.said, says)
	if terms == brokerleave.Unasked {
		return back, nil
	}
	q.asked = append(q.asked, time.Now())
	if q.hears != nil {
		if err := q.hears(ctx); err != nil {
			return nil, err
		}
	}
	if q.keeps--; q.keeps >= 0 {
		return nil, &brokerleave.NotSpared{Voters: 3, Staying: 1, Leaving: []string{"node-c"}}
	}
	if spared := q.spared; spared != nil {
		q.spared = nil
		spared()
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
		q := &leavingQueue{comparing: hearsAll{e.backends.Queue}, keeps: 3}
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
// whom, and takes its leave back WHEREVER IT DOESN'T GO AFTER ALL: told otherwise, stopped while an
// order is taken, gone past by another, or with a record that can't be written. However it goes in the
// end, they have been told; one that asks nobody else's leave tells them at once.
//
// Mutations: go without asking; a leave that isn't taken back, at each of those; a node its machine
// stops that tells nobody.
func TestANodeLeavesTheBrokersMembersAsItGoes(t *testing.T) {
	t.Parallel()
	forced := NodeOrder{Op: NodeRestart, Force: true, By: ada}
	const kept = `"node-c" is about to leave the broker's cluster itself`
	takes := func(t *testing.T, e *Engine) {
		if _, err := e.orderSelf(t.Context(), forced, e.id); err != nil {
			t.Error(err)
		}
	}
	for name, tc := range map[string]struct {
		order *NodeOrder
		keeps int
		// spared is what happens in the moment in which the others spare it.
		spared func(*testing.T, *toldFleet, *Engine)
		// waits is what it waits for first, and then what it does after that moment.
		waits, then string
		said        []string
	}{
		"spared at once":    {order: &restart, said: []string{"asks", "goes"}},
		"kept, then spared": {order: &restart, keeps: 2, waits: kept, said: []string{"asks", "asks", "asks", "goes"}},
		"told otherwise as it is": {order: &restart, said: []string{"asks", "back", "goes", "goes"},
			spared: func(t *testing.T, _ *toldFleet, e *Engine) { takes(t, e) }},
		"stopped by its machine as it is, while an order is taken": {order: &restart, said: []string{"asks", "back", "goes"},
			spared: func(t *testing.T, _ *toldFleet, e *Engine) {
				if _, err := e.orders.taking.take(t.Context()); err != nil {
					t.Error(err)
				}
				e.StopInstead()
			}},
		"another goes past it as it is": {order: &restart, keeps: 1, waits: kept, then: "node-b is restarting",
			said: []string{"asks", "asks", "back", "asks", "goes"},
			spared: func(t *testing.T, f *toldFleet, _ *Engine) {
				b := f.engines["node-b"]
				takes(t, b)
				for on := false; !on; _, on = f.says(t, b.id) {
					time.Sleep(time.Millisecond) //fixedwait:liveness
				}
				time.AfterFunc(20*time.Second, func() { b.leaveAway(t.Context()) }) //fixedwait:simulated how long it is away
			}},
		// Nor can it say then what it waits for.
		"nobody can say who is away as it is": {order: &restart, keeps: 1, waits: kept, then: kept,
			said: []string{"asks", "asks", "back", "asks", "goes"},
			spared: func(_ *testing.T, f *toldFleet, _ *Engine) {
				var read atomic.Bool
				time.AfterFunc(20*time.Second, func() { read.Store(true) }) //fixedwait:simulated how long the record can't be read
				f.unreadWhile(func() bool { return !read.Load() })
			}},
		"forced":                 {order: &forced, said: []string{"goes", "goes"}},
		"stopped by its machine": {said: []string{"goes"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				e := f.started(t, "node-a", nil)
				f.started(t, "node-b", nil)
				q := &leavingQueue{comparing: hearsAll{e.backends.Queue}, keeps: tc.keeps}
				says := func() string { entry, _ := f.says(t, "node-a"); return entry.Waits }
				if tc.spared != nil {
					q.spared = func() {
						tc.spared(t, f, e)
						time.AfterFunc(15*time.Second, func() {
							if got := says(); got != tc.then {
								t.Errorf("the record says then that it waits for %q, want %q", got, tc.then)
							}
						})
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
				if got := says(); got != tc.waits {
					t.Errorf("the record says it waits for %q, want %q", got, tc.waits)
				}
				<-goes
				time.Sleep(15 * time.Second)
				if !slices.Equal(q.said, tc.said) {
					t.Errorf("the other members heard %v, want %v", q.said, tc.said)
				}
			})
		})
	}
}

// WHOEVER TELLS A NODE NOT TO WAIT ISN'T KEPT WAITING FOR WHAT IT ASKS THE OTHERS: they have seconds to
// answer, and an order is taken and ends the question at once.
//
// Mutations: ask them while an order waits its turn; or have the question run on.
func TestAnOrderNotToWaitEndsTheQuestion(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		e := f.started(t, "node-a", nil)
		f.started(t, "node-b", nil)
		q := &leavingQueue{comparing: hearsAll{e.backends.Queue}, hears: func(ctx context.Context) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(brokerleave.AnswerWithin):
				return nil
			}
		}}
		e.backends.Queue = q
		mustTake(t, e, restart)
		e.Drain(t.Context())
		goes := make(chan struct{})
		go func() { defer close(goes); e.AwaitSpared(t.Context()) }()
		time.Sleep(time.Second)
		told := time.Now()
		mustTake(t, e, NodeOrder{Op: NodeRestart, Now: true, By: ada})
		<-goes
		if took := time.Since(told); took > 0 {
			t.Errorf("it went %v after it was told not to wait", took)
		}
		if want := []string{"asks", "goes", "goes"}; !slices.Equal(q.said, want) {
			t.Errorf("the other members heard %v, want %v", q.said, want)
		}
	})
}

// A NODE THAT GOES FOR WHAT ONLY ITS OWN START MENDS asks the others for no more than whether another
// goes, as what they miss may wait for that start. Any other asks whether they go on without it, and so
// does every stop, which mends nothing.
//
// Mutations: ask the same of every node; or take what a stopped node no longer writes for its mend.
func TestANodeAsksByWhatItGoesFor(t *testing.T) {
	t.Parallel()
	still := map[string][]string{"T": {"node-b"}}
	copies := []shortcopy.Stream{{Name: "T", Replicas: 3, Leader: "node-a", Peers: []shortcopy.StreamPeer{
		{Node: "node-b", ID: raftpeer.IDOf("node-b"), Current: true}, {Node: "node-c", ID: raftpeer.IDOf("node-c"), Current: true}}}}
	noCopy, noList := []stoppedwrites.Stop{{Scope: stoppedwrites.Stream, Stream: "OTHER"}}, []stoppedwrites.Stop{{Scope: stoppedwrites.Metadata}}
	for name, tc := range map[string]struct {
		order NodeOrder
		queue comparedQueue
		asks  string
	}{
		"nothing to mend":                         {order: restart, asks: "asks"},
		"to stay down":                            {order: stop, asks: "asks"},
		"a copy here, which holds nobody up":      {order: restart, queue: comparedQueue{stopped: noCopy}, asks: "asks"},
		"a copy here, and one that would hold it": {order: restart, queue: comparedQueue{stopped: noCopy, still: still}, asks: "asks alone"},
		"its list":                                {order: restart, queue: comparedQueue{stopped: noList}, asks: "asks alone"},
		"what a third holds whole": {order: restart, asks: "asks alone", queue: comparedQueue{fuller: []string{"node-b"},
			lacking: map[string][]string{"T": {"node-c"}}, elsewhere: []string{"T"}}},
		"a copy here, to stay down": {order: stop, queue: comparedQueue{stopped: noCopy}, asks: "asks"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f, group := newToldFleet(), groupOf("node-a", "node-b", "node-c")
				group.Peers[0].Self = true
				e := f.started(t, "node-a", &fakeMember{group: group})
				f.started(t, "node-b", nil)
				f.started(t, "node-c", nil)
				tc.queue.EventQueue, tc.queue.heard, tc.queue.readings = e.backends.Queue, heardFrom(group), [][]shortcopy.Stream{copies}
				q := &leavingQueue{comparing: &tc.queue}
				e.backends.Queue = q
				mustTake(t, e, tc.order)
				e.Drain(t.Context())
				e.AwaitSpared(t.Context())
				if want := []string{tc.asks, "goes"}; !slices.Equal(q.said, want) {
					t.Errorf("the other members heard %v, want %v", q.said, want)
				}
			})
		})
	}
}

// A NODE THAT WAITS OFFERS GOING AT ONCE ONLY WHERE THAT TAKES NO COPY AWAY that may be the only one with some
// messages: where another's lacks what its own holds it says what that would cost, whatever it waits for, and
// where they couldn't be compared that it may cost it. Where its own copies may be the last whole ones, not to wait takes it
// no further, so it says how to go on; and to one that goes for good it isn't offered, since that waits for all it alone has.
//
// Mutations: offer it alike whatever the copies are, or to one that is removed; or say it only where the copy is what it waits for; or say
// at each asking how long the other has been up; or have it forced past its last whole copies while others' lack messages, or
// may turn out to.
func TestAWaitingNodeSaysWhatNotWaitingCosts(t *testing.T) {
	const atOnce = "it goes once that is over, or at once when it is told not to wait"
	const costs = "it goes once that is over. Until no copy lacks what its own hold, it is not to be told to go without " +
		"waiting: messages that only its copies hold may be lost then"
	const force = "copy node-a's stream.store_dir now, while it runs, to be able to read afterwards what only it holds. Then restart it with " +
		"crewlet fleet restart node-a -force, which can lose that: node-a no longer writes its copy of 1 stream, and it is the last whole one"
	lack := map[string][]string{"T": {"node-c"}}
	for name, tc := range map[string]struct {
		queue   comparedQueue
		away    bool
		removes bool // whether it goes for good, and doesn't restart
		hint    string
	}{
		"for another node":                            {away: true, hint: atOnce},
		"for another node, as it goes for good":       {away: true, removes: true, hint: "it goes once that is over"},
		"for a copy":                                  {queue: comparedQueue{lacking: lack}, hint: costs},
		"for another node, beside a copy":             {queue: comparedQueue{lacking: lack}, away: true, hint: costs},
		"for another node, and one can't be compared": {queue: comparedQueue{uncompared: map[string][]string{"T": {"node-c"}}}, away: true, hint: atOnce + ", " + MayLose},
		"for an answer, where none could be compared": {queue: comparedQueue{fail: errStoreDown}, hint: atOnce + ", " + MayLose},
		"for half a minute, until it is told whether one is whole": {queue: comparedQueue{uncompared: map[string][]string{"T": {"node-c"}},
			settling: []shortcopy.Settling{{Member: "node-c", Up: time.Second, Starts: 1}}}, hint: "it goes once that is over"},
		"for one that keeps crashing": {queue: comparedQueue{uncompared: map[string][]string{"T": {"node-c"}},
			settling: []shortcopy.Settling{{Member: "node-c", Up: time.Second, Starts: 2}}}, hint: atOnce + ", " + MayLose},
		"for that one and one that crashed once": {queue: comparedQueue{uncompared: map[string][]string{"T": {"node-b", "node-c"}},
			settling: []shortcopy.Settling{{Member: "node-b", Up: time.Second, Starts: 1}, {Member: "node-c", Up: time.Second, Starts: 2}}}, hint: "it goes once that is over"},
		"for a copy of a mailbox, on a first start": {queue: comparedQueue{lacking: lack, likely: []string{"T"}, uncompared: map[string][]string{"U": {"node-c"}},
			settling: []shortcopy.Settling{{Member: "node-c", Up: time.Second, Starts: 1}}}, hint: "it goes once that is over"},
		"for a copy of a mailbox, on a second one": {queue: comparedQueue{lacking: lack, likely: []string{"T"}, uncompared: map[string][]string{"U": {"node-c"}},
			settling: []shortcopy.Settling{{Member: "node-c", Up: time.Second, Starts: 2}}}, hint: atOnce + ", " + MayLose},
		"for another node, beside a first start": {queue: comparedQueue{uncompared: map[string][]string{"T": {"node-c"}},
			settling: []shortcopy.Settling{{Member: "node-c", Up: time.Second, Starts: 1}}}, away: true, hint: "it goes once that is over"},
		"for a copy, beside a first start": {queue: comparedQueue{lacking: lack, uncompared: map[string][]string{"U": {"node-c"}},
			settling: []shortcopy.Settling{{Member: "node-c", Up: time.Second, Starts: 1}}}, hint: costs},
		"for a copy of a mailbox":                           {queue: comparedQueue{lacking: lack, likely: []string{"T"}}, hint: atOnce + ", " + MayLose},
		"for one of a mailbox and one of a log":             {queue: comparedQueue{lacking: map[string][]string{"T": {"node-c"}, "U": {"node-c"}}, likely: []string{"T"}}, hint: costs},
		"for a restart of one that writes its list no more": {queue: comparedQueue{unlisted: []string{"node-c"}}, hint: atOnce},
		"for another node, beside its last whole copy": {queue: comparedQueue{stopped: unwrittenOnA, last: lastKnown}, away: true,
			hint: "it goes once that is over. If that takes too long, " + force},
		"for another node, beside its last whole copy and one that lacks some": {queue: comparedQueue{stopped: unwrittenOnA, last: lastKnown,
			lacking: lack}, away: true, hint: `it goes once that is over. If that takes too long, wait until the copies on "node-c" lack no more ` +
			"messages that its own hold. If that doesn't end, " + force},
		"for another node, beside its last whole copy and a first start": {queue: comparedQueue{stopped: unwrittenOnA, last: lastKnown,
			uncompared: map[string][]string{"T": {"node-c"}}, settling: []shortcopy.Settling{{Member: "node-c", Up: time.Second, Starts: 1}}}, away: true,
			hint: "it goes once that is over"},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			synctest.Test(t, func(t *testing.T) {
				f, group := newToldFleet(), groupOf("node-a", "node-b", "node-c")
				group.Peers[0].Self = true
				e := f.started(t, "node-a", &fakeMember{group: group})
				b := f.started(t, "node-b", nil)
				f.started(t, "node-c", nil)
				order := restart
				if tc.removes {
					order = NodeOrder{Op: NodeStop, Removes: true, By: ada}
				}
				mustTake(t, e, order)
				tc.queue.EventQueue, tc.queue.heard = e.backends.Queue, heardFrom(group)
				tc.queue.during = func() {
					for i := range tc.queue.settling {
						tc.queue.settling[i].Up += time.Second // Which is no news.
					}
				}
				e.backends.Queue = &tc.queue
				if tc.away {
					b.away.put(ordered("node-b", "1", coord.AwayRestart))
					synctest.Wait() // Until the record has it.
				}
				e.Drain(t.Context())
				goes := make(chan struct{})
				go func() { defer close(goes); e.AwaitSpared(t.Context()) }()
				time.Sleep(time.Minute)
				e.StopInstead()
				<-goes
			})
			var hints []any
			for _, line := range logs.records(t) {
				if line["msg"] == "node_waits_to_go" {
					hints = append(hints, line["hint"])
				}
			}
			if want := []any{tc.hint}; !slices.Equal(hints, want) {
				t.Errorf("the log says\n%v\nwant\n%v", hints, want)
			}
		})
	}
}

// A NODE WHOSE LIST OF STREAMS STOPPED IS RESTARTED BEFORE IT IS STOPPED, and is told so at once: its broker
// refuses every listing that a stop is judged by, for the whole fleet. One that finds it as it waits to
// go says so and waits, until it is told to come back. Forced, it goes.
//
// Mutations: judge the stop by what the broker refuses; refuse a restart as well, or a stop of one that
// switched its streams off since; or refuse the stop without a word of copies that the restart would cost.
func TestANodeIsRestartedBeforeItIsStoppedWhereItsListStopped(t *testing.T) {
	t.Parallel()
	const why = "node-a no longer writes its list of streams and has to be restarted before it is stopped"
	noList := []stoppedwrites.Stop{{Scope: stoppedwrites.Metadata}}
	fleet := func(t *testing.T, stopped []stoppedwrites.Stop) (*toldFleet, *Engine, *comparedQueue) {
		f, group := newToldFleet(), groupOf("node-a", "node-b", "node-c")
		group.Peers[0].Self = true
		e := f.started(t, "node-a", &fakeMember{group: group})
		f.started(t, "node-b", nil)
		f.started(t, "node-c", nil)
		q := &comparedQueue{EventQueue: e.backends.Queue, heard: heardFrom(group), stopped: stopped}
		e.backends.Queue = q
		return f, e, q
	}
	synctest.Test(t, func(t *testing.T) {
		_, e, q := fleet(t, noList)
		_, err := e.orderSelf(t.Context(), stop, "node-a")
		unwritten, is := errors.AsType[*ListUnwritten](err)
		if !is || unwritten.Why() != why || errors.Is(err, ErrNodeUndecided) {
			t.Fatalf("a stop is answered with %v, want it refused: %s", err, why)
		}
		if _, risks := errors.AsType[*HoldsMore](err); risks {
			t.Errorf("forcing it is said to be a risk where every copy is whole: %v", err)
		}
		if q.read > 0 {
			t.Errorf("the streams were read %d times for a stop that is refused whatever they say", q.read)
		}
		mustTake(t, e, restart)
	})
	synctest.Test(t, func(t *testing.T) {
		_, e, q := fleet(t, slices.Concat(noList, unwrittenOnA))
		q.last = lastKnown
		_, err := e.orderSelf(t.Context(), stop, "node-a")
		if unwritten, is := errors.AsType[*ListUnwritten](err); !is || unwritten.Last == nil || !unwritten.Last.Known() {
			t.Errorf("a stop of a node whose copy of a stream is the last whole one too is answered with %v, which doesn't say so", err)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		_, e, _ := fleet(t, noList)
		mustTake(t, e, NodeOrder{Op: NodeStop, Force: true, By: ada})
	})
	synctest.Test(t, func(t *testing.T) {
		_, e, _ := fleet(t, []stoppedwrites.Stop{{Scope: stoppedwrites.Broker}})
		if _, err := e.orderSelf(t.Context(), stop, "node-a"); err != nil {
			t.Errorf("a stop of a node that switched its streams off is answered with %v", err)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		f, e, q := fleet(t, nil)
		mustTake(t, e, stop)
		q.stopped = noList
		e.Drain(t.Context())
		goes := make(chan struct{})
		go func() { defer close(goes); e.AwaitSpared(t.Context()) }()
		time.Sleep(time.Minute)
		if entry, _ := f.says(t, "node-a"); entry.State != coord.AwayWaiting || entry.Waits != why {
			t.Errorf("the record says %q, waiting for %q, want it waiting: %s", entry.State, entry.Waits, why)
		}
		mustTake(t, e, restart)
		<-goes
	})
}
