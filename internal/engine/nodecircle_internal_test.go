package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/nodestart"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// trio is three nodes that keep the stream S and their list of streams in three copies. What its
// brokers say follows from what has happened to each, and its engines judge their orders by that.
type trio struct {
	*toldFleet
	t *testing.T

	mu    sync.Mutex // held for what the engines read of nodes meanwhile
	nodes map[string]*trioNode
}

// trioNode is one of them.
type trioNode struct {
	id string
	// engine is the process that runs its engine, nil for none, and stands what stands in for it.
	engine *Engine
	stands *DownNode
	// broker is the process that runs its broker, empty for none. The others don't hear one that is
	// unheard, and one that was evicted is no member of theirs.
	broker           string
	unheard, evicted bool
	boots            int
	// begun is its engine's start being over, and tried how long that start has gone on, or how long ago
	// the last one failed that is tried again by itself.
	begun, again bool
	tried        time.Duration
	// list and copy are its broker writing its list of streams, or its copy of S, no more, and short is
	// that copy lacking messages.
	list, copy, short bool
	// goes is closed once the node, which was told to restart, may go down.
	goes chan struct{}
	// left is its having gone by an order, until its broker is up again.
	left bool
}

var trioIDs = []string{"node-a", "node-b", "node-c"}

//fixedwait:bubble
func newTrio(t *testing.T) *trio {
	f := &trio{toldFleet: newToldFleet(), t: t, nodes: map[string]*trioNode{}}
	for _, id := range trioIDs {
		f.nodes[id] = &trioNode{id: id}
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

// runs has id's next process begin, whose broker is up at once.
func (f *trio) runs(id string) {
	n := f.nodes[id]
	n.boots++
	boot := strconv.Itoa(n.boots)
	n.engine, n.stands, n.begun, n.again, n.tried, n.goes = nil, nil, false, false, 0, nil
	f.toldFleet.mu.Lock()
	delete(f.wentDown, id)
	f.toldFleet.mu.Unlock()
	f.is(func() {
		n.broker, n.unheard, n.evicted, n.left = id+":"+boot, false, false, false
		n.list, n.copy = false, false
		n.short = n.short && !f.wholeBeside(n)
	})
	e := f.node(f.t, id, boot, trioMember{&fakeMember{}, f, id})
	e.backends.Queue, e.backends.Coord = trioQueue{e.backends.Queue, f, id}, trioLeases{f.leases, f}
	n.engine = e
}

// ends has id's process end, by its own way down or not.
func (f *trio) ends(id string, orderly bool) {
	n := f.nodes[id]
	f.is(func() { n.broker = "" })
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
		Since: at, NextTry: at.Add(100 * time.Hour)}, awayTTL, nodestart.Beside(filepath.Join(f.t.TempDir(), "crewlet.db")), into(f.toldFleet).reach)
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

// wholeBeside is whether another node than n has a copy of S that lacks nothing, on a broker that
// runs and writes it. f.mu is held.
func (f *trio) wholeBeside(n *trioNode) bool {
	return slices.ContainsFunc(trioIDs, func(id string) bool {
		o := f.nodes[id]
		return o != n && o.broker != "" && !o.short && !o.copy
	})
}

// listStopped is whether a broker that runs no longer writes its list. f.mu is held.
func (f *trio) listStopped() bool {
	return slices.ContainsFunc(trioIDs, func(id string) bool { return f.nodes[id].broker != "" && f.nodes[id].list })
}

// trioStep is how long lies between two looks at what the nodes do by themselves.
const trioStep = 20 * time.Second

// runsFor lets d pass. A node that may go does, and is started again at once. While a list of streams is
// stopped no short copy is filled but by its own node's start, and no start is over: it fails after five
// minutes, and is tried again a minute later.
//
//fixedwait:bubble
func (f *trio) runsFor(d time.Duration) {
	f.t.Helper()
	for range max(1, int(d/trioStep)) {
		time.Sleep(min(d, trioStep))
		synctest.Wait()
		for _, id := range trioIDs {
			f.goesOn(f.nodes[id])
		}
		synctest.Wait()
	}
}

func (f *trio) goesOn(n *trioNode) {
	f.t.Helper()
	var blocked bool
	f.is(func() {
		if blocked = f.listStopped(); !blocked && n.short && f.wholeBeside(n) {
			n.short = false
		}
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
	case !n.begun && blocked && n.tried >= 5*time.Minute:
		f.ends(n.id, true)
		f.standsIn(n.id, false)
		n.again, n.tried = true, 0
		return
	case !n.begun && !blocked:
		n.engine.takeOrders(f.t.Context())
		n.begun = true
	}
	if _, told := f.goes(n.id); told && n.goes == nil {
		e, goes := n.engine, make(chan struct{})
		n.goes = goes
		go func() {
			defer close(goes)
			e.Drain(f.t.Context())
			e.AwaitSpared(f.t.Context())
		}()
		return
	}
	select {
	case <-n.goes:
	default:
		return
	}
	f.mayGo(n)
	f.ends(n.id, true)
	n.left = true
}

// mayGo fails the case where n, which nobody forced, goes down with another that was told to, takes the
// only whole copy with it, or ends the majority of a stream that its going doesn't mend.
func (f *trio) mayGo(n *trioNode) {
	f.t.Helper()
	up := 0
	for _, id := range trioIDs {
		o := f.nodes[id]
		if o == n {
			continue
		}
		if o.left {
			f.t.Errorf("%s and %s are both down", n.id, id)
		}
		if o.broker != "" {
			up++
		}
		if o.broker != "" && o.short && !n.short && !n.copy {
			f.t.Errorf("%s goes, whose copy holds what %s's lacks", n.id, id)
		}
		if o.evicted {
			up++ // The majority it leaves is no other than before.
		}
	}
	if up < 2 && !n.list && !n.copy {
		f.t.Errorf("%s goes, and leaves S with %d copies", n.id, up)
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

// trioQueue is what a node's broker says of the copies.
type trioQueue struct {
	queue.EventQueue
	f  *trio
	id string
}

func (q trioQueue) OthersLack(context.Context) (shortcopy.Others, error) {
	out := shortcopy.Others{Heard: map[string]string{}, Lacking: map[string][]string{}, Stopped: map[string][]string{}}
	q.f.is(func() {
		self := q.f.nodes[q.id]
		var fuller []string
		for _, id := range trioIDs {
			n := q.f.nodes[id]
			if n == self || n.broker == "" || n.unheard || n.evicted {
				continue
			}
			out.Heard[raftpeer.IDOf(id)] = n.broker
			if n.list {
				out.Unlisted = append(out.Unlisted, id)
			}
			if n.copy {
				out.Stopped["S"] = append(out.Stopped["S"], id)
			}
			if n.short && !self.short {
				out.Lacking["S"] = append(out.Lacking["S"], id)
			}
			if !n.short && !n.copy && self.short {
				fuller = append(fuller, id)
			}
		}
		if len(out.Unlisted) > 0 {
			out.Fuller = fuller
		}
	})
	return out, nil
}

func (q trioQueue) StreamCopies(context.Context) ([]shortcopy.Stream, error) {
	s := shortcopy.Stream{Name: "S", Replicas: len(trioIDs)}
	q.f.is(func() {
		for _, id := range trioIDs {
			n := q.f.nodes[id]
			switch {
			case n.evicted:
			case s.Leader == "" && n.broker != "" && !n.copy:
				s.Leader = id
			default:
				s.Peers = append(s.Peers, shortcopy.StreamPeer{Node: id, ID: raftpeer.IDOf(id), Current: n.broker != "" && !n.copy,
					Offline: n.broker == ""})
			}
		}
	})
	return []shortcopy.Stream{s}, nil
}

func (q trioQueue) StoppedWrites() (out []stoppedwrites.Stop) {
	q.f.is(func() {
		if q.f.nodes[q.id].list {
			out = append(out, stoppedwrites.Stop{Scope: stoppedwrites.Metadata})
		}
		if q.f.nodes[q.id].copy {
			out = append(out, stoppedwrites.Stop{Scope: stoppedwrites.Stream, Stream: "S"})
		}
	})
	return out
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
	down := func(f *trio, n *trioNode) { f.ends(n.id, false) }
	goneBy := func(f *trio, n *trioNode) {
		n.engine.away.put(ordered(n.id, "1", coord.AwayRestart))
		f.ends(n.id, true)
	}
	return []trioState{
		{name: "works"},
		{name: "works and isn't heard", becomes: unheard},
		{name: "is short", becomes: func(f *trio, n *trioNode) { f.is(func() { n.short = true }) }},
		{name: "writes its list no more", becomes: func(f *trio, n *trioNode) { f.is(func() { n.list = true }) }},
		{name: "writes its copy no more", becomes: func(f *trio, n *trioNode) { f.is(func() { n.copy = true }) }},
		{name: "waits", order: &restart},
		{name: "waits and isn't heard", order: &restart, becomes: unheard},
		{name: "waits, and is short", order: &restart, becomes: func(f *trio, n *trioNode) { f.is(func() { n.short = true }) }},
		{name: "is drained", order: &drain},
		{name: "is drained and isn't heard", order: &drain, becomes: unheard},
		{name: "is drained, and short", order: &drain, becomes: func(f *trio, n *trioNode) { f.is(func() { n.short = true }) }},
		{name: "went to restart, and nothing starts it", becomes: goneBy},
		{name: "starts", becomes: func(f *trio, n *trioNode) { goneBy(f, n); f.runs(n.id) }},
		{name: "starts and isn't heard", becomes: func(f *trio, n *trioNode) { goneBy(f, n); f.runs(n.id); unheard(f, n) }},
		{name: "starts, and is short", becomes: func(f *trio, n *trioNode) {
			goneBy(f, n)
			f.runs(n.id)
			f.is(func() { n.short = true })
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

// asks is what a person asks of n who goes by its alarms and by the list of nodes, false for nothing.
func (f *trio) asks(n *trioNode) (NodeOrder, bool) {
	says, on := f.says(f.t, n.id)
	drained := on && says.Reason == coord.AwayDrain
	switch {
	case n.stands != nil && says.State == coord.AwayFailed:
		return start, true
	case n.engine == nil || !n.begun || n.goes != nil:
		return NodeOrder{}, false
	}
	return restart, n.list || n.copy || drained || n.short && f.listStopped()
}

// told asks it, through another node where n has no engine to ask, and says whether it is taken.
func (f *trio) told(n *trioNode, order NodeOrder) (err error) {
	if n.stands == nil {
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

// sees has a person see to a node that no order moves, where a refusal names it or what another waits
// for does, and says whether somebody did.
func (f *trio) sees(to []string, refused map[string]error) bool {
	f.t.Helper()
	for _, id := range to {
		n := f.nodes[id]
		named := slices.ContainsFunc(to, func(asked string) bool {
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
// copy lacks anything, and every engine that runs works.
func (f *trio) over() bool {
	return !slices.ContainsFunc(trioIDs, func(id string) bool {
		n := f.nodes[id]
		_, away := f.says(f.t, id)
		return n.list || n.copy || n.short && n.broker != "" || n.engine != nil && (!n.begun || away) ||
			n.stands != nil && n.stands.Stays() == nil
	})
}

// NO TWO NODES WAIT FOR EACH OTHER FOR GOOD, whatever the other two do as one's broker no longer writes:
// some order that nobody forces is taken and brings the end nearer, or what refuses one names the node
// whose machine or network a person has to see to, or which somebody stopped. On the way there never are
// two down at once by an order, nor is the only whole copy, nor a majority that a restart doesn't mend.
//
// Two that both wait and are told so before are one state less: the second is refused while the first is
// away. How two of them can still hold each other is TestTwoThatWaitUnheardAreEndedByOneThatDoesNot.
//
// Mutation: hold a node whose own start alone fills its copy for one that can't get up; hold one that
// no longer writes for one that somebody drained; or say of a stopped node only that it doesn't run.
func TestNoTwoNodesWaitForEachOtherForGood(t *testing.T) {
	t.Parallel()
	for _, stopped := range []string{"list", "copy"} {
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
				t.Run(fmt.Sprintf("its %s/node-b %s/node-c %s", stopped, b.name, c.name), func(t *testing.T) {
					t.Parallel()
					synctest.Test(t, func(t *testing.T) { endsWithoutForce(t, stopped, b, c, asked) })
				})
			}
		}
	}
}

// endsWithoutForce brings node-b and node-c into their states, has node-a's broker stop writing what
// stopped says, and goes by what the nodes answer a person who asks them in the order of asked.
//
//fixedwait:bubble
func endsWithoutForce(t *testing.T, stopped string, b, c trioState, asked []string) {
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
	f.is(func() { f.nodes["node-a"].list, f.nodes["node-a"].copy = stopped == "list", stopped == "copy" })
	for _, id := range trioIDs[1:] {
		if s := states[id]; s.becomes != nil {
			s.becomes(f, f.nodes[id])
		}
	}
	var refused map[string]error
	// A START THAT FAILS AND IS TRIED AGAIN fills a copy meanwhile, so nothing is stuck before that is over.
	for still, round := 0, 0; still < 4 && round < 40; still, round = still+1, round+1 {
		f.runsFor(4 * time.Minute)
		if t.Failed() || f.over() {
			return
		}
		taken := false
		refused = map[string]error{}
		for _, id := range asked {
			order, asks := f.asks(f.nodes[id])
			if !asks {
				continue
			}
			if refused[id] = f.told(f.nodes[id], order); refused[id] == nil {
				taken = true
				break
			}
		}
		if taken || f.sees(asked, refused) {
			still = 0
		}
	}
	t.Errorf("asked in the order of %v, it never ends:", asked)
	for _, id := range asked {
		n := f.nodes[id]
		says, on := f.says(t, id)
		t.Errorf("%s: list %t, copy %t, short %t; away %t, %s for a %s, waits for %q; refused: %v", id, n.list, n.copy,
			n.short, on, says.State, says.Reason, says.Waits, refused[id])
	}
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
