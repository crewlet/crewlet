package placement

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Load is processor time and memory together: what a seat's runs use of a
// machine, or the room a node has for them.
type Load struct {
	// CPU is thousandths of a core.
	CPU int64

	// Memory is MiB.
	Memory int64
}

func (l Load) plus(o Load) Load  { return Load{CPU: l.CPU + o.CPU, Memory: l.Memory + o.Memory} }
func (l Load) minus(o Load) Load { return Load{CPU: l.CPU - o.CPU, Memory: l.Memory - o.Memory} }

// says reports whether l is a room a node says: some of both.
func (l Load) says() bool { return l.CPU > 0 && l.Memory > 0 }

// of is how full l leaves a node with that room: the more of the two shares,
// because a node short of either starts no further run. One division each, over
// whole numbers added up exactly, so every node works out the same level.
func (l Load) of(room Load) float64 {
	return max(float64(l.CPU)/float64(room.CPU), float64(l.Memory)/float64(room.Memory))
}

const (
	// Wait is how long a free seat waits for the node it falls to, from when it
	// fell to it or from when that node last took any seat. Long enough for a
	// restarted node to open its claim gate and for most starts, which go one after
	// another, and short beside the TTL a dead node's seats were dark for already.
	Wait = 30 * time.Second

	// Patience is how long a node is ready for one more seat before another gives it
	// one ahead of its place in the shared order: a node that never makes its part (its
	// agents are always at work) would otherwise hold up every other's. AND HOW LONG a free
	// seat waits at most, beside a node that is ready, for one that goes on taking others: a
	// restarted node starts its seats one after another, which can take it minutes.
	Patience = time.Minute

	// Rest is how long a node that let a seat lie is given none, unless it is seen to take
	// one or restarts. It says that it takes seats and did not take the one that fell to it
	// for a whole [Wait]: one given to it would lie there too, an agent stopped each time.
	Rest = time.Hour

	// margin is how full the node a seat goes to may be with it, against the node
	// that has it now. At three quarters a fleet whose agents' loads drift moves one
	// of them in one and a half to ten weeks (simulated, 8 to 60 agents on 2 to 6
	// nodes); at nine tenths it moves three to six times as many, for a fullest node at
	// most a thirtieth less full.
	margin = 0.75
)

var (
	// idle is what a held seat weighs with no run at work, on top of what its runs
	// use: its tool servers and its side phases, which run on the engine's host. An
	// estimate, and enough of one: it only has to keep a node from collecting every
	// agent that has never run.
	idle = Load{Memory: 256}

	// alike is the room every node counts as having where none says one: only its
	// proportion matters, 4 GiB a core, a general-purpose machine's.
	alike = Load{CPU: 1000, Memory: 4096}
)

// Look is what a node read of the company's seats for one arrangement, on top of
// what the rows say ([Plan]). Every map is by the seat's handle but Loads.
type Look struct {
	// Holders is the node that holds each held seat. One held by a node that is not
	// placing seats is in it too: that seat is not free.
	Holders map[string]string

	// Last is the node each free seat's lease last named, and nothing of one that somebody removed
	// since: no seat waits for that.
	Last map[string]string

	// Staying are the seats this node holds and cannot give now.
	Staying map[string]struct{}

	// Loads is what each seat's runs use, by the seat's id; a seat not in it weighs
	// only what every held seat does.
	Loads map[uuid.UUID]Load

	// Unread says that Loads could not be read for this look, and is what was read
	// before, or nothing. Free seats are dealt by it all the same, since a statistic
	// holds no agent back, and none is given away.
	Unread bool
}

// Arrangement is this node's own part of how the fleet's seats are spread.
type Arrangement struct {
	// Claim are the free seats that fall to this node, the first to take first.
	Claim []string

	// Give are the seats this node gives away now.
	Give []Move

	// Waiting are the free seats that fall to no node, and wait for the one they were on
	// ([Plan.Waits]).
	Waiting []string

	// Unsettled says a move of this node's own is still to come, so it has to look
	// again on its next pass whether or not anything changes.
	Unsettled bool
}

// Move is a seat given to a node that has more room for it, or that serves it better.
type Move struct {
	Seat string
	To   string

	// For is what the seat needs that the other node has and this one lacks, where it is
	// given for that, whatever room either has ([Fit]); nil where it is given for room.
	For []Thing

	// Level is how full the giving node is with the seat, and ToLevel how full the
	// other is once it has it: 1 is as much as the node's room.
	Level, ToLevel float64
}

// Spread works out which free seats a node takes and which of its own it gives
// away (package doc), and keeps what only time tells: how long a free seat has waited
// for the node it falls to, and since when each node is ready for one more. Moves is the
// only field a caller sets. Not safe for concurrent use.
type Spread struct {
	// Moves is how many seats a node gives in one pass, the same for every node:
	// each works the others' moves out with it.
	Moves int

	// falls are the free seats' waits, and holders who held each held seat at the last
	// look, both by the seat's handle. The rest is by node: when it last took a seat,
	// when it last let one lie, and since when it is ready for one more.
	falls   map[string]*fall
	holders map[string]string
	took    map[string]time.Time
	lay     map[string]time.Time
	ready   map[string]time.Time
}

// fall is one free seat's wait: the node it falls to and since when, and the
// nodes it was passed over for since it came free.
type fall struct {
	seat   uuid.UUID
	to     string
	since  time.Time
	passed map[string]struct{}
}

// Forget drops what is remembered of free seats and of who is ready for one, for a pass
// that did not look: a wait nobody watched says nothing of the node it was for.
func (s *Spread) Forget() {
	clear(s.falls)
	clear(s.ready)
}

// Arrange works this node's part out at now. It is the zero Arrangement for a node
// that is not placing seats.
func (s *Spread) Arrange(now time.Time, p Plan, look Look) Arrangement {
	if s.falls == nil {
		s.falls, s.took, s.lay = map[string]*fall{}, map[string]time.Time{}, map[string]time.Time{}
	}
	f := newFleet(p, look)
	s.watch(now, f, look.Holders)
	if f.me < 0 {
		return Arrangement{}
	}
	for i, n := range f.nodes {
		if _, lay := s.lay[n.ID]; lay || n.Failing {
			f.nodes[i].after = 1
		}
	}
	var out Arrangement
	out.Claim, out.Waiting = s.deal(now, f, look)
	if look.Unread {
		clear(s.ready)
		out.Unsettled = true
		return out
	}
	out.Give, out.Unsettled = s.give(now, f, look)
	return out
}

// watch notes which nodes took a seat since the last look, and passes over each that has
// not taken what fell to it: after a whole [Wait] in which it took none, or after a whole
// [Patience] where another is ready for one.
//
// THIS NODE NEVER PASSES ITSELF OVER: what falls to it is its own to take. AND ONE THAT
// SAID IT TAKES SEATS AND TOOK NONE RESTS ([Rest]), unless it was busy starting others or the
// seat is one some node failed: every node saw it lie, so each keeps that to itself. It rests
// no more once it is seen to take one, or is gone or says it takes none, as it restarts.
func (s *Spread) watch(now time.Time, f fleet, holders map[string]string) {
	for seat, node := range holders {
		if s.holders[seat] != node {
			s.took[node] = now
			delete(s.lay, node)
		}
	}
	s.holders = maps.Clone(holders)
	// One longer ago counts for nothing, and a node may be gone for good.
	maps.DeleteFunc(s.took, func(_ string, at time.Time) bool { return now.Sub(at) >= Wait })
	maps.DeleteFunc(s.lay, func(id string, at time.Time) bool {
		i, live := f.index[id]
		return !live || f.nodes[i].Closed || now.Sub(at) >= Rest
	})
	for handle, x := range s.falls {
		if _, held := holders[handle]; held || f.homes[handle] == nil {
			delete(s.falls, handle)
			continue
		}
		since := x.since
		if took := s.took[x.to]; took.After(since) {
			since = took
		}
		i, live := f.index[x.to]
		lay := now.Sub(since) >= Wait
		if x.to == "" || live && i == f.me || !lay && (now.Sub(x.since) < Patience || !s.other(f, handle, x)) {
			continue
		}
		x.passed[x.to] = struct{}{}
		if lay && live && !f.nodes[i].Closed && !f.nodes[i].Starting && !f.doubts(x.seat) {
			s.lay[x.to] = now
		}
		x.to = ""
	}
}

// other reports whether a node was ready for one more seat at the last look that the free
// seat may fall to and does not, and that serves it no worse than the one it falls to.
func (s *Spread) other(f fleet, handle string, x *fall) bool {
	serve, atMost := f.fits[handle], Unfit
	if i, live := f.index[x.to]; live {
		atMost = serve.at(i)
	}
	return slices.ContainsFunc(f.homes[handle], func(i int) bool {
		id := f.nodes[i].ID
		_, ready := s.ready[id]
		_, passed := x.passed[id]
		return ready && !passed && id != x.to && serve.at(i) <= atMost
	})
}

// node is one node of a fleet as an arrangement weighs it.
type node struct {
	NodeProfile
	room Load
	load Load
	// after is 1 for one that every other goes before, and that is given none: it let a seat lie
	// ([Rest]), or says that it lately started none it tried. Else 0.
	after int
}

func (n node) level() float64         { return n.load.of(n.room) }
func (n node) with(x Load) float64    { return n.load.plus(x).of(n.room) }
func (n node) without(x Load) float64 { return n.load.minus(x).of(n.room) }

// fleet is the nodes placing seats with what each holds, and the company's
// placeable seats with what each weighs.
type fleet struct {
	Plan
	me      int            // this node's index, -1 where it places none
	index   map[string]int // every node's, by id
	nodes   []node
	weighs  map[string]Load        // by the seat's handle
	doubted map[uuid.UUID]struct{} // the seats some node's row counts a failure of
}

// doubts reports whether some node lately failed the seat. FREE, SUCH A SEAT WEIGHS
// NOTHING and keeps no node waiting: it falls from node to node, and the others' answers
// would move along with it.
func (f fleet) doubts(seat uuid.UUID) bool {
	_, ok := f.doubted[seat]
	return ok
}

// newFleet weighs the fleet as it stands.
//
// A SEAT ITS HOLDER LATELY FAILED TO START ADDS NOTHING THERE: the node is trying it again,
// and a level that rises and falls with it would have its other seats given away.
func newFleet(p Plan, look Look) fleet {
	f := fleet{Plan: p, me: -1, index: make(map[string]int, len(p.Nodes)), nodes: make([]node, len(p.Nodes)),
		weighs: make(map[string]Load, len(p.seats)), doubted: map[uuid.UUID]struct{}{}}
	room := rooms(p.Nodes)
	for i, n := range p.Nodes {
		f.nodes[i] = node{NodeProfile: n, room: room[i]}
		f.index[n.ID] = i
		if n.ID == p.me {
			f.me = i
		}
		for seat, times := range n.Failed {
			if times > 0 {
				f.doubted[seat] = struct{}{}
			}
		}
	}
	for _, seat := range p.seats {
		load := idle.plus(look.Loads[seat.ID])
		f.weighs[seat.Handle] = load
		if i, held := f.index[look.Holders[seat.Handle]]; held && f.nodes[i].Failed[seat.ID] == 0 {
			f.nodes[i].load = f.nodes[i].load.plus(load)
		}
	}
	return f
}

// rooms is the room each node is weighed by: what it says, and for one that says
// none the mean of those that do, so that a node of an unread machine takes an
// ordinary part rather than all or nothing.
func rooms(nodes []NodeProfile) []Load {
	var sum Load
	var say int64
	for _, n := range nodes {
		if n.Room.says() {
			sum = sum.plus(n.Room)
			say++
		}
	}
	mean := alike
	if say > 0 {
		mean = Load{CPU: sum.CPU / say, Memory: sum.Memory / say}
	}
	out := make([]Load, len(nodes))
	for i, n := range nodes {
		if out[i] = mean; n.Room.says() {
			out[i] = n.Room
		}
	}
	return out
}

// deal works out the node each free seat falls to, adding what it weighs to that
// node, and returns those that fall to this one, and those that wait for the node they were
// on ([Plan.Waits]).
//
// ONE ORDER FOR EVERY NODE, since each seat's answer rests on the others': fewest
// nodes that serve it best, then heaviest, then by handle. EACH COUNTS AT ITS LAST NODE
// UNTIL IT IS DEALT, or in a fleet that restarts the first ones dealt would find
// every other node empty and go there.
func (s *Spread) deal(now time.Time, f fleet, look Look) (mine, waiting []string) {
	var whole Load
	for _, n := range f.nodes {
		whole = whole.plus(n.room)
	}
	var free []Seat
	choices := map[string]int{}
	for _, seat := range f.seats {
		if _, held := look.Holders[seat.Handle]; held {
			continue
		}
		if f.Waits(seat, look.Last[seat.Handle]) {
			waiting = append(waiting, seat.Handle)
			delete(s.falls, seat.Handle)
			continue
		}
		free, choices[seat.Handle] = append(free, seat), f.choices(seat)
	}
	slices.SortFunc(free, func(a, b Seat) int {
		return cmp.Or(
			cmp.Compare(choices[a.Handle], choices[b.Handle]),
			cmp.Compare(f.weighs[b.Handle].of(whole), f.weighs[a.Handle].of(whole)),
			strings.Compare(a.Handle, b.Handle))
	})
	weighs := func(seat Seat, on int, sign int64) {
		if on >= 0 && !f.doubts(seat.ID) {
			load := f.weighs[seat.Handle]
			f.nodes[on].load = f.nodes[on].load.plus(Load{CPU: sign * load.CPU, Memory: sign * load.Memory})
		}
	}
	had := make([]int, len(free))
	for i, seat := range free {
		if s.falls[seat.Handle] == nil {
			s.falls[seat.Handle] = &fall{seat: seat.ID, passed: map[string]struct{}{}}
		}
		had[i] = f.last(seat, look.Last[seat.Handle], s.falls[seat.Handle])
		weighs(seat, had[i], 1)
	}
	for i, seat := range free {
		wait := s.falls[seat.Handle]
		weighs(seat, had[i], -1)
		to := f.home(seat, had[i], wait)
		if to < 0 {
			wait.to = ""
			continue
		}
		if id := f.nodes[to].ID; wait.to != id {
			wait.to, wait.since = id, now
		}
		weighs(seat, to, 1)
		if to == f.me {
			mine = append(mine, seat.Handle)
		}
	}
	return mine, waiting
}

// choices is how many of the nodes that may take a seat serve it best.
func (f fleet) choices(seat Seat) (n int) {
	best := f.Best(seat.Handle)
	for _, i := range f.homes[seat.Handle] {
		if f.fits[seat.Handle].at(i) == best {
			n++
		}
	}
	return n
}

// rank is where a node stands for a seat before how full it is counts: first by how often it
// lately failed the seat, then by whether every other goes before it ([node.after]), then by how
// well it serves it.
type rank struct {
	failures, after int
	fit             Fit
}

func (f fleet) rank(seat Seat, i int) rank {
	return rank{failures: f.nodes[i].failures(seat.ID), after: f.nodes[i].after, fit: f.fits[seat.Handle].at(i)}
}

// own is where the node stands that the seat was on: one that starts nothing it tries still gets
// its own back.
func (f fleet) own(seat Seat, i int) rank {
	r := f.rank(seat, i)
	r.after = 0
	return r
}

func (r rank) compare(o rank) int {
	return cmp.Or(cmp.Compare(r.failures, o.failures), cmp.Compare(r.after, o.after), cmp.Compare(r.fit, o.fit))
}

// last is the node a free seat's lease last named, where it may go back there: one that
// may take it, was not passed over for it, and ranks no lower for it than another that takes
// seats; else -1.
//
// THOUGH THAT NODE TAKES NONE NOW, for as long as [Wait] allows: one that has just
// restarted is not ready yet, and is the one with the agent's caches and kept boxes.
func (f fleet) last(seat Seat, last string, wait *fall) int {
	at, best := -1, rank{failures: math.MaxInt}
	for _, i := range f.homes[seat.Handle] {
		n := f.nodes[i]
		if _, passed := wait.passed[n.ID]; passed || n.Closed && n.ID != last {
			continue
		}
		if n.ID == last {
			at = i
		}
		if r := f.rank(seat, i); r.compare(best) < 0 {
			best = r
		}
	}
	if at >= 0 && f.own(seat, at).compare(best) > 0 {
		return -1
	}
	return at
}

// home is the node a free seat falls to, or -1 for none: every node that may take it
// takes no seats, or was passed over. had is the one it was on ([fleet.last]).
//
// TO ONE THAT FAILED IT ONLY WHERE EVERY OTHER DID, and then the one that did least
// often, so that all get their turn; to one that starts nothing it tries, or is at rest, only
// where every other is too; and then to one that serves it best. AWAY FROM ITS LAST NODE only
// to one that draws it ([fleet.draws]).
func (f fleet) home(seat Seat, had int, wait *fall) int {
	load, best := f.weighs[seat.Handle], -1
	for _, i := range f.homes[seat.Handle] {
		n := f.nodes[i]
		if _, passed := wait.passed[n.ID]; passed || n.Closed || i == had || had >= 0 && !f.draws(seat, i, had) {
			continue
		}
		if best < 0 || cmp.Or(f.rank(seat, i).compare(f.rank(seat, best)),
			cmp.Compare(n.with(load), f.nodes[best].with(load))) < 0 {
			best = i
		}
	}
	if had >= 0 && (best < 0 || f.nodes[best].with(load) >= margin*f.nodes[had].with(load)) {
		return had
	}
	return best
}

// draws reports whether a free seat whose lease names the node had may fall to node i
// instead, where that one is as much less full as [margin] asks: one it might be given to, and
// that ranks as had does for it. A seat that a node gave away would otherwise go elsewhere
// than the giver had worked out ([fleet.settles]), or straight back.
func (f fleet) draws(seat Seat, i, had int) bool {
	return f.nodes[i].takes() && f.rank(seat, i) == f.own(seat, had)
}

// takes reports whether a seat may be given to the node: it takes seats, and neither says that
// it lately started none it tried nor let one lie. A seat given to one that will not start it is
// an agent stopped for nothing.
func (n node) takes() bool { return !n.Closed && n.after == 0 }

// step is one move of a fleet's, and the level of the fuller of the two nodes
// once it is made.
type step struct {
	seat     Seat
	from, to int
	after    float64
}

// give works out the seats this node gives away now: first one that another node serves better
// ([fleet.better]), alone in its pass and worked out by this node alone, since how full the two are has
// no part in it; else its part in evening the fleet out.
//
// THE WHOLE FLEET'S MOVES, ONE ORDER FOR EVERY NODE: the best move of the fullest node that has one, again
// and again, each node held to what one pass gives and none given more than one. For each move the order
// has of this node, it gives the best it can now to the node that move goes to, by the fleet as it is.
// AND ITS OWN BEST MOVE GOES AHEAD to a node that has been ready for one more for a whole [Patience], in
// which nobody whose turn it was gave it one.
//
// A NODE WHOSE LEVEL IS ABOUT TO CHANGE NEITHER GIVES NOR GETS: it starts seats, or takes some and one falls
// to it, so by what it holds now it looks emptier than it is.
func (s *Spread) give(now time.Time, f fleet, look Look) (moves []Move, unsettled bool) {
	at := make([][]Seat, len(f.nodes))
	var free []Seat // this node's own that can go now
	for _, seat := range f.seats {
		i, held := f.index[look.Holders[seat.Handle]]
		if !held {
			continue
		}
		at[i] = append(at[i], seat)
		if _, stays := look.Staying[seat.Handle]; i == f.me && !stays {
			free = append(free, seat)
		}
	}
	busy, may, open := s.receivers(now, f)
	if own, ok := f.better(free, may); ok {
		if busy[f.me] || !open[own.to] {
			return nil, true
		}
		move := f.move(own)
		move.For = f.gains(own)
		return []Move{move}, true
	}
	left := make([]int, len(f.nodes))
	for i := range left {
		if !busy[i] {
			left[i] = s.Moves
		}
	}

	ahead := slices.Clone(f.nodes) // as the order leaves the fleet
	for {
		next, ok := f.next(ahead, at, left, open)
		if !ok {
			break
		}
		shift(ahead, next, f.weighs[next.seat.Handle])
		at[next.from] = without(at[next.from], next.seat)
		left[next.from]--
		open[next.to] = false
		if next.from != f.me {
			continue
		}
		unsettled = true
		there := make([]bool, len(f.nodes))
		there[next.to] = true
		if own, ok := f.best(f.nodes, f.me, free, there); ok {
			moves = append(moves, f.move(own))
			free = without(free, own.seat)
		}
	}
	if len(moves) > 0 || busy[f.me] {
		return moves, true
	}
	own, ok := f.best(f.nodes, f.me, free, may)
	if !ok {
		return nil, unsettled
	}
	to := f.nodes[own.to].ID
	if since, ready := s.ready[to]; !ready || now.Sub(since) < Patience {
		return nil, true
	}
	s.ready[to] = now // Not another at once: the fleet has yet to show what this one did.
	return []Move{f.move(own)}, true
}

// receivers is what each node is to a give: busy, its level about to change; one a seat may
// be given to, now or once it no longer is; and one that is open to one more now. It keeps
// since when each of the last is.
func (s *Spread) receivers(now time.Time, f fleet) (busy, may, open []bool) {
	owed := map[string]struct{}{}
	for _, x := range s.falls {
		if x.to != "" && !f.doubts(x.seat) {
			owed[x.to] = struct{}{}
		}
	}
	busy, may, open = make([]bool, len(f.nodes)), make([]bool, len(f.nodes)), make([]bool, len(f.nodes))
	ready := map[string]time.Time{}
	for i, n := range f.nodes {
		_, falls := owed[n.ID]
		busy[i], may[i] = n.Starting || falls && !n.Closed, n.takes()
		if open[i] = may[i] && !busy[i]; open[i] {
			ready[n.ID] = now
			if since, was := s.ready[n.ID]; was {
				ready[n.ID] = since
			}
		}
	}
	s.ready = ready
	return busy, may, open
}

func without(seats []Seat, seat Seat) []Seat {
	return slices.DeleteFunc(seats, func(s Seat) bool { return s.Handle == seat.Handle })
}

// move is a step this node makes, with the levels it was judged by; the fleet
// as it stands then counts it as made.
func (f fleet) move(m step) Move {
	load := f.weighs[m.seat.Handle]
	out := Move{Seat: m.seat.Handle, To: f.nodes[m.to].ID,
		Level: f.nodes[m.from].level(), ToLevel: f.nodes[m.to].with(load)}
	shift(f.nodes, m, load)
	return out
}

func shift(nodes []node, m step, load Load) {
	nodes[m.from].load = nodes[m.from].load.minus(load)
	nodes[m.to].load = nodes[m.to].load.plus(load)
}

// next is the fleet's next move in the order every node works out alike: the
// best of the fullest node that has one and has not given its part.
func (f fleet) next(nodes []node, at [][]Seat, left []int, takes []bool) (step, bool) {
	order := make([]int, len(nodes))
	lowest := -1.0
	for i := range nodes {
		order[i] = i
		if level := nodes[i].level(); takes[i] && (lowest < 0 || level < lowest) {
			lowest = level
		}
	}
	slices.SortFunc(order, func(a, b int) int {
		return cmp.Or(cmp.Compare(nodes[b].level(), nodes[a].level()), cmp.Compare(a, b))
	})
	for _, i := range order {
		// Nor has any after it a move: none is fuller, and a node with one more
		// seat is fuller than the emptiest without.
		if lowest < 0 || lowest >= margin*nodes[i].level() {
			break
		}
		if left[i] == 0 {
			continue
		}
		if m, ok := f.best(nodes, i, at[i], takes); ok {
			return m, true
		}
	}
	return step{}, false
}

// taker is the node a seat may be given to, -1 for none: of those in takes that serve it well
// enough, the one that serves it best and is left least full; ties go to the first in name.
//
// NEVER ONE THAT LATELY FAILED THE SEAT, and one that failed it before that only where before
// asks for those, which it does once no other move is worth making: a seat that one node cannot
// start would otherwise be the one to go each time it may be tried again.
func (f fleet) taker(nodes []node, seat Seat, takes []bool, before bool, enough func(node int) bool) int {
	load, serve := f.weighs[seat.Handle], f.fits[seat.Handle]
	to := -1
	for _, i := range f.homes[seat.Handle] {
		_, failed := nodes[i].Failed[seat.ID]
		if takes[i] && enough(i) && failed == before && nodes[i].failures(seat.ID) == 0 && (to < 0 || cmp.Or(
			cmp.Compare(serve.at(i), serve.at(to)),
			cmp.Compare(nodes[i].with(load), nodes[to].with(load))) < 0) {
			to = i
		}
	}
	return to
}

// better is the move of this node's to one that serves the seat better ([fleet.taker]): of the
// seat that is served worst here, and of those to the node that serves it best. Ties go to the
// first in name.
//
// ONLY WHERE THE SEAT THEN FALLS TO THAT NODE, by the rule every node deals it by once it is
// free: one that serves it better still and only starts others now would draw it, and it would
// lie there until that one is done.
func (f fleet) better(seats []Seat, may []bool) (out step, found bool) {
	here := func(seat Seat) Fit { return f.fits[seat.Handle].at(f.me) }
	for _, before := range []bool{false, true} {
		for _, seat := range seats {
			serve, free := f.fits[seat.Handle], fall{}
			to := f.taker(f.nodes, seat, may, before, func(i int) bool { return serve.at(i) < here(seat) })
			if to < 0 || found && cmp.Or(cmp.Compare(here(out.seat), here(seat)),
				cmp.Compare(serve.at(to), f.fits[out.seat.Handle].at(out.to))) >= 0 {
				continue
			}
			if f.home(seat, f.last(seat, f.nodes[to].ID, &free), &free) == to {
				out, found = step{seat: seat, from: f.me, to: to}, true
			}
		}
		if found {
			break
		}
	}
	return out, found
}

// gains is what the seat of a move works with on the node it goes to that the one it leaves lacks.
func (f fleet) gains(m step) []Thing {
	return m.seat.Needs.gains(f.nodes[m.from].Lacks, f.nodes[m.to].Lacks)
}

// best is the move that most evens the fleet out of those that take one of seats from a node,
// each to one that serves it as well ([fleet.taker]) and that it would stay with
// ([fleet.settles]); ties go to the first of both in name.
func (f fleet) best(nodes []node, from int, seats []Seat, takes []bool) (out step, found bool) {
	for _, before := range []bool{false, true} {
		for _, seat := range seats {
			serve := f.fits[seat.Handle]
			to := f.taker(nodes, seat, takes, before, func(i int) bool { return i != from && serve.at(i) == serve.at(from) })
			if to < 0 {
				continue
			}
			m := step{seat: seat, from: from, to: to}
			if !f.evens(nodes, m) || !f.settles(nodes, m) {
				continue
			}
			if m.after = f.after(nodes, m); !found || m.after < out.after {
				out, found = m, true
			}
		}
		if found {
			break
		}
	}
	return out, found
}

// evens reports whether a move is worth an interrupted agent: the node it goes to
// is left under [margin] of the level the giving one has, and both under that level.
func (f fleet) evens(nodes []node, m step) bool {
	level := nodes[m.from].level()
	return nodes[m.to].with(f.weighs[m.seat.Handle]) < margin*level && f.after(nodes, m) < level
}

func (f fleet) after(nodes []node, m step) float64 {
	load := f.weighs[m.seat.Handle]
	return max(nodes[m.to].with(load), nodes[m.from].without(load))
}

// settles reports whether a seat given falls to the node it is given to, by the rule every
// node then deals it by ([fleet.last], [fleet.home]), and not to an emptier one that is busy
// now, or to one that ranks higher for it. It would lie there until that one is done, and the
// giver, for which the node it named is still ready, would give another.
func (f fleet) settles(nodes []node, m step) bool {
	load := f.weighs[m.seat.Handle]
	return !slices.ContainsFunc(f.homes[m.seat.Handle], func(i int) bool {
		return !nodes[i].Closed && f.rank(m.seat, i).compare(f.rank(m.seat, m.to)) < 0 ||
			f.draws(m.seat, i, m.to) && nodes[i].with(load) < margin*nodes[m.to].with(load)
	})
}
