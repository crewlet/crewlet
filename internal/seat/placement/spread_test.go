// How the seats are spread: the node a free one falls to, the ones a node gives
// away, and a random fleet that has to come to rest.
package placement

import (
	"cmp"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// unit is what a seat weighs with no run at work. A board counts in it, so that
// levels read off a test as whole numbers of a node's room.
const unit = 256

var began = time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)

// board is a fleet as every node of it reads it at one moment.
type board struct {
	nodes []NodeProfile
	seats []Seat
	look  Look
}

// boardOf is n nodes of one size, n1 and on, holding nothing.
func boardOf(n int) *board {
	b := &board{look: Look{Holders: map[string]string{}, Last: map[string]string{},
		Staying: map[string]struct{}{}, Loads: map[uuid.UUID]Load{}}}
	for i := range n {
		b.nodes = append(b.nodes, NodeProfile{ID: fmt.Sprintf("n%d", i+1), Room: Load{CPU: 8000, Memory: 100 * unit}})
	}
	return b
}

func seatID(handle string) uuid.UUID { return uuid.NewSHA1(uuid.Nil, []byte(handle)) }

func (b *board) node(id string) *NodeProfile {
	return &b.nodes[slices.IndexFunc(b.nodes, func(n NodeProfile) bool { return n.ID == id })]
}

// seat adds one of that weight in units that only those nodes may run, any where
// none is named.
func (b *board) seat(handle string, units int64, only ...string) uuid.UUID {
	id := seatID(handle)
	b.look.Loads[id] = Load{Memory: (units - 1) * unit}
	var where SeatPlacement
	if len(only) > 0 {
		where.Labels = map[string]string{handle: "yes"}
		for _, node := range only {
			n := b.node(node)
			n.Labels = maps.Clone(n.Labels)
			if n.Labels == nil {
				n.Labels = map[string]string{}
			}
			n.Labels[handle] = "yes"
		}
	}
	b.seats = append(b.seats, Seat{ID: id, Handle: handle, Placement: where})
	return id
}

// holds gives a node seats of those weights, named after it: n1-a, n1-b and on.
func (b *board) holds(node string, units ...int64) *board {
	for i, u := range units {
		handle := node + "-" + string(rune('a'+i))
		b.seat(handle, u)
		b.look.Holders[handle] = node
	}
	return b
}

// fails has a node's row count that many failures in a row of a seat, zero being one that
// lapsed; and fill has it count one of each of n seats that are no more.
func (b *board) fails(node string, seat uuid.UUID, times int) *board {
	n := b.node(node)
	if n.Failed == nil {
		n.Failed = map[uuid.UUID]int{}
	}
	n.Failed[seat] = times
	return b
}

// needs gives a seat what its work needs, and lacks a node what its machine is without.
func (b *board) needs(handle string, needs Needs) *board {
	b.seats[slices.IndexFunc(b.seats, func(s Seat) bool { return s.Handle == handle })].Needs = needs
	return b
}

func (b *board) lacks(node string, things ...Thing) *board {
	b.node(node).Lacks = things
	return b
}

func (b *board) fill(node string, n, times int) *board {
	for i := range n {
		b.fails(node, uuid.NewSHA1(uuid.Nil, []byte{byte(i)}), times)
	}
	return b
}

// arrange is what a node does on a look that long after the first.
func (b *board) arrange(s *Spread, me string, after time.Duration) Arrangement {
	return s.Arrange(began.Add(after), Compute(b.seats, *b.node(me), b.nodes), b.look)
}

// falls is the node each free seat falls to on a first look, as "seat node".
//
// EVERY NODE WORKS IT OUT FOR ITSELF, so two that differ on one seat show here as
// that seat falling to both or to neither.
func (b *board) falls() []string {
	var out []string
	for _, n := range b.nodes {
		for _, seat := range b.arrange(&Spread{Moves: 2}, n.ID, 0).Claim {
			out = append(out, seat+" "+n.ID)
		}
	}
	slices.Sort(out)
	return out
}

// given is every node's moves on a first look, as "seat to".
func (b *board) given() []string {
	var out []string
	for _, n := range b.nodes {
		out = append(out, moved(b.arrange(&Spread{Moves: 2}, n.ID, 0).Give)...)
	}
	slices.Sort(out)
	return out
}

func moved(moves []Move) []string {
	var out []string
	for _, m := range moves {
		out = append(out, m.Seat+" "+m.To)
	}
	return out
}

func want(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: %q, want %q", what, got, want)
	}
}

// ── which node a free seat falls to ──────────────────────────────────

// TO THE NODE IT LEAVES LEAST FULL, by the more of the two shares of its own room:
// by number, by one of the two alone, or by use without the room it is of, a seat
// here falls to a node with less left for it.
func TestAFreeSeatFallsToTheNodeItLeavesLeastFull(t *testing.T) {
	t.Parallel()

	b := boardOf(2).holds("n1", 9).holds("n2", 2, 2, 2)
	b.seat("x", 1)
	want(t, "one heavy seat against three light ones", b.falls(), "x n2")

	b = boardOf(2).holds("n1", 6).holds("n2", 4)
	b.node("n1").Room = Load{CPU: 16_000, Memory: 200 * unit}
	b.seat("x", 1)
	want(t, "more seats on twice the room", b.falls(), "x n1")

	for _, tc := range []struct {
		name   string
		n1, n2 Load
	}{
		{"processors are what n1 is short of", Load{CPU: 4000, Memory: 10 * unit}, Load{CPU: 1000, Memory: 30 * unit}},
		{"memory is what n1 is short of", Load{CPU: 1000, Memory: 50 * unit}, Load{CPU: 2400, Memory: 10 * unit}},
	} {
		b = boardOf(2).holds("n1", 1).holds("n2", 1)
		b.look.Loads[b.seats[0].ID], b.look.Loads[b.seats[1].ID] = tc.n1, tc.n2
		b.seat("x", 1)
		want(t, tc.name, b.falls(), "x n2")
	}

	b = boardOf(3)
	b.seat("x", 1)
	want(t, "all alike", b.falls(), "x n1")
}

// THE SEATS WITH THE FEWEST NODES FIRST, THEN THE HEAVIEST, each counting on its
// node before the next is dealt: a free seat dealt before a pinned one takes the
// only node the pinned one has, and light seats dealt first leave the heavy one on
// top of them.
func TestFreeSeatsAreDealtTheFewestNodesFirstThenTheHeaviest(t *testing.T) {
	t.Parallel()

	b := boardOf(2)
	b.seat("a-heavy", 6)
	b.seat("pinned", 2, "n1")
	want(t, "a pinned seat and a heavier one", b.falls(), "a-heavy n2", "pinned n1")

	b = boardOf(2)
	b.seat("a", 3)
	b.seat("b", 3)
	b.seat("z", 6)
	want(t, "a heavy seat among light ones", b.falls(), "a n2", "b n2", "z n1")
}

// BACK TO ITS LAST NODE, which has its caches and kept boxes, unless another would
// be under three quarters as full with it: at one unit's difference a fleet that
// restarts would shuffle every agent, and with no such bound a node would collect
// again whatever made it too full.
func TestAFreeSeatGoesBackToItsLastNodeUnlessAnotherHasMuchMoreRoom(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		n1, n2 int64
		to     string
	}{
		{6, 7, "n2"}, // 7 of 8 with it
		{4, 7, "n1"}, // 5 of 8
	} {
		b := boardOf(2).holds("n1", tc.n1).holds("n2", tc.n2)
		b.seat("x", 1)
		b.look.Last["x"] = "n2"
		want(t, fmt.Sprintf("n1 %d, n2 %d", tc.n1, tc.n2), b.falls(), "x "+tc.to)
	}
	b := boardOf(2)
	b.seat("x", 1)
	b.look.Last["x"] = "gone"
	want(t, "a last node that is no more", b.falls(), "x n1")
}

// A FLEET THAT RESTARTS KEEPS ITS ARRANGEMENT where it was even enough: each free seat
// counts where it was until it is dealt, or the first ones dealt find every other node
// empty and go there, and half a company changes nodes for nothing.
func TestAFleetThatRestartsKeepsItsArrangement(t *testing.T) {
	t.Parallel()
	b := boardOf(2)
	for _, x := range []string{"a n2", "b n2", "c n1", "d n1"} {
		handle, last, _ := strings.Cut(x, " ")
		b.seat(handle, 1)
		b.look.Last[handle] = last
	}
	want(t, "two and two", b.falls(), "a n2", "b n2", "c n1", "d n1")

	b = boardOf(2)
	for _, handle := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		b.seat(handle, 1)
		b.look.Last[handle] = "n2"
	}
	want(t, "all on one", b.falls(), "a n1", "b n1", "c n1", "d n2", "e n2", "f n2", "g n2")
}

// A NODE THAT TAKES NONE IS DEALT ONLY WHAT WAS ITS OWN, and that only for as long
// as a free seat waits: it has just restarted and will soon take seats, or it will
// not for long, and what never ran there has nothing to wait for.
func TestANodeThatTakesNoneIsDealtOnlyWhatWasItsOwn(t *testing.T) {
	t.Parallel()
	b := boardOf(2).holds("n2", 9)
	b.node("n1").Closed = true
	b.seat("new", 1)
	b.seat("was-n1s", 1)
	b.look.Last["was-n1s"] = "n1"
	want(t, "while n1 takes none", b.falls(), "new n2", "was-n1s n1")

	var n2 Spread
	b.arrange(&n2, "n2", 0)
	want(t, "once the wait is over", b.arrange(&n2, "n2", Wait).Claim, "new", "was-n1s")
}

// A SEAT STILL FREE FALLS TO THE NEXT NODE, after a wait and never before it, and a
// node never passes itself over: it alone knows that it is about to take the seat.
func TestASeatStillFreeFallsToTheNextNode(t *testing.T) {
	t.Parallel()
	b := boardOf(3).holds("n2", 2).holds("n3", 4)
	b.seat("x", 1)
	var s [3]Spread
	for _, at := range []struct {
		after time.Duration
		takes [3]bool
	}{
		{0, [3]bool{true, false, false}},
		{Wait - time.Second, [3]bool{true, false, false}},
		{Wait, [3]bool{true, true, false}},
		{2*Wait - time.Second, [3]bool{true, true, false}},
		{2 * Wait, [3]bool{true, true, true}},
		{20 * Wait, [3]bool{true, true, true}},
	} {
		var got [3]bool
		for i, n := range b.nodes {
			got[i] = len(b.arrange(&s[i], n.ID, at.after).Claim) == 1
		}
		if got != at.takes {
			t.Errorf("after %s the seat falls, by each node's own reckoning, to %v; want %v", at.after, got, at.takes)
		}
	}
}

// A NODE THAT IS TAKING SEATS IS WAITED FOR from the last one it took: starts go one
// after another, so what falls to it last would otherwise go to a fuller node for no
// fault of its own. BUT ONLY SO LONG WHILE ANOTHER STANDS READY: a node that takes twenty,
// each of them slow to start, would keep the last of them stopped for minutes. Nor does that
// say that it lets seats lie, as a whole wait without taking any does.
//
// Mutations: wait on whoever is ready, go to one that is not, or rest the node for it.
func TestANodeThatIsTakingSeatsIsWaitedFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		ready bool // whether n2 is, all along
		falls time.Duration
		given []string // to n1, after it
	}{
		{"n2 is starting others", false, 50*time.Second + Wait, nil},
		{"n2 is ready", true, Patience, []string{"n2-a n1"}},
	} {
		b := boardOf(2).holds("n2", 10, 10, 10, 10)
		for _, handle := range []string{"w", "x", "y", "z"} {
			b.seat(handle, 1)
		}
		b.node("n2").Starting = !tc.ready
		n2 := Spread{Moves: 2}
		look := func(after time.Duration) Arrangement { return b.arrange(&n2, "n2", after) }
		want(t, tc.name+", at first", look(0).Claim)
		for i, handle := range []string{"w", "x"} {
			b.look.Holders[handle] = "n1"
			want(t, tc.name+", as n1 takes "+handle, look(time.Duration(i+1)*25*time.Second).Claim)
		}
		want(t, tc.name+", just before", look(tc.falls-time.Second).Claim)
		want(t, tc.name+", then", look(tc.falls).Claim, "y", "z")

		b.look.Holders["y"], b.look.Holders["z"] = "n2", "n2"
		b.node("n2").Starting = false
		want(t, tc.name+", and once they are held", moved(look(tc.falls+time.Second).Give), tc.given...)
	}
}

// A NODE THAT IS GONE IS FORGOTTEN once it can hold no wait up, or a fleet whose nodes
// start under a new name each time fills every other node with the old ones.
func TestANodeThatIsGoneIsForgotten(t *testing.T) {
	t.Parallel()
	var n1 Spread
	for i := range 5 {
		b := boardOf(1)
		b.nodes = append(b.nodes, NodeProfile{ID: fmt.Sprintf("n2-%d", i)})
		b.holds(b.nodes[1].ID, 1)
		b.arrange(&n1, "n1", time.Duration(i)*Wait)
	}
	if len(n1.took) != 1 {
		t.Errorf("after five nodes, each a wait past the last, %d are remembered; want the one there now", len(n1.took))
	}
}

// A WAIT NOBODY WATCHED BEGINS ANEW, or a seat freed twice with a rest between would
// be taken from the node it falls to the moment it is free.
func TestAForgottenWaitBeginsAnew(t *testing.T) {
	t.Parallel()
	b := boardOf(2).holds("n2", 2)
	b.seat("x", 1)
	var n2 Spread
	b.arrange(&n2, "n2", 0)
	n2.Forget()
	want(t, "at once after", b.arrange(&n2, "n2", Wait).Claim)
	want(t, "a wait later", b.arrange(&n2, "n2", 2*Wait).Claim, "x")
}

// SO DOES THE WAIT FOR A SEAT SOMEBODY HELD SINCE: a node that was passed over for it
// once is waited for again, or one slow boot would lose it that seat for good.
func TestTheWaitForASeatHeldSinceBeginsAnew(t *testing.T) {
	t.Parallel()
	b := boardOf(2).holds("n2", 2)
	b.seat("x", 1)
	b.look.Last["x"], b.node("n1").Closed = "n1", true
	var n2 Spread
	want(t, "as n1 boots", b.arrange(&n2, "n2", 0).Claim)
	want(t, "once it is passed over", b.arrange(&n2, "n2", Wait).Claim, "x")
	b.look.Holders["x"], b.look.Last["x"] = "n2", "n2"
	b.arrange(&n2, "n2", Wait+time.Second)
	b.node("n1").Closed = false
	delete(b.look.Holders, "x")
	want(t, "free again", b.arrange(&n2, "n2", Wait+2*time.Second).Claim)
}

// A SEAT A NODE FAILED TO START FALLS TO ONE THAT DID NOT, however empty the first is
// and though it was the seat's last; where every one failed it, to the one that did
// least often, so that all get their turn. A failure that lapsed is none.
func TestASeatANodeFailedToStartFallsToAnother(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		failed [3]int
		to     string
	}{
		{"n1 failed it", [3]int{1, -1, -1}, "n2"},
		{"n1 failed it once, and may try again", [3]int{0, -1, -1}, "n1"},
		{"n1 and n2 did", [3]int{1, 1, -1}, "n3"},
		{"all did, n2 least often", [3]int{3, 1, 2}, "n2"},
		{"all did as often", [3]int{2, 2, 2}, "n1"},
	} {
		b := boardOf(3).holds("n2", 2).holds("n3", 4)
		id := b.seat("x", 1)
		b.look.Last["x"] = "n1"
		for i, times := range tc.failed {
			if times >= 0 {
				b.fails(b.nodes[i].ID, id, times)
			}
		}
		want(t, tc.name, b.falls(), "x "+tc.to)
	}
}

// A ROW FULL OF FAILURES SAYS THE SAME OF THE SEATS IT HAS NO ROOM TO NAME, or a node that
// starts nothing is tried with every seat of the company. Full of ones that count: a node put
// right names as many that lapsed, and takes seats like any other.
//
// Mutation: go by how many it names, and the node that is put right gets nothing for a day.
func TestARowFullOfFailuresCountsOneOfEverySeat(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		counted, other int
		to             string
	}{
		{"one short of full", MaxFailed - 1, 0, "n1"},
		{"full", MaxFailed, 0, "n2"},
		{"full, of which one lapsed", MaxFailed - 1, 1, "n1"},
		{"full of lapsed ones", 0, MaxFailed, "n1"},
	} {
		b := boardOf(2).holds("n2", 2).fill("n1", tc.counted+tc.other, 0).fill("n1", tc.counted, 1)
		b.seat("x", 1)
		want(t, tc.name, b.falls(), "x "+tc.to)
	}
}

// A SEAT GOES BACK TO WHERE IT WAS THOUGH A NODE THAT STARTS NOTHING WOULD SERVE IT BETTER: it gets no seat
// of another's, and the agent's caches and kept boxes are where the seat was.
//
// Mutations, each red: rank a node that starts nothing by how well it would serve the seat.
func TestASeatGoesBackBesideABetterNodeThatStartsNothing(t *testing.T) {
	t.Parallel()
	b := boardOf(3).holds("n1", 9).holds("n2", 10).lacks("n1", npx).lacks("n2", npx)
	b.seat("free", 1)
	b.needs("free", Needs{Tools: []Thing{npx}}).look.Last["free"] = "n2"
	want(t, "while n3 starts what it tries", b.falls(), "free n3")
	b.node("n3").Failing = true
	want(t, "while it starts nothing", b.falls(), "free n2")
}

// A NODE THAT SAYS IT FAILS STILL GETS ITS SEATS BACK, and those no other node would start: it may
// be only one of them that does not start there, and nobody else has the others' caches. What it is
// spared is every other: a new one, one given away to it, or drawn to it from a node that held it last.
//
// Mutations, each red: deal it none; forget that its own were there; let a seat go there for being less
// full, a new one among them; or none that the other one failed.
func TestANodeThatFailsStillGetsItsSeatsBack(t *testing.T) {
	t.Parallel()
	b := boardOf(2).holds("n2", 9)
	b.node("n1").Failing = true
	b.seat("n1s", 1)
	b.seat("n2s", 1)
	b.seat("new", 1)
	b.look.Last["n1s"], b.look.Last["n2s"] = "n1", "n2"
	b.fails("n2", b.seat("broken", 1), 1)
	want(t, "n1 fails", b.falls(), "broken n1", "n1s n1", "n2s n2", "new n2")
	b.node("n1").Failing = false
	want(t, "n1 does not", b.falls(), "broken n1", "n1s n1", "n2s n1", "new n1")

	b = boardOf(2).holds("n1", 4).holds("n2", 3)
	b.node("n1").Failing = true
	b.seat("n1s", 1)
	b.look.Last["n1s"] = "n1"
	want(t, "n1 fails, and is a little the fuller", b.falls(), "n1s n1")
}

// A SEAT SOMEBODY FAILED WEIGHS NOTHING UNTIL IT IS HELD: it goes from node to node,
// and seats that anyone can start would change nodes along with it, each time
// waiting anew. One whose failure lapsed weighs what it does.
//
// Mutations: have it weigh what it does all the same; or nothing for as long as a row names it.
func TestASeatSomebodyFailedMovesNoOtherAlongWithIt(t *testing.T) {
	t.Parallel()
	b := boardOf(2)
	id := b.seat("broken", 9)
	b.seat("x", 1)
	want(t, "n2's failure lapsed", b.fails("n2", id, 0).falls(), "broken n1", "x n2")
	want(t, "n2 failed it", b.fails("n2", id, 1).falls(), "broken n1", "x n1")
	want(t, "n1 did too", b.fails("n1", id, 2).falls(), "broken n2", "x n1")
}

// A NODE THAT SAYS NO ROOM IS WEIGHED BY THE MEAN of those that do: by the most it
// would collect the fleet's seats and by the least none. Where nobody says any, all
// are alike and the seats spread by number.
func TestANodeThatSaysNoRoomIsWeighedByTheMean(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		held int64
		to   string
	}{
		{7, "n3"}, // 8 of 150, against 11 of 200 and 6 of 100
		{8, "n1"}, // 9 of 150
	} {
		b := boardOf(3).holds("n1", 10).holds("n2", 5).holds("n3", tc.held)
		b.node("n1").Room = Load{CPU: 16_000, Memory: 200 * unit}
		b.node("n3").Room = Load{}
		b.seat("x", 1)
		want(t, fmt.Sprintf("holding %d", tc.held), b.falls(), "x "+tc.to)
	}
	b := boardOf(2).holds("n1", 1, 1, 1).holds("n2", 1)
	b.node("n1").Room, b.node("n2").Room = Load{}, Load{}
	want(t, "nobody says any, and n1 has two more", b.given(), "n1-a n2")
	b.seat("x", 1)
	want(t, "nobody says any", b.falls(), "x n2")
}

// ── which seat a node gives away ─────────────────────────────────────

// A MOVE HAS TO BE WORTH AN INTERRUPTED AGENT: the taker is left under three quarters
// as full as the giver was, and both less full than that. The one that evens most
// goes first.
func TestASeatIsGivenOnlyWhereThatIsWorthAnInterruptedAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		n1, n2 []int64
		given  []string
	}{
		{"even", []int64{1, 1, 1}, []int64{1, 1, 1}, nil},
		{"two apart", []int64{1, 1, 1, 1, 1}, []int64{1, 1, 1}, nil},
		{"three apart", []int64{1, 1, 1, 1, 1}, []int64{1, 1}, []string{"n1-a n2"}},
		{"one node has all", []int64{1, 1, 1, 1, 1, 1, 1, 1}, nil, []string{"n1-a n2"}},
		{"one seat is the whole of it", []int64{9}, nil, nil},
		{"the heavy one evens most", []int64{1, 2, 6}, nil, []string{"n1-c n2"}},
		{"the heavy one only swaps the two", []int64{1, 1, 9}, nil, []string{"n1-a n2"}},
	} {
		want(t, tc.name, boardOf(2).holds("n1", tc.n1...).holds("n2", tc.n2...).given(), tc.given...)
	}
}

// A PASS GIVES TWO AT MOST, AND A NODE GETS ONE AT A TIME: weighed with the next while the
// first still starts, it would be given more than it can take before it says so.
//
// Mutation: leave a node open to more once it is given one, and n2 gets two.
func TestAPassGivesTwoAndANodeGetsOneAtATime(t *testing.T) {
	t.Parallel()
	eight := []int64{1, 1, 1, 1, 1, 1, 1, 1}
	want(t, "one empty node", boardOf(2).holds("n1", eight...).given(), "n1-a n2")
	want(t, "two", boardOf(3).holds("n1", eight...).given(), "n1-a n2", "n1-b n3")
	want(t, "three", boardOf(4).holds("n1", eight...).given(), "n1-a n2", "n1-b n3")
	want(t, "two full nodes and three empty", boardOf(5).holds("n1", eight...).holds("n2", eight...).given(),
		"n1-a n3", "n1-b n5", "n2-a n4")
}

// A NODE WHOSE LOAD IS ABOUT TO CHANGE NEITHER GETS A SEAT NOR GIVES ONE: it says that it is
// starting some, or a free one falls to it. Weighed by what it holds now it would be given what it
// has to give on, or give away what it has no more than its part of.
//
// Mutations: go by either sign alone, keep only the getting or only the giving from it, or let
// its own move go ahead once the other has been ready for long.
func TestANodeWhoseLoadIsAboutToChangeNeitherGetsNorGives(t *testing.T) {
	t.Parallel()
	for _, who := range []string{"n1", "n2"} { // the giver, the taker
		b := boardOf(2).holds("n1", 1, 1, 1, 1, 1)
		b.node(who).Starting = true
		want(t, who+" is starting seats", b.given())
		n1 := Spread{Moves: 2}
		b.arrange(&n1, "n1", 0)
		want(t, who+" is for long", moved(b.arrange(&n1, "n1", Patience).Give))
		b.node(who).Starting = false
		want(t, who+" no longer is", b.given(), "n1-a n2")

		b.seat("x", 1, who)
		want(t, "one falls to "+who, b.given())
		if part := b.arrange(&Spread{Moves: 2}, "n1", 0); !part.Unsettled {
			t.Errorf("with a seat falling to %s, n1 says it is settled: it would not look again", who)
		}
		// ONE SOME NODE FAILED KEEPS NOBODY WAITING: it falls to one node after another for as
		// long as none can start it.
		want(t, "one that "+who+" failed", b.fails(who, b.seats[len(b.seats)-1].ID, 1).given(), "n1-a n2")
	}
}

// A NODE THAT TAKES NO SEAT NOW GIVES ITS OWN AWAY though one falls to it: that one waits for
// it to take seats again, and until then its level stays as it is.
//
// Mutation: go by what falls to it, and it keeps them all.
func TestANodeThatTakesNoneStillGives(t *testing.T) {
	t.Parallel()
	b := boardOf(2).holds("n1", 1, 1, 1, 1, 1)
	b.seat("x", 1, "n1")
	b.look.Last["x"] = "n1"
	want(t, "while it takes seats", b.given())
	b.node("n1").Closed = true
	want(t, "while it takes none", b.given(), "n1-a n2")
}

// A SEAT IS GIVEN ONLY WHERE IT THEN FALLS. A node that is starting others gets none, and yet
// every node would deal the freed seat to it where it is emptier by enough than the one that is
// ready: the seat would lie there, and its giver, for which the one it named is still ready,
// would give the next as well.
//
// Mutation: give it without asking where it falls, and n1-a goes to n2.
func TestASeatIsGivenOnlyWhereItThenFalls(t *testing.T) {
	t.Parallel()
	fleet := func(third ...int64) *board {
		return boardOf(3).holds("n1", 4, 4, 4, 4).holds("n2", 4).holds("n3", third...)
	}
	b := fleet()
	b.node("n3").Starting = true
	want(t, "an empty node is starting others", b.given())
	n1 := Spread{Moves: 2}
	b.arrange(&n1, "n1", 0)
	want(t, "for long", moved(b.arrange(&n1, "n1", Patience).Give))
	b.node("n3").Starting = false
	want(t, "it no longer is", b.given(), "n1-a n3", "n1-b n2")

	b = fleet(3)
	b.node("n3").Starting = true
	want(t, "one hardly emptier is", b.given(), "n1-a n2")
	delete(b.look.Holders, "n1-a")
	b.look.Last["n1-a"] = "n2"
	want(t, "where the seat then falls", b.falls(), "n1-a n2")
}

// NOR IS ONE WHERE THE NODE IT LEAVES STAYS AS FULL: an agent that only takes memory
// frees nothing of a node whose processors are what is busy.
func TestASeatIsNotGivenWhereItsNodeStaysAsFull(t *testing.T) {
	t.Parallel()
	b := boardOf(2)
	b.look.Loads[b.seat("builds", 1)] = Load{CPU: 4000}
	b.seat("writes", 1)
	b.look.Holders["builds"], b.look.Holders["writes"] = "n1", "n1"
	want(t, "off a node busy with another's builds", b.given())
}

// A GIVEN SEAT GOES WHERE IT MAY RUN, and to the node it leaves least full.
func TestAGivenSeatGoesToTheLeastFullNodeThatMayRunIt(t *testing.T) {
	t.Parallel()
	b := boardOf(4).holds("n3", 2).holds("n4", 1)
	for _, handle := range []string{"a", "b", "c", "d"} {
		b.seat(handle, 3, "n1", "n3", "n4")
		b.look.Holders[handle] = "n1"
	}
	got := b.arrange(&Spread{Moves: 1}, "n1", 0).Give
	want(t, "n2 is empty and may not run it", moved(got), "a n4")
	if len(got) == 1 && (got[0].Level != 12.0/100 || got[0].ToLevel != 4.0/100) {
		t.Errorf("the move says it takes n1 from %v and leaves n4 at %v, want 0.12 and 0.04", got[0].Level, got[0].ToLevel)
	}
}

// SEVERAL FULL NODES DO NOT ALL FILL THE SAME EMPTY ONE: each works out the others'
// moves with its own, in one order, and one of them has the turn.
func TestFullNodesDoNotAllFillTheSameEmptyOne(t *testing.T) {
	t.Parallel()
	five := []int64{1, 1, 1, 1, 1}
	b := boardOf(5).holds("n1", five...).holds("n2", five...).holds("n3", five...).holds("n4", five...)
	want(t, "four nodes of five and an empty one", b.given(), "n1-a n5")
}

// A NODE MAKES A MOVE ONLY ONCE IT HOLDS OF THE FLEET AS IT IS: one that is worth
// making only after another node's would interrupt an agent for nothing where that
// one is never made.
func TestAMoveThatRestsOnAnotherWaitsForIt(t *testing.T) {
	t.Parallel()
	b := boardOf(3).holds("n2", 1, 1, 1, 1).holds("n3", 3)
	for _, handle := range []string{"a", "b", "c"} {
		b.seat(handle, 4, "n1", "n2")
		b.look.Holders[handle] = "n1"
	}
	want(t, "n1 gives n2 one, which then has too many", b.given(), "a n2")
	if part := b.arrange(&Spread{Moves: 2}, "n2", 0); !part.Unsettled {
		t.Error("n2 has a move to come and says it is settled, so it would not look again")
	}
	b.look.Holders["a"] = "n2"
	want(t, "once it has", b.given(), "n2-a n3")
}

// A NODE THAT NEVER MAKES ITS MOVE HOLDS NOBODY UP FOR LONG: the ones the order puts
// first go first, and after a while the next node makes its own best move anyway.
func TestAMoveWaitsForTheOnesBeforeItOnlySoLong(t *testing.T) {
	t.Parallel()
	b := boardOf(3).holds("n1", 3, 3, 3).holds("n2", 1, 1, 1, 1, 1)
	for _, handle := range []string{"n1-a", "n1-b", "n1-c"} {
		b.look.Staying[handle] = struct{}{} // n1 can give none of them now
	}
	var n1, n2 Spread
	n1.Moves, n2.Moves = 2, 2
	for _, at := range []struct {
		after time.Duration
		gives []string
	}{
		{0, nil}, {Patience - time.Second, nil}, {Patience, []string{"n2-a n3"}},
		// Not another at once: the fleet has yet to show what the first did.
		{Patience + 5*time.Second, nil}, {2 * Patience, []string{"n2-a n3"}},
	} {
		part := b.arrange(&n2, "n2", at.after)
		want(t, "n2 after "+at.after.String(), moved(part.Give), at.gives...)
		if !part.Unsettled {
			t.Errorf("after %s n2 says it is settled with a move to come", at.after)
		}
		if part = b.arrange(&n1, "n1", at.after); len(part.Give) > 0 || !part.Unsettled {
			t.Errorf("after %s n1, whose seats all stay, has %+v; want nothing given and not settled", at.after, part)
		}
	}
}

// THE WAIT IS FOR A NODE THAT IS READY, and begins as it is: one that is starting seats, that
// a free one falls to, or that nobody watched for a while has yet to show what it has room for.
//
// Mutation: count from the first look, and n2 gives as n3 is done starting.
func TestTheWaitOfAnOwnMoveBeginsAsItsNodeIsReady(t *testing.T) {
	t.Parallel()
	b := boardOf(3).holds("n1", 3, 3, 3).holds("n2", 1, 1, 1, 1, 1)
	for _, handle := range []string{"n1-a", "n1-b", "n1-c"} {
		b.look.Staying[handle] = struct{}{} // n1 has the turn, and can give none of them
	}
	n2 := Spread{Moves: 2}
	gives := func(what string, after time.Duration, given ...string) {
		t.Helper()
		want(t, what, moved(b.arrange(&n2, "n2", after).Give), given...)
	}
	b.node("n3").Starting = true
	gives("while n3 starts seats", 0)
	b.node("n3").Starting = false
	gives("as it is done", Patience)
	n2.Forget()
	gives("once nobody watched", 2*Patience)
	gives("a wait after that", 3*Patience, "n2-a n3")
}

// A SEAT THAT CANNOT GO NOW KEEPS NO OTHER: in its place goes the one of the rest that evens
// most, to the node whose turn it is.
//
// Mutation: give the one the order names or none, and a node whose heaviest agent is always at
// work gives a minute late each time.
func TestAnotherGoesInTheStayingOnesPlace(t *testing.T) {
	t.Parallel()
	b := boardOf(2).holds("n1", 3, 2, 2)
	b.look.Staying["n1-a"] = struct{}{} // the one that evens most
	want(t, "with n1-a at work", b.given(), "n1-b n2")
	b.look.Staying["n1-b"], b.look.Staying["n1-c"] = struct{}{}, struct{}{}
	want(t, "with all three", b.given())
}

// NOTHING IS GIVEN TO A NODE THAT WOULD NOT START IT: one that takes none, one that says it
// fails, and one whose row counts a failure of that very seat, or of as many as it can name.
// That it failed another says nothing of this one, or one broken agent would stop the whole
// fleet from evening out.
//
// Mutations: ignore any of the four, or take a failure of another seat for one of all.
func TestNothingIsGivenToANodeThatWouldNotStartIt(t *testing.T) {
	t.Parallel()
	fleet := func() *board { return boardOf(3).holds("n1", 1, 1, 1, 1, 1, 1, 1, 1).holds("n3", 7) }
	want(t, "n2 takes seats", fleet().given(), "n1-a n2")

	b := fleet()
	b.node("n2").Closed = true
	want(t, "n2 takes none", b.given())
	b = fleet()
	b.node("n2").Failing = true
	want(t, "n2 says it fails", b.given())
	b = fleet()
	want(t, "n2 failed one", b.fails("n2", b.seats[0].ID, 1).given(), "n1-b n2")
	want(t, "n2 failed as many as it can name", fleet().fill("n2", MaxFailed, 1).given())
	want(t, "and may try them again", fleet().fill("n2", MaxFailed, 0).given(), "n1-a n2")
}

// ONE THAT FAILED THERE BEFORE GOES ONLY WHERE NO OTHER IS WORTH IT, though it may be tried
// again and would even most: it would be the one to go, and to come back, each time it may.
//
// Mutation: look at both alike, and n1-a goes.
func TestASeatThatFailedThereBeforeIsTheLastToGo(t *testing.T) {
	t.Parallel()
	b := boardOf(2).holds("n1", 3, 2, 2)
	b.fails("n2", b.seats[0].ID, 0)
	want(t, "with others to give", b.given(), "n1-b n2")
	b.fails("n2", b.seats[1].ID, 1).fails("n2", b.seats[2].ID, 2)
	want(t, "with those n2 lately failed", b.given(), "n1-a n2")
}

// A SEAT ITS OWN NODE LATELY FAILED WEIGHS NOTHING THERE: it is being tried again, and the
// node's other seats would leave each time that it starts, and come back as it fails.
//
// Mutation: weigh it, and n1 gives a sound agent away.
func TestASeatBeingTriedAgainDrivesNoOtherAway(t *testing.T) {
	t.Parallel()
	b := boardOf(2).holds("n1", 1, 1, 1).holds("n2", 1, 1, 1)
	id := b.seat("broken", 9, "n1")
	b.look.Holders["broken"] = "n1"
	want(t, "as it is tried again", b.fails("n1", id, 1).given())
	want(t, "a seat that starts", b.fails("n1", id, 0).given(), "n1-a n2")
}

// A NODE THAT LETS A SEAT LIE IS GIVEN NONE FOR A WHILE: it says that it takes seats, and one
// given to it would lie there too. Not where it said that it takes none, or that it is starting
// others, nor for a seat some node failed; and what is free still falls to it.
//
// Mutations: rest it in any of the three, never, or for good.
func TestANodeThatLetsASeatLieRests(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		as    func(*board, uuid.UUID)
		rests bool
	}{
		{"it takes seats", func(*board, uuid.UUID) {}, true},
		{"it took none", func(b *board, _ uuid.UUID) { b.node("n2").Closed = true }, false},
		{"it was starting others", func(b *board, _ uuid.UUID) { b.node("n2").Starting = true }, false},
		{"n3 failed the seat", func(b *board, id uuid.UUID) { b.fails("n3", id, 1) }, false},
	} {
		b := boardOf(3).holds("n1", 1, 1, 1, 1, 1, 1).holds("n3", 1, 1, 1, 1, 1)
		id := b.seat("x", 1, "n2", "n3")
		b.look.Last["x"] = "n2"
		n1 := Spread{Moves: 2}
		b.arrange(&n1, "n1", 0)
		tc.as(b, id)
		b.arrange(&n1, "n1", Wait) // which passes n2 over
		b.look.Holders["x"] = "n3"
		b.node("n2").Closed, b.node("n2").Starting = false, false
		gives := func(what string, after time.Duration, rests bool) {
			t.Helper()
			var given []string
			if !rests {
				given = []string{"n1-a n2"}
			}
			want(t, tc.name+", "+what, moved(b.arrange(&n1, "n1", after).Give), given...)
		}
		gives("at once", Wait+time.Second, tc.rests)
		gives("much later", Wait+Rest-time.Second, tc.rests)
		gives("a rest later", Wait+Rest, false)
	}
}

// resting is what n1 keeps of a fleet in which n2, which holds nothing, has just let a seat
// lie that n3 has taken since.
func resting(t *testing.T) (*board, *Spread) {
	t.Helper()
	b := boardOf(3).holds("n1", 1, 1, 1, 1, 1, 1).holds("n3", 1, 1, 1, 1, 1)
	b.seat("x", 1, "n2", "n3")
	b.look.Last["x"] = "n2"
	n1 := &Spread{Moves: 2}
	b.arrange(n1, "n1", 0)
	b.arrange(n1, "n1", Wait)
	b.look.Holders["x"] = "n3"
	want(t, "while n2 rests, n1 gives", moved(b.arrange(n1, "n1", Wait+time.Second).Give))
	return b, n1
}

// ITS REST IS OVER ONCE IT TAKES SEATS AFTER ALL, or restarts: a node says that it takes none
// before it is ready, and its row is gone in between. One slow pass would otherwise leave a sound
// node without an agent for an hour.
//
// Mutations: rest on whatever it takes, says, or is gone for.
func TestARestEndsWithWhatItWasFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		as, andThen func(*board)
	}{
		{"it takes one", func(b *board) { b.seat("y", 1); b.look.Holders["y"] = "n2" }, func(*board) {}},
		{"it says it takes none", func(b *board) { b.node("n2").Closed = true }, func(b *board) { b.node("n2").Closed = false }},
		{"it is gone", func(b *board) { b.node("n2").Withdrawn = true }, func(b *board) { b.node("n2").Withdrawn = false }},
	} {
		b, n1 := resting(t)
		tc.as(b)
		b.arrange(n1, "n1", Wait+2*time.Second)
		tc.andThen(b)
		want(t, tc.name+", then n1 gives", moved(b.arrange(n1, "n1", Wait+3*time.Second).Give), "n1-a n2")
	}
}

// WHAT IS FREE FALLS TO A NODE AT REST LAST, and one whose lease names another never leaves that
// one for it: it would lie there for one more wait.
//
// Mutations: deal either kind by how full the nodes are alone, or nothing to one at rest.
func TestANodeAtRestIsDealtASeatLast(t *testing.T) {
	t.Parallel()
	b, n1 := resting(t)
	b.seat("was-n1s", 1, "n1", "n2")
	b.look.Last["was-n1s"] = "n1"
	b.seat("new", 1)
	b.seat("n2s-alone", 1, "n2")
	b.arrange(n1, "n1", Wait+2*time.Second)
	for seat, node := range map[string]string{"was-n1s": "n1", "new": "n3", "n2s-alone": "n2"} {
		if to := n1.falls[seat].to; to != node {
			t.Errorf("%s falls to %s; want %s", seat, to, node)
		}
	}
	want(t, "to n2, by its own reckoning", b.arrange(&Spread{Moves: 2}, "n2", 0).Claim, "n2s-alone", "was-n1s", "new")
}

// WHERE NOBODY CAN READ WHAT THE AGENTS USE, free seats are dealt all the same, by what was
// read before, and none is moved: a statistic holds no agent back, and none is interrupted
// without it. The node looks again at once, and a move waits its whole time from then.
func TestLoadsThatCannotBeReadDealFreeSeatsAndMoveNone(t *testing.T) {
	t.Parallel()
	b := boardOf(2).holds("n1", 9, 1).holds("n2", 1, 1, 1)
	b.seat("x", 1)
	b.look.Unread = true
	want(t, "the free seat, by what was read before", b.falls(), "x n2")
	b.look.Loads = nil
	want(t, "by number, where nothing was", b.falls(), "x n1")

	b = boardOf(3).holds("n1", 3, 3, 3).holds("n2", 1, 1, 1, 1, 1)
	for _, handle := range []string{"n1-a", "n1-b", "n1-c"} {
		b.look.Staying[handle] = struct{}{}
	}
	n2 := Spread{Moves: 2}
	b.arrange(&n2, "n2", 0)
	b.look.Unread = true
	if part := b.arrange(&n2, "n2", Patience); len(part.Give) > 0 || !part.Unsettled {
		t.Errorf("a node that could not read the loads has %+v; want nothing given and not settled", part)
	}
	b.look.Unread = false
	want(t, "read again", moved(b.arrange(&n2, "n2", Patience+time.Second).Give))
	want(t, "a wait later", moved(b.arrange(&n2, "n2", 2*Patience+time.Second).Give), "n2-a n3")
}

// A NODE THAT IS NOT PLACING SEATS HAS NO PART, whatever is free.
func TestANodeNotPlacingSeatsHasNoPart(t *testing.T) {
	t.Parallel()
	b := boardOf(2).holds("n2", 1, 1, 1, 1)
	b.seat("x", 1)
	b.node("n1").Withdrawn = true
	if part := b.arrange(&Spread{Moves: 2}, "n1", 0); !reflect.DeepEqual(part, Arrangement{}) {
		t.Errorf("a withdrawn node has %+v", part)
	}
	want(t, "its peer", b.falls(), "x n2")
}

// ── what a node lacks ────────────────────────────────────────────────

// A FREE SEAT FALLS TO THE NODE THAT SERVES IT BEST, however full that one is, and goes back to
// its last node only where none serves it better. Of those it goes to the least full, and where
// each of them failed it, to one that serves it worse.
//
// Mutations: go by how full they are first; go back whatever the last one lacks; go by how a
// node serves it before how often it failed it; leave a node for an emptier one that serves it worse.
func TestAFreeSeatFallsToTheNodeThatServesItBest(t *testing.T) {
	t.Parallel()
	fleet := func() *board {
		b := boardOf(3).holds("n1", 9).holds("n2", 4)
		b.seat("x", 1)
		return b.needs("x", coder).lacks("n3", npx)
	}
	want(t, "an empty node without a tool's program", fleet().falls(), "x n2")
	for last, to := range map[string]string{"n1": "n2", "n2": "n2", "n3": "n2"} {
		b := fleet()
		b.look.Last["x"] = last
		want(t, "last on "+last, b.falls(), "x "+to)
	}
	b := fleet()
	b.node("n1").Closed, b.node("n2").Closed = true, true
	want(t, "while the others take none", b.falls(), "x n3")

	b = fleet()
	b.fails("n1", seatID("x"), 1).fails("n2", seatID("x"), 1)
	want(t, "after the others failed it", b.falls(), "x n3")

	b = boardOf(2).lacks("n1", docker).lacks("n2", signed, spare)
	b.seat("x", 1)
	want(t, "no container, or no sign-in", b.needs("x", coder).falls(), "x n2")
}

// A SEAT THAT ONE NODE SERVES BEST IS DEALT BEFORE A HEAVIER ONE that two do: dealt after it, it
// would go to the same node, on top of it.
//
// Mutation: count every node that may take it.
func TestASeatThatOneNodeServesBestIsDealtBeforeAHeavierOne(t *testing.T) {
	t.Parallel()
	b := boardOf(2)
	b.seat("a-heavy", 6)
	b.seat("x", 2)
	want(t, "one of two has x's tools", b.needs("x", coder).lacks("n2", npx).falls(), "a-heavy n2", "x n1")
}

// A SEAT WAITS FOR THE NODE IT WAS ON WHERE NO OTHER IS SIGNED IN FOR IT: anywhere else its turns
// would be refused, and an agent that is refused twice stands still until a person resumes it. It
// falls to one as soon as one is signed in, or as its own may take it again. And it holds up
// nobody: no node counts as busy for a seat that falls to none.
//
// ONE THAT WAS NOWHERE, or whose last node is not signed in either or may no longer have it, is
// dealt like any other: nothing says it would fare better anywhere.
//
// Mutations: deal it all the same; have it wait wherever nobody is signed in; have it wait for a
// node that its placement leaves out; keep a fall of it; say nothing of it.
func TestASeatWaitsForItsNodeWhereNoOtherIsSignedIn(t *testing.T) {
	t.Parallel()
	fleet := func(last string) *board {
		b := boardOf(3).holds("n1", 1, 1, 1, 1, 1, 1, 1, 1, 1)
		b.seat("x", 1)
		b.look.Last["x"] = last
		return b.needs("x", coder).lacks("n1", signed, spare).lacks("n2", signed, spare).lacks("n3", docker)
	}
	for last, falls := range map[string][]string{"gone": nil, "n3": nil, "": {"x n2"}, "n2": {"x n2"}} {
		b := fleet(last)
		want(t, fmt.Sprintf("last on %q", last), b.falls(), falls...)
		for _, n := range b.nodes {
			var waits []string
			if falls == nil {
				waits = []string{"x"}
			}
			want(t, fmt.Sprintf("waiting by %s's reckoning, last on %q", n.ID, last),
				b.arrange(&Spread{Moves: 2}, n.ID, 0).Waiting, waits...)
		}
	}
	want(t, "once n1 is signed in", fleet("gone").lacks("n1").falls(), "x n1")
	want(t, "once its own node has a container", fleet("n3").lacks("n3", signed, spare).falls(), "x n3")
	want(t, "the moves beside it", fleet("gone").given(), "n1-a n2", "n1-b n3")

	pinned := boardOf(2).lacks("n1", signed, spare).lacks("n2", signed, spare)
	pinned.seat("x", 1, "n1")
	pinned.look.Last["x"] = "n2"
	want(t, "a seat that may no longer be where it was", pinned.needs("x", coder).falls(), "x n1")
	pinned.seats[0].Placement = SeatPlacement{Node: "n1"}
	pinned.look.Last["x"] = "gone"
	want(t, "one pinned elsewhere since", pinned.falls(), "x n1")
}

// A SEAT FREE FOR LONG GOES TO NO NODE THAT SERVES IT WORSE while the one it falls to goes on
// taking others: that one is ready for it soon, and from the other it would be moved again.
//
// Mutation: pass over a node for any that is ready.
func TestASeatWaitsLongerForANodeThatServesItBetter(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		lacks []Thing // of n2, which is ready all along
		falls []string
	}{
		{nil, []string{"x"}},
		{[]Thing{npx}, nil},
	} {
		b := boardOf(2).holds("n2", 9).lacks("n2", tc.lacks...)
		b.seat("x", 1)
		b.needs("x", coder).look.Last["x"] = "n1"
		b.node("n1").Starting = true
		var n2 Spread
		for at := time.Duration(0); at < Patience; at += Wait / 2 {
			handle := fmt.Sprintf("taken-%s", at)
			b.seat(handle, 1)
			b.look.Holders[handle] = "n1"
			want(t, fmt.Sprintf("after %s beside one that lacks %v", at, tc.lacks), b.arrange(&n2, "n2", at).Claim)
		}
		want(t, fmt.Sprintf("after a minute beside one that lacks %v", tc.lacks), b.arrange(&n2, "n2", Patience).Claim, tc.falls...)
	}
}

// A SEAT THAT ANOTHER NODE SERVES BETTER IS GIVEN THERE, WHATEVER ROOM EITHER HAS: the one that is
// served worst first, to the node that serves it best, and one a pass, with nothing else.
//
// Mutations: give it only where that evens the fleet; give the first one in name; give it to the
// emptiest that serves it better; give two; give it beside an evening move; say that it goes for what
// both are without, for what its work doesn't miss here, or for nothing.
func TestASeatGoesWhereItIsServedBetter(t *testing.T) {
	t.Parallel()
	b := boardOf(3).holds("n1", 1, 1, 1).holds("n2", 20).holds("n3", 30)
	b.needs("n1-a", Needs{Tools: []Thing{npx}}).needs("n1-b", coder)
	b.lacks("n1", npx, signed, spare).lacks("n2", npx)
	var n1 Spread
	n1.Moves = 2
	got := b.arrange(&n1, "n1", 0)
	want(t, "what n1 gives first", moved(got.Give), "n1-b n3")
	if !got.Unsettled || len(got.Give) != 1 || !slices.Equal(got.Give[0].For, []Thing{signed, spare, npx}) {
		t.Errorf("it is %+v, want a move for the sign-ins and the program that n3 has, and another look", got)
	}
	b.look.Holders["n1-b"] = "n3"
	want(t, "what it gives then", moved(b.arrange(&n1, "n1", time.Second).Give), "n1-a n3")
	b.look.Holders["n1-a"] = "n3"
	got = b.arrange(&n1, "n1", 2*time.Second)
	want(t, "what it gives once each is served whole", moved(got.Give))
	if got.Unsettled {
		t.Error("it looks again though there is nothing left to give")
	}
	want(t, "what the others give", append(moved(b.arrange(&Spread{Moves: 2}, "n2", 0).Give), moved(b.arrange(&Spread{Moves: 2}, "n3", 0).Give)...))

	b = boardOf(2).holds("n1", 1, 20, 20, 20).lacks("n1", npx).lacks("n2", ProgramThing.Named("uvx"))
	want(t, "while the fleet is uneven", b.needs("n1-a", coder).given(), "n1-a n2")
	b.lacks("n1")
	if even := b.arrange(&Spread{Moves: 2}, "n1", 0).Give; len(even) != 1 || even[0].For != nil {
		t.Errorf("once each is served whole it gives %+v, want one for room", even)
	}

	b = boardOf(2).holds("n1", 1).needs("n1-a", coder).lacks("n1", npx, signed, spare).lacks("n2", npx)
	if some := b.arrange(&Spread{Moves: 2}, "n1", 0).Give; len(some) != 1 || !slices.Equal(some[0].For, []Thing{signed, spare}) {
		t.Errorf("to a node that is only signed in it gives %+v, want it for the sign-ins", some)
	}

	b = boardOf(2).holds("n1", 1).needs("n1-a", either).lacks("n1", docker, signed).lacks("n2", signed)
	if other := b.arrange(&Spread{Moves: 2}, "n1", 0).Give; len(other) != 1 || !slices.Equal(other[0].For, []Thing{docker}) {
		t.Errorf("to a node where its work goes the other way it gives %+v, want it for the container", other)
	}

	b = boardOf(2).holds("n1", 1).needs("n1-a", Needs{Work: either.Work, Tools: []Thing{npx}})
	b.lacks("n1", docker, npx).lacks("n2", direct)
	if tools := b.arrange(&Spread{Moves: 2}, "n1", 0).Give; len(tools) != 1 || !slices.Equal(tools[0].For, []Thing{npx}) {
		t.Errorf("to a node where its work goes the other way, and no better, it gives %+v, want it for the tool", tools)
	}
}

// IT IS GIVEN ONLY TO A NODE THAT WILL START IT NOW, as any seat is, and waits for that one rather
// than go to a second best: what goes there is moved again. One with a turn at work stays.
//
// Mutations: give it to one that takes none, lately failed it or starts nothing; give it to one
// that it then does not fall to; give it to the second best while the best starts others; give
// it while this node starts others.
func TestASeatIsGivenOnlyWhereItIsServedBetterNow(t *testing.T) {
	t.Parallel()
	x := seatID("n1-a")
	for _, tc := range []struct {
		name    string
		changes func(b *board)
		gives   []string
		again   bool // it has to look again without anything changing
	}{
		{"both are ready", func(*board) {}, []string{"n1-a n3"}, true},
		{"n3 takes none", func(b *board) { b.node("n3").Closed = true }, []string{"n1-a n2"}, true},
		{"n3 starts nothing it tries", func(b *board) { b.node("n3").Failing = true }, []string{"n1-a n2"}, true},
		{"n3 lately failed it", func(b *board) { b.fails("n3", x, 1) }, []string{"n1-a n2"}, true},
		{"n3 failed it long ago", func(b *board) { b.fails("n3", x, 0) }, []string{"n1-a n3"}, true},
		{"n3 is starting others", func(b *board) { b.node("n3").Starting = true }, nil, true},
		{"n1 is starting others", func(b *board) { b.node("n1").Starting = true }, nil, true},
		{"its turn is at work", func(b *board) { b.look.Staying["n1-a"] = struct{}{} }, nil, false},
		{"nobody says what agents use", func(b *board) { b.look.Unread = true }, nil, true},
	} {
		b := boardOf(3).holds("n1", 1).holds("n2", 1).holds("n3", 1)
		b.needs("n1-a", coder).lacks("n1", npx, signed, spare).lacks("n2", npx)
		tc.changes(b)
		got := b.arrange(&Spread{Moves: 2}, "n1", 0)
		want(t, tc.name, moved(got.Give), tc.gives...)
		if got.Unsettled != tc.again {
			t.Errorf("%s: it looks again %v, want %v", tc.name, got.Unsettled, tc.again)
		}
	}
}

// TO EVEN THE FLEET OUT A SEAT GOES ONLY TO A NODE THAT SERVES IT AS WELL: to one that serves it
// worse, it would lose by it, and one that serves it better is given it whatever the levels are,
// which holds up no other node's evening. While that one is busy it goes to no other for its room
// either; one that starts nothing it tries, which may be for long, holds nothing up.
//
// Mutations: even it out to one that serves it worse, or better; count on a fuller node's move of a
// seat that a third one serves better; or even nothing out beside one that starts nothing.
func TestASeatIsEvenedOutOnlyAmongNodesThatServeItAsWell(t *testing.T) {
	t.Parallel()
	full := func(needs Needs) *board {
		b := boardOf(2).holds("n1", 1, 1, 1, 1)
		for _, handle := range []string{"n1-a", "n1-b", "n1-c", "n1-d"} {
			b.needs(handle, needs)
		}
		return b
	}
	want(t, "n2 lacks what they need", full(coder).lacks("n2", npx).given())
	want(t, "n2 lacks what they don't need", full(Needs{}).lacks("n2", npx).given(), "n1-a n2")
	want(t, "both lack what they need", full(coder).lacks("n1", npx).lacks("n2", npx).given(), "n1-a n2")
	b := full(coder).lacks("n2", npx)
	b.node("n1").Closed = true // it would not have them back, and serves them better all the same
	want(t, "n2 lacks what they need, and n1 takes none", b.given())

	b = boardOf(3).holds("n1", 1, 1, 1, 1).holds("n3", 3).needs("n3-a", coder).lacks("n3", npx)
	b.seat("pinned", 3, "n3")
	b.look.Holders["pinned"] = "n3"
	want(t, "n3 is fuller, and all it may give is better off with n2", b.given(), "n1-a n2", "n3-a n2")
	b.lacks("n2", npx)
	want(t, "n3 is fuller, and all it may give is better off with n1", b.given(), "n1-a n2", "n3-a n1")

	b = full(coder).lacks("n1", npx).lacks("n2", npx)
	b.nodes = append(b.nodes, NodeProfile{ID: "n3", Room: b.node("n1").Room, Starting: true})
	want(t, "n3 has it, and is starting others", b.given())
	b.node("n3").Starting, b.node("n3").Failing = false, true
	want(t, "n3 has it, and starts nothing it tries", b.given(), "n1-a n2")
}

// ── a whole fleet over time ──────────────────────────────────────────

// A FLEET COMES TO REST WHATEVER HAPPENS TO IT, every seat that some node can start held, each
// where it is served as well as it can be, and nothing moving any more, though each node reads
// and acts on its own: with nodes that die, join, take none, or start nothing; machines that
// lose what the agents need and get it back; seats that some or all nodes fail; starts that
// take from a second to two minutes; and use that no two nodes read at the same moment.
//
// `go test -fuzz FuzzAFleetComesToRest` runs more of them.
func FuzzAFleetComesToRest(f *testing.F) {
	for seed := range uint64(24) {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, seed uint64) {
		w := newWorld(seed)
		w.settle(t, "at first")
		for range 6 {
			w.settle(t, w.happens())
		}
	})
}

const (
	pass    = 5 * time.Second // internal/seat's SweepInterval
	claims  = 4               // its ClaimLimitPerSweep
	backoff = 45 * time.Second
	still   = 10 * time.Minute
)

// world is a simulated fleet: the truth its nodes read, and what is to happen next.
type world struct {
	rng    *rand.Rand
	now    time.Duration
	all    []*member // every node there ever was, by name
	seats  []Seat
	loads  map[uuid.UUID]Load
	holder map[string]string
	last   map[string]string
	broken map[string]bool // "seat node" that never starts
	stay   map[string]struct{}
	given  int
	change time.Duration // when a seat last came to rest somewhere or left
}

// machine is what the nodes of a [world] may lack.
var machine = []Thing{docker, direct, claude, codex, signed, spare, npx}

// member is one node of a [world]: its row, its own [Spread], and the pass it is in
// the middle of.
type member struct {
	NodeProfile
	up, down bool // live; and able to start nothing
	spread   Spread
	due      time.Duration // when it acts next
	began    time.Duration // when its pass did
	give     []Move
	claim    []string
	took     int
	taking   string // the seat it is starting
	waits    map[string]time.Duration
	failures Failures
	plan     Plan // its last pass's
}

func newWorld(seed uint64) *world {
	w := &world{rng: rand.New(rand.NewPCG(seed, 7)), loads: map[uuid.UUID]Load{}, holder: map[string]string{},
		last: map[string]string{}, broken: map[string]bool{}, stay: map[string]struct{}{}}
	for i := range 1 + w.rng.IntN(7) {
		m := &member{NodeProfile: NodeProfile{ID: fmt.Sprintf("n%d", i),
			Labels: map[string]string{"half": fmt.Sprint(i % 2), "third": fmt.Sprint(i % 3)},
			Room:   Load{CPU: 2000 << w.rng.IntN(4), Memory: []int64{4096, 8192, 24_576, 65_536}[w.rng.IntN(4)]}}}
		for _, thing := range machine {
			if w.rng.IntN(5) == 0 {
				m.Lacks = append(m.Lacks, thing)
			}
		}
		w.all = append(w.all, m)
	}
	for i := range 1 + w.rng.IntN(30) {
		w.hire(fmt.Sprintf("s%02d", i))
	}
	for i, m := range w.all {
		if i == 0 || w.rng.IntN(7) > 0 {
			w.start(m)
		}
	}
	return w
}

func (w *world) hire(handle string) {
	seat := Seat{ID: seatID(handle), Handle: handle}
	switch w.rng.IntN(10) {
	case 0:
		seat.Placement.Node = w.any().ID
	case 1, 2:
		seat.Placement.Labels = map[string]string{"half": "1"}
	case 3:
		seat.Placement.Labels = map[string]string{"third": "0"}
	}
	seat.Needs = []Needs{{}, {}, coder, either, calls, {Work: [][]Way{{{In: []Thing{docker}}}}},
		{Work: [][]Way{{{SignIn: signed}}}}, {Tools: []Thing{npx}}}[w.rng.IntN(8)]
	w.seats = append(w.seats, seat)
	w.work(seat.ID)
	if w.rng.IntN(12) == 0 {
		for range 1 + w.rng.IntN(len(w.all)) {
			w.broken[handle+" "+w.any().ID] = true
		}
	}
}

// work gives a seat what its runs use: nothing for about half, and for the rest from
// a tenth of a core to several.
func (w *world) work(id uuid.UUID) {
	w.loads[id] = Load{}
	if w.rng.IntN(2) == 0 {
		cpu := int64(100 * (1 << w.rng.IntN(6)))
		w.loads[id] = Load{CPU: cpu, Memory: cpu * int64(1+w.rng.IntN(4))}
	}
}

func (w *world) any() *member { return w.all[w.rng.IntN(len(w.all))] }

func (w *world) start(m *member) {
	*m = member{NodeProfile: m.NodeProfile, up: true, down: m.down, spread: Spread{Moves: 2},
		due: w.now + w.within(pass), began: w.now - pass, waits: map[string]time.Duration{}}
	m.Starting = false
}

func (w *world) within(d time.Duration) time.Duration { return time.Duration(w.rng.Int64N(int64(d))) }

// happens changes one thing about the fleet and says what.
func (w *world) happens() string {
	m := w.any()
	switch w.rng.IntN(10) {
	case 0:
		if !m.up {
			w.start(m)
			return m.ID + " joins"
		}
		if up := slices.ContainsFunc(w.all, func(o *member) bool { return o != m && o.up }); !up {
			return "nothing"
		}
		m.up = false
		maps.DeleteFunc(w.holder, func(_, node string) bool { return node == m.ID })
		w.change = w.now
		return m.ID + " dies"
	case 1:
		m.Closed = !m.Closed
		return fmt.Sprintf("%s takes seats: %v", m.ID, !m.Closed)
	case 2:
		m.down = !m.down
		return fmt.Sprintf("%s can start seats: %v", m.ID, !m.down)
	case 3:
		handle := fmt.Sprintf("t%02d", len(w.seats))
		w.hire(handle)
		return handle + " is hired"
	case 4, 5:
		seat := w.seats[w.rng.IntN(len(w.seats))]
		w.work(seat.ID)
		return fmt.Sprintf("%s uses %+v", seat.Handle, w.loads[seat.ID])
	case 6, 7:
		thing := machine[w.rng.IntN(len(machine))]
		if i := slices.Index(m.Lacks, thing); i >= 0 {
			m.Lacks = slices.Delete(slices.Clone(m.Lacks), i, i+1)
			return fmt.Sprintf("%s has %s again", m.ID, thing)
		}
		m.Lacks = append(slices.Clone(m.Lacks), thing)
		return fmt.Sprintf("%s has no %s any more", m.ID, thing)
	case 8:
		seat := w.seats[w.rng.IntN(len(w.seats))]
		delete(w.holder, seat.Handle)
		w.change = w.now
		return seat.Handle + " comes free"
	default:
		seat := w.seats[w.rng.IntN(len(w.seats))]
		w.stay = map[string]struct{}{seat.Handle: {}}
		return seat.Handle + " cannot be given"
	}
}

// settle runs the fleet until nothing has changed for a while and every seat some
// node can start is held.
func (w *world) settle(t *testing.T, after string) {
	t.Helper()
	from, given := w.now, w.given
	w.change = w.now
	for w.now-w.change < still || w.unserved() != "" {
		if w.now-from > 3*time.Hour {
			t.Fatalf("after %s the fleet does not rest: given %d in three hours, last change %s ago, not served: %q",
				after, w.given-given, w.now-w.change, w.unserved())
		}
		next := slices.MinFunc(w.all, func(a, b *member) int {
			return cmp.Or(-compareBool(a.up, b.up), cmp.Compare(a.due, b.due), strings.Compare(a.ID, b.ID))
		})
		w.now = max(w.now, next.due)
		w.act(next)
	}
	if seat := w.misplaced(); seat != "" {
		t.Fatalf("after %s the fleet rests with %s", after, seat)
	}
	// Each seat of these fleets has at most moved twice for one thing that happened.
	if n := w.given - given; n > 2*len(w.seats) {
		t.Fatalf("after %s: %d seats of %d were given away", after, n, len(w.seats))
	}
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	default:
		return -1
	}
}

// unserved is a seat some live node could start and nobody holds: one that is signed in for it, or
// one that is not where none is and the seat waits for no other.
func (w *world) unserved() string {
	for _, seat := range w.seats {
		if _, held := w.holder[seat.Handle]; held {
			continue
		}
		upTo, was := Unsigned, (*member)(nil)
		for _, m := range w.all {
			if m.up && m.Fit(seat) < Unsigned {
				upTo = Short
			}
			if m.ID == w.last[seat.Handle] {
				was = m
			}
		}
		if upTo == Unsigned && was != nil && seat.Placement.Node == "" &&
			(!was.up || was.Fit(seat) == Unfit && seat.Placement.Matches(was.ID, was.Labels)) {
			continue
		}
		for _, m := range w.all {
			if m.up && !m.Closed && w.starts(m, seat.Handle) && m.Fit(seat) <= upTo {
				return seat.Handle
			}
		}
	}
	return ""
}

// misplaced is a seat on a node that cannot run it, or that serves it worse than one that seats are
// given to and that would start it, for all its holder knows.
func (w *world) misplaced() string {
	for _, seat := range w.seats {
		at := slices.IndexFunc(w.all, func(m *member) bool { return m.ID == w.holder[seat.Handle] })
		if _, stays := w.stay[seat.Handle]; at < 0 || stays {
			continue
		}
		m := w.all[at]
		for _, o := range w.all {
			row := w.row(o)
			_, lay := m.spread.lay[o.ID]
			if m.Fit(seat) == Unfit || o.up && !o.Closed && !row.Failing && !lay && row.failures(seat.ID) == 0 && o.Fit(seat) < m.Fit(seat) {
				return fmt.Sprintf("%s on %s, which serves it as %d, and %s as %d", seat.Handle, m.ID, m.Fit(seat), o.ID, o.Fit(seat))
			}
		}
	}
	return ""
}

func (w *world) starts(m *member, handle string) bool { return !m.down && !w.broken[handle+" "+m.ID] }

// act is a node's next step: the end of a start, one seat given or tried, or a pass.
func (w *world) act(m *member) {
	if handle := m.taking; handle != "" {
		m.taking = ""
		w.started(m, handle)
	}
	if len(m.give) > 0 {
		g := m.give[0]
		m.give = m.give[1:]
		if w.holder[g.Seat] == m.ID {
			delete(w.holder, g.Seat)
			w.last[g.Seat] = g.To
			w.given++
			w.change = w.now
		}
		m.due = w.now + w.within(2*time.Second)
		return
	}
	for m.took < claims && len(m.claim) > 0 {
		handle := m.claim[0]
		m.claim = m.claim[1:]
		if _, held := w.holder[handle]; held || m.Closed || m.waits[handle] > w.now {
			continue
		}
		m.Starting = m.Starting || m.failures.Count(began.Add(w.now), seatID(handle)) == 0
		w.holder[handle], w.last[handle] = m.ID, m.ID
		m.taking, m.due = handle, w.now+time.Second+w.within(3*time.Second)
		if w.rng.IntN(10) == 0 {
			m.due += w.within(2 * time.Minute)
		}
		return
	}
	m.Starting = false
	if w.now < m.began+pass {
		m.due = m.began + pass
		return
	}
	m.began, m.took, m.due = w.now, 0, w.now
	for _, seat := range w.seats {
		if _, stays := w.stay[seat.Handle]; !stays && w.holder[seat.Handle] == m.ID && m.Fit(seat) == Unfit {
			delete(w.holder, seat.Handle) // as the sweep lets go of it
			w.change = w.now
		}
	}
	m.plan = Compute(w.seats, w.row(m), w.rows())
	part := m.spread.Arrange(began.Add(w.now), m.plan, w.look())
	m.give, m.claim = part.Give, part.Claim
}

func (w *world) started(m *member, handle string) {
	if w.holder[handle] != m.ID {
		return // it came free meanwhile
	}
	if !w.starts(m, handle) {
		delete(w.holder, handle)
		m.failures.Note(began.Add(w.now), seatID(handle))
		m.waits[handle] = w.now + backoff
		return
	}
	m.failures.Started(began.Add(w.now), seatID(handle))
	m.took++
	w.change = w.now
}

func (w *world) rows() []NodeProfile {
	var out []NodeProfile
	for _, m := range w.all {
		if m.up {
			out = append(out, w.row(m))
		}
	}
	return out
}

func (w *world) row(m *member) NodeProfile {
	row, now := m.NodeProfile, began.Add(w.now)
	row.Failed, row.Failing = m.failures.Row(now), m.failures.Failing(now, m.plan)
	return row
}

// look is what a node reads now, no two of them quite the same of what the agents use.
func (w *world) look() Look {
	loads := map[uuid.UUID]Load{}
	for id, load := range w.loads {
		k := 98 + w.rng.Int64N(5)
		loads[id] = Load{CPU: load.CPU * k / 100, Memory: load.Memory * k / 100}
	}
	return Look{Holders: maps.Clone(w.holder), Last: w.last, Staying: w.stay, Loads: loads}
}
