package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/words"
)

// WHETHER THE FLEET'S BROKER CAN SPARE THIS NODE, which a restart is judged by when it is
// asked for and again right before the node goes (nodeorder.go; ADR-3395). What the broker
// keeps in three copies or more stops once a majority of them is down, so a node goes only
// while the others are one without it. And only while none of them lacks what its own
// holds: the broker takes such a copy for level, may have it lead once this node is gone,
// and then makes this node's as short when it is back (internal/shortcopy).
//
// A MAJORITY IS WAITED FOR ONLY WHERE WAITING HELPS: what is kept in one copy or two stops
// without any one of them, whenever that one goes. And a copy this node no longer writes
// is left out of both ([Engine.unwritten]), since only the node's next start mends it.

// copyComparer says what the other members' copies lack of this node's, and how all the copies
// stand of each stream that it keeps one of: the embedded broker ([jetstream.Queue.OthersLack],
// [jetstream.Queue.StreamCopies]).
type copyComparer interface {
	OthersLack(ctx context.Context) (shortcopy.Others, error)
	StreamCopies(ctx context.Context) ([]shortcopy.Stream, error)
}

// BrokerNeedsNode is a node the fleet's broker cannot spare: without it something the
// broker keeps has no majority of its copies, or none that is whole.
type BrokerNeedsNode struct {
	// Node is the node that would go.
	Node string
	// Down are the other members that aren't running, by node id, or by raft peer
	// id for one nobody has heard from.
	Down []string
	// Behind are those still catching up, and Streams how many streams wait for them.
	Behind  []string
	Streams int
	// Stopped are those that no longer write their copy until they are restarted, and
	// StoppedStreams how many streams have no majority for that. CopyFirst are those of them
	// that may be the only ones to hold a stream whole.
	Stopped        []string
	StoppedStreams int
	CopyFirst      []string
	// Unlisted are those that no longer write their list of streams, where that has no
	// majority and nothing else is said of them.
	Unlisted []string
	// Moving is how many streams have a copy on its way to a member still.
	Moving int
	// Short are the members whose copies lack messages this node's hold, and
	// ShortStreams how many streams they lack them of.
	Short        []string
	ShortStreams int
	// Unanswered is how many streams couldn't say how their copies stand.
	Unanswered int

	// lone are the streams that have no majority without this node for a copy that isn't
	// written any more, which holds nobody here ([Engine.brokerSpares]). [listOfStreams] is one.
	lone []string
}

// listOfStreams is what the metadata group keeps, among the streams a person is told of: without
// a majority no stream and no consumer is made or removed.
const listOfStreams = "the cluster's list of streams"

func (b *BrokerNeedsNode) Error() string {
	return fmt.Sprintf("engine: the fleet's broker can't do without %s now: %s", b.Node, b.Why())
}

// nothing reports whether the node may go.
func (b *BrokerNeedsNode) nothing() bool {
	return len(b.Down) == 0 && len(b.Behind) == 0 && len(b.Stopped) == 0 && len(b.Unlisted) == 0 && b.Moving == 0 &&
		len(b.Short) == 0 && b.Unanswered == 0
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
	if len(b.Stopped) > 0 {
		why = append(why, words.Said(words.AndMore(b.Stopped, namesSaid)+
			oneOr(b.Stopped, " no longer writes its copy of ", " no longer write their copies of ")+
			words.Count(b.StoppedStreams, "stream", "streams")+
			oneOr(b.Stopped, " and has to be restarted first", " and have to be restarted first")+b.copied()))
	}
	if len(b.Unlisted) > 0 {
		why = append(why, words.Said(words.AndMore(b.Unlisted, namesSaid)+
			oneOr(b.Unlisted, " no longer writes its list of streams and has to be restarted first",
				" no longer write their lists of streams and have to be restarted first")))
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
	return words.And(why)
}

// copied is how the sentence about the stopped members goes on where the store of one has to be
// copied before it starts.
func (b *BrokerNeedsNode) copied() string {
	first := slices.DeleteFunc(slices.Clone(b.Stopped), func(member string) bool { return !slices.Contains(b.CopyFirst, member) })
	if len(first) == 0 {
		return ""
	}
	return " (copy the stream.store_dir of " + words.AndMore(first, namesSaid) +
		oneOr(first, " while it is stopped, since it", " while they are stopped, since each") + " may hold the only whole copy of a stream)"
}

// others is how the copies of one thing the broker keeps stand on the members
// beside this node.
type others struct {
	// size is how many copies it is kept in, this node's among them, and 0 where
	// this node holds none.
	size int
	// up is how many of the others are running and level, down, behind and stopped name the
	// members whose copies aren't or are no longer written, and moving is whether one is on
	// its way to a member.
	up                    int
	down, behind, stopped []string
	moving                bool
}

// enough reports whether the others go on without this node's copy, or would stop
// without it whenever it went.
func (o others) enough() bool { return o.size < 3 || o.up > o.size/2 }

// othersInGroup is how the metadata group's other voters stand: by who is running and
// who still writes its list, unlisted being those that don't, by name or peer id. Only the
// group's leader knows which of the others are level with it.
func othersInGroup(group jetstream.MetaGroup, unlisted []string) others {
	var o others
	counted := false
	for _, p := range group.Peers {
		switch {
		case p.Self:
			counted = true
		case p.Offline:
			o.down = append(o.down, cmp.Or(p.Name, p.Peer))
		case slices.Contains(unlisted, p.Name) || slices.Contains(unlisted, p.Peer):
			o.stopped = append(o.stopped, cmp.Or(p.Name, p.Peer))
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
// that is catching up is behind at every one. stopped are the members that no longer
// write theirs, by name or peer id: the leader calls those behind from the next write on, and
// only their members' start ends that. Where they are too many the stream has no leader to say
// anything, and they are why.
func othersOfStream(self string, s shortcopy.Stream, level map[[2]string]bool, stopped []string) (others, bool) {
	if s.Replicas >= 3 && s.Leader == "" {
		o := others{size: s.Replicas, stopped: stopped}
		o.up = o.size - 1 - len(stopped)
		if len(stopped) == 0 || o.enough() {
			return others{}, false
		}
		return o, true
	}
	o := others{size: s.Replicas, moving: s.Moving}
	held := s.Leader == self
	if s.Leader != "" && !held {
		o.up++ // A copy that is no longer written leads nothing.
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
		case slices.Contains(stopped, p.Node) || slices.Contains(stopped, p.ID):
			o.stopped = append(o.stopped, member)
		case !level[[2]string{s.Name, member}]:
			o.behind = append(o.behind, member)
		default:
			o.up++
		}
	}
	if !held {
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

// brokerSpares is nil where the fleet's broker goes on without this node and loses nothing
// by it, and a [*BrokerNeedsNode] where it wouldn't; any other error is a broker that
// couldn't be asked. It goes on with one exception, lone: the streams that take no writes
// until this node is back.
//
// ANOTHER NODE'S COPY THAT IS NO LONGER WRITTEN IS NONE OF A MAJORITY, as one that is down: its
// member confirms no write (internal/shortcopy). So that node goes first, and the cluster's list
// of streams counts as they do. A node that has such a copy itself doesn't wait for it, or two of
// them would wait for each other for ever. That is what leaves lone. Nor does one whose copies are
// filled by its own start alone wait for those that hold more: they wait for it
// ([shortcopy.Others.Fuller]).
func (e *Engine) brokerSpares(ctx context.Context) (lone []string, err error) {
	idle := e.unwritten()
	if e.backends.broker == nil || idle.all {
		return nil, nil
	}
	// BEFORE THE MAJORITY IS READ, whose word on who is running is then the later one: a
	// member that went down meanwhile is among those it finds down.
	var copies shortcopy.Others
	if b, ok := e.backends.Queue.(copyComparer); ok {
		if copies, err = b.OthersLack(ctx); err != nil {
			return nil, fmt.Errorf("engine: compare the copies on the fleet's broker: %w", err)
		}
	}
	needs, running, err := e.majorityNeeds(ctx, idle, copies)
	if err != nil || needs == nil {
		return nil, err
	}
	needs.CopyFirst = copies.CopyFirst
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
		return nil, needs
	}
	// What the copies of a member that is down hold is nobody's to read. One that runs and
	// says nothing has said no yes.
	silent := slices.DeleteFunc(copies.Silent, func(member string) bool { return !running[member] })
	if len(silent) > 0 {
		return nil, fmt.Errorf("engine: %s didn't say what the copies there hold", words.AndMore(silent, namesSaid))
	}
	return needs.lone, nil
}

// sameMember is whether a and b name one member, each by its name or its raft peer id.
func sameMember(a, b string) bool { return a == b || raftpeer.IDOf(a) == b || a == raftpeer.IDOf(b) }

// majorityNeeds is what the others lack to be a majority without this node, read again
// where a moment may bring it, and which of them are running. It is nil on a node whose
// broker has no others.
func (e *Engine) majorityNeeds(ctx context.Context, idle unwritten, copies shortcopy.Others) (*BrokerNeedsNode, map[string]bool, error) {
	level := map[[2]string]bool{}
	for reading := 1; ; reading++ {
		needs, running, err := e.brokerNeeds(ctx, level, idle, copies)
		if err != nil || needs == nil || reading == spareReadings ||
			len(needs.Behind)+needs.Moving+needs.Unanswered == 0 {
			return needs, running, err
		}
		select {
		case <-ctx.Done():
			return nil, nil, fmt.Errorf("engine: ask whether the fleet's broker can spare %s: %w", e.id, ctx.Err())
		case <-time.After(sparePause):
		}
	}
}

// brokerNeeds is one reading of it.
func (e *Engine) brokerNeeds(ctx context.Context, level map[[2]string]bool, idle unwritten, copies shortcopy.Others) (*BrokerNeedsNode, map[string]bool, error) {
	group, err := e.backends.broker.MetaGroup()
	switch {
	case errors.Is(err, jetstream.ErrNoMetaGroup):
		// A lone member, or a node that holds none of the fleet's copies.
		return nil, nil, nil
	case err != nil:
		return nil, nil, fmt.Errorf("engine: read which members the fleet's broker has: %w", err)
	}
	needs := &BrokerNeedsNode{Node: e.id}
	down, behind, still := map[string]bool{}, map[string]bool{}, map[string]bool{}
	missing := func(o others) {
		if o.enough() {
			return
		}
		for _, member := range o.down {
			down[member] = true
		}
		for _, member := range o.behind {
			behind[member] = true
		}
		for _, member := range o.stopped {
			still[member] = true
		}
		if len(o.stopped) > 0 {
			needs.StoppedStreams++
		}
		switch {
		case len(o.behind) > 0:
			needs.Streams++
		case o.moving && len(o.down) == 0:
			// NOT A STREAM WITH A COPY GONE FOR GOOD: nothing brings that one back.
			needs.Moving++
		}
	}
	// passes notes what kept as lone where o, how its copies stand, has a majority only with the
	// stopped members that this node doesn't wait for, and counts those as up.
	passes := func(kept string, o *others) {
		alone, waits := !o.enough(), []string(nil)
		for _, member := range o.stopped {
			if idle.any() || slices.ContainsFunc(copies.Fuller, func(fuller string) bool { return sameMember(fuller, member) }) {
				o.up++
			} else {
				waits = append(waits, member)
			}
		}
		if o.stopped = waits; alone && o.enough() {
			needs.lone = append(needs.lone, kept)
		}
	}
	voters := othersInGroup(group, copies.Unlisted)
	if passes(listOfStreams, &voters); idle.metadata {
		needs.lone = nil // It takes no change with this node either.
	}
	if !voters.enough() {
		needs.Unlisted, voters.stopped = slices.Sorted(slices.Values(voters.stopped)), nil
	}
	missing(voters)
	var streams []shortcopy.Stream
	if b, ok := e.backends.Queue.(copyComparer); ok {
		if streams, err = b.StreamCopies(ctx); err != nil {
			return nil, nil, fmt.Errorf("engine: read how the copies on the fleet's broker stand: %w", err)
		}
	}
	for _, s := range streams {
		if idle.streams[s.Name] {
			continue
		}
		o, said := othersOfStream(e.id, s, level, copies.Stopped[s.Name])
		if idle.metadata {
			if !said || s.Leader == "" {
				continue // It takes no writes with this node either.
			}
			o.moving = false // The move may be waiting for this node, which can't take it.
		}
		if !said {
			needs.Unanswered++
		}
		passes(s.Name, &o)
		missing(o)
	}
	needs.Down, needs.Behind = slices.Sorted(maps.Keys(down)), slices.Sorted(maps.Keys(behind))
	needs.Stopped = slices.Sorted(maps.Keys(still))
	needs.Unlisted = slices.DeleteFunc(needs.Unlisted, func(member string) bool { return still[member] }) // Said once.
	running := map[string]bool{}
	for _, p := range group.Peers {
		// By both, as the comparison calls one by its peer id where nobody told it the name.
		running[p.Name], running[p.Peer] = !p.Offline, !p.Offline
	}
	return needs, running, nil
}
