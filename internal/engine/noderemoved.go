package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/words"
)

// A REMOVED NODE STAYS OUT WHOEVER STARTS IT: what runs it may do so at its machine's next boot, and a container's keeper whenever it ends.
// So it asks as it starts, and nobody else is told to start it. Only what somebody has back comes back ([NodeRemovals.Readmit]).

// NodeRemoved is that somebody removed a node, as its own start says it and as whoever asks for that start is told.
type NodeRemoved struct{ Removal coord.NodeRemoval }

func (r *NodeRemoved) Error() string { return "engine: " + r.Why() }

// Why is it as a sentence, with how the node comes back.
func (r *NodeRemoved) Why() string {
	return fmt.Sprintf("%s was removed from the fleet by %s on %s, and stays down until somebody has it back: "+
		"`crewlet fleet readmit %s`, asked of a node that runs", r.Removal.Node, r.Removal.By,
		r.Removal.At.UTC().Format("2006-01-02 15:04 MST"), r.Removal.Node)
}

// removedFrom is a [*NodeRemoved] where the node called id is to stay out of the fleet that js reaches, nil where it isn't, and any other
// error where that couldn't be read.
func removedFrom(ctx context.Context, b *config.Bootstrap, js natsjs.JetStream, id string) error {
	is, found, err := kv.FindNodeRemoval(ctx, js, coordinationStoresOf(b).fleet, id)
	switch {
	case err != nil:
		return fmt.Errorf("engine: look whether somebody removed %s: %w", id, err)
	case found && is.StaysOut:
		return &NodeRemoved{Removal: is}
	}
	return nil
}

// asksToJoin has a start of the node called cfg.ServerName end where somebody removed it: before its broker joins the others, asked of
// them as a guest, and once more when it reaches them.
//
// WHERE NOBODY CAN SAY, IT JOINS: the others may be down with it, and nothing starts then but by starting. It reads the record itself after
// that, and what it was removed from takes it out once more if it was too late to ask ([nodeRemovalsDuty]). IT STAYS WHERE THEY COULDN'T DO
// WITHOUT IT by then, or nobody leads them who could say: they count it again, and with too few others up they could decide nothing, its
// removal least of all. That duty has it go once they can.
func asksToJoin(b *config.Bootstrap, cfg *jetstream.Config) {
	id := cfg.ServerName
	cfg.MayJoin = func(ctx context.Context, js natsjs.JetStream) error {
		err := removedFrom(ctx, b, js, id)
		if removed, is := errors.AsType[*NodeRemoved](err); is {
			return removed
		}
		if err != nil {
			log.WarnContext(ctx, "node_removal_unread", "node", id, "error", err.Error(),
				"detail", "whether somebody removed this node couldn't be read before it joins the others, so it is read once it has")
		}
		return nil // What couldn't be read is, once it has joined.
	}
	cfg.MayMeet = func(ctx context.Context, conn *nats.Conn) error {
		if err := refuseWhileRestored(ctx, b, conn); errors.Is(err, ErrRestoreIncomplete) {
			return err
		}
		return nil // What couldn't be asked is, once it has joined.
	}
	cfg.MayStay = func(ctx context.Context, js natsjs.JetStream, heard func(context.Context) (jetstream.MetaGroup, error)) error {
		if err := refuseWhileRestored(ctx, b, js.Conn()); err != nil {
			return err
		}
		removed := removedFrom(ctx, b, js, id)
		if _, is := errors.AsType[*NodeRemoved](removed); !is {
			return removed
		}
		decides := func(group jetstream.MetaGroup) (bool, error) {
			// OF TWO THAT ARE TO STAY OUT NEITHER GOES BY THE OTHER, which it finds up: both would be gone.
			var out []string
			for _, p := range group.Peers {
				if !p.Runs() {
					continue
				}
				err := removedFrom(ctx, b, js, p.Name)
				if _, is := errors.AsType[*NodeRemoved](err); is {
					out = append(out, p.Peer)
				} else if err != nil {
					return false, err
				}
			}
			return group.DecidesWithout(raftpeer.IDOf(id), out...), nil
		}
		group, err := heardUntil(ctx, heard, func(group jetstream.MetaGroup) bool {
			does, err := decides(group)
			return does || err != nil
		})
		if errors.Is(err, jetstream.ErrNoMetaGroup) {
			return removed // Nobody's vote hangs on it.
		}
		held := "this node stays up until more of the others run: without it their broker could decide nothing"
		if errors.Is(err, jetstream.ErrNoMetaLeader) {
			held = "this node stays up for now: no server answered as the one that leads the broker's others, so nobody can tell whether they can do without it"
		} else if err != nil {
			return err
		} else if does, err := decides(group); does || err != nil {
			return cmp.Or(err, removed)
		}
		log.WarnContext(ctx, "node_removal_held", "node", id, "error", removed.Error(), "detail", held)
		return nil
	}
}

// stillKeeps is a node that is to go for good and keeps something still that the others lack: what is that, in a
// sentence's words.
type stillKeeps struct{ what string }

func (s *stillKeeps) Error() string { return "engine: " + s.what }

// keepsNothing is nil where this node, which is to go for good, has nothing that the others lack, and a [*stillKeeps]
// where it may. IT ASKS AS IT GOES, however lately the duty did ([nodeSight.goes]): its work may have taken hours since,
// and a stream lands on a node at any moment.
func (e *Engine) keepsNothing(ctx context.Context) error {
	all, err := removalsInOrder(ctx, e.backends.Fleet)
	if err != nil {
		return undecided(err)
	}
	fleet, err := e.fleetSight(ctx)
	if err == nil {
		err = e.copiesOn(ctx, fleet, e.id)
	}
	if err != nil {
		return undecided(err)
	}
	n := fleet.of(e.id, nil)
	at := n.copies(e.now())
	switch alone, _ := n.dataAlone(wentBefore(all, e.id)); {
	case at.waits != "":
		return &stillKeeps{what: at.waits}
	case at.left > 0:
		return &stillKeeps{what: "another server is still to be given its copy of " + words.Count(at.left, "stream", "streams")}
	case alone != "":
		return &stillKeeps{what: alone}
	case n.answersFirst() != "":
		return &stillKeeps{what: n.answersFirst()}
	}
	return nil
}

// staysOutFromNow has the record say that this node went, so that whatever starts it again finds it so.
func (e *Engine) staysOutFromNow(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, placeWait)
	defer cancel()
	_, err := unlessMoved(func() (is coord.NodeRemoval, err error) {
		is, found, err := e.backends.Fleet.NodeRemoval(ctx, e.id)
		if err != nil || !found || is.Step == coord.RemovalReturns || is.Step.Left() {
			return is, err // Somebody has it back, and it is started again once it is down.
		}
		is.Step, is.StaysOut, is.Since, is.Copies = coord.RemovalLeaves, true, e.FleetTime().Started(), 0
		is.Waits, is.Unless, is.Behind = "", "", ""
		is, ok, err := e.backends.Fleet.SetNodeRemoval(ctx, is)
		if err == nil && !ok {
			err = ErrRemovalMoved
		}
		return is, err
	})
	if err != nil {
		return fmt.Errorf("engine: keep that this node went for good: %w", err)
	}
	return nil
}

// staysOut is a [*NodeRemoved] where somebody removed the node called id and hasn't had it back.
func (e *Engine) staysOut(ctx context.Context, id string) error {
	if e.backends == nil || e.backends.Fleet == nil {
		return nil
	}
	switch is, found, err := e.backends.Fleet.NodeRemoval(ctx, id); {
	case err != nil:
		return fmt.Errorf("engine: read whether somebody removed %s: %w", id, err)
	case found && is.StaysOut:
		return &NodeRemoved{Removal: is}
	}
	return nil
}

// staysAway is whether a node that is on the record of the nodes away neither runs nor comes back: it is stopped, or it can't run its
// engine and somebody removed it, so that every start of it ends with that ([asksToJoin]). One that starts again all the same is taken
// out once more.
func (e *Engine) staysAway(ctx context.Context, n coord.NodeAway) (bool, error) {
	if n.State == coord.AwayStopped || n.Failed == nil {
		return n.State == coord.AwayStopped, nil
	}
	err := e.staysOut(ctx, n.Node)
	if _, removed := errors.AsType[*NodeRemoved](err); removed {
		return true, nil
	}
	return false, err
}
