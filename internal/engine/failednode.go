package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
)

// A NODE WHOSE ENGINE CAN'T RUN IS ON THE RECORD OF THE NODES AWAY AS WELL (away.go): the
// process that stands in for the engine says there that it failed, why, and when it is tried
// again (ADR-3487). It reaches the record as a guest of the fleet's broker
// ([jetstream.OpenGuest]), so it takes nothing that the engine's next start needs.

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
	failed      coord.NodeFailure
	// ttl is how long a word stands unless it is said again, which each third of it is.
	ttl   time.Duration
	reach func(context.Context) (*fleetReached, error)

	// fleet is nil while nothing reaches it. It is the loop's, and after that Leave's.
	fleet *fleetReached
	end   context.CancelFunc
	ended chan struct{}
}

// fleetReached is what a process that runs no engine asks of the fleet.
type fleetReached struct {
	records interface {
		coord.NodesAwayRecords
		coord.StoreClocks
	}
	// live is every node whose process holds its presence.
	live  func(context.Context) ([]string, error)
	close func()
}

// NewFailedNode is the node called id, configured as b, whose engine failed as failed says.
func NewFailedNode(b *config.Bootstrap, id string, failed coord.NodeFailure) *FailedNode {
	failed.Error = coord.FitText(failed.Error, coord.MaxAwayErrorBytes)
	own := *b // a keyring kept in Vault is opened into it, which others read b beside
	return &FailedNode{id: id, process: incarnation.New(id), failed: failed, ttl: leaseTTL(b),
		reach: func(ctx context.Context) (*fleetReached, error) { return reachFleet(ctx, &own) }}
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
	return &fleetReached{records: records, live: live, close: guest.Close}, nil
}

// errAnswered is a node that another process answers for.
var errAnswered = errors.New("engine: another process answers for this node")

// say has the record say what word makes of what it says of this node, nil for nothing.
//
// NEVER WHERE ANOTHER PROCESS ANSWERS FOR THE NODE: one that holds its presence, or whose own
// entry stands. A node that was moved to another machine runs there, and this one may not
// know. The one before this process has ended, and said so, or its word lapses soon.
func (n *FailedNode) say(ctx context.Context, word func(before coord.NodeAway, now fleettime.Clock) *coord.NodeAway) error {
	live, err := n.fleet.live(ctx)
	if err != nil {
		return fmt.Errorf("engine: read who holds this node's presence: %w", err)
	}
	if slices.Contains(live, n.id) {
		return errAnswered
	}
	now, err := n.clock(ctx)
	if err != nil {
		return err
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

// clock is the fleet's time as the clock of the record's own store has it, since this node's
// may be what keeps its engine from running. NOT THE DATA NODES' MEDIAN, which an engine goes
// by (ADR-0201): that takes a history of this node's own, and a process here for some minutes
// has none.
func (n *FailedNode) clock(ctx context.Context) (fleettime.Clock, error) {
	asked := time.Now()
	stored, err := coord.ReadStoreNow[coord.InPositions](ctx, n.fleet.records)
	if err != nil {
		return fleettime.Clock{}, fmt.Errorf("engine: read the clock of the nodes away: %w", err)
	}
	within := time.Since(asked)
	ahead := asked.Sub(stored.Shown())
	return fleettime.New(nil, func() (time.Duration, time.Duration, bool) { return ahead, within, true }), nil
}

// entry is what the record says of this node from before on, in state. A return the node owes
// already keeps who asked for it, and since when.
func (n *FailedNode) entry(before coord.NodeAway, state coord.AwayState, failed coord.NodeFailure,
	until fleettime.Deadline) *coord.NodeAway {
	entry := coord.NodeAway{Node: n.id, Reason: coord.AwayRestart, Since: failed.Since}
	if before.Reason == coord.AwayRestart {
		entry = before
	}
	entry.Boot, entry.State, entry.Failed, entry.Until = n.process, state, &failed, until
	entry.InFlight, entry.Waits = 0, ""
	return &entry
}

// waits is this node while its engine's next start is waited for.
func (n *FailedNode) waits(before coord.NodeAway, now fleettime.Clock) *coord.NodeAway {
	return n.entry(before, coord.AwayFailed, n.failed, now.DeadlineIn(n.ttl))
}

// startsAgain is this node once its engine is started again. When that was to be is over.
func (n *FailedNode) startsAgain(before coord.NodeAway, now fleettime.Clock) *coord.NodeAway {
	failed := n.failed
	failed.NextTry = time.Time{}
	return n.entry(before, coord.AwayGone, failed, now.DeadlineIn(returnWithin))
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
			err := n.tell(ctx, n.ttl/3, n.waits)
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

// tell is say within wait, over a way to the fleet that is made anew where the last one failed.
// ONE WHOSE WORD WAS CUT SHORT BY ctx HASN'T: the last word goes over it.
func (n *FailedNode) tell(ctx context.Context, wait time.Duration,
	word func(coord.NodeAway, fleettime.Clock) *coord.NodeAway) (err error) {
	within, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if n.fleet == nil {
		if n.fleet, err = n.reach(within); err != nil {
			return err
		}
	}
	if err = n.say(within, word); err != nil && ctx.Err() == nil && !errors.Is(err, errAnswered) {
		n.letGo()
	}
	return err
}

func (n *FailedNode) letGo() {
	if n.fleet != nil {
		n.fleet.close()
		n.fleet = nil
	}
}

// Leave ends what Start began with its last word: that the engine is started again now, or,
// for a node that was stopped instead, nothing, since it owes nobody its return.
func (n *FailedNode) Leave(ctx context.Context, starts bool) {
	n.end()
	<-n.ended
	defer n.letGo()
	if n.fleet == nil {
		return
	}
	word := n.startsAgain
	if !starts {
		word = func(coord.NodeAway, fleettime.Clock) *coord.NodeAway { return nil }
	}
	if err := n.tell(context.WithoutCancel(ctx), lastWordWait, word); err != nil && !errors.Is(err, errAnswered) {
		log.WarnContext(ctx, "node_away_not_written", "node", n.id, "error", err.Error(),
			"detail", "the fleet's record of the nodes away doesn't say what became of this node; what it "+
				"said last lapses")
	}
}

// TellOnce has the record say that this node's engine failed and is started again by what runs
// the node. That one counts nothing here, so the record does: a failure follows the one before
// it for as long as the node hasn't started since.
func (n *FailedNode) TellOnce(ctx context.Context) error {
	defer n.letGo()
	err := n.tell(ctx, tellOnceWait, func(before coord.NodeAway, now fleettime.Clock) *coord.NodeAway {
		failed := n.failed
		if before.Reason == coord.AwayRestart && before.Failed != nil {
			failed.Tries, failed.Since = before.Failed.Tries+failed.Tries, before.Failed.Since
		}
		return n.entry(before, coord.AwayGone, failed, now.DeadlineIn(returnWithin))
	})
	if errors.Is(err, jetstream.ErrNoFleet) {
		return nil
	}
	return err
}
