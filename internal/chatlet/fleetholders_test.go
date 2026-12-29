package chatlet_test

import (
	"fmt"
	"math/rand"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
)

// A LOG THAT LOST ITS END TWICE TELLS WHO STILL HOLDS WHAT, over random histories of three nodes: each time one of them
// re-anchors, others may be away, and at the end a database is replaced, by an older copy or by none.
//
//   - NOBODY LOSES A ROOM UNNAMED: where a node goes on, and another one that held a room which the log and that node lack can
//     only take its rows afterwards, an answer or a refusal on the way named that other node.
//   - ONE LIST FOR EVERYBODY: two nodes asked at once name the same holders of the same record, and neither sends its operator
//     to the other while that one sends its own back.
//
// Mutations: name who stood in the newest generation alone; go by a peer's generation, not by its rows; send each operator to
// the peer that holds what the node itself lacks.
func TestALogThatLostItsEndTwiceTellsWhoHoldsIt(t *testing.T) {
	t.Parallel()
	seeds := make([]int, 60)
	for i := range seeds {
		seeds[i] = i
	}
	if os.Getenv("CREWLET_FLEET_SEEDS") != "" {
		seeds = fleetSeeds(t)
	}
	asked, held := make([]bool, len(seeds)), make([]bool, len(seeds))
	t.Run("seeds", func(t *testing.T) {
		for i, seed := range seeds {
			t.Run(strconv.Itoa(seed), func(t *testing.T) {
				t.Parallel()
				asked[i], held[i] = losesItsEndTwice(t, int64(seed))
			})
		}
	})
	if !slices.Contains(asked, true) || !slices.Contains(held, true) {
		t.Errorf("no node asked, or nobody held what it asked about, so these histories hold nothing")
	}
}

// losesItsEndTwice is the history of seed. It answers whether a node asked, and whether another one held what that one lacked.
func losesItsEndTwice(t *testing.T, seed int64) (asked, held bool) {
	r := rand.New(rand.NewSource(seed))
	w := newFleetWorld(t, "n1", "n2", "n3")
	w.runs = map[string]bool{"n1": true, "n2": true, "n3": true}
	room, kept := 0, map[string]*fleetNode{}
	writes := func(n *fleetNode, read ...*fleetNode) {
		n.opensRoom(room)
		n.sync()
		for room++; len(read) > 0; read = read[1:] {
			if r.Intn(2) == 0 {
				read[0].sync()
			}
		}
	}
	writes(w.nodes[0], w.nodes...)
	away := map[string]bool{}
	for range 2 + r.Intn(2) {
		var here []*fleetNode
		for _, n := range w.nodes {
			if !away[n.id] && n.up() {
				here = append(here, n)
			}
		}
		if len(here) == 0 {
			break
		}
		first := here[r.Intn(len(here))]
		for range r.Intn(3) {
			writes(here[r.Intn(len(here))], here...)
		}
		if n := here[r.Intn(len(here))]; r.Intn(3) == 0 {
			kept[n.id] = n.copied()
		}
		ends := len(w.log.recs)
		for range 1 + r.Intn(2) {
			writes(first, here...)
		}
		w.restored(max(1, ends-r.Intn(2)))
		clear(away)
		for _, n := range w.nodes {
			if away[n.id] = n != first && r.Intn(3) == 0; !away[n.id] {
				n.build()
				n.sync()
			}
		}
		first.goesOnAnyhow()
		for _, n := range w.nodes {
			if !away[n.id] {
				n.beat(true, map[string]bool{first.id: true})
			}
		}
	}
	lost := w.nodes[r.Intn(len(w.nodes))]
	lost.replaced(kept[lost.id])
	for _, n := range w.nodes {
		w.runs[n.id] = !away[n.id] || r.Intn(2) == 0
		n.build()
		n.sync()
	}
	return w.tellsWhoHolds(r)
}

// goesOnAnyhow is n's operator, who gives each flag only once the verb asks for it. It answers all that was said.
func (n *fleetNode) goesOnAnyhow() (said string, plan statelog.ReanchorPlan, done bool) {
	for _, flags := range [][2]bool{{false, false}, {true, false}, {false, true}, {true, true}} {
		plan, err := n.reanchorsAs(flags[0], false, flags[1])
		if err == nil {
			n.sync()
			return said, plan, true
		}
		said += err.Error() + "\n"
	}
	return said, plan, false
}

var sendsTo = regexp.MustCompile("(?:re-anchor on|run the verb on) `?\"?(n[0-9])")

// tellsWhoHolds asks every node that can't go on, and then one of them goes on.
func (w *fleetWorld) tellsWhoHolds(r *rand.Rand) (asked, held bool) {
	names := map[string]map[string][]string{} // by record, and by the node asked: who holds it
	sent := map[string]string{}
	var ask []*fleetNode
	for _, n := range w.nodes {
		if n.up() || !w.runs[n.id] {
			continue
		}
		in, err := n.inputs(w.t.Context())
		w.must(err)
		ask = append(ask, n)
		unflagged := statelog.ReanchorGuard{Confirm: statelog.ConfirmationOf(in.StreamCreatedAt)}
		if _, refused := statelog.PermitReanchor(in, unflagged); refused != nil {
			if to := sendsTo.FindStringSubmatch(refused.Error()); to != nil {
				sent[n.id] = to[1]
			}
		}
		if in.Followed == nil {
			continue
		}
		for _, lost := range in.Followed.Held {
			of := names[lost.Held.String()]
			if of == nil {
				of = map[string][]string{}
				names[lost.Held.String()] = of
			}
			of[n.id] = []string{}
			for _, h := range lost.Holders {
				of[n.id] = append(of[n.id], h.Node)
			}
			slices.Sort(of[n.id])
		}
	}
	for from, to := range sent {
		if sent[to] == from {
			w.fails("%s sends its operator to %s, and that one back", from, to)
		}
	}
	for record, by := range names {
		var one []string
		for asked, nodes := range by {
			// NEITHER IS A HOLDER of what it lacks itself, so the lists are the same as they stand.
			if one == nil {
				one = nodes
			} else if !slices.Equal(one, nodes) {
				w.fails("of %s %s names %q, and another one asked %q", record, asked, nodes, one)
			}
		}
	}
	if len(ask) == 0 {
		return false, false
	}
	n := ask[r.Intn(len(ask))]
	before := map[string][]string{}
	for _, m := range w.nodes {
		if m != n {
			before[m.id] = w.lacks(n, m)
			held = held || len(before[m.id]) > 0
		}
	}
	said, plan, done := n.goesOnAnyhow()
	if !done {
		return true, held
	}
	for _, m := range w.nodes {
		if m == n || len(before[m.id]) == 0 {
			continue
		}
		m.build()
		m.sync()
		if m.up() || slices.Contains(plan.Holders, m.id) || regexp.MustCompile(`\b`+m.id+`\b`).MatchString(said) {
			continue
		}
		w.fails("%s went on in generation %d without %s, which %s holds and can only drop now, and nobody named that one: %q",
			n.id, plan.Generation, strings.Join(before[m.id], " and "), m.id, said)
	}
	return true, held
}

// lacks is every room of m's rows that neither n's rows nor the log hold, and that somebody was told is applied.
func (w *fleetWorld) lacks(n, m *fleetNode) (out []string) {
	had, theirs := n.rooms(), m.rooms()
	for _, room := range w.rooms {
		onLog := slices.ContainsFunc(w.log.recs, func(rec fleetRecord) bool { return rec.id == room.op })
		if room.applied && !onLog && slices.Contains(theirs, room.name) && !slices.Contains(had, room.name) {
			out = append(out, room.name)
		}
	}
	return out
}

// onlyRuns is which nodes run from now on.
func (w *fleetWorld) onlyRuns(ids ...string) {
	w.runs = map[string]bool{}
	for _, id := range ids {
		w.runs[id] = true
	}
}

// goesAway is n away from now on: its row in the register stays.
func (w *fleetWorld) goesAway(n *fleetNode) {
	w.say("  %s IS AWAY", n.id)
	w.nodes = slices.DeleteFunc(slices.Clone(w.nodes), func(m *fleetNode) bool { return m == n })
}

// asksUnflagged is what the verb says on n without a flag, "" where it goes on.
func (n *fleetNode) asksUnflagged() string {
	if _, err := n.reanchorsAs(false, false, false); err != nil {
		return err.Error()
	}
	return ""
}

// emptyBesideAnOlderCopy is two nodes: b's database is empty, and a's is a copy from generation 1, over room-2.
func emptyBesideAnOlderCopy(t *testing.T) (w *fleetWorld, a, b *fleetNode) {
	w = newFleetWorld(t, "a", "b")
	a, b = w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.sync()
	a.lostTo(2, b)
	kept := a.copied()
	b.sync()
	b.lostTo(3, a)
	a.sync()
	w.agrees()
	b.replaced(nil)
	a.replaced(kept)
	a.sync()
	return w, a, b
}

// A NODE THAT WAS ONLY AWAY COMES BACK, and the one that wrote on has lost its database. Doing what the answers name
// voids nothing that the log holds, or the operator was asked about it before.
//
// Mutation: send the operator to the holder without what going on there gives up.
func TestAHolderThatWasAwayVoidsNothingUnasked(t *testing.T) {
	t.Parallel()
	for _, asked := range []string{"a", "b"} {
		for _, trimmed := range []bool{false, true} {
			name := "asked on " + asked
			if trimmed {
				name += ", a trimmed log"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				w := newFleetWorld(t, "a", "b")
				a, b := w.nodes[0], w.nodes[1]
				a.opensRoom(1)
				a.sync()
				a.lostTo(2, b) // generation 1, over room-2, which the log lost
				w.goesAway(a)
				b.lostTo(3) // generation 2, over room-3, which the log lost
				b.opensRoom(4)
				b.opensRoom(5)
				b.sync()
				if trimmed {
					w.trimmedTo(2)
				}
				b.replaced(nil)
				w.nodes = []*fleetNode{a, b}
				a.sync()
				b.sync()
				w.onlyRuns("a", "b")
				from := len(w.said)
				if err := w.goOnTogether(w.nodes[slices.Index([]string{"a", "b"}, asked)]); err != nil {
					w.fails("no way on is named: %v", err)
				}
				told := strings.Join(w.said[from:], "\n")
				for _, room := range []string{"room-1", "room-4", "room-5"} {
					if !slices.Contains(a.rooms(), room) && !strings.Contains(told, "discard flag") {
						w.fails("%s is on the log and gone from both nodes, and nobody was asked", room)
					}
				}
				if !slices.Contains(a.rooms(), "room-2") && !strings.Contains(told, `"a"`) {
					w.fails("room-2 is gone, and nobody was told that a holds it")
				}
			})
		}
	}
}

// A HOLDER ISN'T PASSED WHATEVER GENERATION IT STANDS IN: the node that is asked stands in a later one, by a copy of rows
// that generation was opened over without the record.
//
// Mutation: go by the generation that a peer stands in, and not by what that was opened over.
func TestAHolderInAnEarlierGenerationIsNotPassed(t *testing.T) {
	t.Parallel()
	for _, runs := range []bool{true, false} {
		t.Run(map[bool]string{true: "it runs", false: "it is away"}[runs], func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			a.opensRoom(1)
			a.sync()
			b.sync()
			zero := b.copied()
			a.lostTo(2, b) // generation 1, over room-2
			one := a.copied()
			b.replaced(zero)
			b.takes("a", false)
			b.goesOn(true) // generation 2, without room-2
			b.takes("a", true)
			a.sync()
			a.adoptsFrom("b")
			b.sync()
			two := b.copied()
			b.replaced(one)
			b.takes("a", false)
			b.goesOn(true) // generation 3, with room-2 again
			b.takes("a", true)
			a.sync()
			a.adoptsFrom("b")
			w.agrees()
			b.replaced(two)
			a.replaced(one)
			a.sync()
			w.onlyRuns("b")
			if runs {
				w.onlyRuns("a", "b")
			}
			if says := b.asksUnflagged(); !strings.Contains(says, `"a"`) {
				w.fails("b doesn't say that a holds room-2: %s", says)
			}
			if _, err := b.reanchorsAs(true, false, true); runs && err == nil {
				w.fails("b goes past a, which runs and holds room-2")
			}
		})
	}
}

// THE QUESTION NAMES THE HOLDER THOUGH ANOTHER NODE STOOD IN THE NEWEST GENERATION, which is evicted and gone.
//
// Mutation: ask who holds it only where nobody stood in that generation.
func TestAHolderIsNamedBesideAnEvictedNodeOfTheNewestGeneration(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b", "c")
	a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
	a.opensRoom(1)
	a.sync()
	a.lostTo(2, b, c)
	b.sync()
	w.goesAway(a)
	b.lostTo(3, c)
	c.sync()
	b.takes("c", false)
	w.goesAway(c)
	b.replaced(nil)
	w.onlyRuns("b")
	b.says(b.asksUnflagged(), `"a"`, "record 2 of generation 0")
}

// ONE HOLDER RUNS AND ANOTHER, WHICH HOLDS MORE, IS AWAY: whoever goes on is told of that one before room-4 is given up,
// and not that the empty node which it has just evicted may hold it.
//
// Mutation: count whoever stood in the newest generation as a holder, whatever its rows are now.
func TestAHolderThatIsAwayIsNamedBesideOneThatRuns(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b", "c")
	a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
	a.opensRoom(1)
	a.sync()
	a.lostTo(2, b, c)
	one := a.copied()
	b.opensRoom(3)
	b.lostTo(4, a, c)
	two := c.copied()
	b.opensRoom(5)
	b.lostTo(6, a, c)
	for _, m := range w.nodes {
		m.sync()
	}
	w.agrees()
	b.replaced(nil)
	a.replaced(one)
	c.replaced(two)
	a.sync()
	c.sync()
	w.goesAway(c)
	w.onlyRuns("a", "b")
	a.takes("b", false) // as a's answer says
	says := a.asksUnflagged()
	a.says(says, `"c"`, "record 4 of generation 1")
	if strings.Contains(says, `"b" may still hold`) || strings.Contains(says, `"b" and "c" may still hold`) {
		w.fails("a is told that b may hold it, whose database is empty")
	}
}

// AN EVICTED HOLDER IS NAMED, and how to readmit it.
//
// Mutation: leave the evicted out of the list.
func TestAnEvictedHolderIsNamed(t *testing.T) {
	t.Parallel()
	w, _, b := emptyBesideAnOlderCopy(t)
	b.takes("a", false)
	w.onlyRuns("a", "b")
	b.says(b.asksUnflagged(), `"a"`, "retention readmit a")
}

// A REGISTER THAT CAN'T BE READ IS SAID: nobody can tell who holds it, which isn't that nobody is known to.
//
// Mutation: read it as one with no rows.
func TestAnUnreadRegisterLeavesTheHoldersUnknown(t *testing.T) {
	t.Parallel()
	w, _, b := emptyBesideAnOlderCopy(t)
	w.onlyRuns("a", "b")
	w.unread = true
	says := b.asksUnflagged()
	b.says(says, "couldn't be read")
	if strings.Contains(says, "is known to hold") {
		w.fails("b says that nobody is known to hold it, and couldn't read who does")
	}
}

// EACH HOLDER IS NAMED WITH ITS OWN RECORDS, and a record that nobody holds by itself.
//
// Mutation: name every holder with the newest record that one of them holds.
func TestEachHolderIsNamedWithItsOwnRecords(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b", "c")
	a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
	a.opensRoom(1)
	a.sync()
	a.lostTo(2, b, c)
	one := a.copied()
	b.opensRoom(3)
	b.lostTo(4, a, c)
	two := c.copied()
	b.opensRoom(5)
	b.lostTo(6, a, c)
	b.replaced(nil)
	a.replaced(one)
	c.replaced(two)
	a.sync()
	c.sync()
	w.onlyRuns("b")
	b.says(b.asksUnflagged(), `"a" and "c" may still hold record 2 of generation 0`, `"c" may still hold record 4 of generation 1`,
		"No other node is known to hold record 6 of generation 2")
}

// WHAT AN EVICTION GIVES UP IS COUNTED BEFORE IT: a peer that wrote on is gone for good, and the node that was only behind
// evicts it, as the refusal says to. The eviction is the word for giving up what that peer wrote, so the refusal says how
// much of it the log holds, up to which record: two rooms and the record that opened its generation.
//
// Mutation: name the eviction alone.
func TestWhatAnEvictionGivesUpIsCountedBeforeIt(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.sync()
	b.sync()
	a.lostTo(2)
	a.opensRoom(3)
	a.opensRoom(4)
	w.goesAway(a)
	b.sync()
	w.onlyRuns("b")
	_, _, last, _ := w.log.Span(t.Context())
	b.says(b.asksUnflagged(), "retention evict a", `3 records that the log holds, by "a"`, fmt.Sprintf("up to record %d", last))
	b.takes("a", false)
	b.goesOn(false)
}
