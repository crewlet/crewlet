package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/words"
)

// WHETHER THE FLEET'S BROKER CAN SPARE THIS NODE, asked as a restart or a stop is ordered and right
// before the node goes (nodeorder.go; ADR-3395). What the broker keeps in three copies or more stops
// once a majority of them is down, so a node goes only while the others are one, and none of them lacks
// what its own holds: that one may lead then, and makes its own as short (internal/shortcopy).
//
// A MEMBER COUNTS ONLY WHERE THE PROCESS THAT RUNS IT RUNS ITS NODE'S ENGINE ([Engine.whereAll], and
// while a list of streams is stopped [Engine.whereHeard]): a node's broker answers well before its
// start is over, and goes where that fails. Where none ends before this node's, its broker counts.
//
// A MAJORITY IS WAITED FOR ONLY WHERE WAITING HELPS. A copy that this node no longer writes
// ([Engine.unwritten]) is mended by its next start alone. What is kept in one copy or two stops
// whichever goes: for seconds with a restart, and a node that stays down doesn't go (ADR-3625).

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
	// id for one nobody has heard from. Off are those that somebody stopped, so that nothing but
	// their start has them back.
	Down, Off []string
	// Aside are those whose engine runs on while their broker has switched its streams off: only
	// a restart of theirs brings their copies back.
	Aside []string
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
	// Short are the members whose copies lack messages this node's hold, ShortStreams how many streams
	// they lack them of, and ShortLikely that all of those drop what is acknowledged ([HoldsMore]).
	Short        []string
	ShortStreams int
	ShortLikely  bool
	// Filling are the members whose copies came into their streams' groups and weren't found whole since, and FillingStreams how
	// many streams those are of ([shortcopy.Others.Filling]).
	Filling        []string
	FillingStreams int
	// Unshown are the members whose copies of mailboxes haven't shown in the last minute that they hold all that this node's do, and
	// UnshownStreams how many mailboxes those are of ([shortcopy.Others.Unshown]).
	Unshown        []string
	UnshownStreams int
	// Untold are the members that hold a copy of one of those streams too and don't say whether that has
	// them, where the node would go if it did.
	Untold []string
	// Unproven are those that seem to have them, and would let the node go once they were compared a second time.
	Unproven []string
	// Settling are the members that hold a copy too and started a moment ago after a stop that wasn't
	// clean, so that nobody can tell yet whether that stays whole.
	Settling []shortcopy.Settling
	// Unanswered is how many streams couldn't say how their copies stand.
	Unanswered int
	// FewMembers says that the broker has one or two members, and FewCopies is how many streams
	// have one or two copies, this node's among them: none goes on without it, whoever else
	// runs. Only a node that would stay down is kept for those.
	FewMembers bool
	FewCopies  int

	// lone are the streams that have no majority without this node for a copy that isn't
	// written any more, which holds nobody here ([Engine.brokerSpares]). [listOfStreams] is one. mends
	// is whether it would go in spite of members that are missed ([spare]), and copies how the
	// others' compared then.
	lone   []string
	mends  bool
	copies *shortcopy.Others
	// filling is [shortcopy.Others.Filling] but for those that nobody fills before this node's restart.
	filling map[string][]string
}

// listOfStreams is what the metadata group keeps, among the streams a person is told of: without
// a majority no stream and no consumer is made or removed.
const listOfStreams = "the cluster's list of streams"

func (b *BrokerNeedsNode) Error() string {
	return fmt.Sprintf("engine: the fleet's broker can't do without %s now: %s", b.Node, b.Why())
}

// nothing reports whether the node may go.
func (b *BrokerNeedsNode) nothing() bool {
	return len(b.Down)+len(b.Off)+len(b.Aside)+len(b.Behind)+len(b.Stopped)+len(b.Unlisted)+len(b.Short)+len(b.Filling)+len(b.Unshown)+len(b.Settling) == 0 &&
		b.Moving == 0 && b.Unanswered == 0 && !b.TooFew()
}

// TooFew reports whether it is for the number of members or copies, which no waiting changes.
func (b *BrokerNeedsNode) TooFew() bool { return b.FewMembers || b.FewCopies > 0 }

// namesSaid is how many members a sentence names before it counts the rest: past
// three, whoever reads it has the fleet's own screen to look at.
const namesSaid = 3

// oneOr is one where it is said of one of them, and more where of several.
func oneOr(nodes []string, one, more string) string {
	if len(nodes) == 1 {
		return one
	}
	return more
}

// Why is what keeps the node, in a sentence's words.
func (b *BrokerNeedsNode) Why() string {
	var why []words.Said
	if len(b.Down) > 0 {
		why = append(why, words.Said(words.AndMore(b.Down, namesSaid)+oneOr(b.Down, " isn't", " aren't")+" running"))
	}
	if len(b.Off) > 0 {
		why = append(why, words.Said(words.AndMore(b.Off, namesSaid)+oneOr(b.Off, " is stopped and has", " are stopped and have")+
			" to be started first"))
	}
	if len(b.Aside) > 0 {
		why = append(why, words.Said("the "+oneOr(b.Aside, "broker of ", "brokers of ")+words.AndMore(b.Aside, namesSaid)+
			oneOr(b.Aside, " has its streams switched off until it restarts", " have their streams switched off until they restart")))
	}
	if len(b.Behind) > 0 {
		why = append(why, words.Said(fmt.Sprintf("%s %s still catching up on %s", words.AndMore(b.Behind, namesSaid),
			oneOr(b.Behind, "is", "are"), words.Count(b.Streams, "stream", "streams"))))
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
		copies, lack, seems, filled := "the copies of ", " lack messages", " seem to lack messages", "the short ones"
		if len(b.Short) == 1 && b.ShortStreams == 1 {
			copies, lack, seems, filled = "the copy of ", " lacks messages", " seems to lack messages", "the short one"
		}
		if b.ShortLikely {
			lack = seems
		}
		if len(b.Untold) > 0 {
			lack += " that " + words.AndMore(b.Untold, namesSaid) + oneOr(b.Untold, " doesn't say it holds", " don't say they hold")
		}
		if len(b.Unproven) > 0 {
			if len(b.Untold) > 0 {
				lack += " and"
			}
			lack += " that " + words.AndMore(b.Unproven, namesSaid) + oneOr(b.Unproven, " isn't known to hold until its copy was",
				" aren't known to hold until their copies were") + " compared a second time, which may need " + filled + " refilled first"
		}
		why = append(why, words.Said(copies+words.Count(b.ShortStreams, "stream", "streams")+" on "+
			words.AndMore(b.Short, namesSaid)+lack))
	}
	if len(b.Filling) > 0 {
		copies, are, found := "the copies of ", " are still being filled", ", or weren't found whole since"
		if len(b.Filling) == 1 && b.FillingStreams == 1 {
			copies, are, found = "the copy of ", " is still being filled", ", or wasn't found whole since"
		}
		why = append(why, words.Said(copies+words.Count(b.FillingStreams, "stream", "streams")+" on "+
			words.AndMore(b.Filling, namesSaid)+are+found))
	}
	if len(b.Unshown) > 0 {
		copies, have := "whether the copies of ", " have all its messages"
		if len(b.Unshown) == 1 && b.UnshownStreams == 1 {
			copies, have = "whether the copy of ", " has all its messages"
		}
		why = append(why, words.Said(copies+words.Count(b.UnshownStreams, "mailbox", "mailboxes")+" on "+
			words.AndMore(b.Unshown, namesSaid)+have+" isn't known yet"))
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
	if len(b.Settling) > 0 {
		why = append(why, words.Said(b.settling()))
	}
	return words.And(why)
}

// settling is the sentence about those that just started, and may still lose what a crash cost them. It names
// no crash: the last stop may have been a clean one, too soon after it.
func (b *BrokerNeedsNode) settling() string {
	var names []string
	longest, told := time.Duration(0), true
	for _, s := range b.Settling {
		names = append(names, s.Member)
		longest, told = max(longest, s.Up), told && s.Up > 0
	}
	is := " may still drop messages after " + oneOr(names, "its", "their") + " last start"
	if told {
		up := words.Count(int((longest+time.Second-1)/time.Second), "second", "seconds")
		is = oneOr(names, " started "+up+" ago", " started within the last "+up) + " and may still drop messages"
	}
	said := words.AndMore(names, namesSaid) + is + ", so it can't be told yet whether " + oneOr(names, "its", "their") + " copies are whole"
	for _, s := range b.Settling {
		if slices.Contains(b.KeepStarting(), s.Member) {
			said += fmt.Sprintf("; %q has now started %d times in a row, each time within ten minutes of the last", s.Member, s.Starts)
		}
	}
	return said
}

// KeepStarting is those of Settling that started like that at least twice in a row. Each start has everybody wait
// anew, so whoever is refused for such alone is offered a way past them.
func (b *BrokerNeedsNode) KeepStarting() []string {
	keep, _ := byStarts(b.Settling)
	return keep
}

// byStarts is those of settling that keep starting like that, and those that did for the first time in a row.
func byStarts(settling []shortcopy.Settling) (keep, first []string) {
	for _, s := range settling {
		if s.Starts > 1 {
			keep = append(keep, s.Member)
		} else {
			first = append(first, s.Member)
		}
	}
	return keep, first
}

// copied is how the sentence about the stopped members goes on where the store of one has to be
// copied before it starts. FORCE IS LEFT TO THAT NODE'S OWN REFUSAL, which knows whether to wait first ([HoldsMore.Early]).
func (b *BrokerNeedsNode) copied() string {
	first := slices.DeleteFunc(slices.Clone(b.Stopped), func(member string) bool { return !slices.Contains(b.CopyFirst, member) })
	if len(first) == 0 {
		return ""
	}
	return " (" + words.AndMore(first, namesSaid) + oneOr(first,
		" may hold the only whole copy of a stream, and what only it holds can be lost as soon as it starts: "+
			"copy its stream.store_dir while it runs, to be able to read that afterwards, and then restart it with crewlet fleet restart, "+
			"which says when to force it)",
		" may each hold the only whole copy of a stream, and what only one holds can be lost as soon as it starts: "+
			"copy the stream.store_dir of each while it runs, to be able to read that afterwards, and then restart it with crewlet fleet restart, "+
			"which says when to force it)")
}

// others is how the copies of one thing the broker keeps stand on the members
// beside this node.
type others struct {
	// size is how many copies it is kept in, this node's among them, and 0 where
	// this node holds none.
	size int
	// up is how many of the others run and are level, down, aside, behind and stopped name the
	// members whose copies aren't or are no longer written ([BrokerNeedsNode]), and moving is
	// whether one is on its way to a member.
	up                           int
	down, aside, behind, stopped []string
	moving                       bool
	// silent are those among up and behind that gave no answer, or not the whole of it, and
	// pending those among behind that the stream's leader is still to take in.
	silent, pending []string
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

// told is what is known of the other members beside how the broker finds their copies.
type told struct {
	shortcopy.Others
	// engines is the process that runs each node's engine, by the node's peer id.
	engines map[string]string
}

// copyOf is a copy on another member, as the broker finds it.
type copyOf struct {
	// member is what it is called, and peer its peer id.
	member, peer string
	// offline is whether the broker has lost the member, level whether the copy is, and pending
	// whether the stream's leader is still to take it in.
	offline, level, pending bool
}

// count takes in c. stopped are the members that no longer write theirs, and untold those that
// didn't say so of a copy they were asked for. One that has stepped aside is said to be so by
// itself alone: the others call it behind, or lost.
func (o *others) count(c copyOf, by told, stopped, untold []string) {
	among := func(members []string) bool {
		return slices.Contains(members, c.member) || slices.Contains(members, c.peer)
	}
	engine, runs := by.engines[c.peer]
	broker, answered := by.Heard[c.peer]
	switch {
	case runs && answered && broker == engine && slices.Contains(by.Aside, c.peer):
		o.aside = append(o.aside, c.member)
		return
	case c.offline || !runs || answered && broker != engine:
		o.down = append(o.down, c.member)
		return
	case among(stopped):
		o.stopped = append(o.stopped, c.member)
		return
	case c.level:
		o.up++
	default:
		o.behind = append(o.behind, c.member)
		if c.pending {
			o.pending = append(o.pending, c.member)
		}
	}
	if !answered || among(untold) {
		o.silent = append(o.silent, c.member)
	}
}

// othersInGroup is how the metadata group's other voters stand: by who is running and who still
// writes its list. Only the group's leader knows which of the others are level with it.
func othersInGroup(group jetstream.MetaGroup, by told) others {
	o, counted := others{size: len(group.Peers)}, false
	for _, p := range group.Peers {
		if p.Self {
			counted = true
			continue
		}
		o.count(copyOf{member: cmp.Or(p.Name, p.Peer), peer: p.Peer, offline: p.Offline, level: true}, by, by.Unlisted, nil)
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
// that is catching up is behind at every one. One that is no longer written is called behind
// from the next write on, and only its member's start ends that. Where those are too many the
// stream has no leader to say anything, and they are why.
func othersOfStream(self string, s shortcopy.Stream, by told, level map[[2]string]bool) (others, bool) {
	stopped := by.Stopped[s.Name]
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
		o.count(copyOf{member: s.Leader, peer: raftpeer.IDOf(s.Leader), level: true}, by, stopped, by.Untold)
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
		o.count(copyOf{member: member, peer: p.ID, offline: p.Offline, level: level[[2]string{s.Name, member}], pending: p.Pending}, by, stopped, by.Untold)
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

// spare is how the fleet's broker goes on without this node.
type spare struct {
	// lone is the streams that take no writes until the node is back.
	lone []string
	// mends is whether it goes in spite of members that the broker needs, for what only its own start
	// mends. Asked last of all ([Engine.leavesBroker]), they may keep it only for one that goes too.
	mends bool
}

// brokerSpares is how the fleet's broker goes on without this node, for the seconds that a
// restart takes or for as long as the node stays down, and loses nothing by it; and a
// [*BrokerNeedsNode] where it wouldn't. Any other error is a broker that couldn't be asked.
//
// ANOTHER NODE'S COPY THAT IS NO LONGER WRITTEN IS NONE OF A MAJORITY, as one that is down: its
// member confirms no write (internal/shortcopy). So that node goes first, and the cluster's list
// of streams counts as they do. A node that has such a copy itself doesn't wait for it, or two
// would wait for each other for ever: that leaves some lone. Nor does one whose copies only its own
// start fills wait for those that hold more ([shortcopy.Others.Fuller]), as they wait for it. And neither
// waits for one that lacks what a third holds whole ([shortcopy.Others.Elsewhere]), which may wait for it.
// ITS RESTART LOSES NOTHING: what it alone holds keeps it here, also in a copy that it no longer writes
// ([LastCopies]). ONE THAT STAYS DOWN mends nothing by going, and waits for all of them.
func (e *Engine) brokerSpares(ctx context.Context, stays bool) (spare, error) {
	idle := e.unwritten()
	if e.backends.broker == nil || idle.all && stays {
		return spare{}, nil
	}
	if idle.all { // It is none of a majority, so its own copies are all that can keep it.
		if last := e.askLastCopies(ctx); last != nil {
			return spare{}, last
		}
		return spare{}, nil
	}
	// BEFORE THE MAJORITY IS READ, whose word on who is running is then the later one: a
	// member that went down meanwhile is among those it finds down.
	var copies shortcopy.Others
	if b, ok := e.backends.Queue.(copyComparer); ok {
		var err error
		if copies, err = b.OthersLack(ctx); err != nil {
			return spare{}, fmt.Errorf("engine: compare the copies on the fleet's broker: %w", err)
		}
	}
	if last := e.lastCopies(copies.Last); last != nil && !stays {
		last.compared = &copies
		return spare{}, last
	}
	needs, silent, err := e.majorityNeeds(ctx, stays, idle, copies)
	if err != nil || needs == nil {
		return spare{}, err
	}
	needs.CopyFirst, needs.copies = copies.CopyFirst, &copies
	var elsewhere []string
	fills := !stays && (len(idle.streams) > 0 || len(copies.Fuller) > 0)
	if fills {
		elsewhere = copies.Elsewhere
	}
	short, streams := lackingBeside(idle, copies, elsewhere)
	needs.ShortLikely = likely(copies, streams)
	if needs.Short, needs.ShortStreams = short, len(streams); fills {
		needs.Untold, needs.Unproven = whoseOf(copies.Uncompared, streams), whoseOf(copies.Unproven, streams)
	}
	needs.Filling, needs.FillingStreams = whoseOf(needs.filling, slices.Collect(maps.Keys(needs.filling))), len(needs.filling)
	needs.Unshown, needs.UnshownStreams = whoseOf(copies.Unshown, slices.Collect(maps.Keys(copies.Unshown))), len(copies.Unshown)
	needs.Settling = copies.Settling
	if !needs.nothing() {
		return spare{}, needs
	}
	// What the copies of a member that is down hold is nobody's to read. One that runs and
	// says nothing has said no yes.
	if len(silent) > 0 {
		return spare{}, fmt.Errorf("engine: the broker on %s gave no answer, or not the whole of it", words.AndMore(silent, namesSaid))
	}
	return spare{lone: needs.lone, mends: needs.mends || len(elsewhere) > 0}, nil
}

// lackingBeside is the members whose copies lack messages of what this node writes, and the streams
// they lack them of, elsewhere left out.
func lackingBeside(idle unwritten, copies shortcopy.Others, elsewhere []string) (members, streams []string) {
	short := map[string]bool{}
	for stream, lack := range copies.Lacking {
		if idle.streams[stream] || slices.Contains(elsewhere, stream) {
			continue
		}
		streams = append(streams, stream)
		for _, member := range lack {
			short[member] = true
		}
	}
	return slices.Sorted(maps.Keys(short)), streams
}

// likely is whether streams, which other copies lack messages of, are all ones that drop what is acknowledged, so
// that this is likely and never sure ([shortcopy.Others.Likely]).
func likely(copies shortcopy.Others, streams []string) bool {
	return len(streams) > 0 && !slices.ContainsFunc(streams, func(stream string) bool { return !slices.Contains(copies.Likely, stream) })
}

// whoseOf is the members that copies, by stream, names for any of streams.
func whoseOf(copies map[string][]string, streams []string) []string {
	members := map[string]bool{}
	for _, stream := range streams {
		for _, member := range copies[stream] {
			members[member] = true
		}
	}
	return slices.Sorted(maps.Keys(members))
}

// HoldsMore is a refusal of a node whose copies hold messages that those of Lacking, other members,
// don't, or may hold some, where Lacking is empty: not every copy could be compared, or a third one holds
// them too. Forcing the node gets past the refusal, and may take away the only copy that has them.
//
// Likely is whether all of those streams drop what is acknowledged, so that they lack some is never sure ([likely]).
//
// FirstStart is the members that started after a crash a moment ago, and for the first time in a row. In a minute or
// two it can be told whether their copies lack messages, or they have started again. SO NOBODY IS OFFERED FORCE
// MEANWHILE, whatever the refusal is for.
type HoldsMore struct {
	Refusal    error
	Lacking    []string
	Likely     bool
	FirstStart []string
	// settling is FirstStart and those that started like that before, by this node's own word: it crosses to none.
	settling []shortcopy.Settling
	// Last is the copies that a restart, which is what was refused, would start again, nil for none.
	Last *LastCopies
}

func (h *HoldsMore) Error() string { return h.Refusal.Error() }

func (h *HoldsMore) Unwrap() error { return h.Refusal }

// Sure is whether copies are known to lack messages that this node's hold. Then forcing it is offered nowhere,
// though it is taken: its own may be the only ones.
func (h *HoldsMore) Sure() bool { return h != nil && len(h.Lacking) > 0 && !h.Likely }

// Early is whether that may turn out within a minute or two ([HoldsMore.FirstStart]). Then forcing isn't offered yet.
func (h *HoldsMore) Early() bool { return h != nil && len(h.FirstStart) > 0 }

// Way is hint, how a node gets past its [LastCopies], behind what comes before that: once it is forced, what the copies that it
// still writes hold alone can go with it too.
func (h *HoldsMore) Way(hint string) string {
	switch {
	case h.Early():
		return "ask again in a minute or two: until then it can't be told whether the copies on " + words.And(h.FirstStart) +
			" lack messages that its own hold"
	case h.Sure():
		return "wait until the copies on " + words.And(h.Lacking) + " lack no more messages that its own hold. If that doesn't end, " + hint
	}
	return hint
}

// MayLose is what is said to whoever has a node go in spite of what holds it, where its copies weren't
// all compared.
const MayLose = "which may lose messages that only its copies hold"

// besideItsCopies is refusal, for which this node doesn't go down for reason, as a [*HoldsMore] where it
// is one, whatever it is for: also one that nothing could be told for.
//
// A COPY THAT LACKS WHAT A THIRD HOLDS WHOLE isn't known to cost anything ([shortcopy.Others.Elsewhere]),
// but that third may go as well.
func (e *Engine) besideItsCopies(ctx context.Context, reason coord.AwayReason, refusal error) error {
	b, compares := e.backends.Queue.(copyComparer)
	if !compares || e.backends.broker == nil {
		return refusal
	}
	var copies shortcopy.Others
	more := &HoldsMore{Refusal: refusal}
	needs, isNeeds := errors.AsType[*BrokerNeedsNode](refusal)
	last, isLast := errors.AsType[*LastCopies](refusal)
	switch { // The first two compared a moment ago.
	case isNeeds && needs.copies != nil:
		copies = *needs.copies
	case isLast && last.compared != nil:
		copies = *last.compared
	default:
		var err error
		if copies, err = b.OthersLack(ctx); err != nil {
			if reason == coord.AwayRestart {
				more.Last = e.heardLastCopies()
			}
			return more
		}
	}
	more.settling = copies.Settling
	_, more.FirstStart = byStarts(copies.Settling)
	var streams []string
	if more.Lacking, streams = lackingBeside(e.unwritten(), copies, copies.Elsewhere); len(more.Lacking) > 0 {
		more.Likely = likely(copies, streams)
	}
	if reason == coord.AwayRestart {
		more.Last = e.lastCopies(copies.Last)
	}
	if len(more.Lacking)+len(copies.Uncompared)+len(copies.Unshown)+len(copies.Elsewhere) == 0 && more.Last == nil {
		return refusal
	}
	return more
}

// sameMember is whether a and b name one member, each by its name or its raft peer id.
func sameMember(a, b string) bool { return a == b || raftpeer.IDOf(a) == b || a == raftpeer.IDOf(b) }

// majorityNeeds is what the others lack to be a majority without this node, read again
// where a moment may bring it, and which of them are counted on and haven't answered in full.
// It is nil on a node whose broker has no others.
func (e *Engine) majorityNeeds(ctx context.Context, stays bool, idle unwritten, copies shortcopy.Others) (*BrokerNeedsNode, []string, error) {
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
	where := e.whereAll
	if idle.metadata || len(copies.Unlisted) > 0 {
		where = func(ctx context.Context) (fleetWhere, error) { return e.whereHeard(ctx, group, copies.Heard) }
	}
	all, err := where(ctx)
	if err != nil {
		return nil, nil, err
	}
	mends, fuller := idle, copies.Fuller
	if stays {
		mends, fuller = unwritten{}, nil // Its next start would, and may be weeks away.
	}
	by := told{Others: copies, engines: map[string]string{}}
	for node, at := range all.nodes {
		peer := raftpeer.IDOf(node)
		process, runs := at.engine()
		// ITS BROKER ALONE IS COUNTED ON where no engine starts before this node did ([Engine.holdsGoing]):
		// it is up for the seconds in which this one goes, or this one waits.
		if n, heard := at.entry(), copies.Heard[peer]; len(fuller) > 0 && n != nil && brokerUp(*n, heard) {
			process, runs = heard, true
		}
		if runs {
			by.engines[peer] = process
		}
	}
	needs := &BrokerNeedsNode{Node: e.id, filling: maps.Clone(copies.Filling)}
	down, aside, behind := map[string]bool{}, map[string]bool{}, map[string]bool{}
	still, silent := map[string]bool{}, map[string]bool{}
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
		for _, member := range o.stopped {
			still[member] = true
		}
		if len(o.stopped) > 0 {
			needs.StoppedStreams++
		}
		switch {
		case len(o.behind) > 0:
			needs.Streams++
		case o.moving && len(o.down)+len(o.aside) == 0:
			// NOT A STREAM WITH A COPY GONE FOR GOOD: nothing brings that one back.
			needs.Moving++
		}
	}
	// passes notes what kept as lone where o, how its copies stand, has a majority only with the
	// members that this node doesn't wait for, and counts those as up.
	passes := func(kept string, o *others) {
		alone, waits := !o.enough(), []string(nil)
		if mends.metadata {
			o.up, o.down = o.up+len(o.down), nil // None of them starts before this node has ([Engine.holdsGoing]).
		}
		for _, member := range o.stopped {
			if mends.any() || slices.ContainsFunc(fuller, func(holds string) bool { return sameMember(holds, member) }) {
				o.up++
			} else {
				waits = append(waits, member)
			}
		}
		if o.stopped = waits; alone && o.enough() {
			needs.lone, needs.mends = append(needs.lone, kept), true
		}
	}
	voters := othersInGroup(group, by)
	needs.FewMembers = stays && voters.few()
	if passes(listOfStreams, &voters); mends.metadata {
		needs.lone, needs.mends = nil, true // It takes no change with this node either.
	}
	if !voters.enough() {
		needs.Unlisted, voters.stopped = slices.Sorted(slices.Values(voters.stopped)), nil
	}
	if voters.sure() {
		voters.silent = nil // Its copies aren't compared, so the rest needn't answer.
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
		o, said := othersOfStream(e.id, s, by, level)
		if mends.metadata {
			if s.Leader == "" {
				delete(needs.filling, s.Name) // Nobody fills one of its copies.
			}
			if !said || s.Leader == "" {
				continue // It takes no writes with this node either.
			}
			// NOT WAITED FOR IS WHAT MAY NEED THIS NODE'S RESTART: a move, and a copy that a leader whose own
			// list stopped is still to take in. One that has joined catches up from the leader without
			// anybody's list, so that wait ends.
			o.moving = false
			if s.Leader == e.id || slices.ContainsFunc(copies.Unlisted, func(member string) bool { return sameMember(member, s.Leader) }) {
				o.down = append(o.down, o.pending...)
				o.behind = slices.DeleteFunc(o.behind, func(member string) bool { return slices.Contains(o.pending, member) })
				late := slices.DeleteFunc(slices.Clone(needs.filling[s.Name]), func(member string) bool {
					return slices.ContainsFunc(o.pending, func(taken string) bool { return sameMember(member, taken) })
				})
				if len(late) == 0 {
					delete(needs.filling, s.Name)
				} else {
					needs.filling[s.Name] = late
				}
			}
		}
		if !said {
			needs.Unanswered++
		}
		if stays && o.few() {
			needs.FewCopies++
		}
		passes(s.Name, &o)
		missing(o)
	}
	for node := range all.stopped {
		for member := range down {
			if sameMember(member, node) {
				needs.Off = append(needs.Off, member)
				delete(down, member)
			}
		}
	}
	slices.Sort(needs.Off)
	needs.Down, needs.Aside, needs.Behind = slices.Sorted(maps.Keys(down)), slices.Sorted(maps.Keys(aside)), slices.Sorted(maps.Keys(behind))
	needs.Stopped = slices.Sorted(maps.Keys(still))
	needs.Unlisted = slices.DeleteFunc(needs.Unlisted, func(member string) bool { return still[member] }) // Said once.
	return needs, slices.Sorted(maps.Keys(silent)), nil
}
