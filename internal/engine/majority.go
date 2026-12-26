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
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/words"
)

// WHETHER THE FLEET'S BROKER CAN SPARE THIS NODE, which a restart or a stop is judged by when
// asked for and again right before the node goes (nodeorder.go; ADR-3395). What the broker
// keeps in three copies or more stops once a majority of them is down, so a node goes only
// while the others are one without it. And only while none of them lacks what its own holds:
// such a copy may lead once this node is gone, and makes its own as short (internal/shortcopy).
//
// A MEMBER COUNTS ONLY WHERE THE PROCESS THAT RUNS IT RUNS ITS NODE'S ENGINE ([Engine.whereAll]):
// the broker of a node that starts answers well before that is over, and goes where it fails.
//
// A MAJORITY IS WAITED FOR ONLY WHERE WAITING HELPS. A copy that this node no longer writes
// ([Engine.unwritten]) is mended by its next start alone. What is kept in one copy or two stops
// whichever goes: for seconds with a restart, and a node that stays down doesn't go (ADR-3625).

// streamLister lists the broker's streams and how their copies stand: [jsapi.Meta].
type streamLister interface {
	Streams(ctx context.Context, visit func(jsapi.Stream) error) error
}

// copyComparer says how the other members' copies compare with this node's, and which process
// runs each that answered: the embedded broker ([jetstream.Queue.OthersLack]).
type copyComparer interface {
	OthersLack(ctx context.Context) (shortcopy.Others, error)
}

// BrokerNeedsNode is a node the fleet's broker cannot spare: without it something the
// broker keeps has no majority of its copies, or none that is whole.
type BrokerNeedsNode struct {
	// Node is the node that would go.
	Node string
	// Down are the other members that aren't running, by node id, or by raft peer
	// id for one nobody has heard from.
	Down []string
	// Aside are those whose engine runs on while their broker has switched its streams off: only
	// a restart of theirs brings their copies back.
	Aside []string
	// Behind are those still catching up, and Streams how many streams wait for them.
	Behind  []string
	Streams int
	// Moving is how many streams have a copy on its way to a member still.
	Moving int
	// Short are the members whose copies lack messages this node's hold, and
	// ShortStreams how many streams they lack them of.
	Short        []string
	ShortStreams int
	// Unanswered is how many streams couldn't say how their copies stand.
	Unanswered int
	// FewMembers says that the broker has one or two members, and FewCopies is how many streams
	// have one or two copies, this node's among them: none goes on without it, whoever else
	// runs. Only a node that would stay down is kept for those.
	FewMembers bool
	FewCopies  int
}

func (b *BrokerNeedsNode) Error() string {
	return fmt.Sprintf("engine: the fleet's broker can't do without %s now: %s", b.Node, b.Why())
}

// nothing reports whether the node may go.
func (b *BrokerNeedsNode) nothing() bool {
	return len(b.Down)+len(b.Aside)+len(b.Behind) == 0 && b.Moving == 0 && len(b.Short) == 0 && b.Unanswered == 0 &&
		!b.TooFew()
}

// TooFew reports whether it is for the number of members or copies, which no waiting changes.
func (b *BrokerNeedsNode) TooFew() bool { return b.FewMembers || b.FewCopies > 0 }

// namesSaid is how many members a sentence names before it counts the rest: past
// three, whoever reads it has the fleet's own screen to look at.
const namesSaid = 3

// Why is what keeps the node, in a sentence's words.
func (b *BrokerNeedsNode) Why() string {
	var why []words.Said
	if len(b.Down) > 0 {
		why = append(why, words.Said(words.AndMore(b.Down, namesSaid)+oneOr(b.Down, " isn't", " aren't")+" running"))
	}
	if len(b.Aside) > 0 {
		why = append(why, words.Said("the "+oneOr(b.Aside, "broker of ", "brokers of ")+words.AndMore(b.Aside, namesSaid)+
			oneOr(b.Aside, " has its streams switched off until it restarts", " have their streams switched off until they restart")))
	}
	if len(b.Behind) > 0 {
		why = append(why, words.Said(fmt.Sprintf("%s %s still catching up on %s", words.AndMore(b.Behind, namesSaid),
			isOrAre(b.Behind), words.Count(b.Streams, "stream", "streams"))))
	}
	if b.Moving > 0 {
		why = append(why, words.Said("a copy of "+words.Count(b.Moving, "stream", "streams")+" is still being made"))
	}
	if len(b.Short) > 0 {
		copies, lack := "the copies of ", " lack messages"
		if len(b.Short) == 1 && b.ShortStreams == 1 {
			copies, lack = "the copy of ", " lacks messages"
		}
		why = append(why, words.Said(copies+words.Count(b.ShortStreams, "stream", "streams")+" on "+
			words.AndMore(b.Short, namesSaid)+lack))
	}
	if b.Unanswered > 0 {
		why = append(why, words.Said(words.Count(b.Unanswered, "stream", "streams")+
			" didn't say how the copies stand"))
	}
	switch {
	case b.FewMembers: // Its streams have no more copies than it has members.
		why = append(why, words.Said("the broker has too few members to go on without "+b.Node))
	case b.FewCopies > 0:
		why = append(why, words.Said(words.Count(b.FewCopies, "stream has", "streams have")+
			" too few copies to go on without "+b.Node))
	}
	return words.And(why)
}

// others is how the copies of one thing the broker keeps stand on the members
// beside this node.
type others struct {
	// size is how many copies it is kept in, this node's among them, and 0 where
	// this node holds none.
	size int
	// up is how many of the others run and are level, down, aside and behind name the members
	// whose copies aren't ([BrokerNeedsNode]), and moving is whether one is on its way to a member.
	up                  int
	down, aside, behind []string
	moving              bool
	// silent are those among up and behind that gave no answer.
	silent []string
}

// sure is [others.enough] whatever runs those that gave no answer.
func (o others) sure() bool {
	o.up -= len(o.silent)
	return o.enough()
}

// enough reports whether the others go on without this node's copy, or would stop
// without it whenever it went.
func (o others) enough() bool { return o.size == 0 || o.few() || o.up > o.size/2 }

// few reports whether there are too few copies to do without this node's, whoever else runs.
func (o others) few() bool { return o.size == 1 || o.size == 2 }

// processes is who runs the other nodes, each by its peer id.
type processes struct {
	// engines run the nodes' engines, and brokers the members that have just answered.
	engines, brokers map[string]string
	// aside are those of them that have switched their streams off.
	aside []string
}

// count takes in the copy on one of the other members, called name: offline is whether the
// broker has lost it, and level whether its copy is. One that has stepped aside is said to be so by
// itself alone: the others call it behind, or lost.
func (o *others) count(name, peer string, offline, level bool, by processes) {
	engine, runs := by.engines[peer]
	broker, answered := by.brokers[peer]
	switch {
	case runs && answered && broker == engine && slices.Contains(by.aside, peer):
		o.aside = append(o.aside, name)
		return
	case offline || !runs || answered && broker != engine:
		o.down = append(o.down, name)
		return
	case level:
		o.up++
	default:
		o.behind = append(o.behind, name)
	}
	if !answered {
		o.silent = append(o.silent, name)
	}
}

// othersInGroup is how the metadata group's other voters stand. By who is running alone:
// only the group's leader knows which of the others are level with it.
func othersInGroup(group jetstream.MetaGroup, by processes) others {
	o, counted := others{size: len(group.Peers)}, false
	for _, p := range group.Peers {
		if p.Self {
			counted = true
			continue
		}
		o.count(cmp.Or(p.Name, p.Peer), p.Peer, p.Offline, true, by)
	}
	if !counted {
		return others{}
	}
	return o
}

// othersOfStream is how the other copies of a stream stand, false where the stream
// cannot say. A copy counts as level where its leader calls it so now, or did at an
// earlier reading (level, by stream and member): on a stream that is written to all
// the time a copy that keeps up is a few records behind at most readings, and one
// that is catching up is behind at every one.
func othersOfStream(self string, s jsapi.Stream, by processes, level map[[2]string]bool) (others, bool) {
	if s.Unanswered {
		return others{}, false
	}
	o := others{size: s.Replicas, moving: s.Moving}
	held := s.Leader == self
	if s.Leader != "" && !held {
		o.count(s.Leader, raftpeer.IDOf(s.Leader), false, true, by)
	}
	for _, p := range s.Peers {
		member := p.Node
		if raftpeer.IDOf(p.Node) != p.ID {
			member = p.ID
		}
		if p.Current {
			level[[2]string{s.Name, member}] = true
		}
		if member == self {
			held = true
			continue
		}
		o.count(member, p.ID, p.Offline, level[[2]string{s.Name, member}], by)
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

// brokerSpares is nil where the fleet's broker goes on without this node, for the seconds that a
// restart takes or for as long as the node stays down, and loses nothing by it; and a
// [*BrokerNeedsNode] where it wouldn't. Any other error is a broker that couldn't be asked.
func (e *Engine) brokerSpares(ctx context.Context, stays bool) error {
	idle := e.unwritten()
	if e.backends.broker == nil || idle.all {
		return nil
	}
	// BEFORE THE MAJORITY IS READ, whose word on who is running is then the later one: a
	// member that went down meanwhile is among those it finds down.
	var copies shortcopy.Others
	if b, ok := e.backends.Queue.(copyComparer); ok {
		var err error
		if copies, err = b.OthersLack(ctx); err != nil {
			return fmt.Errorf("engine: compare the copies on the fleet's broker: %w", err)
		}
	}
	needs, silent, err := e.majorityNeeds(ctx, stays, idle, copies)
	if err != nil || needs == nil {
		return err
	}
	short := map[string]bool{}
	for stream, members := range copies.Lacking {
		if idle.streams[stream] {
			continue
		}
		needs.ShortStreams++
		for _, member := range members {
			short[member] = true
		}
	}
	needs.Short = slices.Sorted(maps.Keys(short))
	if !needs.nothing() {
		return needs
	}
	// What the copies of a member that is down hold is nobody's to read. One that runs and
	// says nothing has said no yes.
	if len(silent) > 0 {
		return fmt.Errorf("engine: the broker on %s gave no answer", words.AndMore(silent, namesSaid))
	}
	return nil
}

// majorityNeeds is what the others lack to be a majority without this node, read again
// where a moment may bring it, and which of them are counted on and gave no answer
// as copies were compared. It is nil on a node whose broker has no others.
func (e *Engine) majorityNeeds(ctx context.Context, stays bool, idle unwritten,
	copies shortcopy.Others) (*BrokerNeedsNode, []string, error) {
	level := map[[2]string]bool{}
	for reading := 1; ; reading++ {
		needs, silent, err := e.brokerNeeds(ctx, stays, level, idle, copies)
		if err != nil || needs == nil || reading == spareReadings ||
			len(needs.Behind)+needs.Moving+needs.Unanswered == 0 {
			return needs, silent, err
		}
		select {
		case <-ctx.Done():
			return nil, nil, fmt.Errorf("engine: ask whether the fleet's broker can spare %s: %w", e.id, ctx.Err())
		case <-time.After(sparePause):
		}
	}
}

// brokerNeeds is one reading of it.
func (e *Engine) brokerNeeds(ctx context.Context, stays bool, level map[[2]string]bool, idle unwritten,
	copies shortcopy.Others) (*BrokerNeedsNode, []string, error) {
	group, err := e.backends.broker.MetaGroup()
	switch {
	case errors.Is(err, jetstream.ErrNoMetaGroup):
		// A lone member, or a node that holds none of the fleet's copies.
		return nil, nil, nil
	case err != nil:
		return nil, nil, fmt.Errorf("engine: read which members the fleet's broker has: %w", err)
	}
	all, err := e.whereAll(ctx)
	if err != nil {
		return nil, nil, err
	}
	by := processes{engines: map[string]string{}, brokers: copies.Heard, aside: copies.Aside}
	for node, at := range all.nodes {
		if process, runs := at.engine(); runs {
			by.engines[raftpeer.IDOf(node)] = process
		}
	}
	needs := &BrokerNeedsNode{Node: e.id}
	down, aside, behind, silent := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	missing := func(o others) {
		for _, member := range o.silent {
			silent[member] = true
		}
		if o.enough() {
			return
		}
		for _, member := range o.down {
			down[member] = true
		}
		for _, member := range o.aside {
			aside[member] = true
		}
		for _, member := range o.behind {
			behind[member] = true
		}
		switch {
		case len(o.behind) > 0:
			needs.Streams++
		case o.moving && len(o.down)+len(o.aside) == 0:
			// NOT A STREAM WITH A COPY GONE FOR GOOD: nothing brings that one back.
			needs.Moving++
		}
	}
	if !idle.metadata {
		o := othersInGroup(group, by)
		if o.sure() {
			o.silent = nil // Its copies aren't compared, so the rest needn't answer.
		}
		needs.FewMembers = stays && o.few()
		missing(o)
	}
	if err := e.backends.streams.Streams(ctx, func(s jsapi.Stream) error {
		if idle.streams[s.Name] {
			return nil
		}
		o, said := othersOfStream(e.id, s, by, level)
		if !said {
			needs.Unanswered++
		}
		if stays && o.few() {
			needs.FewCopies++
		}
		missing(o)
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("engine: read how the copies on the fleet's broker stand: %w", err)
	}
	needs.Down, needs.Aside, needs.Behind = slices.Sorted(maps.Keys(down)), slices.Sorted(maps.Keys(aside)), slices.Sorted(maps.Keys(behind))
	return needs, slices.Sorted(maps.Keys(silent)), nil
}
