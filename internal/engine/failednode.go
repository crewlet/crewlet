package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/nodestart"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A NODE WHOSE ENGINE CAN'T RUN IS ON THE RECORD OF THE NODES AWAY AS WELL (away.go): the
// process that stands in for the engine says there that it failed, why, and when it is tried
// again (ADR-3487). It reaches the record as a guest of the fleet's broker
// ([jetstream.OpenGuest]), so it takes nothing that the engine's next start needs.
//
// IT TAKES A START, AND A RESTART AS ONE (nodeorder.go), so that whoever has put right what the
// engine failed at has it started now, and not when it is due. Nothing is judged: the node is
// down already, and what a check of its next start would say, that start says.

const (
	// lastWordWait bounds the word of a process that ends: the engine's next start waits for
	// it, and what isn't said lapses.
	lastWordWait = 5 * time.Second

	// tellOnceWait bounds a word said once, the way to the fleet included. A fleet that is
	// there is reached within a second or two, and what runs the node waits for this process.
	tellOnceWait = 10 * time.Second
)

// FailedNode is a node whose engine can't run, as the rest of the fleet is told of it: by
// what stands in for the engine, for as long as it does ([FailedNode.Start]), or once, by an
// engine with nothing beside it as it ends ([FailedNode.TellOnce]).
type FailedNode struct {
	id, process string
	// follows is the engine that failed, empty where that one was nothing to the fleet yet.
	follows string
	failed  coord.NodeFailure
	// ttl is how long a word stands unless it is said again, which each third of it is.
	ttl   time.Duration
	reach func(context.Context) (*fleetReached, error)
	// starts keeps the mode that the next start is asked to run in.
	starts nodestart.Files

	// fleet is nil while nothing reaches it. It is the loop's, and after that Leave's.
	fleet *fleetReached
	end   context.CancelFunc
	ended chan struct{}

	// startAsked is its having been told to start its engine, and left its last word having been
	// said.
	startAsked, left said

	mu sync.Mutex
	// refuses is why it takes no order any more, nil while it does.
	refuses error
	// restarts is what it says of itself once it was told that, until a time by now.
	restarts coord.NodeAway
	now      fleettime.Clock
}

// fleetReached is what a process that runs no engine asks of the fleet.
type fleetReached struct {
	records interface {
		coord.NodesAwayRecords
		coord.StoreClocks
	}
	// live is every node whose process holds its presence.
	live func(context.Context) ([]string, error)
	// orders is where the fleet passes this node its orders, wire what they are signed in,
	// and withdraw ends their being taken, nil while none are.
	orders   nodeOrderServer
	wire     *nodeOrderWire
	withdraw queue.Unsubscribe
	close    func()
}

// NewFailedNode is the node called id, configured as b, whose engine failed as failed says. The
// fleet knew that one as follows, empty where it failed before it had a name there.
func NewFailedNode(b *config.Bootstrap, id, follows string, failed coord.NodeFailure) *FailedNode {
	failed.Error = coord.FitText(failed.Error, coord.MaxAwayErrorBytes)
	own := *b // a keyring kept in Vault is opened into it, which others read b beside
	return newFailedNode(id, incarnation.New(id), follows, failed, leaseTTL(b), nodestart.Beside(b.Store.Path),
		func(ctx context.Context) (*fleetReached, error) { return reachFleet(ctx, &own) })
}

func newFailedNode(id, process, follows string, failed coord.NodeFailure, ttl time.Duration, starts nodestart.Files,
	reach func(context.Context) (*fleetReached, error)) *FailedNode {
	return &FailedNode{id: id, process: process, follows: follows, failed: failed, ttl: ttl, starts: starts,
		reach: reach, startAsked: newSaid(), left: newSaid()}
}

// reachFleet reaches the fleet of a node configured as b.
func reachFleet(ctx context.Context, b *config.Bootstrap) (*fleetReached, error) {
	if err := b.Secrets.OpenFromVault(ctx); err != nil {
		return nil, fmt.Errorf("engine: open the keyring: %w", err)
	}
	cfg, err := brokerOf(b)
	if err != nil {
		return nil, err
	}
	ring, err := recordKeyring(b)
	if err != nil {
		return nil, fmt.Errorf("engine: secrets keyring: %w", err)
	}
	wire, err := newNodeOrderWire(ring)
	if err != nil {
		return nil, err
	}
	guest, err := jetstream.OpenGuest(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("engine: reach the fleet: %w", err)
	}
	fleet := coordinationStoresOf(b).fleet
	records, err := kv.FindNodesAway(ctx, guest.JetStream(), fleet)
	if err != nil {
		guest.Close()
		return nil, fmt.Errorf("engine: find the nodes away on %s: %w", guest.Where(), err)
	}
	live := func(ctx context.Context) ([]string, error) {
		return kv.LivePresences(ctx, guest.JetStream(), fleet.BucketPrefix, fleet.Clustered)
	}
	return &fleetReached{records: records, live: live, orders: guest, wire: wire, close: guest.Close}, nil
}

// errAnswered is a node that another process answers for.
var errAnswered = errors.New("engine: another process answers for this node")

// say has the record say what word makes of what it says of this node, nil for nothing.
//
// NEVER WHERE ANOTHER PROCESS ANSWERS FOR THE NODE: one that holds its presence, or whose own
// entry stands. A node that was moved to another machine runs there, and this one may not
// know. The one before this process has ended, and said so, or its word lapses soon.
func (n *FailedNode) say(ctx context.Context, word func(before coord.NodeAway, now fleettime.Clock) *coord.NodeAway) error {
	if err := n.alone(ctx); err != nil {
		return err
	}
	return n.write(ctx, word)
}

// alone is errAnswered where another process holds this node's presence.
func (n *FailedNode) alone(ctx context.Context) error {
	live, err := n.fleet.live(ctx)
	if err != nil {
		return fmt.Errorf("engine: read who holds this node's presence: %w", err)
	}
	if slices.Contains(live, n.id) {
		return errAnswered
	}
	return nil
}

// write is say for a node whose presence nobody holds.
func (n *FailedNode) write(ctx context.Context, word func(before coord.NodeAway, now fleettime.Clock) *coord.NodeAway) error {
	now, err := storeTime(ctx, n.fleet.records)
	if err != nil {
		return fmt.Errorf("engine: read the clock of the nodes away: %w", err)
	}
	return writeAway(ctx, n.fleet.records, func() fleettime.Clock { return now },
		func(away coord.NodesAway, now fleettime.Clock) (coord.NodesAway, error) {
			before, _ := away.Of(n.id)
			if before.Boot != "" && before.Boot != n.process && before.State != coord.AwayGone && before.Standing(now) {
				return away, errAnswered
			}
			if entry := word(before, now); entry != nil {
				return away.With(*entry, now)
			}
			return away.Without(n.id, now), nil
		})
}

// storeTime is the fleet's time as the clock of the store that keeps the nodes away has it, for a
// process that runs no engine: this machine's may be what keeps one from running. NOT THE DATA
// NODES' MEDIAN, which an engine goes by (ADR-0201): that takes a history of this node's own, and
// a process here for some minutes has none.
func storeTime(ctx context.Context, clocks coord.StoreClocks) (fleettime.Clock, error) {
	asked := time.Now()
	stored, err := coord.ReadStoreNow[coord.InPositions](ctx, clocks)
	if err != nil {
		return fleettime.Clock{}, err
	}
	within := time.Since(asked)
	ahead := asked.Sub(stored.Shown())
	return fleettime.New(nil, func() (time.Duration, time.Duration, bool) { return ahead, within, true }), nil
}

// counted is what this node failed at, as the record has it: one more than the last of its row,
// which another parent process may have seen, or nobody. An engine that failed before it had said
// that it starts is told of here alone, and so is one before it that was killed as it started
// ([awayKept.takeOver]).
func (n *FailedNode) counted(before coord.NodeAway) coord.NodeFailure {
	failed, last := n.failed, before.Failed
	switch {
	case before.Boot == n.process && last != nil: // It has counted this one already.
		failed.Tries, failed.Since = last.Tries, last.Since
		return failed
	case before.Boot != n.follows:
		last = failedBefore(before, n.ttl)
	}
	if last != nil {
		failed = failed.Following(*last)
	}
	return failed
}

// entry is what the record says of this node from before on, in state. A return the node owes
// already keeps who asked for it, and since when.
func (n *FailedNode) entry(before coord.NodeAway, state coord.AwayState, failed coord.NodeFailure,
	until fleettime.Deadline) *coord.NodeAway {
	entry := coord.NodeAway{Node: n.id, Reason: coord.AwayRestart, Since: failed.Since, Trying: before.Trying}
	if before.Reason == coord.AwayRestart {
		entry = before
	}
	entry.Boot, entry.State, entry.Failed, entry.Until = n.process, state, &failed, until
	entry.InFlight, entry.Waits = 0, ""
	return &entry
}

// waits is this node while its engine's next start is waited for.
func (n *FailedNode) waits(before coord.NodeAway, now fleettime.Clock) *coord.NodeAway {
	return n.entry(before, coord.AwayFailed, n.counted(before), now.DeadlineIn(n.ttl))
}

// startsAgain is this node once its engine is started again. When that was to be is over.
func (n *FailedNode) startsAgain(before coord.NodeAway, now fleettime.Clock) *coord.NodeAway {
	failed := n.counted(before)
	failed.NextTry = time.Time{}
	return n.entry(before, coord.AwayGone, failed, now.DeadlineIn(returnWithin))
}

// restarted is this node once it was told to start its engine: owed as any other that restarts,
// whatever its engine failed at before.
func (n *FailedNode) restarted(_ coord.NodeAway, now fleettime.Clock) *coord.NodeAway {
	n.mu.Lock()
	defer n.mu.Unlock()
	entry := n.owes(now)
	return &entry
}

// owes is this node, told to start its engine, given returnWithin by now to come back. It is
// called with mu held.
func (n *FailedNode) owes(now fleettime.Clock) coord.NodeAway {
	n.restarts.Until, n.now = now.DeadlineIn(returnWithin), now
	return n.restarts
}

// StartAsked is closed once this node was told to start its engine: whoever stands in for that
// one ends, and has the next started.
func (n *FailedNode) StartAsked() <-chan struct{} { return n.startAsked.done }

// Order has this node do what order says, asked at its own address, and answers what it says
// of itself then.
func (n *FailedNode) Order(ctx context.Context, order NodeOrder) (AwayNode, error) {
	ctx, cancel := context.WithTimeout(ctx, NodeOrderWait())
	defer cancel()
	if _, err := n.take(ctx, order, n.id); err != nil {
		return AwayNode{}, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return awayNode(n.restarts, n.now), nil
}

// take has this node do what order says, and answers what it says of itself then. from is the
// node that took the request. IT ANSWERS ONCE THE LAST WORD IS SAID, so that whoever asks how
// the node is after that isn't told of the failure somebody has put right.
func (n *FailedNode) take(ctx context.Context, order NodeOrder, from string) (coord.NodeAway, error) {
	if err := order.check(); err != nil {
		return coord.NodeAway{}, err
	}
	if order.Op == NodeDrain {
		return coord.NodeAway{}, ErrNodeRestarting
	}
	mode, err := n.startNow(order)
	if err != nil {
		return coord.NodeAway{}, err
	}
	log.WarnContext(ctx, "node_ordered", "node", n.id, "op", string(order.Op), "mode", string(mode),
		"now", order.Now, "force", order.Force, "by", order.By.Name, "by_kind", string(order.By.Kind),
		"operator_id", order.By.OperatorID, "asked_by", from, "detail", "its engine can't run, and is started now")
	select {
	case <-n.left.done:
	case <-ctx.Done():
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if errors.Is(n.refuses, ErrNodeStopping) {
		return coord.NodeAway{}, ErrNodeStopping
	}
	return n.restarts, nil
}

// startNow has the engine started, in the mode it answers. THE ONE THAT WAS ASKED FOR
// BEFORE HOLDS unless order names another: a node sent into maintenance doesn't come up at
// work because its first start failed (internal/nodestart).
func (n *FailedNode) startNow(order NodeOrder) (statelog.MaintenanceMode, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch {
	case n.startAsked.is() && order.Mode == "":
		return statelog.MaintenanceMode(n.restarts.Mode), nil // It does so already.
	case n.refuses != nil:
		return "", n.refuses
	}
	mode := order.Mode
	if mode != "" {
		if err := n.starts.AskMode(mode); err != nil {
			return "", fmt.Errorf("engine: %w", err)
		}
	} else if asked, err := n.starts.AskedMode(); err == nil { // The start says what is wrong with it.
		mode = asked
	}
	n.restarts = coord.NodeAway{Node: n.id, Boot: n.process, Reason: coord.AwayRestart, State: coord.AwayGone,
		Mode: string(mode), By: order.By.Name, ByKind: order.By.Kind, OperatorID: order.By.OperatorID,
		Since: time.Now().UTC()}
	n.owes(fleettime.New(nil, nil)) // Its own clock, until the fleet is told by the fleet's.
	n.refuses = ErrNodeStarting
	n.startAsked.say()
	return mode, nil
}

// Start keeps the fleet told, from now until Leave, whenever it can be reached: the way to it
// may be what keeps the engine from running.
func (n *FailedNode) Start(ctx context.Context) {
	ctx, n.end = context.WithCancel(context.WithoutCancel(ctx))
	n.ended = make(chan struct{})
	go func() {
		defer close(n.ended)
		beat := time.NewTicker(n.ttl / 3)
		defer beat.Stop()
		var told, warned bool
		for {
			err := n.tell(ctx, n.ttl/3, n.beat)
			switch {
			case ctx.Err() != nil || errors.Is(err, jetstream.ErrNoFleet):
				return
			case err != nil && !warned:
				warned = true
				log.WarnContext(ctx, "node_failure_not_told", "node", n.id, "error", err.Error(),
					"detail", "the rest of the fleet isn't told that this node's engine can't run; it is "+
						"tried again until the next start")
			case err == nil && !told:
				told = true
				log.InfoContext(ctx, "node_failure_told", "node", n.id, "next_try", n.failed.NextTry)
			}
			select {
			case <-ctx.Done():
				return
			case <-beat.C:
			}
		}
	}()
}

// beat answers for this node once more. ITS ORDERS ARE TAKEN BEFORE IT IS SAID TO HAVE FAILED,
// since whoever reads that may order it started at once, and not where another process answers
// for the node: that one hears each as well, and whoever asks believes the first to answer.
func (n *FailedNode) beat(ctx context.Context) error {
	err := n.alone(ctx)
	if err == nil {
		err = n.takeOrders(ctx)
	}
	if err == nil {
		err = n.write(ctx, n.waits)
	}
	if errors.Is(err, errAnswered) {
		n.fleet.takeNone(ctx)
	}
	return err
}

// takeOrders has the fleet pass this node its orders, over the way to it there is now.
func (n *FailedNode) takeOrders(ctx context.Context) (err error) {
	if n.fleet.withdraw == nil {
		n.fleet.withdraw, err = nodeOrderDesk{node: n.id, process: n.process, wire: n.fleet.wire, held: idsHeld(nil),
			take: n.take}.serve(ctx, n.fleet.orders)
	}
	return err
}

// takeNone has the fleet pass it none any more, once each that was passed is answered.
func (f *fleetReached) takeNone(ctx context.Context) {
	if f.withdraw == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lastWordWait)
	defer cancel()
	if err := f.withdraw(ctx); err != nil {
		log.WarnContext(ctx, "node_orders_not_withdrawn", "error", err.Error())
	}
	f.withdraw = nil
}

// tell is say within wait, over a way to the fleet that is made anew where the last one failed.
// ONE WHOSE WORD WAS CUT SHORT BY ctx HASN'T: the last word goes over it.
func (n *FailedNode) tell(ctx context.Context, wait time.Duration, say func(context.Context) error) (err error) {
	within, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if n.fleet == nil {
		if n.fleet, err = n.reach(within); err != nil {
			return err
		}
	}
	if err = say(within); err != nil && ctx.Err() == nil && !errors.Is(err, errAnswered) {
		n.letGo(ctx)
	}
	return err
}

func (n *FailedNode) letGo(ctx context.Context) {
	if n.fleet != nil {
		n.fleet.takeNone(ctx)
		n.fleet.close()
		n.fleet = nil
	}
}

// Leave ends what Start began with its last word: that the engine is started again now, or,
// for a node that was stopped instead, nothing, since it owes nobody its return.
func (n *FailedNode) Leave(ctx context.Context, starts bool) {
	ctx = context.WithoutCancel(ctx)
	word := n.lastWord(starts)
	n.end()
	<-n.ended
	defer n.letGo(ctx) // Which answers whoever told the node to start.
	defer n.left.say()
	if n.fleet == nil {
		return
	}
	err := n.tell(ctx, lastWordWait, func(ctx context.Context) error { return n.say(ctx, word) })
	if err != nil && !errors.Is(err, errAnswered) {
		log.WarnContext(ctx, "node_away_not_written", "node", n.id, "error", err.Error(),
			"detail", "the fleet's record of the nodes away doesn't say what became of this node; what it "+
				"said last lapses")
	}
}

// lastWord is what this node says last, from when on it takes no order.
func (n *FailedNode) lastWord(starts bool) func(coord.NodeAway, fleettime.Clock) *coord.NodeAway {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch {
	case !starts:
		n.refuses = ErrNodeStopping
		return func(coord.NodeAway, fleettime.Clock) *coord.NodeAway { return nil }
	case n.startAsked.is():
		return n.restarted
	}
	n.refuses = ErrNodeStarting
	return n.startsAgain
}

// TellOnce has the record say that this node's engine failed and is started again by what runs
// the node.
func (n *FailedNode) TellOnce(ctx context.Context) error {
	defer n.letGo(ctx)
	err := n.tell(ctx, tellOnceWait, func(ctx context.Context) error { return n.say(ctx, n.startsAgain) })
	if errors.Is(err, jetstream.ErrNoFleet) {
		return nil
	}
	return err
}
