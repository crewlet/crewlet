package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/fleetkeys"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/nodelog"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/secrets"
)

// A NODE WHOSE ENGINE IS DOWN IS ON THE RECORD OF THE NODES AWAY AS WELL (away.go): the process
// that stands in for the engine says there that it failed, why, and when it is tried again
// (ADR-3487), or who stopped it (ADR-3625). It reaches the record as a guest of the fleet's
// broker ([jetstream.OpenGuest]), so it takes nothing that the engine's next start needs.
//
// IT TAKES A START, AND A RESTART AS ONE (nodeorder.go): whoever has put right what the engine
// failed at has it started now, and not when it is due, and for one that was stopped it is the
// only way back. AND A STOP, by which an engine that fails is started no more. None of them is
// judged: the node is down already, and what a check of its next start would say, that start says.
// A change of its settings is (downchange.go), which writes a file.

const (
	// lastWordWait bounds the word of a process that ends: the engine's next start waits for
	// it, and what isn't said lapses.
	lastWordWait = 5 * time.Second

	// tellOnceWait bounds a word said once, the way to the fleet included. A fleet that is
	// there is reached within a second or two, and what runs the node waits for this process.
	tellOnceWait = 10 * time.Second
)

// DownNode is a node whose engine is down, as the rest of the fleet is told of it: by
// what stands in for the engine, for as long as it does ([DownNode.Start]), or once, by an
// engine with nothing beside it as it ends ([DownNode.TellOnce]).
type DownNode struct {
	id, process string
	// profile is what the node is by the file it goes by.
	profile placement.NodeProfile
	// follows is what answered for the node before this process, whose end its parent saw: the
	// engine that failed as failed says, or what was there as the node was stopped. Empty where
	// that one was nothing to the fleet yet.
	follows string
	failed  coord.NodeFailure
	// ttl is how long a word stands unless it is said again, which each third of it is.
	ttl   time.Duration
	reach func(context.Context) (*fleetReached, error)
	// settings is the file its next start goes by, and nodeLog the copy it keeps of its log.
	settings *SettingsFile
	nodeLog  *nodelog.Log
	// programs is what runs on its machine, for everybody who asks at once ([DownNode.Programs]).
	programs shared[machine.Programs]

	end   context.CancelFunc
	ended chan struct{}

	// asked is its having been told what this process ends for: to start its engine, or no more
	// to. left is its last word having been said.
	asked, left said
	// changing is had while a change of its settings is judged and made.
	changing orderTurn
	// unread is whether it has said that its removal can't be read, and shut that it takes no order.
	unread, shut bool

	mu sync.Mutex
	// fleet is nil while nothing reaches it, and unreached is why, where that is known. Only the
	// loop makes it another, and after that Leave: those two read it without mu.
	fleet     *fleetReached
	unreached error
	// refuses is why it takes no order any more, nil while it does.
	refuses error
	// told is what it says of itself by the last order it took, until a time by now: that it is
	// stopped, or that its engine is started. The zero value where its engine failed and nobody
	// has said anything since, and what it says is up to the record.
	told coord.NodeAway
	now  fleettime.Clock
}

// fleetReached is what a process that runs no engine asks of the fleet.
type fleetReached struct {
	records interface {
		coord.NodesAwayRecords
		coord.StoreClocks
		NodeRemoval(ctx context.Context, node string) (coord.NodeRemoval, bool, error)
	}
	// live is every node that a process holds the presence of, with the lease it does that by.
	live func(context.Context) (map[string]coord.Lease, error)
	// settings is what somebody set for the whole fleet.
	settings func(context.Context) (coord.FleetSettings, error)
	// orders is where the fleet passes this node its orders, wire reads the fleet's keys, which they
	// are signed under, and withdraw ends their being taken, nil while none are.
	orders   nodeOrderServer
	wire     func(context.Context) (*nodeOrderWire, error)
	withdraw queue.Unsubscribe
	close    func()
}

// DownNodeFiles are the files of a node whose engine is down: the settings it goes by, and the copy it keeps
// of its log. Either is nil where nobody will ask for it.
type DownNodeFiles struct {
	Settings *SettingsFile
	Log      *nodelog.Log
}

// NewFailedNode is the node called id, configured as b, whose engine failed as failed says. The
// fleet knew that one as follows, empty where it failed before it had a name there.
func NewFailedNode(b *config.Bootstrap, id, follows string, failed coord.NodeFailure, files DownNodeFiles) *DownNode {
	failed.Error = coord.FitText(failed.Error, coord.MaxAwayErrorBytes)
	n := configuredDown(b, id, files)
	n.follows, n.failed = follows, failed
	return n
}

// NewStoppedNode is the node called id, configured as b, that by had stopped.
func NewStoppedNode(b *config.Bootstrap, id string, by engineparent.Stopped, files DownNodeFiles) *DownNode {
	return configuredDown(b, id, files).stoppedBy(by)
}

// stoppedBy has it be a node that by had stopped, before anything else is said of it.
func (n *DownNode) stoppedBy(by engineparent.Stopped) *DownNode {
	n.follows, n.told = by.Process, stoppedEntry(n.id, n.process, by)
	n.saysNow(fleettime.New(nil, nil)) // Its own clock, until the fleet is told by the fleet's.
	return n
}

func configuredDown(b *config.Bootstrap, id string, files DownNodeFiles) *DownNode {
	own := *b // a keyring kept in Vault is opened into it, which others read b beside
	n := newDownNode(id, incarnation.New(id), "", coord.NodeFailure{}, leaseTTL(b),
		func(ctx context.Context) (*fleetReached, error) { return reachFleet(ctx, &own, id) })
	n.profile, n.settings, n.nodeLog = b.Profile(id), files.Settings, files.Log
	return n
}

func newDownNode(id, process, follows string, failed coord.NodeFailure, ttl time.Duration,
	reach func(context.Context) (*fleetReached, error)) *DownNode {
	return &DownNode{id: id, process: process, follows: follows, failed: failed, ttl: ttl, reach: reach,
		asked: newSaid(), left: newSaid()}
}

// reachFleet reaches the fleet of the node called id, configured as b.
func reachFleet(ctx context.Context, b *config.Bootstrap, id string) (*fleetReached, error) {
	if err := b.Secrets.OpenFromVault(ctx); err != nil {
		return nil, fmt.Errorf("engine: open the keyring: %w", err)
	}
	cfg, err := brokerOf(b)
	if err != nil {
		return nil, err
	}
	file, err := keysIn(b)
	if err != nil {
		return nil, err
	}
	guest, err := jetstream.OpenGuest(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("engine: reach the fleet: %w", err)
	}
	fleet := coordinationStoresOf(b).fleet
	records, err := kv.FindPositions(ctx, guest.JetStream(), fleet)
	if err != nil {
		guest.Close()
		return nil, fmt.Errorf("engine: find the nodes away on %s: %w", guest.Where(), err)
	}
	keys := besideTheEngine(records, file, id)
	live := func(ctx context.Context) (map[string]coord.Lease, error) {
		return kv.LivePresences(ctx, guest.JetStream(), fleet.BucketPrefix, fleet.Clustered)
	}
	settings := func(ctx context.Context) (coord.FleetSettings, error) {
		held, _, err := kv.FindFleetSettings(ctx, guest.JetStream(), fleet)
		return held, err
	}
	return &fleetReached{records: records, live: live, settings: settings, orders: guest, wire: keys.wire, close: func() {
		keys.close()
		guest.Close()
	}}, nil
}

// errNoKeyYet is a fleet that no node has made a key for yet, so that none has an order to sign either.
var errNoKeyYet = errors.New("engine: the fleet has no key yet")

// keysBeside is the fleet's keys for a process that runs no engine: read once they are needed, and followed from then on.
type keysBeside struct {
	records coord.FleetKeyRecords
	cfg     fleetkeys.Config
	signs   *nodeOrderWire
	follows *loop
}

// besideTheEngine is the keys of the fleet whose store is records, as the node called id reads them with the keys in its file. THE STORE'S
// ALONE: this node's own copy is in its database, which its engine's next start needs.
func besideTheEngine(records coord.FleetKeyRecords, file secrets.Keyring, id string) *keysBeside {
	return &keysBeside{records: records, cfg: fleetkeys.Config{Records: records, File: file, Node: id,
		New: func(context.Context) error { return errNoKeyYet }}}
}

// wire is what the orders are signed in.
func (k *keysBeside) wire(ctx context.Context) (*nodeOrderWire, error) {
	if k.signs != nil {
		return k.signs, nil
	}
	keys, err := fleetkeys.Open(ctx, k.cfg)
	if err != nil {
		return nil, fmt.Errorf("engine: the fleet's keys: %w", err)
	}
	if k.signs, err = newNodeOrderWire(keys.Signing()); err != nil {
		return nil, err
	}
	k.follows = startRunning(ctx, func(ctx context.Context) { keys.Follow(ctx, k.records.WatchFleetKeys, nil) })
	return k.signs, nil
}

func (k *keysBeside) close() {
	if k.follows != nil {
		k.follows.stop()
	}
}

// errAnswered is a node that another process answers for.
var errAnswered = errors.New("engine: another process answers for this node")

// say has the record say what word makes of what it says of this node, nil for nothing.
//
// NEVER WHERE ANOTHER PROCESS ANSWERS FOR THE NODE: one that holds its presence, or whose own
// entry stands. A node that was moved to another machine runs there, and this one may not
// know. What the one before this process left is nobody's ([DownNode.another]).
func (n *DownNode) say(ctx context.Context, word func(before coord.NodeAway, now fleettime.Clock) *coord.NodeAway) error {
	if err := n.alone(ctx); err != nil {
		return err
	}
	return n.write(ctx, word)
}

// another reports whether process, which one of the fleet's records says answers for this node, is
// neither this one nor the one it follows. THAT ONE HAS ENDED, whatever it left there: one that was
// killed, or ended itself, gave up neither its presence nor its entry, and each stands for a lease's
// time yet. Were that waited for, a node that was stopped would go on draining on the record and then
// be on none, with nobody to take its start.
func (n *DownNode) another(process string) bool {
	return process != "" && process != n.process && process != n.follows
}

// alone is errAnswered where another process holds this node's presence.
func (n *DownNode) alone(ctx context.Context) error {
	live, err := n.fleet.live(ctx)
	if err != nil {
		return fmt.Errorf("engine: read who holds this node's presence: %w", err)
	}
	if n.another(live[n.id].Owner) {
		return errAnswered
	}
	return nil
}

// write is say for a node whose presence nobody holds.
func (n *DownNode) write(ctx context.Context, word func(before coord.NodeAway, now fleettime.Clock) *coord.NodeAway) error {
	now, err := storeTime(ctx, n.fleet.records)
	if err != nil {
		return fmt.Errorf("engine: read the clock of the nodes away: %w", err)
	}
	return writeAway(ctx, n.fleet.records, func() fleettime.Clock { return now },
		func(away coord.NodesAway, now fleettime.Clock) (coord.NodesAway, error) {
			before, _ := away.Of(n.id)
			if n.another(before.Boot) && before.State != coord.AwayGone && before.Standing(now) {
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
func (n *DownNode) counted(before coord.NodeAway) coord.NodeFailure {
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
func (n *DownNode) entry(before coord.NodeAway, state coord.AwayState, failed coord.NodeFailure,
	until fleettime.Deadline) *coord.NodeAway {
	entry := coord.NodeAway{Node: n.id, Reason: coord.AwayRestart, Since: failed.Since, Trying: before.Trying}
	if before.Reason == coord.AwayRestart {
		entry = before
	}
	entry.Boot, entry.State, entry.Failed, entry.Until = n.process, state, &failed, until
	entry.InFlight, entry.Files, entry.Keys, entry.Waits = 0, nil, nil, "" // What the engine did ended with it.
	return &entry
}

// waits is this node while its engine's next start is waited for, or somebody's word for one.
func (n *DownNode) waits(before coord.NodeAway, now fleettime.Clock) *coord.NodeAway {
	if says := n.wasTold(before, now); says != nil {
		return says
	}
	return n.entry(before, coord.AwayFailed, n.counted(before), now.DeadlineIn(n.ttl))
}

// startsAgain is this node once its engine is started again. When that was to be is over.
func (n *DownNode) startsAgain(before coord.NodeAway, now fleettime.Clock) *coord.NodeAway {
	failed := n.counted(before)
	failed.NextTry = time.Time{}
	return n.entry(before, coord.AwayGone, failed, now.DeadlineIn(returnWithin))
}

// wasTold is this node by the last order it took, whatever its engine failed at before, and nil
// where it took none.
func (n *DownNode) wasTold(_ coord.NodeAway, now fleettime.Clock) *coord.NodeAway {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.told.Node == "" {
		return nil
	}
	n.saysNow(now)
	says := n.told
	return &says
}

// saysNow has what it says by that order stand from now on: one that is stopped says so again and
// again, and one whose engine is started is given returnWithin to come back. It is called with mu
// held.
func (n *DownNode) saysNow(now fleettime.Clock) {
	within := returnWithin
	if n.stays() {
		within = n.ttl
	}
	n.told.Until, n.now = now.DeadlineIn(within), now
}

// stays is whether it stays down until somebody has it started. It is called with mu held.
func (n *DownNode) stays() bool { return n.told.State == coord.AwayStopped }

// Asked is closed once this node was told what the process that stands in for its engine ends
// for: to start that one ([DownNode.Stays] is nil then), or to start none until it is told to.
func (n *DownNode) Asked() <-chan struct{} { return n.asked.done }

// Stays is who has it stay down, nil where its engine is started again.
func (n *DownNode) Stays() *engineparent.Stopped {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.stays() {
		return nil
	}
	return whoStopped(n.told)
}

// Order has this node do what order says, asked at its own address, and answers what it says
// of itself then.
func (n *DownNode) Order(ctx context.Context, order NodeOrder) (AwayNode, error) {
	ctx, cancel := context.WithTimeout(ctx, NodeOrderWait())
	defer cancel()
	if _, err := n.take(ctx, order, n.id); err != nil {
		return AwayNode{}, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return awayNode(n.told, n.now), nil
}

// take has this node do what order says, and answers what it says of itself then. from is the
// node that took the request. IT ANSWERS ONCE THE LAST WORD IS SAID, so that whoever asks how
// the node is after that isn't told of the failure somebody has put right.
func (n *DownNode) take(ctx context.Context, order NodeOrder, from string) (coord.NodeAway, error) {
	if err := order.check(); err != nil {
		return coord.NodeAway{}, err
	}
	n.mu.Lock()
	says, err := n.does(order)
	n.mu.Unlock()
	if err != nil {
		return coord.NodeAway{}, err
	}
	n.logOrdered(ctx, order, nil, says, from)
	if !n.asked.is() {
		return says, nil // As it has all along.
	}
	last, refuses := n.saysLast(ctx)
	if says.State != coord.AwayStopped && errors.Is(refuses, ErrNodeStopping) {
		return coord.NodeAway{}, ErrNodeStopping
	}
	return last, nil
}

// logOrdered logs an order that this node took, which moves settings, and what it says of itself since.
func (n *DownNode) logOrdered(ctx context.Context, order NodeOrder, settings []string, says coord.NodeAway, from string) {
	becomes := "is started now"
	if says.State == coord.AwayStopped {
		becomes = "stays so"
	}
	log.WarnContext(ctx, "node_ordered", "node", n.id, "op", string(order.Op), "now", order.Now,
		"force", order.Force, "settings", settings, "by", order.By.Name, "by_kind", string(order.By.Kind),
		"operator_id", order.By.OperatorID, "asked_by", from, "detail", "its engine is down, and "+becomes)
}

// saysLast is what it says of itself, and why it takes no order any more, once its last word is said
// or ctx is over.
func (n *DownNode) saysLast(ctx context.Context) (says coord.NodeAway, refuses error) {
	select {
	case <-n.left.done:
	case <-ctx.Done():
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.told, n.refuses
}

// does has the node do what order says from here on, and answers what it says of itself then. It
// is called with mu held.
func (n *DownNode) does(order NodeOrder) (coord.NodeAway, error) {
	stays := n.stays()
	starts := n.told.Node != "" && !stays
	switch {
	case stays && order.Op == NodeStop,
		starts && (order.Op == NodeStart || order.Op == NodeRestart):
		return n.told, nil // It does so already.
	case stays && order.Op == NodeDrain:
		return coord.NodeAway{}, ErrNodeStopped
	case order.Op == NodeDrain:
		return coord.NodeAway{}, ErrNodeRestarting
	case n.refuses != nil:
		return coord.NodeAway{}, n.refuses
	}
	told := coord.NodeAway{Node: n.id, Boot: n.process, Reason: coord.AwayRestart, State: coord.AwayGone,
		By: order.By.Name, ByKind: order.By.Kind, OperatorID: order.By.OperatorID, Since: time.Now().UTC()}
	if order.Op == NodeStop {
		told.Reason, told.State = coord.AwayStop, coord.AwayStopped
		n.refuses = ErrNodeStopping
	} else {
		told.LastCopies = n.told.LastCopies // Said once more, to whoever starts it.
		n.refuses = ErrNodeStarting
	}
	n.told = told
	n.saysNow(fleettime.New(nil, nil)) // Its own clock, until the fleet is told by the fleet's.
	n.asked.say()
	return n.told, nil
}

// Start keeps the fleet told, from now until Leave, whenever it can be reached: the way to it
// may be what keeps the engine from running.
func (n *DownNode) Start(ctx context.Context) {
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
				log.WarnContext(ctx, "node_down_not_told", "node", n.id, "error", err.Error(),
					"detail", "the rest of the fleet isn't told that this node's engine is down; it is "+
						"tried again until the next start")
			case err == nil && !told:
				told = true
				log.InfoContext(ctx, "node_down_told", "node", n.id)
			}
			select {
			case <-ctx.Done():
				return
			case <-beat.C:
			}
		}
	}()
}

// beat answers for this node once more. ITS ORDERS ARE TAKEN BEFORE IT IS SAID TO BE DOWN,
// since whoever reads that may order it started at once, and not where another process answers
// for the node: that one hears each as well, and whoever asks believes the first to answer.
func (n *DownNode) beat(ctx context.Context) error {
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
	if err == nil && n.Stays() == nil {
		n.heedsRemoval(ctx)
	}
	return err
}

// heedsRemoval has this node stay down from here on where somebody removed it, as if they had had it
// stopped. ITS ENGINE ASKS FOR THAT ONLY ONCE IT REACHES THE OTHERS ([asksToJoin]): one that fails before
// it does would be tried for ever, and none of them could go while it is to come back.
func (n *DownNode) heedsRemoval(ctx context.Context) {
	removed := n.staysOut(ctx)
	if removed == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	order := removalOrder(*removed, NodeStop)
	if says, err := n.does(order); err == nil { // Else its engine is about to start, and asks that itself.
		n.logOrdered(ctx, order, nil, says, n.id)
	}
}

// staysOut is this node's removal where it is to stay out of the fleet, nil where it isn't, and where that
// can't be read: whatever stands in for its engine next asks again.
func (n *DownNode) staysOut(ctx context.Context) *coord.NodeRemoval {
	is, _, err := n.fleet.records.NodeRemoval(ctx, n.id)
	if err != nil && !n.unread {
		n.unread = true
		log.WarnContext(ctx, "node_removal_unread", "node", n.id, "error", err.Error(),
			"detail", "whether somebody removed this node couldn't be read, so its engine is tried again as if nobody had")
	}
	if err != nil || !is.StaysOut {
		return nil
	}
	return &is
}

// takeOrders has the fleet pass this node its orders, over the way to it there is now.
//
// ONE WHOSE FILE DOESN'T OPEN THE FLEET'S KEYS TAKES NONE, since it can't tell a node's from a stranger's. That may be what its engine
// failed at, so the fleet is told that it is down all the same, and why.
func (n *DownNode) takeOrders(ctx context.Context) error {
	if n.fleet.withdraw != nil {
		return nil
	}
	wire, err := n.fleet.wire(ctx)
	if errors.Is(err, fleetkeys.ErrShut) || errors.Is(err, errNoKeyYet) {
		if !n.shut {
			n.shut = true
			log.WarnContext(ctx, "node_down_takes_no_orders", "node", n.id, "error", err.Error(),
				"detail", "start its engine from its own machine once that is put right")
		}
		return nil
	}
	if err != nil {
		return err
	}
	n.fleet.withdraw, err = nodeOrderDesk{node: n.id, process: n.process, wire: wire, held: idsHeld(nil),
		take: n.take, settings: n.Settings, change: n.changeSettings, keep: n.keepSettings,
		looks: nodeLooks{log: n.Log, programs: n.Programs}}.serve(ctx, n.fleet.orders)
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
func (n *DownNode) tell(ctx context.Context, wait time.Duration, say func(context.Context) error) (err error) {
	within, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if n.fleet == nil {
		fleet, unreached := n.reach(within)
		n.goesOver(fleet, unreached)
		if unreached != nil {
			return unreached
		}
	}
	if err = say(within); err != nil && ctx.Err() == nil && !errors.Is(err, errAnswered) {
		n.letGo(ctx, err)
	}
	return err
}

// letGo gives up the way to the fleet, which failed as unreached says, nil for one that isn't needed
// any more.
func (n *DownNode) letGo(ctx context.Context, unreached error) {
	if fleet := n.fleet; fleet != nil {
		fleet.takeNone(ctx)
		n.goesOver(nil, unreached)
		fleet.close()
	}
}

// goesOver has the way to the fleet be fleet from here on, nil for none, for which unreached is why.
func (n *DownNode) goesOver(fleet *fleetReached, unreached error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.fleet, n.unreached = fleet, unreached
}

// Leave ends what Start began with its last word. followed is whether another process of the node
// follows this one: its engine, or where that is to stay down, another that stands in for it. One
// that nothing follows was stopped by what runs it, and owes nobody its return.
func (n *DownNode) Leave(ctx context.Context, followed bool) {
	ctx = context.WithoutCancel(ctx)
	word := n.lastWord(followed)
	n.end()
	<-n.ended
	defer n.letGo(ctx, nil) // Which answers whoever told the node to start.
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
func (n *DownNode) lastWord(followed bool) func(coord.NodeAway, fleettime.Clock) *coord.NodeAway {
	n.mu.Lock()
	defer n.mu.Unlock()
	told, stays := n.told, n.stays()
	n.refuses = ErrNodeStarting
	if stays || !followed {
		n.refuses = ErrNodeStopping
	}
	switch {
	case stays:
		return func(_ coord.NodeAway, now fleettime.Clock) *coord.NodeAway {
			var within time.Duration // Nobody answers for it any longer.
			if followed {
				within = n.ttl
			}
			says := isDown(told, now.DeadlineIn(within))
			return &says
		}
	case !followed:
		return func(coord.NodeAway, fleettime.Clock) *coord.NodeAway { return nil }
	case told.Node != "":
		return n.wasTold
	}
	return n.startsAgain
}

// TellOnce has the record say that this node's engine failed and is started again by what runs
// the node. One that somebody removed owes nobody that, however often it is.
func (n *DownNode) TellOnce(ctx context.Context) error {
	defer n.letGo(ctx, nil)
	err := n.tell(ctx, tellOnceWait, func(ctx context.Context) error {
		word := n.startsAgain
		if n.staysOut(ctx) != nil {
			word = func(coord.NodeAway, fleettime.Clock) *coord.NodeAway { return nil }
		}
		return n.say(ctx, word)
	})
	if errors.Is(err, jetstream.ErrNoFleet) {
		return nil
	}
	return err
}
