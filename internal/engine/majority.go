package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/words"
)

// WHETHER THE FLEET'S BROKER CAN SPARE THIS NODE, which a restart is judged by when
// it is asked for and again right before the node goes (away.go). What the broker
// keeps in three copies or more goes on while one of them is down and stops once a
// majority is, so a node goes only while the other copies of everything it holds a
// copy of are a majority without it (ADR-3395).
//
// REFUSED ONLY WHERE WAITING HELPS: what is kept in one copy or two stops without
// any one of them, whenever that one goes.

// streamLister lists the broker's streams and how their copies stand: [jsapi.Meta].
type streamLister interface {
	Streams(ctx context.Context, visit func(jsapi.Stream) error) error
}

// BrokerNeedsNode is a node the fleet's broker cannot spare: without it something
// the broker keeps has no majority of its copies.
type BrokerNeedsNode struct {
	// Node is the node that would go.
	Node string
	// Down are the other members that aren't running, by node id, or by raft peer
	// id for one nobody has heard from.
	Down []string
	// Behind are those still catching up, and Streams how many streams wait for them.
	Behind  []string
	Streams int
	// Unanswered is how many streams couldn't say how their copies stand.
	Unanswered int
}

func (b *BrokerNeedsNode) Error() string {
	return fmt.Sprintf("engine: the fleet's broker needs %s to go on: %s", b.Node, b.Why())
}

// namesSaid is how many members a sentence names before it counts the rest: past
// three, whoever reads it has the fleet's own screen to look at.
const namesSaid = 3

// Why is what keeps the node, in a sentence's words.
func (b *BrokerNeedsNode) Why() string {
	var why []words.Said
	if len(b.Down) > 0 {
		why = append(why, words.Said(words.AndMore(b.Down, namesSaid)+oneOr(b.Down, " isn't", " aren't")+" running"))
	}
	if len(b.Behind) > 0 {
		why = append(why, words.Said(fmt.Sprintf("%s %s still catching up on %s", words.AndMore(b.Behind, namesSaid),
			isOrAre(b.Behind), words.Count(b.Streams, "stream", "streams"))))
	}
	if b.Unanswered > 0 {
		why = append(why, words.Said(words.Count(b.Unanswered, "stream", "streams")+
			" didn't say how the copies stand"))
	}
	return words.And(why)
}

// others is how the copies of one thing the broker keeps stand on the members
// beside this node.
type others struct {
	// size is how many copies it is kept in, this node's among them, and 0 where
	// this node holds none.
	size int
	// up is how many of the others are running and level, and down and behind name
	// the members whose copies aren't.
	up           int
	down, behind []string
}

// enough reports whether the others go on without this node's copy, or would stop
// without it whenever it went.
func (o others) enough() bool { return o.size < 3 || o.up > o.size/2 }

// othersInGroup is how the metadata group's other voters stand. By who is running
// alone: only the group's leader knows which of the others are level with it.
func othersInGroup(group jetstream.MetaGroup) others {
	var o others
	counted := false
	for _, p := range group.Peers {
		switch {
		case p.Self:
			counted = true
		case p.Offline:
			o.down = append(o.down, cmp.Or(p.Name, p.Peer))
		default:
			o.up++
		}
	}
	if !counted {
		return others{}
	}
	o.size = len(group.Peers)
	return o
}

// othersOfStream is how the other copies of a stream stand, false where the stream
// cannot say. A copy counts as level where its leader calls it so now, or did at an
// earlier reading (level, by stream and member): on a stream that is written to all
// the time a copy that keeps up is a few records behind at most readings, and one
// that is catching up is behind at every one.
func othersOfStream(self string, s jsapi.Stream, level map[[2]string]bool) (others, bool) {
	if s.Unanswered {
		return others{}, false
	}
	o := others{size: s.Replicas}
	held := s.Leader == self
	if s.Leader != "" && !held {
		o.up++
	}
	for _, p := range s.Peers {
		member := p.Node
		if raftpeer.IDOf(p.Node) != p.ID {
			member = p.ID
		}
		if p.Current {
			level[[2]string{s.Name, member}] = true
		}
		switch {
		case member == self:
			held = true
		case p.Offline:
			o.down = append(o.down, member)
		case !level[[2]string{s.Name, member}]:
			o.behind = append(o.behind, member)
		default:
			o.up++
		}
	}
	switch {
	case s.Replicas >= 3 && s.Leader == "":
		return others{}, false
	case !held:
		return others{}, true
	}
	return o, true
}

const (
	// spareReadings is how many times a copy that is behind is looked at before it
	// is believed to be, and sparePause the time between two looks: the raft
	// heartbeat at which a member tells its leader how far it is
	// ([jsprovision.ReAsk]). Two seconds in all, for a person who waits for the
	// answer and a fleet that is well nearly always answers at the first.
	spareReadings = 3
	sparePause    = jsprovision.ReAsk
)

// brokerSpares is nil where the fleet's broker goes on without this node, and a
// [*BrokerNeedsNode] where it wouldn't; any other error is a broker that couldn't
// be asked.
func (e *Engine) brokerSpares(ctx context.Context) error {
	if e.backends.broker == nil {
		return nil
	}
	level := map[[2]string]bool{}
	for reading := 1; ; reading++ {
		needs, err := e.brokerNeeds(ctx, level)
		switch {
		case err != nil:
			return err
		case needs == nil:
			return nil
		case reading == spareReadings || len(needs.Behind) == 0 && needs.Unanswered == 0:
			return needs
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("engine: ask whether the fleet's broker can spare %s: %w", e.id, ctx.Err())
		case <-time.After(sparePause):
		}
	}
}

// brokerNeeds is one reading: nil where everything this node holds a copy of has
// enough others.
func (e *Engine) brokerNeeds(ctx context.Context, level map[[2]string]bool) (*BrokerNeedsNode, error) {
	group, err := e.backends.broker.MetaGroup()
	switch {
	case errors.Is(err, jetstream.ErrNoMetaGroup):
		// A lone member, or a node that holds none of the fleet's copies.
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("engine: read which members the fleet's broker has: %w", err)
	}
	needs := &BrokerNeedsNode{Node: e.id}
	down, behind := map[string]bool{}, map[string]bool{}
	short := func(o others) {
		if o.enough() {
			return
		}
		for _, member := range o.down {
			down[member] = true
		}
		for _, member := range o.behind {
			behind[member] = true
		}
		if len(o.behind) > 0 {
			needs.Streams++
		}
	}
	short(othersInGroup(group))
	if err := e.backends.streams.Streams(ctx, func(s jsapi.Stream) error {
		o, said := othersOfStream(e.id, s, level)
		if !said {
			needs.Unanswered++
		}
		short(o)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("engine: read how the copies on the fleet's broker stand: %w", err)
	}
	needs.Down, needs.Behind = slices.Sorted(maps.Keys(down)), slices.Sorted(maps.Keys(behind))
	if len(needs.Down) == 0 && len(needs.Behind) == 0 && needs.Unanswered == 0 {
		return nil, nil
	}
	return needs, nil
}
