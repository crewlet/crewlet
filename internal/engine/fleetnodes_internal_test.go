package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
)

// ANY NODE PASSES AN ORDER TO THE ONE IT IS FOR, which answers what it does from then
// on. It is reached while it drains as well, when it has given its presence up: that is
// when somebody tells it not to wait.
//
// Mutation: find a node by its presence alone; carry the order out where it was asked.
func TestAnOrderReachesTheNodeItIsFor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		a, b := f.started(t, "node-a", nil), f.started(t, "node-b", nil)
		for _, order := range []NodeOrder{drain,
			{Op: NodeRestart, Mode: statelog.ModeNormal, By: ada}, stop,
			{Op: NodeRestart, Mode: statelog.ModeMaintenance, Now: true, By: ada}} {
			entry, err := b.FleetNodes().Order(t.Context(), "node-a", order)
			if err != nil {
				t.Fatalf("%+v: %v", order, err)
			}
			synctest.Wait()
			on, _ := f.says(t, "node-a")
			if entry.Node != "node-a" || entry.By != "ada" || entry.Mode != string(order.Mode) ||
				entry.Reason != on.Reason || entry.Overdue {
				t.Errorf("%+v was answered %+v, and the record says %+v", order, entry, on)
			}
			if stays, _ := f.goes("node-a"); (stays != nil) != (order.Op == NodeStop) {
				t.Errorf("%+v is carried out as a stop by %+v", order, stays)
			}
		}
		if !a.orders.down.is() || !a.orders.hurry.is() || b.ShuttingDown() || b.orders.down.is() {
			t.Errorf("node-a is to restart: %v, without waiting: %v; and node-b goes: %v",
				a.orders.down.is(), a.orders.hurry.is(), b.ShuttingDown() || b.orders.down.is())
		}
	})
}

// IT CROSSES WHOLE, each word of it.
//
// Mutation: leave one out as it is sent, or as it is read.
func TestAnOrderCrossesWhole(t *testing.T) {
	t.Parallel()
	for _, order := range []NodeOrder{{Op: NodeRestart, Mode: statelog.ModeMaintenance, Now: true, By: ada},
		{Op: NodeStop, Force: true, By: ada}, {Op: NodeStop, Now: true, Removes: true, By: grace}} {
		sent, err := json.Marshal(orderRequest(order))
		if err != nil {
			t.Fatal(err)
		}
		var read nodeRequest
		if err := json.Unmarshal(sent, &read); err != nil || read.order() != order {
			t.Errorf("%+v is read as %+v (%v)", order, read.order(), err)
		}
	}
}

// A NODE THAT CRASHED AND IS BACK AT ONCE IS THE PROCESS THAT IS BACK: that takes its orders, while
// the lease of the one that was killed still stands, and is on the record until that has lapsed and
// it holds the node's presence itself. Then another may go.
//
// Mutation: pass an order to whoever the lease names; take the node off the record as its start
// ends, or a beat after it has its presence.
func TestANodeThatCrashedIsTheProcessThatIsBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		b := f.started(t, "node-b", nil)
		dead, _, err := f.leases.TryAcquire(t.Context(), coord.NodeResource("node-a"),
			coord.AcquireOptions{Owner: "node-a:1", TTL: awayTTL})
		if err != nil || dead == nil {
			t.Fatalf("the presence of the process that dies: %v (%v)", dead, err)
		}
		time.Sleep(time.Second)
		a := f.node(t, "node-a", "2", nil)
		a.takeOrders(t.Context())
		waits := func() bool {
			entry, away := f.says(t, "node-a")
			return away && entry.State == coord.AwayJoining && entry.Boot == "node-a:2"
		}
		if !waits() || a.HoldsPresence() {
			t.Fatalf("it holds its presence: %v, or isn't on the record as joining", a.HoldsPresence())
		}
		if _, err := b.FleetNodes().Order(t.Context(), "node-a", start); !errors.Is(err, ErrNodeRunning) {
			t.Errorf("a start of it is answered %v, want the one that is back to say that it runs", err)
		}
		if _, err := b.orderSelf(t.Context(), restart, "node-b"); err == nil {
			t.Error("another node goes while it waits for its presence")
		}
		for synctest.Wait(); !a.HoldsPresence(); synctest.Wait() {
			if !waits() {
				t.Fatal("it is off the record without its presence")
			}
			time.Sleep(time.Second)
		}
		if waits() {
			t.Error("it holds its presence, and is on the record still")
		}
		mustTake(t, b, restart)
	})
}

// A NODE THAT NOTHING ANSWERS FOR IS SAID TO BE THAT, rather than asked and waited for: one nobody
// has, one that is down for a restart, and one whose engine failed with nothing beside it, of
// which that is said, since what runs it starts it again. One that restarts starts already.
//
// SO IS ONE THAT WAS STOPPED, whose engine has only just ended, or that nothing answers for any
// longer: that one is started at its machine. A stop of either is what it does.
//
// Mutation: ask whatever process the record names, or say no more of the others than of the first;
// refuse a start of one that restarts, or take one in a mode it doesn't start in; have whoever stops
// a stopped node wait for an answer.
func TestANodeNothingRunsIsNotAsked(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		gone := ordered("node-a", "1", coord.AwayRestart)
		gone.State, gone.Until = coord.AwayGone, clockHere().DeadlineIn(returnWithin)
		failed := gone
		failed.Node, failed.Boot = "node-c", "node-c:1"
		failed.Failed = &coord.NodeFailure{Error: "no such key", Tries: 1, Since: failed.Since}
		ended, unanswered := isDown(isStopped("node-d"), clockHere().DeadlineIn(awayTTL)), isStopped("node-e")
		unanswered.Until = clockHere().DeadlineIn(-time.Hour)
		if _, landed, err := f.record.SetNodesAway(t.Context(), coord.NodesAway{Nodes: []coord.NodeAway{gone, failed, ended, unanswered}}); err != nil || !landed {
			t.Fatal(landed, err)
		}
		b := f.started(t, "node-b", nil)
		inAMode := NodeOrder{Op: NodeStart, Mode: statelog.ModeMaintenance, By: ada}
		for _, tc := range []struct {
			node string
			NodeOrder
			says string
		}{
			{"node-a", restart, "node-a restarts, and is down now"}, {"node-a", inAMode, "node-a restarts, and is down now"},
			{"node-c", restart, "the engine of node-c failed"}, {"node-c", start, "the engine of node-c failed"},
			{"node-z", restart, "isn't running: node-z"}, {"node-z", start, "isn't running: node-z"},
			{"node-z", stop, "isn't running: node-z"}, {"node-a", stop, "node-a restarts, and is down now"},
			{"node-e", start, "node-e is stopped, and nothing there answers any longer: start its service, or its machine"},
			{"node-e", drain, "node-e is stopped"},
		} {
			_, err := b.FleetNodes().Order(t.Context(), tc.node, tc.NodeOrder)
			if !errors.Is(err, ErrNodeNotRunning) || !strings.Contains(err.Error(), tc.says) {
				t.Errorf("a %s of %s: %v, want it said not to run, and %q", tc.Op, tc.node, err, tc.says)
			}
		}
		if entry, err := b.FleetNodes().Order(t.Context(), "node-a", start); err != nil || entry.State != coord.AwayGone ||
			entry.By != gone.By || entry.Overdue {
			t.Errorf("a start of a node that restarts is answered %+v (%v), want the restart it is down for", entry, err)
		}
		if _, err := b.FleetNodes().Order(t.Context(), "node-d", start); !errors.Is(err, ErrNodeStopping) {
			t.Errorf("a start of a node whose engine has only just ended is answered %v, want that it is stopping", err)
		}
		for _, node := range []coord.NodeAway{ended, unanswered} {
			if entry, err := b.FleetNodes().Order(t.Context(), node.Node, stop); err != nil ||
				entry != awayNode(node, clockHere()) {
				t.Errorf("a stop of %s, which is stopped, is answered %+v (%v), want what it is", node.Node, entry, err)
			}
		}
	})
}

// AN ORDER FINDS A NODE THAT RUNS WITHOUT A PRESENCE, by the word of its own broker: while a member's
// list of streams is stopped, that member can't keep the lease and nobody can read it, and it is
// the one to be told. With neither, the answer says which it was: gone, or unread. A question about its
// settings and a change of them find it the same way.
//
// Mutation: ask the leases alone, or wait for them until nothing is left to judge the order in; ask
// its broker once, or go on asking for one that the broker has lost.
func TestAnOrderFindsANodeThatLostItsPresence(t *testing.T) {
	t.Parallel()
	for asks, ask := range map[string]func(context.Context, *FleetNodes) error{
		"told to restart": func(ctx context.Context, f *FleetNodes) error {
			_, err := f.Order(ctx, "node-a", restart)
			return err
		},
		"asked for its settings": func(ctx context.Context, f *FleetNodes) error {
			_, err := f.Settings(ctx, "node-a")
			return err
		},
		"told to change them": func(ctx context.Context, f *FleetNodes) error {
			_, err := f.Change(ctx, "node-a", changes(`{"node": {"max_concurrent": 4}}`))
			return err
		},
	} {
		for name, unread := range map[string]bool{"lapsed": false, "unread": true} {
			t.Run(asks+", its presence "+name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					f := newToldFleet()
					group := groupOf("node-a", "node-b")
					a, b := f.started(t, "node-a", nil), f.started(t, "node-b", &fakeMember{group: group})
					goesBy(t, a, "")
					a.node.Stop(t.Context()) // Its presence goes, and it takes orders still.
					if unread {
						b.backends.Coord = slowLeases{b.backends.Coord}
					}
					broker := &comparedQueue{EventQueue: b.backends.Queue}
					broker.during = func() {
						if broker.asked == 2 {
							broker.heard = map[string]string{raftpeer.IDOf("node-a"): a.incarnation}
						}
					}
					b.backends.Queue = broker
					group.Peers[0].Offline = true
					want := ErrNodeNotRunning
					if unread {
						want = ErrNodeNotAsked
					}
					if err := ask(t.Context(), b.FleetNodes()); !errors.Is(err, want) || broker.asked != 0 {
						t.Errorf("with its broker lost as well, answered %v, having asked for it %d times; want %v, unasked", err, broker.asked, want)
					}

					group.Peers[0].Offline = false
					from := time.Now()
					if err := ask(t.Context(), b.FleetNodes()); err != nil {
						t.Errorf("answered %v, want it taken", err)
					}
					if took := time.Since(from); took > NodeOrderWait()/2 {
						t.Errorf("taken after %v, which leaves the node too little to judge it", took)
					}
				})
			})
		}
	}
}

// slowLeases answers no read before whoever asks gives up, or the store does by itself.
type slowLeases struct{ coord.Backend }

func (slowLeases) unread(ctx context.Context) error {
	select {
	case <-ctx.Done():
	case <-time.After(jsprovision.LookupBudget): //fixedwait:simulated a store that asks on for as long as it may, on the bubble's clock
	}
	return errStoreDown
}

func (l slowLeases) Get(ctx context.Context, _ string) (*coord.Lease, error) {
	return nil, l.unread(ctx)
}

func (l slowLeases) ListLive(ctx context.Context, _ coord.Class) ([]coord.Lease, error) {
	return nil, l.unread(ctx)
}

// EVERY REFUSAL REACHES THE ONE WHO ASKED AS IT WAS MADE, whichever node made it: a
// surface tells a node to wait for from one to force by what the error is.
//
// Mutation: drop a code from the table, or a refusal's facts from the reply; say one twice.
func TestEveryRefusalCrossesAsItWasMade(t *testing.T) {
	t.Parallel()
	crossed := func(err error) error {
		reply := nodeReplyFor(err)
		reply.Node = "node-a"
		raw, encErr := json.Marshal(reply)
		if encErr != nil {
			t.Fatal(encErr)
		}
		var read nodeReply
		if decErr := json.Unmarshal(raw, &read); decErr != nil {
			t.Fatal(decErr)
		}
		_, out := read.result()
		return out
	}
	for _, refusal := range []error{ErrInvalidNodeOrder, ErrNodeStarting, ErrNodeRestarting, ErrNodeRunning,
		ErrNodeDrained, ErrNodeStopping, ErrNodeStopped, ErrNodeKeptRunning, ErrNodeUndecided, ErrNodeRestarted,
		ErrNodeNotAsked, ErrSettingsMoved, ErrNothingToKeep} {
		if got := crossed(fmt.Errorf("%w: and why", refusal)); !errors.Is(got, refusal) {
			t.Errorf("%v crossed as %v", refusal, got)
		}
	}
	if got, want := crossed(ErrNodeRunning).Error(), ErrNodeRunning.Error()+" (node-a)"; got != want {
		t.Errorf("a refusal with nothing to add crossed as %q, want %q", got, want)
	}
	away := ordered("node-b", "1", coord.AwayRestart)
	more, is := errors.AsType[*HoldsMore](crossed(&HoldsMore{Refusal: &OthersAway{Nodes: []coord.NodeAway{away}}, Lacking: []string{"node-c"}, Likely: true, FirstStart: []string{"node-c"}}))
	if !is || !slices.Equal(more.Lacking, []string{"node-c"}) || !more.Likely || !slices.Equal(more.FirstStart, []string{"node-c"}) || more.Sure() || !heldFor(more, "node-b") {
		t.Errorf("a refusal of a node that holds more crossed as %+v", more)
	}
	if more, is = errors.AsType[*HoldsMore](crossed(&HoldsMore{Refusal: ErrNodeUndecided})); !is || len(more.Lacking) > 0 || more.Early() || !errors.Is(more, ErrNodeUndecided) {
		t.Errorf("a refusal of a node whose copies couldn't be compared crossed as %+v", more)
	}
	unwritten := &ListUnwritten{Node: "node-a"}
	if got, is := errors.AsType[*ListUnwritten](crossed(unwritten)); !is || *got != *unwritten {
		t.Errorf("a node whose list of streams stopped crossed as %+v", got)
	}
	last := &LastCopies{Node: "node-a", Streams: 2, Lacking: []string{"node-b"}, Untold: []string{"node-c"}, Down: []string{"node-c"},
		New: []string{"node-d"}, StoreDir: "/var/lib/crewlet/stream"}
	if got, is := errors.AsType[*LastCopies](crossed(last)); !is || !reflect.DeepEqual(got, last) {
		t.Errorf("a node that may hold the last whole copies crossed as %+v, want %+v", got, last)
	}
	unwritten.Last = last
	if got, is := errors.AsType[*ListUnwritten](crossed(unwritten)); !is || !reflect.DeepEqual(got, unwritten) {
		t.Errorf("one whose list of streams stopped too crossed as %+v", got)
	}
	if more, is = errors.AsType[*HoldsMore](crossed(&HoldsMore{Refusal: &OthersAway{Nodes: []coord.NodeAway{away}}, Last: last})); !is ||
		!reflect.DeepEqual(more.Last, last) || !heldFor(more, "node-b") {
		t.Errorf("a refusal of a node whose copies may be the last crossed as %+v", more)
	}
	if got, is := errors.AsType[*OthersAway](crossed(&OthersAway{Nodes: []coord.NodeAway{away}})); !is ||
		got.Nodes[0].Node != "node-b" || got.Why() != "node-b is restarting" {
		t.Errorf("the nodes away crossed as %v", got)
	}
	needs := &BrokerNeedsNode{Node: "node-a", Down: []string{"node-c"}, Aside: []string{"node-e"}, Behind: []string{"node-b"}, Streams: 2,
		Moving: 3, Short: []string{"node-d"}, ShortStreams: 4, Unanswered: 1, FewMembers: true, FewCopies: 5}
	if got, is := errors.AsType[*BrokerNeedsNode](crossed(needs)); !is || !reflect.DeepEqual(got, needs) {
		t.Errorf("what the broker needs crossed as %+v, want %+v", got, needs)
	}
	roles := &RolesNeedNode{Node: "node-a", Roles: []placement.NodeRole{placement.RoleData, placement.RoleSeats}}
	if got, is := errors.AsType[*RolesNeedNode](crossed(roles)); !is || !reflect.DeepEqual(got, roles) {
		t.Errorf("what the company needs crossed as %+v, want %+v", got, roles)
	}
	fails := &WouldNotStart{Node: "node-a", Reason: "no such key", Installed: "v9.9.9"}
	if got, is := errors.AsType[*WouldNotStart](crossed(fails)); !is || *got != *fails {
		t.Errorf("a start that would fail crossed as %+v, want %+v", got, fails)
	}
	fleets := &config.FleetSettingError{Moves: []config.SettingMove{{Path: "stream.replicas"}}}
	if got, is := errors.AsType[*config.FleetSettingError](crossed(fleets)); !is || !reflect.DeepEqual(got, fleets) {
		t.Errorf("a setting that the whole fleet has one value of crossed as %+v, want %+v", got, fleets)
	}
	if got := crossed(errStoreDown); got == nil || errors.Is(got, ErrNodeNotAsked) {
		t.Errorf("a failure with no code of its own crossed as %v", got)
	}
}

// AN ORDER HEARD AGAIN AFTER THE RESTART IT ASKED FOR DOES NOTHING: it names the process
// that took it, or a replay would restart the node once more.
//
// Mutation: address the node rather than its process.
func TestAnOrderReplayedAfterTheNodeRestartedDoesNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		a, b := f.started(t, "node-a", nil), f.started(t, "node-b", nil)
		sent := &capturingQueue{EventQueue: b.backends.Queue}
		b.backends.Queue = sent
		if _, err := b.FleetNodes().Order(t.Context(), "node-a", restart); err != nil {
			t.Fatal(err)
		}
		a.Drain(t.Context())
		a.stopServingNodeOrders(t.Context())
		a.node.Stop(t.Context())
		a.leaveAway(t.Context())

		again := f.node(t, "node-a", "2", nil)
		again.takeOrders(t.Context())
		reply := rawNodeReply(t, b.backends.Queue, "node-a", sent.payloads()[0])
		if reply.Code != nodeCodeAnotherProcess || again.orders.down.is() || again.ShuttingDown() {
			t.Errorf("the replay was answered %+v and the node goes: %v", reply, again.orders.down.is())
		}
	})
}

// rawNodeReply sends sent to node's subject as it stands and reads the reply the node
// signed, bound to nothing, as no asker reads one ([rawBrokerReply]).
func rawNodeReply(t *testing.T, q queue.EventQueue, node string, sent []byte) nodeReply {
	t.Helper()
	replies, err := q.Ask(t.Context(), nodeOrderSubject(node), sent, 1)
	if err != nil || len(replies) != 1 {
		t.Fatalf("ask %s = (%d replies, %v), want the node to answer", node, len(replies), err)
	}
	wire, err := newNodeOrderWire(orderRing)
	if err != nil {
		t.Fatal(err)
	}
	_, domain := wire.Domains()
	verifier, err := recordseal.NewVerifier(domain, orderRing)
	if err != nil {
		t.Fatal(err)
	}
	body, verdict := verifier.Open(replies[0])
	if verdict != recordseal.Verified {
		t.Fatalf("the node's reply did not verify: %s", verdict)
	}
	var reply nodeReply
	if err := json.Unmarshal(body, &reply); err != nil {
		t.Fatal(err)
	}
	return reply
}

// NOBODY BUT THE FLEET TELLS A NODE ANYTHING: whoever reaches the broker can put a
// message on the subject, and only the fleet's key signs an order.
//
// Mutation: open the order before its seal is checked.
func TestAnOrderTheFleetDidNotSignDoesNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		a, b := f.started(t, "node-a", nil), f.started(t, "node-b", nil)
		wire, err := newNodeOrderWire(recordseal.OneKey("k1", "somebody else's key material, as long as ours"))
		if err != nil {
			t.Fatal(err)
		}
		b.nodeWire = wire
		if _, err := b.FleetNodes().Order(t.Context(), "node-a", restart); err == nil {
			t.Error("an order under another key was taken")
		}
		if a.orders.down.is() || a.ShuttingDown() {
			t.Error("the node goes")
		}
	})
}

// AN ORDER REACHES A NODE THIS ONE'S BROKER HEARS OF LATE: the record says that a node takes
// orders a moment before every member of the broker knows where, and an ask in between finds
// nobody. It is carried out once all the same. One that never takes them was told nothing, and
// whoever asked hears that, not that the node may be doing it.
//
// Mutation: ask once, ask on for as long as a node has to answer, read nobody there as silence, or
// ask again after an answer.
func TestAnOrderNobodyIsThereForYetIsAskedAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		takes  time.Duration
		cancel time.Duration
		want   error
		within time.Duration
	}{
		"it takes them a moment later":  {takes: 120 * time.Millisecond, within: 120*time.Millisecond + nodeServedAgain},
		"it never takes them":           {want: ErrNodeNotAsked, within: nodeServedWait + nodeServedAgain},
		"whoever asked is gone by then": {cancel: 70 * time.Millisecond, want: ErrNodeNotAsked, within: 70 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				a, b := f.started(t, "node-a", nil), f.started(t, "node-b", nil)
				a.stopServingNodeOrders(t.Context())
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var carried atomic.Int32
				if tc.takes > 0 {
					serving := make(chan struct{})
					defer func() { <-serving }()
					time.AfterFunc(tc.takes, func() {
						defer close(serving)
						var err error
						a.stopNodeOrders, err = nodeOrderDesk{node: a.id, process: a.incarnation, wire: a.nodeWire,
							held: idsHeld(nil), take: func(ctx context.Context, order NodeOrder, from string) (coord.NodeAway, error) {
								carried.Add(1)
								return a.orderSelf(ctx, order, from)
							}}.serve(t.Context(), a.backends.Queue)
						if err != nil {
							t.Error(err)
						}
					})
				}
				if tc.cancel > 0 {
					time.AfterFunc(tc.cancel, cancel)
				}
				before := time.Now()
				_, err := b.FleetNodes().Order(ctx, "node-a", restart)
				if !errors.Is(err, tc.want) || errors.Is(err, ErrNodeUnanswered) {
					t.Errorf("answered %v, want %v", err, tc.want)
				}
				if waited := time.Since(before); waited > tc.within {
					t.Errorf("answered after %v, want within %v", waited, tc.within)
				}
				if goes := a.orders.down.is(); goes != (tc.want == nil) || goes != (carried.Load() == 1) {
					t.Errorf("the node goes: %v, told %d times, answered %v", goes, carried.Load(), err)
				}
			})
		})
	}
}

// AN ORDER NOBODY ANSWERS IS NOT ONE THAT WASN'T TAKEN: the node may have, and whoever
// asked is told to look rather than that nothing happened.
//
// Mutation: read silence as a refusal.
func TestAnUnansweredOrderIsNotSaidToBeRefused(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		a, b := f.started(t, "node-a", nil), f.started(t, "node-b", nil)
		a.stopServingNodeOrders(t.Context())
		stop, err := a.backends.Queue.Serve(t.Context(), nodeOrderSubject("node-a"), queue.ConcurrentAnswers,
			func(ctx context.Context, _ []byte) ([]byte, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
		before := time.Now()
		if _, err := b.FleetNodes().Order(t.Context(), "node-a", restart); !errors.Is(err, ErrNodeUnanswered) {
			t.Errorf("answered %v, want an outcome nobody knows", err)
		}
		if waited := time.Since(before); waited > NodeOrderWait() {
			t.Errorf("the order was waited on for %v, want at most %v", waited, NodeOrderWait())
		}
	})
}
