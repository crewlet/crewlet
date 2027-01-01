package engine

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/brokerleave"
	"github.com/crewlet/crewlet/internal/brokerleave/brokerleavetest"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// trio is three nodes that keep the streams S and Q and their list of streams in three copies. What its
// brokers say follows from what has happened to each, and its engines judge their orders by that.
type trio struct {
	*toldFleet
	t *testing.T
	// hub is what its brokers ask each other over, whether one may leave.
	hub brokerleavetest.Hub
	// stepsAside is whether a broker whose list stopped leaves by itself where the others spare it, and
	// forced how often a person had to force a node.
	stepsAside bool
	forced     int
	// began is when it did, and age how long ago an instant is, by the clock of the bubble that [newTrio] needs. The
	// engines call what reads it through interfaces, where the gate on fixed waits can't see that.
	began time.Time
	age   func(time.Time) time.Duration

	mu    sync.Mutex // held for what the engines read of nodes and looked meanwhile
	nodes map[string]*trioNode
	// looked is what the brokers know of the copies in doubt, look after look ([trio.looksAt]).
	looked map[trioLook]trioFound
}

// trioLook is whose copy of stream is held against beside's, and by which of the two.
type trioLook struct{ of, stream, beside, by string }

// trioFound is what those looks found: since when it looks whole, whether that proves it, and that it lacks
// messages, which holds until then.
type trioFound struct {
	since        time.Time
	whole, lacks bool
}

// THE SHARES OF LOOKS THAT ARE WRONG, of S, a mailbox: whole copies called short and short ones called whole by
// a look of ten seconds, 2 of 292 and none of 421, rounded up, and by what one answer takes (measured,
// internal/shortcopy's closeFor). Q is a log, and each look at it is right.
const (
	calledShort, calledWhole             = 0.01, 0.005
	calledShortAtOnce, calledWholeAtOnce = 0.02, 0.6
)

// draw is one drawn for what at this moment, alike in every run.
func (f *trio) draw(what trioLook) float64 {
	h := fnv.New64a()
	fmt.Fprint(h, what, f.age(f.began))
	return rand.New(rand.NewPCG(h.Sum64(), 1)).Float64() //nolint:gosec // alike in every run
}

// trioNode is one of them.
type trioNode struct {
	id string
	// engine is the process that runs its engine, nil for none, and stands what stands in for it.
	engine *Engine
	stands *DownNode
	// broker is the process that runs its broker, empty for none, and member that broker as it asks the
	// others and answers them. They don't hear one that is unheard, and one that was evicted is no member
	// of theirs.
	broker           string
	member           *brokerleave.Member
	unheard, evicted bool
	boots            int
	// asking is how often it asks the others just now whether it may leave: for an order, and to step aside.
	asking int
	// begun is its engine's start being over, and tried how long that start has gone on, or how long ago
	// the last one failed that is tried again by itself.
	begun, again bool
	tried        time.Duration
	// list is its broker writing its list of streams no more, and aside its having switched its streams
	// off since. copies is the streams whose copies it writes no more, and short those whose copies lack
	// messages.
	list, aside   bool
	copies, short map[string]bool
	// knew is, of each stream whose copy its broker writes no more, what it had found of the others' by then, which is all
	// it learns of them, and stood since when that is so ([trio.stops]).
	knew  map[string]map[string]trioJudged
	stood map[string]time.Time
	// doubts is which of those that it knew to be whole may have been cut down by a start since, and still is that they were
	// heard after its own stood still ([trio.startsAnew]). went is when its last process ended.
	doubts map[trioCopy]trioDoubt
	still  map[trioCopy]bool
	went   time.Time
	// few is those of short that lack a few letters of a mailbox, which not every look shows, as a crash costs
	// them. What a running copy loses is a file, which every one does. since is from when on each was short.
	few   map[string]bool
	since map[string]time.Time
	// behind is the streams that the others wrote on without it, and cut those of short whose copies a start cut down
	// to what a short leader held ([trio.takes]).
	behind, cut map[string]bool
	// untold is that nobody can tell that its copies are whole, though it is heard. Where wavers it comes
	// and goes, as on a broker that is written too much for a while. Else it is for good: whether one can be
	// like that isn't known.
	untold, wavers bool
	// afterCrash is whether its last process ended by a crash, or in order and with a copy that wasn't proven
	// whole since one, and recovers that this one began after that, at up, for the time starts in a row. cuts is
	// the streams whose copies a broker cuts seconds after such a start, each one anew until it was up for that
	// long, and which look whole until then.
	afterCrash, recovers bool
	up                   time.Time
	starts               int
	cuts                 map[string]bool
	// works is how long what the node has under way takes once it is told to go down, and goes is closed once
	// it may.
	works time.Duration
	goes  chan struct{}
	// left is its having been let go by an order, until its broker is up again. warned is the streams of its last whole
	// copies as somebody last forced it, who was told of those, and saw what its engine found as it last looked ([trio.looks]).
	left   bool
	warned map[string]bool
	saw    trioSaw
}

// trioSaw is what a node's engine could know of the node's own copies as it looked, which was at: those written no more that
// may be the last whole ones, and the streams of which one of those is the only whole one, each with who had its own cut.
type trioSaw struct {
	at   time.Time
	last []shortcopy.Last
	only map[string]string
}

// trioCopy is of's copy of stream, and trioDoubt whether that a start may have cut it down was looked into since: no wait
// tells more then.
type (
	trioCopy  struct{ stream, of string }
	trioDoubt struct{ told bool }
)

// writes is whether its broker runs and writes its copy of stream, and writesList its list of streams.
func (n *trioNode) writes(stream string) bool { return n.broker != "" && !n.aside && !n.copies[stream] }

func (n *trioNode) writesList() bool { return n.broker != "" && !n.aside && !n.list }

// lacks is whether its copy of stream lacks messages, shown or not yet.
func (n *trioNode) lacks(stream string) bool { return n.short[stream] || n.cuts[stream] }

var (
	trioIDs     = []string{"node-a", "node-b", "node-c"}
	trioStreams = []string{"S", "Q"}
)

//fixedwait:bubble
func newTrio(t *testing.T) *trio {
	f := &trio{toldFleet: newToldFleet(), t: t, nodes: map[string]*trioNode{}, looked: map[trioLook]trioFound{}, began: time.Now(), age: time.Since}
	f.hub.Reaches = func(from, _ string) (reaches bool) {
		f.is(func() { reaches = !f.nodes[from].unheard })
		return reaches
	}
	for _, id := range trioIDs {
		f.nodes[id] = &trioNode{id: id, copies: map[string]bool{}, short: map[string]bool{}, cuts: map[string]bool{},
			few: map[string]bool{}, since: map[string]time.Time{}, behind: map[string]bool{}, cut: map[string]bool{}, knew: map[string]map[string]trioJudged{}, stood: map[string]time.Time{}, doubts: map[trioCopy]trioDoubt{}, still: map[trioCopy]bool{}}
	}
	for _, id := range trioIDs {
		f.runs(id)
	}
	f.runsFor(time.Second)
	return f
}

// is changes what the nodes are like, or reads it, under what the engines read it by.
func (f *trio) is(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

// beside is every node but n.
func (f *trio) beside(n *trioNode) (others []*trioNode) {
	for _, id := range trioIDs {
		if f.nodes[id] != n {
			others = append(others, f.nodes[id])
		}
	}
	return others
}

// runs has id's next process begin, whose broker is up at once and fills what it is short of from one that
// is whole.
func (f *trio) runs(id string) {
	n := f.nodes[id]
	n.boots++
	boot := strconv.Itoa(n.boots)
	n.engine, n.stands, n.begun, n.again, n.tried, n.goes = nil, nil, false, false, 0, nil
	f.toldFleet.mu.Lock()
	delete(f.wentDown, id)
	f.toldFleet.mu.Unlock()
	member, err := brokerleave.Join(f.hub.Wire(id), id, raftpeer.IDOf(id), func() brokerleave.Own { return f.own(n) })
	if err != nil {
		f.t.Fatal(err)
	}
	f.is(func() {
		if n.recovers = n.afterCrash; !n.recovers {
			n.starts = 0
		} else if n.starts++; f.age(n.up) >= 10*time.Minute {
			n.starts = 1
		}
		n.broker, n.member, n.unheard, n.evicted, n.left, n.warned, n.up = id+":"+boot, member, false, false, false, nil, time.Now()
		f.startsAnew(n)
		f.takes(n)
		f.fills(n)
		for stream := range n.short {
			n.since[stream] = n.up // What it didn't know of as it stopped, it has to find anew.
		}
		// ITS OWN LOOKS BEGIN ANEW, and so do the others' at its copies, but for what lacked messages.
		maps.DeleteFunc(f.looked, func(at trioLook, found trioFound) bool { return at.by == id || at.of == id && !found.lacks })
	})
	e := f.node(f.t, id, boot, trioMember{&fakeMember{}, f, id})
	e.backends.Queue, e.backends.Coord = trioQueue{e.backends.Queue, f, id, member}, trioLeases{f.leases, f}
	draws := rand.New(rand.NewPCG(uint64(n.boots), uint64(slices.Index(trioIDs, id)))) //nolint:gosec // alike in every run
	e.orders.pause = func() time.Duration {
		return brokerleave.Pause(func(below time.Duration) time.Duration { return time.Duration(draws.Int64N(int64(below))) })
	}
	n.engine = e
}

// ends has id's process end, by its own way down or not.
func (f *trio) ends(id string, orderly bool) {
	n := f.nodes[id]
	n.member.Goes()
	n.member.Close()
	f.is(func() {
		n.afterCrash = !orderly || n.recovers && !f.proven(n)
		n.broker, n.list, n.aside = "", false, false
		clear(n.copies)
		n.went = time.Now()
		clear(n.knew)
		clear(n.stood)
		clear(n.doubts)
		clear(n.still)
	})
	if orderly {
		n.engine.leaveAway(f.t.Context())
	}
	n.engine.away.halt()
	n.engine.stopServingNodeOrders(f.t.Context())
	n.engine.node.Stop(f.t.Context())
	n.engine, n.begun, n.goes = nil, false, nil
}

// standsIn has a process answer for id in place of its engine: one that ada had stopped, or one
// whose engine failed.
func (f *trio) standsIn(id string, stopped bool) {
	n, at := f.nodes[id], time.Now().UTC()
	n.stands = newDownNode(id, id+":stand-in", id+":"+strconv.Itoa(n.boots), coord.NodeFailure{Error: "no such key", Version: "v1", Tries: 3,
		Since: at, NextTry: at.Add(100 * time.Hour)}, awayTTL, into(f.toldFleet).reach)
	if stopped {
		n.stands.stoppedBy(*whoStopped(ordered(id, "1", coord.AwayStop)))
	}
	n.stands.Start(f.t.Context())
	f.t.Cleanup(func() {
		if n.stands != nil {
			n.stands.Leave(context.WithoutCancel(f.t.Context()), false)
		}
	})
	startsWhenAsked(f.t, n.stands)
}

// own is what n's broker says of its copies to one that wants to leave.
func (f *trio) own(n *trioNode) (own brokerleave.Own) {
	f.is(func() {
		level := 0
		for _, o := range f.nodes {
			if !o.evicted {
				own.Voters++
			}
			if o.writesList() {
				level++
			}
		}
		own.Stopped = slices.Sorted(maps.Keys(n.copies))
		switch {
		case n.aside:
			own = brokerleave.Own{List: brokerleave.ListOff}
		case n.list:
			own.List = brokerleave.ListStopped
		case level*2 > own.Voters:
			own.List = brokerleave.ListLevel
		default:
			own.List = brokerleave.ListBehind
		}
	})
	return own
}

// needs is what has to go on without n's broker, which leaves on terms.
func (f *trio) needs(n *trioNode, terms brokerleave.Terms) brokerleave.Need {
	need := brokerleave.Need{Alone: terms == brokerleave.Alone, Voters: map[string]string{}}
	f.is(func() {
		need.Broken = n.list
		for _, o := range f.beside(n) {
			if !o.evicted {
				need.Voters[raftpeer.IDOf(o.id)] = o.id
			}
		}
		for _, stream := range trioStreams {
			if need.Alone || n.copies[stream] {
				continue
			}
			s := brokerleave.Stream{Name: stream, Copies: len(trioIDs)}
			for _, o := range f.beside(n) {
				switch shows := o.broker != "" && !o.unheard && !o.evicted && !o.aside; {
				case shows && n.list && f.judges(n, o, stream) == trioUntold:
					s.Uncompared = append(s.Uncompared, raftpeer.IDOf(o.id))
				case shows && (!n.list || f.judges(n, o, stream) != trioLacks):
					s.Whole = append(s.Whole, raftpeer.IDOf(o.id))
				}
			}
			need.Streams = append(need.Streams, s)
		}
	})
	return need
}

// stepAside has n's broker switch its streams off, as one does whose list stopped, where the others go on
// without it.
func (f *trio) stepAside(n *trioNode, member *brokerleave.Member) {
	defer f.asks(n)()
	if _, err := member.Ask(f.t.Context(), f.needs(n, brokerleave.Spared)); err != nil {
		return
	}
	f.is(func() {
		if n.member == member && n.broker != "" {
			n.list = false
			f.switchesOff(n)
		}
	})
}

// asks has n ask the others from now on, until over.
func (f *trio) asks(n *trioNode) (over func()) {
	f.is(func() { n.asking++ })
	return func() { f.is(func() { n.asking-- }) }
}

// nobodyAsks is whether none asks the others whether it may leave: what they were like as they were asked
// is what they still are as it goes.
func (f *trio) nobodyAsks() (none bool) {
	f.is(func() {
		none = !slices.ContainsFunc(trioIDs, func(id string) bool { return f.nodes[id].asking > 0 })
	})
	return none
}

// untilNobodyAsks lets the time pass in which somebody does. ONE THAT WAS LET GO AT THAT INSTANT IS JUDGED FIRST
// ([trio.keepsLast], [trio.mayGo]), before anything else befalls them, which it couldn't know of.
//
//fixedwait:bubble
func (f *trio) untilNobodyAsks() {
	for synctest.Wait(); !f.nobodyAsks(); synctest.Wait() {
		time.Sleep(time.Second)
	}
}

// wholeBeside is whether another node than n has a copy of stream that lacks nothing, on a broker that
// runs and writes it. f.mu is held.
func (f *trio) wholeBeside(n *trioNode, stream string) bool {
	return slices.ContainsFunc(f.beside(n), func(o *trioNode) bool { return o.writes(stream) && !o.lacks(stream) })
}

// stops has n's broker write its copy of stream no more. What n knows of the others' stays what it was. f.mu is held.
func (f *trio) stops(n *trioNode, stream string) {
	f.remembers(n, stream)
	n.copies[stream] = true
}

// switchesOff is stops for every stream at once, as a broker does whose list stopped. f.mu is held.
func (f *trio) switchesOff(n *trioNode) {
	for _, stream := range trioStreams {
		f.remembers(n, stream)
	}
	n.aside = true
}

// remembers keeps what n knows of the others' copies of stream, as it holds its own against them for the last time.
// A LOSS THAT WASN'T FOUND BY THEN is none that it knows of. f.mu is held.
func (f *trio) remembers(n *trioNode, stream string) {
	if n.knew[stream] != nil {
		return
	}
	n.knew[stream], n.stood[stream] = map[string]trioJudged{}, time.Now()
	for _, o := range f.beside(n) {
		knew := trioWhole
		switch found := f.looked[trioLook{o.id, stream, n.id, n.id}]; {
		case o.short[stream] && n.short[stream], o.untold, o.copies[stream], o.aside, o.recovers && !found.whole && !found.lacks:
			knew = trioUntold
		case found.lacks, o.short[stream] && !o.since[stream].IsZero():
			knew = trioLacks
		}
		n.knew[stream][o.id] = knew
	}
}

// lastOf is the copies that n's broker writes no more and that may be the last whole ones, by what it knew of the others'
// and by which of them are up and written now, as [shortcopy.Others.Last] has them. f.mu is held.
func (f *trio) lastOf(n *trioNode) (out []shortcopy.Last) {
	for _, stream := range trioStreams {
		if n.broker == "" || n.writes(stream) {
			continue
		}
		last, whole := shortcopy.Last{Stream: stream}, false
		for _, o := range f.beside(n) {
			knew, heard := n.knew[stream][o.id], o.broker != "" && !o.unheard
			switch {
			case o.evicted:
			case knew == trioLacks:
				last.Lacking = append(last.Lacking, o.id)
			case heard && o.writes(stream) && f.counts(n, o, stream):
				whole = true
			default:
				last.Untold = append(last.Untold, o.id)
				doubt, cut := n.doubts[trioCopy{stream, o.id}]
				switch {
				case heard && cut && !doubt.told && f.age(o.up) < 2*time.Minute:
					last.New = append(last.New, o.id)
				case !heard && f.counts(n, f.third(n, o), stream) && knew == trioWhole && !doubt.told, !heard && f.counts(n, o, stream) && n.still[trioCopy{stream, o.id}]:
					last.Down = append(last.Down, o.id)
				}
			}
		}
		if !whole && len(last.Lacking)+len(last.Untold) > 0 {
			out = append(out, last)
		}
	}
	return out
}

// looks keeps what n's engine can know as it reads what its broker says. f.mu is held, in one step with that reading.
func (f *trio) looks(n *trioNode) {
	n.saw = trioSaw{at: time.Now(), last: f.lastOf(n), only: map[string]string{}}
	for _, stream := range trioStreams {
		cut := slices.IndexFunc(f.beside(n), func(o *trioNode) bool { return o.cut[stream] })
		if !n.writes(stream) && !n.lacks(stream) && cut >= 0 && !f.wholeBeside(n, stream) {
			n.saw.only[stream] = f.beside(n)[cut].id
		}
	}
}

// third is the one beside n and o.
func (f *trio) third(n, o *trioNode) *trioNode {
	return f.nodes[trioIDs[slices.IndexFunc(trioIDs, func(id string) bool { return id != n.id && id != o.id })]]
}

// counts is whether o's copy of stream counts as whole for n, whose own stands still, or is none of the group's. f.mu is held.
func (f *trio) counts(n, o *trioNode, stream string) bool {
	_, doubt := n.doubts[trioCopy{stream, o.id}]
	return o.evicted || n.knew[stream][o.id] == trioWhole && !doubt
}

// startsAnew has the others doubt o's copies that they knew to be whole, now that it starts: after a crash, or where the third
// one's may be short, which can lead. After a crash they doubt the third one's too, had that started meanwhile. f.mu is held.
func (f *trio) startsAnew(o *trioNode) {
	for _, n := range f.beside(o) {
		third := f.third(n, o)
		for stream := range n.knew {
			if !f.counts(n, o, stream) || !o.recovers && f.counts(n, third, stream) {
				continue
			}
			if n.doubts[trioCopy{stream, o.id}] = (trioDoubt{}); f.counts(n, third, stream) && f.age(third.up) < f.age(o.went) {
				n.doubts[trioCopy{stream, third.id}] = trioDoubt{}
			}
		}
	}
}

// settles has the others look at what they doubt of o's copies, once those have caught up: a log's shows whether it holds what it
// did, and a mailbox's where nobody read a letter meanwhile. f.mu is held.
func (f *trio) settles(o *trioNode) {
	for _, n := range f.beside(o) {
		for stream := range n.knew {
			at := trioCopy{stream, o.id}
			if n.unheard || o.unheard || !o.writes(stream) {
				continue
			}
			n.still[at] = true
			doubt, is := n.doubts[at]
			if !is || doubt.told || o.behind[stream] || o.recovers && f.age(o.up) < time.Minute {
				continue
			}
			quiet := stream == "Q" || f.draw(trioLook{o.id, stream, "itself", n.id}) < 0.5
			switch {
			case !o.lacks(stream) && quiet:
				delete(n.doubts, at)
			case stream == "Q" && n.knew[stream][f.third(n, o).id] == trioLacks && o.lacks(stream):
				n.knew[stream][o.id] = trioLacks
				delete(n.doubts, at)
			default:
				n.doubts[at] = trioDoubt{told: true}
			}
		}
	}
}

// goesOn notes which streams the others write on without n. f.mu is held.
func (f *trio) goesOn(n *trioNode) {
	for _, stream := range trioStreams {
		written := 0
		for _, o := range f.beside(n) {
			if o.writes(stream) && !o.evicted {
				written++
			}
		}
		n.behind[stream] = n.behind[stream] || !n.writes(stream) && written > 1
	}
}

// takes has n's broker take on what it missed of each stream from whoever leads it now. A SHORT LEADER'S STATE CUTS ITS
// COPY DOWN TO THAT ONE'S, whole as it was before. Where a whole copy is written, that one leads. f.mu is held.
func (f *trio) takes(n *trioNode) {
	for _, stream := range trioStreams {
		leads := slices.IndexFunc(f.beside(n), func(o *trioNode) bool { return o.writes(stream) && !o.evicted && !o.behind[stream] })
		if !n.behind[stream] || !n.writes(stream) || leads < 0 {
			continue
		}
		if n.behind[stream] = false; !n.lacks(stream) && !f.wholeBeside(n, stream) {
			n.short[stream], n.cut[stream], n.since[stream] = true, true, time.Now()
			n.few[stream] = f.beside(n)[leads].few[stream]
		}
	}
}

// fills has n's broker fill each copy that lacks messages, and that was short for the minute it takes to be told of,
// from one that is whole. f.mu is held.
func (f *trio) fills(n *trioNode) {
	maps.DeleteFunc(n.short, func(stream string, _ bool) bool {
		fills := !n.copies[stream] && f.age(n.since[stream]) >= time.Minute && f.wholeBeside(n, stream)
		if fills {
			delete(n.cut, stream)
			delete(n.few, stream)
			delete(n.since, stream)
		}
		return fills
	})
}

// looksAt has the others look at n's copies, and n at its own beside theirs, where they are in doubt: after a
// crash, or found short. Two looks half a minute apart that find one whole prove it, with none between that finds
// it short. f.mu is held.
func (f *trio) looksAt(n *trioNode) {
	for _, o := range f.beside(n) {
		for _, stream := range trioStreams {
			if !n.writes(stream) || !o.writes(stream) || n.evicted || o.evicted {
				continue
			}
			for _, by := range []*trioNode{n, o} {
				at := trioLook{n.id, stream, o.id, by.id}
				found := f.looked[at]
				if !found.lacks && (!n.recovers || found.whole) || by == n && o.unheard || by == o && n.unheard {
					continue
				}
				short, drawn := n.short[stream] && !o.short[stream], f.draw(at)
				if stream == "S" && (short && n.few[stream] && drawn < calledWhole || !short && drawn < calledShort) {
					short = !short
				}
				switch {
				case short:
					found = trioFound{lacks: true}
				case n.untold: // No look can tell that it is whole. A log's lacks what the last one showed.
					found.lacks = found.lacks && stream == "S"
				case found.since.IsZero():
					found.since = time.Now()
				case f.age(found.since) >= 30*time.Second:
					found = trioFound{whole: true}
				}
				f.looked[at] = found
			}
		}
	}
}

// proven is whether n's own looks proved each of its copies whole beside every other member's. f.mu is held.
func (f *trio) proven(n *trioNode) bool {
	for _, o := range f.beside(n) {
		for _, stream := range trioStreams {
			if !o.evicted && !f.looked[trioLook{n.id, stream, o.id, n.id}].whole || n.short[stream] && f.age(n.since[stream]) >= time.Minute {
				return false
			}
		}
	}
	return true
}

// trioJudged is what an asking finds of a copy.
type trioJudged string

const (
	trioWhole  trioJudged = "whole"
	trioLacks  trioJudged = "lacks messages"
	trioUntold trioJudged = "can't be told"
)

// judges is what self says of o's copy of stream beside its own, as it is asked: by the looks where that is in
// doubt, and else by what one answer takes. WHAT THAT FINDS SHORT IS IN DOUBT from then on. f.mu is held.
func (f *trio) judges(self, o *trioNode, stream string) trioJudged {
	at := trioLook{o.id, stream, self.id, self.id}
	found, short := f.looked[at], o.short[stream] && !self.short[stream]
	switch {
	case found.lacks && self.short[stream]:
		return trioUntold
	case found.lacks:
		return trioLacks
	case o.recovers && !found.whole:
		return trioUntold
	}
	if drawn := f.draw(at); stream == "S" && (short && o.few[stream] && drawn < calledWholeAtOnce || !short && !self.short[stream] && drawn < calledShortAtOnce) {
		short = !short
	}
	switch {
	case short:
		f.looked[at] = trioFound{lacks: true}
		return trioLacks
	case o.untold:
		return trioUntold
	}
	return trioWhole
}

// listStopped is whether a broker that runs no longer writes its list. f.mu is held.
func (f *trio) listStopped() bool {
	return slices.ContainsFunc(trioIDs, func(id string) bool { return f.nodes[id].broker != "" && f.nodes[id].list })
}

// trioStep is how long lies between two looks at what the nodes do by themselves.
const trioStep = 20 * time.Second

// runsFor lets d pass. A node that may go does, and one that restarts is started again at once. While a
// list of streams is stopped no short copy is filled but by its own node's start, and no start is over: it
// fails after five minutes, and is tried again. That is a minute later here, where what runs an engine
// waits ten seconds the first time and up to five minutes in the end (internal/engineparent).
//
//fixedwait:bubble
func (f *trio) runsFor(d time.Duration) {
	f.t.Helper()
	for range max(1, int(d/trioStep)) {
		time.Sleep(min(d, trioStep))
		synctest.Wait()
		for _, id := range trioIDs {
			f.movesOn(f.nodes[id])
		}
		for _, id := range trioIDs {
			if n := f.nodes[id]; f.stepsAside && n.broker != "" && n.list {
				go f.stepAside(n, n.member)
			}
		}
		synctest.Wait()
	}
}

// movesOn has n do what it does by itself since the last look: start again, take its orders, or carry one out.
//
//fixedwait:bubble
func (f *trio) movesOn(n *trioNode) {
	f.t.Helper()
	var blocked bool
	f.is(func() {
		if len(n.cuts) > 0 && time.Since(n.up) >= 8*time.Second {
			maps.Copy(n.short, n.cuts)
			maps.Copy(n.few, n.cuts)
			clear(n.cuts)
		}
		for stream := range n.short {
			if n.since[stream].IsZero() {
				n.since[stream] = time.Now()
			}
		}
		f.goesOn(n)
		f.takes(n)
		f.settles(n)
		if n.wavers {
			n.untold = time.Now().Unix()%int64((30*time.Minute).Seconds()) < int64((10 * time.Minute).Seconds())
		}
		if blocked = f.listStopped(); !blocked && n.broker != "" && !n.aside {
			f.fills(n)
		}
		f.looksAt(n)
	})
	n.tried += trioStep
	switch {
	case n.stands != nil && !n.stands.asked.is() && n.again && n.tried >= time.Minute:
		n.stands.Leave(f.t.Context(), true)
		f.runs(n.id)
		return
	case n.stands != nil && n.stands.asked.is() || n.engine == nil && n.left:
		f.runs(n.id)
		return
	case n.engine == nil:
		return
	case !n.begun && blocked && n.tried >= 5*time.Minute && f.nobodyAsks():
		f.ends(n.id, true)
		f.standsIn(n.id, false)
		n.again, n.tried = true, 0
		return
	case !n.begun && !blocked:
		n.engine.takeOrders(f.t.Context())
		n.begun = true
	}
	if _, told := f.goes(n.id); told && n.goes == nil {
		e, works, goes := n.engine, n.works, make(chan struct{})
		n.goes = goes
		go func() {
			defer close(goes)
			select {
			case <-time.After(works):
			case <-f.t.Context().Done():
			}
			e.Drain(f.t.Context())
			e.AwaitSpared(f.t.Context())
			order := e.orders.goes.Load()
			if f.t.Context().Err() != nil || e.orders.stopped.is() {
				return
			}
			f.keepsLast(n, order.reason == coord.AwayStop)
			if !order.unjudged {
				f.mayGo(n, order.reason == coord.AwayStop)
			}
		}()
		return
	}
	select {
	case <-n.goes:
	default:
		return
	}
	stays, _ := f.goes(n.id)
	f.ends(n.id, true)
	f.is(func() { n.left = stays == nil })
	if stays != nil {
		f.standsIn(n.id, true)
	}
}

// keepsLast fails the case where n, which was just let go, starts copies again by itself that may be the last whole ones and
// that nobody forced it past, or stays down with such and whoever starts it isn't told.
//
// BY WHAT ITS ENGINE LAST SAW, not by what n is like now. Once the others let n go for its engine, its broker steps aside
// without asking them again ([brokerleave.Member.Ask]), at that same instant where it waited to ask: its copies stop then
// that were written each time the engine looked. That look is no older than a step of the nodes, which the askings fit in.
func (f *trio) keepsLast(n *trioNode, stays bool) {
	f.t.Helper()
	var last []shortcopy.Last
	f.is(func() {
		if ago := f.age(n.saw.at); ago >= trioStep {
			f.t.Errorf("%s goes by what it saw %v ago", n.id, ago)
		}
		last = slices.DeleteFunc(slices.Clone(n.saw.last), func(l shortcopy.Last) bool { return !stays && n.warned[l.Stream] })
		for stream, cut := range n.saw.only {
			if !stays && !n.warned[stream] && !slices.ContainsFunc(last, func(l shortcopy.Last) bool { return l.Stream == stream }) {
				f.t.Errorf("%s restarts with the only whole copy of %s, as if %s, whose start cut its own, had one", n.id, stream, cut)
			}
		}
	})
	if len(last) == 0 {
		return
	}
	if !stays {
		f.t.Errorf("%s restarts by itself with copies that may be the last whole ones: %+v", n.id, last)
		return
	}
	away, err := f.record.NodesAway(f.t.Context())
	if says, _ := away.Of(n.id); err != nil || says.LastCopies.Streams == 0 {
		f.t.Errorf("%s stops with copies that may be the last whole ones, and nobody is told (%v): %+v", n.id, err, last)
	}
}

// mayGo fails the case where n, which nobody forced and which was just let go, goes down with another
// that was told to, takes the only whole copy with it, or leaves what it writes itself with too few
// written copies: the list of streams, or a stream. One that comes back goes past those that only its
// own start mends, or that wait for it ([Engine.brokerSpares]), but not past one that switched its
// streams off and says so.
func (f *trio) mayGo(n *trioNode, stays bool) {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, o := range f.beside(n) {
		if o.left {
			f.t.Errorf("%s and %s are both down", n.id, o.id)
		}
	}
	if n.left = true; n.aside {
		return // It takes nothing of the broker's with it.
	}
	filled := !stays && f.listStopped() && len(n.short) > 0
	mends := filled || !stays && len(n.copies) > 0
	leaves := func(kept string, written func(*trioNode) bool, goesPast func(*trioNode) bool) {
		up := 0
		for _, o := range f.beside(n) {
			// The majority that one leaves which was evicted is no other than before.
			if written(o) || o.evicted || !stays && (!o.aside || o.unheard) && goesPast(o) {
				up++
			}
		}
		if up < 2 {
			f.t.Errorf("%s goes, and leaves %s with %d written copies", n.id, kept, up)
		}
	}
	// holdsMore is whether o holds what only n's own start fills it with.
	holdsMore := func(o *trioNode) bool {
		return filled && o.broker != "" && slices.ContainsFunc(trioStreams, func(stream string) bool {
			return n.short[stream] && !o.lacks(stream) && !o.copies[stream]
		})
	}
	// Two that are left of three have a majority of the list only together, whoever goes.
	if two := slices.ContainsFunc(f.beside(n), func(o *trioNode) bool { return o.evicted }); !n.list && !two {
		leaves("the list of streams", (*trioNode).writesList, func(o *trioNode) bool { return o.broker != "" && len(n.copies) > 0 || holdsMore(o) })
	}
	for _, stream := range trioStreams {
		if n.copies[stream] {
			continue
		}
		leaves(stream, func(o *trioNode) bool { return o.writes(stream) },
			func(o *trioNode) bool { return n.list || o.broker != "" && len(n.copies) > 0 || holdsMore(o) })
		for _, o := range f.beside(n) {
			if o.broker != "" && o.lacks(stream) && !o.copies[stream] && !n.lacks(stream) && (!mends || !f.wholeBeside(n, stream)) {
				f.t.Errorf("%s goes, whose copy of %s holds what %s's lacks", n.id, stream, o.id)
			}
		}
	}
}

// trioLeases can't be read while a list of streams is stopped.
type trioLeases struct {
	coord.Backend
	f *trio
}

func (l trioLeases) unread() (err error) {
	l.f.is(func() {
		if l.f.listStopped() {
			err = errStoreDown
		}
	})
	return err
}

func (l trioLeases) Get(ctx context.Context, resource string) (*coord.Lease, error) {
	if err := l.unread(); err != nil {
		return nil, err
	}
	return l.Backend.Get(ctx, resource)
}

func (l trioLeases) ListLive(ctx context.Context, class coord.Class) ([]coord.Lease, error) {
	if err := l.unread(); err != nil {
		return nil, err
	}
	return l.Backend.ListLive(ctx, class)
}

// trioMember is what a node's broker says of the cluster's members.
type trioMember struct {
	*fakeMember
	f  *trio
	id string
}

func (m trioMember) MetaGroup() (jetstream.MetaGroup, error) {
	var members []string
	m.f.is(func() {
		for _, id := range trioIDs {
			if !m.f.nodes[id].evicted {
				members = append(members, id)
			}
		}
	})
	group := groupOf(members...)
	m.f.is(func() {
		for i, p := range group.Peers {
			group.Peers[i].Self, group.Peers[i].Offline = p.Name == m.id, m.f.nodes[p.Name].broker == ""
		}
	})
	return group, nil
}

func (m trioMember) Heard(context.Context) (jetstream.MetaGroup, error) {
	group, err := m.MetaGroup()
	return ledBy(group), err
}

// trioQueue is what a node's broker says of the copies, and member that broker as it leaves the others.
//
// THE OTHERS WAIT FOR ONE THAT RECOVERS for two minutes, or until each copy is proven whole, whichever is first.
type trioQueue struct {
	queue.EventQueue
	f      *trio
	id     string
	member *brokerleave.Member
}

func (q trioQueue) OthersLack(context.Context) (shortcopy.Others, error) {
	out := shortcopy.Others{Heard: map[string]string{}, Lacking: map[string][]string{}, Stopped: map[string][]string{}, Uncompared: map[string][]string{}}
	q.f.is(func() {
		self := q.f.nodes[q.id]
		q.f.looks(self)
		untold := func(stream string, o *trioNode) {
			if !self.aside && !self.copies[stream] {
				out.Uncompared[stream] = append(out.Uncompared[stream], o.id)
			}
		}
		if self.list {
			out.Unlisted = append(out.Unlisted, q.id)
		}
		out.Last = q.f.lastOf(self)
		var fuller []string
		type pair struct{ of, stream string }
		judged := map[pair]trioJudged{}
		for _, o := range q.f.beside(self) {
			for _, stream := range trioStreams {
				if o.broker != "" && !o.unheard && !o.evicted && o.writes(stream) && self.writes(stream) {
					judged[pair{o.id, stream}] = q.f.judges(self, o, stream)
				}
			}
		}
		for _, o := range q.f.beside(self) {
			heard := o.broker != "" && !o.unheard && !o.evicted
			if !heard {
				for _, stream := range trioStreams {
					if !o.evicted {
						untold(stream, o)
					}
				}
				continue
			}
			out.Heard[raftpeer.IDOf(o.id)] = o.broker
			switch {
			case o.aside:
				out.Aside = append(out.Aside, raftpeer.IDOf(o.id))
			case o.list:
				out.Unlisted = append(out.Unlisted, o.id)
			}
			for _, stream := range trioStreams {
				switch {
				case self.aside: // It shows nothing to compare theirs with.
				case o.copies[stream] && !o.aside:
					out.Stopped[stream] = append(out.Stopped[stream], o.id)
				case self.copies[stream]:
				case o.aside:
					untold(stream, o)
				default:
					switch judged[pair{o.id, stream}] {
					case trioLacks:
						out.Lacking[stream] = append(out.Lacking[stream], o.id)
						if slices.ContainsFunc(q.f.beside(self), func(third *trioNode) bool {
							return !third.unheard && third.writes(stream) && judged[pair{third.id, stream}] == trioWhole && !third.short[stream]
						}) && !slices.Contains(out.Elsewhere, stream) {
							out.Elsewhere = append(out.Elsewhere, stream)
						}
					case trioUntold:
						untold(stream, o)
						if o.recovers && q.f.age(o.up) < 2*time.Minute && !slices.ContainsFunc(out.Settling, func(s shortcopy.Settling) bool { return s.Member == o.id }) {
							out.Settling = append(out.Settling, shortcopy.Settling{Member: o.id, Starts: o.starts})
						}
					}
					if self.short[stream] && !o.short[stream] {
						fuller = append(fuller, o.id)
					}
				}
			}
		}
		if len(out.Lacking["S"]) > 0 {
			out.Likely = []string{"S"}
		}
		if len(out.Unlisted) > 0 {
			out.Fuller = slices.Compact(fuller)
		}
	})
	return out, nil
}

func (q trioQueue) LastCopies() (last []shortcopy.Last) {
	q.f.is(func() {
		n := q.f.nodes[q.id]
		q.f.looks(n)
		last = q.f.lastOf(n)
	})
	return last
}

func (q trioQueue) StreamCopies(context.Context) (streams []shortcopy.Stream, _ error) {
	q.f.is(func() {
		for _, stream := range trioStreams {
			s := shortcopy.Stream{Name: stream, Replicas: len(trioIDs)}
			for _, id := range trioIDs {
				n := q.f.nodes[id]
				switch {
				case n.evicted:
				case s.Leader == "" && n.writes(stream):
					s.Leader = id
				default:
					s.Peers = append(s.Peers, shortcopy.StreamPeer{Node: id, ID: raftpeer.IDOf(id), Current: n.writes(stream), Offline: n.broker == ""})
				}
			}
			streams = append(streams, s)
		}
	})
	return streams, nil
}

func (q trioQueue) StoppedWrites() (out []stoppedwrites.Stop) {
	q.f.is(func() {
		n := q.f.nodes[q.id]
		q.f.looks(n)
		if n.aside {
			out = append(out, stoppedwrites.Stop{Scope: stoppedwrites.Broker})
			return
		}
		if n.list {
			out = append(out, stoppedwrites.Stop{Scope: stoppedwrites.Metadata})
		}
		for _, stream := range slices.Sorted(maps.Keys(n.copies)) {
			out = append(out, stoppedwrites.Stop{Scope: stoppedwrites.Stream, Stream: stream})
		}
	})
	return out
}

func (q trioQueue) SteppedAside() (is jetstream.StepAside) {
	q.f.is(func() { is.Off = q.f.nodes[q.id].aside })
	return is
}

// LeaveCluster asks by the rule itself, as [jetstream.Queue.LeaveCluster] does.
func (q trioQueue) LeaveCluster(ctx context.Context, terms brokerleave.Terms) (func(), error) {
	need := q.f.needs(q.f.nodes[q.id], terms)
	if terms == brokerleave.Unasked || q.SteppedAside().Off || len(need.Voters) < 2 {
		return q.member.Goes().Back, nil
	}
	defer q.f.asks(q.f.nodes[q.id])()
	leave, err := q.member.Ask(ctx, need)
	if err != nil {
		return nil, err
	}
	return leave.Back, nil
}

// trioState is one a node may be in as another's broker stops writing. order is what it was told while
// all was well, and becomes what has happened to it since.
type trioState struct {
	name    string
	order   *NodeOrder
	becomes func(f *trio, n *trioNode)
}

// trioStates is every one of them. That its broker isn't heard is one for each state in which it runs.
func trioStates() []trioState {
	unheard := func(f *trio, n *trioNode) { f.is(func() { n.unheard = true }) }
	short := func(f *trio, n *trioNode) { f.is(func() { n.short["S"] = true }) }
	down := func(f *trio, n *trioNode) { f.ends(n.id, false) }
	goneBy := func(f *trio, n *trioNode) {
		n.engine.away.put(ordered(n.id, "1", coord.AwayRestart))
		f.ends(n.id, true)
	}
	return []trioState{
		{name: "works"},
		{name: "works and isn't heard", becomes: unheard},
		{name: "is short", becomes: short},
		{name: "works, and its copies can't be compared", becomes: func(f *trio, n *trioNode) { f.is(func() { n.untold, n.wavers = true, true }) }},
		{name: "works, and its copies can never be compared", becomes: func(f *trio, n *trioNode) { f.is(func() { n.untold = true }) }},
		{name: "writes its list no more", becomes: func(f *trio, n *trioNode) { f.is(func() { n.list = true }) }},
		{name: "writes its copy no more", becomes: func(f *trio, n *trioNode) { f.is(func() { f.stops(n, "S") }) }},
		// The third of a circle: node-a's copy of S, this one's list, and another that is short of S.
		{name: "writes its list no more, and is short of Q", becomes: func(f *trio, n *trioNode) {
			f.is(func() { n.list, n.short["Q"] = true, true })
		}},
		{name: "has switched its streams off", becomes: func(f *trio, n *trioNode) {
			n.member.Goes()
			f.is(func() { f.switchesOff(n) })
		}},
		{name: "waits", order: &restart},
		{name: "waits and isn't heard", order: &restart, becomes: unheard},
		{name: "waits, and is short", order: &restart, becomes: short},
		{name: "waits, and writes its copy no more", order: &restart, becomes: func(f *trio, n *trioNode) { f.is(func() { f.stops(n, "S") }) }},
		{name: "is drained", order: &drain},
		{name: "is drained and isn't heard", order: &drain, becomes: unheard},
		{name: "is drained, and short", order: &drain, becomes: short},
		{name: "went to restart, and nothing starts it", becomes: goneBy},
		{name: "starts", becomes: func(f *trio, n *trioNode) { goneBy(f, n); f.runs(n.id) }},
		{name: "starts and isn't heard", becomes: func(f *trio, n *trioNode) { goneBy(f, n); f.runs(n.id); unheard(f, n) }},
		{name: "starts, and is short", becomes: func(f *trio, n *trioNode) {
			goneBy(f, n)
			f.runs(n.id)
			short(f, n)
		}},
		{name: "came back from a crash, and its copy is cut soon", becomes: func(f *trio, n *trioNode) {
			down(f, n)
			f.runs(n.id)
			f.is(func() { n.cuts["S"] = true })
		}},
		{name: "failed", becomes: func(f *trio, n *trioNode) { down(f, n); f.standsIn(n.id, false) }},
		{name: "failed, and its broker is heard", becomes: func(f *trio, n *trioNode) {
			down(f, n)
			f.standsIn(n.id, false)
			f.is(func() { n.broker = n.id + ":try" })
		}},
		{name: "is stopped", becomes: func(f *trio, n *trioNode) { down(f, n); f.standsIn(n.id, true) }},
		{name: "went without a word", becomes: down},
		{name: "was evicted", becomes: func(f *trio, n *trioNode) { down(f, n); f.is(func() { n.evicted = true }) }},
	}
}

// orderFor is what a person asks of n who goes by its alarms and by the list of nodes, false for nothing.
func (f *trio) orderFor(n *trioNode) (NodeOrder, bool) {
	says, on := f.says(f.t, n.id)
	drained := on && says.Reason == coord.AwayDrain
	mends := n.list || n.aside || len(n.copies) > 0 || len(n.short) > 0 && f.listStopped()
	switch {
	case n.stands != nil && says.State == coord.AwayFailed:
		return start, true
	case n.engine == nil || !n.begun:
		return NodeOrder{}, false
	case n.goes != nil:
		// It is to stay down, and others are held until it was restarted.
		return restart, says.State == coord.AwayWaiting && says.Reason == coord.AwayStop && mends
	}
	return restart, mends || drained
}

// told asks it, through another node where n has no engine to ask, and says whether it is taken.
func (f *trio) told(n *trioNode, order NodeOrder) (err error) {
	if n.stands == nil {
		if order.Force && order.Op == NodeRestart {
			f.is(func() {
				n.warned = map[string]bool{}
				for _, l := range f.lastOf(n) {
					n.warned[l.Stream] = true
				}
			})
		}
		_, err = n.engine.orderSelf(f.t.Context(), order, n.id)
		return err
	}
	for _, id := range trioIDs {
		if through := f.nodes[id]; through.begun {
			_, err = through.engine.FleetNodes().Order(f.t.Context(), n.id, order)
			return err
		}
	}
	return errors.New("no node is there to ask")
}

// saves has a person do what a node says whose copies may be the last whole ones, which holds it as held, and says whether
// they did: copy its store while it runs, and then force its restart. A NODE THAT IS DOWN AND COULD STILL TELL is started
// first ([trio.sees]), and one that has only just come back is waited for.
func (f *trio) saves(n *trioNode, held string) bool {
	f.t.Helper()
	var last []shortcopy.Last
	f.is(func() { last = f.lastOf(n) })
	if !strings.Contains(held, "the last whole one") || slices.ContainsFunc(last, func(l shortcopy.Last) bool { return len(l.Down)+len(l.New) > 0 }) {
		return false
	}
	order := restart
	order.Force = true
	if err := f.told(n, order); err != nil {
		f.t.Errorf("%s is forced once its store is copied, and answers %v", n.id, err)
	}
	return true
}

// sees has a person see to a node that no order moves, where a refusal names it or what another waits
// for does, or where it waits itself for the others' answers, and says whether somebody did.
func (f *trio) sees(to []string, refused map[string]error) bool {
	f.t.Helper()
	for _, id := range to {
		n := f.nodes[id]
		itself, _ := f.says(f.t, id)
		named := n.unheard && strings.Contains(itself.Waits, "gave no answer") || slices.ContainsFunc(to, func(asked string) bool {
			says, _ := f.says(f.t, asked)
			return asked != id && (strings.Contains(says.Waits, id) || refused[asked] != nil && strings.Contains(refused[asked].Error(), id))
		})
		switch {
		case !named:
		case n.stands != nil && n.stands.Stays() != nil:
			if err := f.told(n, start); err != nil {
				f.t.Errorf("%s is stopped, and its start is refused: %v", id, err)
			}
			return true
		case n.engine == nil && n.stands == nil:
			f.runs(id)
			return true
		case n.unheard:
			f.is(func() { n.unheard = false })
			return true
		}
	}
	return false
}

// over reports whether nothing is left that somebody would see to: every broker that runs writes, no
// copy lacks what another that runs holds, and every engine that runs works.
func (f *trio) over() bool {
	return !slices.ContainsFunc(trioIDs, func(id string) bool {
		n := f.nodes[id]
		_, away := f.says(f.t, id)
		return n.list || n.aside || len(n.copies) > 0 || n.engine != nil && (!n.begun || away) || n.stands != nil && n.stands.Stays() == nil ||
			n.broker != "" && slices.ContainsFunc(trioStreams, func(stream string) bool { return n.short[stream] && f.wholeBeside(n, stream) })
	})
}

// apart reports whether two that are left of three each hold alone what the other lacks, while no short
// copy is filled but by its own node's start: whichever goes, the other would lead a stream with less.
func (f *trio) apart() bool {
	alone := func(n *trioNode) bool {
		return slices.ContainsFunc(trioStreams, func(stream string) bool {
			return n.writes(stream) && !n.short[stream] && slices.ContainsFunc(f.beside(n), func(o *trioNode) bool { return o.short[stream] })
		})
	}
	var left, hold int
	for _, id := range trioIDs {
		if n := f.nodes[id]; !n.evicted {
			left++
			if alone(n) {
				hold++
			}
		}
	}
	return f.listStopped() && left == 2 && hold == 2
}

// NO TWO NODES WAIT FOR EACH OTHER FOR GOOD where copies can be compared at times, whatever the other two do
// as one's broker writes no more: an order that nobody forces is taken and brings the end nearer, or a refusal
// names the node to see to. On the way there never are two down at once by an order, nor is the only whole
// copy, nor a majority a restart doesn't mend. WHERE THE COPIES OF ONE NEVER CAN BE, 100 of the 2,728 pairs
// do until a person forces a node ([trio.forces]). Of two that both wait and are told so, the second is
// refused while the first is away: TestTwoThatWaitUnheardAreEndedByOneThatDoesNot has how they still can.
//
// Mutation: hold a node whose own start alone fills its copy for one that can't get up, or for one that
// lacks what a third holds whole; hold one that no longer writes for one that somebody drained; say of a
// stopped node only that it doesn't run; ask for a majority for one that goes for its own mend; go past
// one that has switched its streams off; or have the others go on taking a copy for whole after its node's
// start, which 10 pairs show.
func TestNoTwoNodesWaitForEachOtherForGood(t *testing.T) {
	t.Parallel()
	// AS THE OTHERS ARE BY THEN, a node knows of their copies when its own stops.
	const last = "its copy, after the others were seen"
	for name, happens := range map[string]func(f *trio, a *trioNode){
		last:       func(f *trio, a *trioNode) { f.stops(a, "S") },
		"its list": func(_ *trio, a *trioNode) { a.list = true },
		"its copy": func(f *trio, a *trioNode) { f.stops(a, "S") },
		// Where another is short of S, each of the two holds what the other lacks.
		"its list, short of Q":                       func(_ *trio, a *trioNode) { a.list, a.short["Q"] = true, true },
		"its list, and its copies can't be compared": func(_ *trio, a *trioNode) { a.list, a.untold, a.wavers = true, true, true },
		"its list, short of Q, and its copies can't be compared": func(_ *trio, a *trioNode) {
			a.list, a.short["Q"], a.untold, a.wavers = true, true, true, true
		},
		"its list, and its copies can never be compared": func(_ *trio, a *trioNode) { a.list, a.untold = true, true },
		"its list, which it steps aside for": func(f *trio, a *trioNode) {
			f.stepsAside, a.list = true, true
		},
	} {
		for i, b := range trioStates() {
			for j, c := range trioStates()[i:] {
				if b.order == &restart && c.order == &restart {
					continue
				}
				// Whom a person asks first is one of two ways round, and every state meets both.
				asked := trioIDs
				if j%2 == 1 {
					asked = []string{"node-c", "node-b", "node-a"}
				}
				t.Run(fmt.Sprintf("%s/node-b %s/node-c %s", name, b.name, c.name), func(t *testing.T) {
					t.Parallel()
					synctest.Test(t, func(t *testing.T) { endsWithoutForce(t, happens, name == last, b, c, asked) })
				})
			}
		}
	}
}

// endsWithoutForce brings node-b and node-c into their states, has happens befall node-a's broker, before that or once
// it has seen them so where last, and goes by what the nodes answer a person who asks them in the order of asked.
//
//fixedwait:bubble
func endsWithoutForce(t *testing.T, happens func(f *trio, a *trioNode), last bool, b, c trioState, asked []string) {
	f := newTrio(t)
	states := map[string]trioState{"node-b": b, "node-c": c}
	// WHO WAITS WAS TOLD FIRST, with nobody away.
	for _, op := range []*NodeOrder{&restart, &drain} {
		for id, s := range states {
			if s.order == op {
				order := *op
				order.Force = op == &drain // Beside another that is away already.
				if err := f.told(f.nodes[id], order); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	if !last {
		f.is(func() { happens(f, f.nodes["node-a"]) })
	}
	for _, id := range trioIDs[1:] {
		if s := states[id]; s.becomes != nil {
			s.becomes(f, f.nodes[id])
		}
	}
	if last {
		f.runsFor(trioStep)
		f.untilNobodyAsks()
		f.is(func() { happens(f, f.nodes["node-a"]) })
	}
	f.isSeenTo(asked)
}

// isSeenTo has a person see to the nodes, whom they ask in the order of asked, until nothing is left to
// see to, and fails the case where that never ends.
//
//fixedwait:bubble
func (f *trio) isSeenTo(asked []string) {
	f.t.Helper()
	var refused map[string]error
	asks := func() (taken bool) {
		refused = map[string]error{}
		for _, id := range asked {
			n := f.nodes[id]
			says, _ := f.says(f.t, id)
			held := says.Waits
			if order, asks := f.orderFor(n); asks {
				if refused[id] = f.told(n, order); refused[id] == nil {
					return true
				}
				held = refused[id].Error()
			}
			if f.saves(n, held) {
				return true
			}
		}
		return false
	}
	// A START THAT FAILS AND IS TRIED AGAIN fills a copy meanwhile, so nothing is stuck before that is over.
	for still, round := 0, 0; round < 40; still, round = still+1, round+1 {
		// THE START OF A NODE THAT FAILED IS TAKEN EACH TIME, and brings nothing nearer while a list is stopped: so
		// a person's patience ends after some rounds too.
		if still == 4 || round%10 == 9 {
			moves, early := f.forces(asked, refused)
			// WHO IS TOLD THAT A MINUTE OR TWO WILL TELL ASKS AGAIN: the first starts of the two others take four at most.
			for again := 0; early && again < 5; again++ {
				if f.runsFor(time.Minute); f.over() {
					return
				}
				if moves = asks(); moves {
					break
				}
				moves, early = f.forces(asked, refused)
			}
			if moves {
				still = 0
			}
		}
		if still == 4 {
			break
		}
		f.runsFor(4 * time.Minute)
		if f.t.Failed() || f.over() {
			return
		}
		if asks() || f.sees(asked, refused) {
			still = 0
		}
	}
	if f.apart() {
		return // Nobody can order this without what may cost messages, which the refusals say.
	}
	f.t.Errorf("asked in the order of %v, it never ends:", asked)
	for _, id := range asked {
		n := f.nodes[id]
		says, on := f.says(f.t, id)
		f.t.Errorf("%s: list %t, aside %t, copies %v, short of %v; away %t, %s for a %s, waits for %q; refused: %v", id, n.list, n.aside,
			n.copies, n.short, on, says.State, says.Reason, says.Waits, refused[id])
	}
}

// forces has a person force a node, where the copies of one can never be compared, and says whether there was
// one to force: one that it is offered for, which is none that another's copy is known to lack messages of, nor one that
// no longer writes what may be the last whole copy, whose store is copied before ([trio.saves]). early is that it is offered
// for none yet, since somebody is on a first start.
func (f *trio) forces(asked []string, refused map[string]error) (forced, early bool) {
	f.t.Helper()
	if !slices.ContainsFunc(trioIDs, func(id string) bool { return f.nodes[id].untold && !f.nodes[id].wavers }) {
		return false, false
	}
	for _, id := range asked {
		n := f.nodes[id]
		says, _ := f.says(f.t, id)
		held := refused[id]
		if held == nil && says.Waits != "" {
			held = errors.New(says.Waits)
		}
		if !n.begun || held == nil {
			continue
		}
		more, _ := errors.AsType[*HoldsMore](n.engine.besideItsCopies(f.t.Context(), coord.AwayRestart, held))
		if early = early || more.Early(); more.Early() || more.Sure() || more != nil && more.Last != nil {
			continue
		}
		order := restart
		order.Force = true
		if err := f.told(n, order); err != nil {
			f.t.Errorf("%s is forced, and answers %v", id, err)
		}
		f.forced++
		return true, false
	}
	return false, early
}

// ONE THAT WAITED SAYS THAT IT GOES BEFORE ANYTHING OF IT ENDS, whatever ends the wait: another node may go
// past one that only waits, and would be down with it for as long as its engine takes to end.
//
// Mutation: say it for one that claims its turn alone, or leave it to the next beat.
func TestANodeThatWaitsNoMoreSaysSoBeforeItGoes(t *testing.T) {
	t.Parallel()
	hurried, forced := restart, restart
	hurried.Now, forced.Force = true, true
	for name, ends := range map[string]func(t *testing.T, e *Engine){
		"told not to wait":        func(t *testing.T, e *Engine) { mustTake(t, e, hurried) },
		"forced":                  func(t *testing.T, e *Engine) { mustTake(t, e, forced) },
		"stopped by what runs it": func(_ *testing.T, e *Engine) { e.StopInstead() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newTrio(t)
				a, b := f.nodes["node-a"], f.nodes["node-b"]
				if err := f.told(a, restart); err != nil {
					t.Fatal(err)
				}
				f.is(func() { b.list = true })
				f.runsFor(time.Minute)
				if says, on := f.says(t, a.id); !on || says.State != coord.AwayWaiting {
					t.Fatalf("it says %+v of itself (%t), want that it waits", says, on)
				}
				// WHAT THE RECORD SAYS THE MOMENT THE WAIT IS OVER is all that holds another then.
				said := make(chan coord.AwayState, 1)
				go func() {
					<-a.goes
					away, err := f.record.NodesAway(t.Context())
					if err != nil {
						t.Error(err)
					}
					entry, _ := away.Of(a.id)
					said <- entry.State
				}()
				ends(t, a.engine)
				if state := <-said; state != coord.AwayDrained {
					t.Errorf("it goes, and is %s on the record", state)
				}
				if err := f.told(b, restart); !heldFor(err, a.id) {
					t.Errorf("another is told to go meanwhile and answers %v, want it held for the one that goes", err)
				}
			})
		})
	}
}

// TWO THAT WAIT, AND ARE WELL BY THEN, GO ONE AFTER THE OTHER: node-b waited for node-c's stopped list and
// node-a's short copy, node-a went past it for that copy and still drains, and meanwhile node-c crashes and is
// started by its machine. Both are well from then on, and nothing but the other's word holds either.
//
// Mutation: hold one that waits for another that only waits.
func TestTwoThatWaitedForWhatIsOverGoOneAfterTheOther(t *testing.T) {
	t.Parallel()
	for _, order := range []NodeOrder{restart, stop} {
		t.Run(string(order.Op), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newTrio(t)
				a, b, c := f.nodes["node-a"], f.nodes["node-b"], f.nodes["node-c"]
				if err := f.told(b, order); err != nil {
					t.Fatal(err)
				}
				f.is(func() { c.list, a.short["S"] = true, true })
				f.runsFor(time.Minute)
				a.works = 10 * time.Minute
				if err := f.told(a, restart); err != nil {
					t.Fatal(err)
				}
				f.runsFor(2 * time.Minute)
				f.ends(c.id, false)
				f.runsFor(time.Minute)
				f.runs(c.id)
				f.runsFor(time.Minute)
				drains, _ := f.says(t, a.id)
				waits, _ := f.says(t, b.id)
				if drains.State != coord.AwayDraining || waits.State != coord.AwayWaiting || a.short["S"] || !c.begun {
					t.Fatalf("node-a says %+v and node-b %+v, short %t, node-c back %t; want one draining, one waiting and all well", drains, waits, a.short["S"], c.begun)
				}
				f.isSeenTo(trioIDs)
				if a.boots != 2 {
					t.Errorf("node-a was started %d times, want it restarted", a.boots)
				}
			})
		})
	}
}

// A STOP THAT WAITED MAY GO BEFORE A RESTART THAT WAITS, whose broker runs on: where the rest has a majority of
// every copy with it, and else after it. The restart then waits until somebody has started the stopped node.
//
// Mutation: hold a stop that waited for one that only waits; or have it go whatever the waiting one still writes.
func TestAStopGoesBeforeARestartThatWaits(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		// copy is whether the waiting node no longer writes its copy of S, so that two write it only with the
		// one that is to stop.
		copy bool
	}{
		"with every copy written":               {},
		"but not where it would leave one copy": {copy: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newTrio(t)
				restarts, stops, c := f.nodes["node-a"], f.nodes["node-b"], f.nodes["node-c"]
				restarts.engine.orders.pause = func() time.Duration { return time.Hour } // So the stop asks first.
				if err := f.told(stops, stop); err != nil {
					t.Fatal(err)
				}
				f.is(func() { c.list, restarts.short["S"] = true, true })
				f.runsFor(time.Minute)
				restarts.works = 5 * time.Minute
				if err := f.told(restarts, restart); err != nil {
					t.Fatal(err)
				}
				f.ends(c.id, false)
				f.runsFor(6 * time.Minute) // Its copy is filled, and it waits for node-c to be back.
				for _, n := range []*trioNode{restarts, stops} {
					if says, _ := f.says(t, n.id); says.State != coord.AwayWaiting || len(n.short) > 0 {
						t.Fatalf("%s says %+v, short of %v; want both well and waiting", n.id, says, n.short)
					}
				}
				f.is(func() {
					if tc.copy {
						f.stops(restarts, "S")
					}
				})
				f.runs(c.id)
				f.runsFor(5 * time.Minute)
				// has is whether node-b was stopped, and what each of the two says.
				has := func() (stopped bool, node, other coord.NodeAway) {
					node, _ = f.says(t, stops.id)
					other, _ = f.says(t, restarts.id)
					return node.State == coord.AwayStopped, node, other
				}
				if stopped, node, other := has(); stopped == tc.copy || other.State != coord.AwayWaiting {
					t.Fatalf("node-b says %+v and node-a %+v; want node-b stopped: %t, and node-a to wait", node, other, !tc.copy)
				}
				f.runsFor(2 * time.Hour)
				if !tc.copy {
					if _, _, other := has(); restarts.boots != 1 || !strings.Contains(other.Waits, `"node-b" is stopped`) {
						t.Fatalf("node-a was started %d times and says %+v, want it to wait for node-b's start", restarts.boots, other)
					}
					if err := f.told(stops, start); err != nil {
						t.Fatal(err)
					}
					f.runsFor(2 * time.Hour)
				}
				if stopped, node, _ := has(); restarts.boots != 2 || stopped != tc.copy {
					t.Errorf("node-a was started %d times, and node-b says %+v; want it restarted, and node-b stopped: %t", restarts.boots, node, tc.copy)
				}
			})
		})
	}
}

// TWO THAT BOTH WAIT, EACH WITH A STOPPED LIST AND WITHOUT HEARING THE OTHER'S BROKER, are the one pair that
// hold each other for as long as both run: neither can tell whether the other goes on running. One that is
// told not to wait goes, and the other follows it once its broker is heard again.
//
// Mutation: go past one that waits unheard, or wait on for one that has gone.
func TestTwoThatWaitUnheardAreEndedByOneThatDoesNot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newTrio(t)
		a, b := f.nodes["node-a"], f.nodes["node-b"]
		for _, n := range []*trioNode{a, b} {
			if err := f.told(n, restart); err != nil {
				t.Fatal(err)
			}
			// The one whose list stopped goes past the other, which only waits for it.
			f.is(func() { b.list = true })
			if n == a {
				f.runsFor(time.Minute)
			}
		}
		f.is(func() { a.list, a.unheard, b.unheard = true, true, true })
		f.runsFor(5 * time.Hour)
		for _, n := range []*trioNode{a, b} {
			if says, _ := f.says(t, n.id); n.boots != 1 || says.State != coord.AwayWaiting {
				t.Fatalf("%s was started %d times and says %+v, want both to wait", n.id, n.boots, says)
			}
		}
		hurried := restart
		hurried.Now = true
		if err := f.told(a, hurried); err != nil {
			t.Fatal(err)
		}
		f.runsFor(5 * time.Minute)
		if a.boots != 2 || b.boots != 2 || !f.over() {
			t.Errorf("node-a was started %d times and node-b %d times, and it is over: %t; want both back", a.boots, b.boots, f.over())
		}
	})
}
