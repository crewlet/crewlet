package chatlet_test

import (
	"fmt"
	"maps"
	"math/rand"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A LOG THAT LOST ITS END TWICE TELLS WHO STILL HOLDS WHAT, over random histories of three nodes, away at times, whose last loss
// is a database replaced by an older copy or by none.
//   - NOBODY LOSES A ROOM UNNAMED: an answer named each node that held what goes with its rows.
//   - NOBODY GOES PAST A NODE THAT RUNS but where the question named all that this one alone holds ([fleetWorld.namedAll]).
//   - NOTHING ON THE LOG GOES VOID UNCOUNTED: the refusal had what an eviction then cost ([fleetNode.evictsAsTold]).
//   - SOMEBODY ALWAYS GETS THROUGH by doing what the refusals say ([fleetWorld.somebodyGoesOn]), and the way over a node's own
//     rows that an answer offers leads on ([fleetWorld.choiceLeadsOn]).
//   - ONE LIST FOR EVERYBODY: two asked at once name the same holders, and don't send their operators to each other.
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
	asked, held := make([]bool, 2*len(seeds)), make([]bool, 2*len(seeds))
	t.Run("seeds", func(t *testing.T) {
		for i, seed := range seeds {
			for j, name := range []string{"", "with one gone ahead "} {
				t.Run(name+strconv.Itoa(seed), func(t *testing.T) {
					t.Parallel()
					asked[2*i+j], held[2*i+j] = losesItsEndTwice(t, int64(seed), j == 1)
				})
			}
		}
	})
	if !slices.Contains(asked, true) || !slices.Contains(held, true) {
		t.Errorf("no node asked, or nobody held what it asked about, so these histories hold nothing")
	}
}

// losesItsEndTwice is the history of seed. It answers whether a node asked, and whether another one held what that one lacked.
// goneAhead has one node read all that the log first loses and then go away for good, past everybody else.
func losesItsEndTwice(t *testing.T, seed int64, goneAhead bool) (asked, held bool) {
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
	var gone *fleetNode
	for range 2 + r.Intn(2) {
		var here []*fleetNode
		for _, n := range w.nodes {
			if n != gone && !away[n.id] && n.up() {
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
		if others := slices.DeleteFunc(slices.Clone(here), func(n *fleetNode) bool { return n == first }); goneAhead && gone == nil && len(others) > 0 {
			gone = others[r.Intn(len(others))]
			gone.sync()
		}
		w.restored(max(1, ends-r.Intn(2)))
		clear(away)
		for _, n := range w.nodes {
			if away[n.id] = n == gone || n != first && r.Intn(3) == 0; !away[n.id] {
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
	for lost == gone {
		lost = w.nodes[r.Intn(len(w.nodes))]
	}
	lost.replaced(kept[lost.id])
	if last := len(w.log.recs); last > 2 && r.Intn(4) == 0 {
		w.trimmedTo(uint64(2 + r.Intn(last-1)))
	}
	for _, n := range w.nodes {
		if w.runs[n.id] = n != gone && (!away[n.id] || r.Intn(2) == 0); n != gone {
			n.build()
			n.sync()
		}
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
		if flags == [2]bool{} {
			n.w.flagsAreNamed(n, n.w.facts, err)
			n.w.choiceLeadsOn(n, err)
		}
		said += err.Error() + "\n"
	}
	return said, plan, false
}

var sendsTo = regexp.MustCompile("(?:re-anchor on|run the verb on) `?\"?(n[0-9])")

// leavesTheChoice is an answer that names both ways, and not one that its operator is sent.
var leavesTheChoice = regexp.MustCompile("[Ee]ach way loses something|To keep them, stop this node and re-anchor on")

// stopsFirst and evictsFirst are the step that such an answer asks for before the verb is run here again, each with whom.
var (
	stopsFirst  = regexp.MustCompile(`stop ("[^.]*?"),? (?:and )?re-run here`)
	evictsFirst = regexp.MustCompile("evict (\"[^`]*?\") (?:each )?on ")
)

// choiceLeadsOn fails where refused leaves its operator the choice and the way over n's rows is none: the flags are still refused
// once those it names are stopped, or evicted, as it says. FROM THE VERY SAME FACTS where it names no such step.
func (w *fleetWorld) choiceLeadsOn(n *fleetNode, refused error) {
	w.t.Helper()
	said := refused.Error()
	if !leavesTheChoice.MatchString(said) {
		return
	}
	runs, evicts := maps.Clone(w.runs), slices.Clone(n.evicts)
	defer func() { w.runs, n.evicts = runs, evicts }()
	named := func(step *regexp.Regexp, m *fleetNode) bool {
		first := step.FindStringSubmatch(said)
		return first != nil && m != n && strings.Contains(first[1], strconv.Quote(m.id))
	}
	for _, m := range w.nodes {
		if w.runs[m.id] && named(stopsFirst, m) {
			w.runs[m.id] = false
		} else if named(evictsFirst, m) {
			n.evicts = append(n.evicts, m.id)
		}
	}
	in, err := n.inputs(w.t.Context())
	w.must(err)
	w.sees(&in)
	guard := statelog.ReanchorGuard{Confirm: statelog.ConfirmationOf(in.StreamCreatedAt), Force: true, Discard: true}
	if _, err := statelog.PermitReanchor(in, guard); err != nil {
		w.fails("%s is left the choice, and its own way is refused (running %v, evicted %v): %v\nIt was told: %s", n.id, w.runs, n.evicts, err, said)
	}
}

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
		w.sees(&in)
		if _, refused := statelog.PermitReanchor(in, unflagged); refused != nil {
			w.flagsAreNamed(n, in, refused)
			w.choiceLeadsOn(n, refused)
			if to := sendsTo.FindStringSubmatch(refused.Error()); to != nil && !leavesTheChoice.MatchString(refused.Error()) {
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
	n.evictsAsTold()
	before := map[string][]string{}
	for _, m := range w.nodes {
		if m != n {
			before[m.id] = w.lacks(n, m)
			held = held || len(before[m.id]) > 0
		}
	}
	said, plan, done := n.goesOnAnyhow()
	if !done {
		w.somebodyGoesOn(ask)
		return true, held
	}
	for _, m := range w.nodes {
		if m == n || len(before[m.id]) == 0 {
			continue
		}
		if past := w.facts.Others; slices.ContainsFunc(past, func(row statelog.RegisterRow) bool { return row.Node == m.id && row.Runs && !row.Evicted }) {
			w.namedAll(n, m, before[m.id])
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

// somebodyGoesOn fails where nobody that runs gets on by doing what the refusals say, a step on another node there, and no
// other node serves either. NOTHING ELSE IS TRIED: a flag that no refusal names doesn't count. It starts at the
// node that was asked, then at each other one that asked. Being sent round in a circle, or told the same again, is the failure.
// ONE NODE THAT SERVES AGAIN IS ENOUGH: whether the others get back in isn't asked here.
func (w *fleetWorld) somebodyGoesOn(asked []*fleetNode) {
	w.t.Helper()
	serves := func() bool {
		return slices.ContainsFunc(w.nodes, func(n *fleetNode) bool { return w.runs[n.id] && n.up() })
	}
	if serves() {
		return
	}
	together := w.goOnTogether(asked[0])
	if serves() {
		return
	}
	ends := []string{fmt.Sprintf("%s and whom it sends to: %v", asked[0].id, together)}
	for _, n := range asked {
		_, err := n.goesByWord()
		if err == nil && n.up() {
			return
		}
		ends = append(ends, fmt.Sprintf("%s alone: %v", n.id, err))
	}
	w.fails("nobody that runs gets on by what it is told: %s", strings.Join(ends, "\n"))
}

// namedAll fails where n went past m, which runs, and one of rooms, which m alone holds, is of no record that the question named.
func (w *fleetWorld) namedAll(n, m *fleetNode, rooms []string) {
	w.t.Helper()
	for _, room := range w.rooms {
		if slices.Contains(rooms, room.name) && questionOf(w.facts, m, room.seq) == nil {
			w.fails("%s went past %s, which runs, and %s at %d, which that one alone holds, was named in no question", n.id, m.id,
				room.name, room.seq)
		}
	}
}

// questionOf is the record by which in's question names what m's rows hold at seq, nil where none does.
func questionOf(in statelog.ReanchorInputs, m *fleetNode, seq uint64) *statelog.LostRecord {
	if in.Followed == nil {
		return nil
	}
	for _, r := range in.Followed.Lost {
		from := r.Held.Seq
		if r.Lacked > 0 {
			from = min(from, r.Lacked)
		}
		for _, l := range in.Followed.Held {
			if l.Held == r.Held && seq >= from && seq <= r.Held.Seq &&
				slices.ContainsFunc(l.Holders, func(h statelog.LostHolder) bool { return h.Node == m.id }) {
				return &l
			}
		}
	}
	return nil
}

// flagsAreNamed fails where the flags would take n, from the very facts that refused answers without one, past a node that runs,
// and that answer doesn't name the node and every record that its rows hold and neither n's nor the log do. WHO RUNS, WHO IS EVICTED
// AND WHAT EACH HOLDS IS THE MODEL'S OWN, read off the rows: taken from in, a holder that in misses would be missed here too.
func (w *fleetWorld) flagsAreNamed(n *fleetNode, in statelog.ReanchorInputs, refused error) {
	w.t.Helper()
	plan, err := statelog.PermitReanchor(in, statelog.ReanchorGuard{Confirm: statelog.ConfirmationOf(in.StreamCreatedAt), Force: true, Discard: true})
	if err != nil || plan.Case == statelog.ReanchorServed {
		return
	}
	said := refused.Error()
	for _, m := range w.nodes {
		if m == n || !w.runs[m.id] || w.evictedBefore(m, w.log.created, uint64(len(w.log.recs))+1) {
			continue
		}
		lacks := w.lacks(n, m)
		for _, room := range w.rooms {
			if !slices.Contains(lacks, room.name) {
				continue
			}
			if l := questionOf(in, m, room.seq); l == nil || !strings.Contains(said, l.Held.String()) || !strings.Contains(said, strconv.Quote(m.id)+" runs") {
				w.fails("the flags take %s past %s, which runs and holds %s at %d, and the answer without one doesn't say so: %s", n.id, m.id,
					room.name, room.seq, said)
			}
		}
	}
}

// evictsAsTold is n's operator who evicts the peers past it, as its refusal says to, and asks on until n serves. What the log
// holds of rooms and n goes on without then was counted in the refusal before the first eviction.
func (n *fleetNode) evictsAsTold() {
	w := n.w
	w.t.Helper()
	in, err := n.inputs(w.t.Context())
	w.must(err)
	if len(in.ReanchoredPeers) == 0 || slices.ContainsFunc(in.ReanchoredPeers, func(node string) bool { return w.runs[node] }) {
		return
	}
	told, onLog := in.AfterEviction, w.onLog()
	for _, node := range in.ReanchoredPeers {
		if _, err := n.gates(node, false, w.op()); err != nil {
			return // and another way is named
		}
	}
	for range 4 {
		if said, _, done := n.goesOnAnyhow(); n.up() || !done {
			if !done {
				w.fails("%s evicted %q as told, and no flag takes it on: %s", n.id, in.ReanchoredPeers, said)
			}
			break
		}
	}
	var void []string
	for _, room := range onLog {
		if n.up() && !slices.Contains(n.rooms(), room) {
			void = append(void, room)
		}
	}
	if counted := told.Records + told.Evicted; !told.Uncounted && !told.AtLeast && counted < len(void) {
		w.fails("%s evicted %q as told, and %s are void: the refusal counted %d", n.id, in.ReanchoredPeers,
			strings.Join(void, " and "), counted)
	}
}

// onLog is every room that somebody was told is applied and that the log holds, in a generation past the first a trim left.
func (w *fleetWorld) onLog() (out []string) {
	for _, room := range w.rooms {
		if at := slices.IndexFunc(w.log.recs, func(rec fleetRecord) bool { return rec.id == room.op }); room.applied && uint64(at+1) >= max(w.log.first, 1) {
			out = append(out, room.name)
		}
	}
	return out
}

// lacks is every room of m's rows that neither n's rows nor the log hold, and that somebody was told is applied.
func (w *fleetWorld) lacks(n, m *fleetNode) (out []string) {
	had, theirs := n.rooms(), m.rooms()
	for _, room := range w.rooms {
		at := slices.IndexFunc(w.log.recs, func(rec fleetRecord) bool { return rec.id == room.op })
		if onLog := uint64(at+1) >= max(w.log.first, 1); room.applied && !onLog && slices.Contains(theirs, room.name) && !slices.Contains(had, room.name) {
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

// staysOutBeside is n's operator with every flag, which takes n's rows past no node that runs, and names what.
func (n *fleetNode) staysOutBeside(says ...string) {
	n.w.t.Helper()
	said, plan, done := n.goesOnAnyhow()
	if done {
		n.w.fails("%s went on into generation %d", n.id, plan.Generation)
	}
	n.says(said, says...)
}

// NO FLAG GOES PAST A NODE THAT HOLDS MORE THAN THE QUESTION NAMES, though each way gives something up: what a trim took and its
// rows had read, or a tail of its own that the log lost. The refusal calls neither way the right one. It says what the other's
// rows cost BEFORE IT SENDS ANYBODY THERE, counted as the verb there does, or that nobody can count it here: only its rows say
// where they part from the log. Both ways it names lead on, and keep what it says.
//
// Mutations: leave whoever has a choice out of the nodes that a flag may not pass; leave out what a trim took; send to the
// other's rows without what that costs; leave out the way on from here; count the later generations alone for a tail of its own.
func TestNoFlagGoesPastWhatTheQuestionDoesNotName(t *testing.T) {
	t.Parallel()
	trimmed := func(first uint64) func(*testing.T) (w *fleetWorld, a, b *fleetNode) {
		return func(t *testing.T) (w *fleetWorld, a, b *fleetNode) {
			w = newFleetWorld(t, "a", "b")
			a, b = w.nodes[0], w.nodes[1]
			a.opensRoom(1)
			a.opensRoom(2)
			a.opensRoom(3)
			a.sync()
			a.lostTo(4, b)
			w.goesAway(a)
			b.lostTo(5)
			b.opensRoom(6)
			b.opensRoom(7)
			b.sync()
			w.trimmedTo(first)
			b.replaced(nil)
			return w, a, b
		}
	}
	ownTail := func(t *testing.T) (w *fleetWorld, a, b *fleetNode) {
		w = newFleetWorld(t, "a", "b")
		a, b = w.nodes[0], w.nodes[1]
		a.opensRoom(1)
		a.sync()
		a.lostTo(2, b)
		b.sync()
		w.quiet["a"] = true // it dies before its next heartbeat
		a.opensRoom(9)
		a.sync()
		w.goesAway(a)
		w.restored(2)
		b.build()
		b.sync()
		b.opensRoom(31)
		b.opensRoom(32)
		b.sync()
		b.lostTo(33)
		b.opensRoom(41)
		b.sync()
		b.replaced(nil)
		delete(w.quiet, "a")
		a.build()
		return w, a, b
	}
	const some = "some of what the log holds, which isn't counted yet"
	for name, tc := range map[string]struct {
		history func(*testing.T) (w *fleetWorld, a, b *fleetNode)
		costs   string // what going on with a's rows gives up, as b says and then a
		counted int    // how many records that is, where b can count them
		alone   string // what b says of a's rows once a is stopped
		as, bs  []int  // the rooms that going on with a's rows keeps, and from b
	}{
		"the log begins at 2": {trimmed(2), `3 records that the log holds, by "b" in later generations`, 3,
			`"a" had read as far as what the trim removed`, []int{1, 2, 3, 4}, []int{6, 7}},
		"the log begins at 4": {trimmed(4), `3 records that the log holds, by "b" in later generations`, 3,
			`"a" had read as far as what the trim removed`, []int{1, 2, 3, 4}, []int{6, 7}},
		"a tail of its own": {ownTail, some, 0, "TO KEEP WHAT THEY HOLD", []int{1, 2, 9}, []int{31, 32, 41}},
	} {
		beside := func(t *testing.T) (w *fleetWorld, a, b *fleetNode) {
			w, a, b = tc.history(t)
			w.nodes = []*fleetNode{a, b}
			a.sync()
			b.sync()
			w.onlyRuns("a", "b")
			b.staysOutBeside("Each way loses something, and which is for you to choose", `Going on with the rows of "a" gives up `+tc.costs,
				`run the verb on "a" for that`, `Going on from this node gives up what only the rows of "a" hold: stop "a" and re-run here`,
				`Then start "a" again, which takes this node's snapshot`)
			return w, a, b
		}
		t.Run(name+", and a's rows go on", func(t *testing.T) {
			t.Parallel()
			w, a, _ := beside(t)
			a.says(a.asksUnflagged(), tc.costs)
			if err := w.goOnTogether(a); err != nil { // which evicts b where the answer says to
				w.fails("a is told no way on: %v", err)
			}
			w.holdsRooms(a, tc.as...)
			if void := w.facts.Skipped; tc.counted > 0 && void.Records+void.Evicted != tc.counted {
				w.fails("a's rows made %d records void, by %q and %q, and b had counted %d", void.Records+void.Evicted, void.Writers,
					void.EvictedWriters, tc.counted)
			}
		})
		t.Run(name+", and b goes on", func(t *testing.T) {
			t.Parallel()
			w, a, b := beside(t)
			w.onlyRuns("b")
			said, plan, done := b.goesOnAnyhow()
			if b.says(said, tc.alone); !done || !slices.Equal(plan.Holders, []string{"a"}) {
				w.fails("a is stopped, as b was told. b goes on: %v, and names %q as who still holds some of it: %s", done, plan.Holders, said)
			}
			w.holdsRooms(b, tc.bs...)
			w.onlyRuns("a", "b")
			a.adoptsFrom("b")
			w.holdsRooms(a, tc.bs...)
		})
	}
}

// A NODE THAT IS AWAY AND FURTHER ALONG DOESN'T HIDE ONE THAT RUNS and holds what is lost: the answer names both, and what the
// running one's rows hold, before the force flag goes past it. The answer is the same about that one where nobody is away.
//
// Mutation: say who is further along, and leave out who holds what.
func TestANodeFurtherAlongDoesntHideOneThatRuns(t *testing.T) {
	t.Parallel()
	for name, away := range map[string]bool{"with one away": true, "with nobody away": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b", "c")
			a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
			a.opensRoom(1)
			for _, n := range w.nodes {
				n.sync()
			}
			b.opensRoom(4)
			b.sync()
			if away {
				c.sync()
			}
			w.goesAway(c)
			w.onlyRuns("a", "b")
			loses := func(n *fleetNode, end int) {
				w.restored(end)
				n.build()
				n.sync()
				if said, _, done := n.goesOnAnyhow(); !done {
					w.fails("%s can't go on: %s", n.id, said)
				}
			}
			loses(b, 1)
			a.adoptsFrom("b")
			w.goesAway(b)
			w.onlyRuns("a")
			end := len(w.log.recs)
			a.opensRoom(5)
			a.sync()
			loses(a, end)
			a.opensRoom(7)
			a.sync()
			a.replaced(nil)
			w.nodes = []*fleetNode{a, b}
			if away {
				w.nodes = append(w.nodes, c)
			}
			a.sync()
			b.build()
			b.sync()
			w.onlyRuns("a", "b")
			said := a.asksUnflagged()
			if a.says(said, `"b" runs, and each way loses something. Going on here gives up record 2 of generation 0`,
				`run the verb on "b" for that`); away {
				a.says(said, "c reached 2 in generation 0")
			}
			if said, plan, done := a.goesOnAnyhow(); !done || !slices.Contains(plan.Holders, "b") {
				w.fails("a goes on: %v, and names %q as who still holds some of it: %s", done, plan.Holders, said)
			}
		})
	}
}

// WHAT AN EVICTED NODE OPENED ISN'T THE LOG'S NEWEST GENERATION: no node applies it, so what the log lost is what the one before
// it was opened over, and that is kept by whose rows go on. c's record lands behind its eviction, as one that was on its way.
//
// Mutation: go by the newest number on the log, whoever opened it.
func TestWhatAnEvictedNodeOpenedIsNotWhatIsKept(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b", "c")
	a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
	a.opensRoom(1)
	a.sync()
	a.lostTo(2, b, c)
	end := len(w.log.recs)
	c.opensRoom(3)
	c.sync()
	w.restored(end)
	c.build()
	c.sync()
	if said, plan, done := c.goesOnAnyhow(); !done || plan.Generation != 2 {
		w.fails("the premise: c opens generation 2 over room-3: %v, %+v: %s", done, plan, said)
	}
	late := w.log.recs[len(w.log.recs)-1]
	w.restored(end)
	a.takes("c", false)
	if _, _, err := w.log.put(late.subject, late.id, nil, late.frame); err != nil {
		t.Fatal(err)
	}
	a.sync()
	b.replaced(nil)
	b.sync()
	in, err := b.inputs(t.Context())
	w.must(err)
	if len(in.Kept) != 1 || in.Kept[0].Held.Seq != 2 {
		w.fails("the log lost %+v, want room-2's record alone, which generation 1 was opened over", in.Kept)
	}
}

// holdsRooms fails where n's rows lack one of rooms.
func (w *fleetWorld) holdsRooms(n *fleetNode, rooms ...int) {
	w.t.Helper()
	for _, z := range rooms {
		if name := "room-" + strconv.Itoa(z); !slices.Contains(n.rooms(), name) {
			w.fails("%s lacks %s, and holds %q", n.id, name, n.rooms())
		}
	}
}

// WHAT AN EVICTION GIVES UP IS COUNTED TO THE END OF THE WAY, not by what the next run does: rows that first go on in an older
// generation, which gives up nothing, make the newer one void with the run after that. And going on in one below the newest
// gives up the newest.
//
// Mutations: count the next step alone; count nothing where these rows go on in an open generation; call a count that broke off a
// whole one.
func TestWhatAnEvictionGivesUpIsCountedToTheEnd(t *testing.T) {
	t.Parallel()
	t.Run("past the one they go on in", func(t *testing.T) {
		t.Parallel()
		w := newFleetWorld(t, "a", "c")
		a, c := w.nodes[0], w.nodes[1]
		a.opensRoom(1)
		a.sync()
		keep := len(w.log.recs)
		a.opensRoom(2)
		a.sync()
		zero := a.copied()
		w.restored(keep)
		for _, m := range w.nodes {
			m.build()
			m.sync()
		}
		a.goesOn(false)
		c.adoptsFrom("a")
		a.opensRoom(3)
		a.sync()
		c.sync()
		w.goesAway(a)
		c.lostTo(4)
		c.opensRoom(5)
		c.opensRoom(6)
		c.sync()
		w.nodes = []*fleetNode{a}
		a.replaced(zero)
		w.onlyRuns("a")
		a.says(a.asksUnflagged(), "GIVES UP 3 records that the log holds, by \"c\"")
		a.evicts = []string{"c"}
		after, err := a.inputs(t.Context())
		w.must(err)
		w.log.answers = 1 // none from now on
		d := chatlet.Domain{}
		if cost := statelog.OnceEvicted(t.Context(), d, d.Stream(), chatlet.GenerationRecord{}, a.standing(), after, a.peerGone); !cost.Uncounted {
			w.fails("the log can't be read, and evicting c is said to cost %+v", cost)
		}
		w.log.answers, a.evicts = 0, nil
		a.takes("c", false)
		for range 3 {
			if a.goesOnAnyhow(); a.up() {
				break
			}
		}
		if rooms := a.rooms(); !a.up() || slices.Contains(rooms, "room-5") || slices.Contains(rooms, "room-6") {
			w.fails("a holds %q, want it to serve without rooms 5 and 6", rooms)
		}
	})
	t.Run("below the newest", func(t *testing.T) {
		t.Parallel()
		w := newFleetWorld(t, "a", "b", "c")
		a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
		a.opensRoom(1)
		a.sync()
		b.sync()
		c.sync()
		b.lostTo(2, a, c)
		b.lostTo(3, a, c)
		a.sync()
		w.goesAway(a)
		c.sync()
		c.lostTo(5, b)
		c.opensRoom(6)
		c.opensRoom(7)
		c.sync()
		b.sync()
		w.nodes = []*fleetNode{a}
		a.replaced(nil)
		w.onlyRuns("a")
		a.says(a.asksUnflagged(), "GIVES UP 3 records that the log holds, by \"c\"")
	})
}

// THE WAY BACK TO AN EVICTED NODE IS ONE THAT WORKS with two nodes: it can't readmit itself once the other one is stopped, so
// that one does it first.
//
// Mutation: name the stop first.
func TestAnEvictedNodeIsReadmittedBeforeTheOtherStops(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.sync()
	a.lostTo(2, b)
	w.goesAway(a)
	b.lostTo(3)
	b.opensRoom(4)
	b.opensRoom(5)
	b.sync()
	b.replaced(nil)
	w.nodes = []*fleetNode{a, b}
	a.sync()
	b.sync()
	w.onlyRuns("a", "b")
	a.takes("b", false)
	a.sync()
	b.sync()
	a.says(a.asksUnflagged(), `readmit "b" here, then stop this node and re-anchor there instead`)
	a.takes("b", true)
	w.onlyRuns("b")
	b.sync()
	if said, _, done := b.goesOnAnyhow(); !done || !slices.Contains(b.rooms(), "room-4") || !slices.Contains(b.rooms(), "room-5") {
		w.fails("b goes on: %v, with %q: %s", done, b.rooms(), said)
	}
}
