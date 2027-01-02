package chatlet_test

import (
	"cmp"
	"context"
	"errors"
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
	"github.com/crewlet/crewlet/internal/coord"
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
	// 330: a node serves that has it all, and the choice beside it was one of two losses. 552: the way over the asker's rows takes a
	// second eviction, which only the next answer asks for.
	seeds = append(seeds, 330, 552)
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
		first := said
		plan, err := n.reanchorsAs(flags[0], false, flags[1])
		if err == nil {
			n.sync()
			return said, plan, true
		}
		if flags == [2]bool{} {
			n.w.flagsAreNamed(n, n.w.facts, err)
			n.w.choiceLeadsOn(n, err)
		}
		if flags == [2]bool{true, false} && strings.Contains(err.Error(), voidOver) && !strings.Contains(first, voidOver) {
			n.w.fails("%s is asked for one flag, and told what goes by the other only once it's given: %s\n%v", n.id, first, err)
		}
		said += err.Error() + "\n"
	}
	return said, plan, false
}

var sendsTo = regexp.MustCompile("(?:re-anchor on|run the verb on) `?\"?(n[0-9])")

// leavesTheChoice is an answer that names both ways, and not one that its operator is sent: EVERY FORM of it, or a way that is none
// goes unseen in the forms left out.
var leavesTheChoice = regexp.MustCompile("[Ee]ach way (?:loses|may lose) something|To keep (?:them|that instead), stop this node and re-anchor on|" +
	"To go on with this node's, evict it|TO KEEP WHAT THEY HOLD, evict this node|so no flag goes past it while it does|" +
	"stop this node and re-anchor there instead|re-anchor the log on a node whose rows hold them instead")

// stopsThem and evictsThem are the steps by which an answer goes on here, each with whom.
var (
	stopsThem = []*regexp.Regexp{
		regexp.MustCompile(`stop ("[^.]*?")(?: first)?,? (?:and )?re-run`),
		regexp.MustCompile(`("\w+") runs, and its rows hold more than what is named here, so no flag`),
	}
	evictsThem = []*regexp.Regexp{
		regexp.MustCompile("evict (\"[^`]*?\") (?:each )?on "),
		regexp.MustCompile(`re-anchor on (\w+), let this node take the snapshot of that, and readmit it there then: .*If a peer named here is gone for good, evict it`),
		regexp.MustCompile("evict a peer that's gone for good \\(`crewlet retention evict (\\w+) -confirm"),
		regexp.MustCompile("gone for good is evicted \\(`crewlet retention evict (\\w+) -confirm"),
	}
)

// choiceLeadsOn fails where refused leaves its operator the choice and the way over n's rows is none: whoever does what it says to go
// on here, AND WHAT EACH NEXT ANSWER SAYS, is still refused with both flags. FROM THE VERY SAME FACTS where it names no such step.
// A few steps are enough for as many nodes as there are.
func (w *fleetWorld) choiceLeadsOn(n *fleetNode, refused error) {
	w.t.Helper()
	if !leavesTheChoice.MatchString(refused.Error()) {
		return
	}
	runs, evicts := maps.Clone(w.runs), slices.Clone(n.evicts)
	defer func() { w.runs, n.evicts = runs, evicts }()
	told := []string{refused.Error()}
	for range 2 * len(w.nodes) {
		stepped := w.doesAsTold(n, told[len(told)-1])
		in, err := n.inputs(w.t.Context())
		w.must(err)
		w.sees(&in)
		guard := statelog.ReanchorGuard{Confirm: statelog.ConfirmationOf(in.StreamCreatedAt), Force: true, Discard: true}
		if _, err = statelog.PermitReanchor(in, guard); err == nil {
			return
		}
		if told = append(told, err.Error()); !stepped && len(told) > 2 {
			break // nothing was left to do, and it's told the same again
		}
	}
	w.fails("%s is left the choice, and its own way is refused (running %v, evicted %v). It was told: %s", n.id, w.runs, n.evicts,
		strings.Join(told, "\nAND THEN: "))
}

// doesAsTold stops the nodes that said asks n's operator to stop, or else evicts those it asks to evict. It answers whether that was
// anybody.
func (w *fleetWorld) doesAsTold(n *fleetNode, said string) (stepped bool) {
	named := func(steps []*regexp.Regexp, m *fleetNode) bool {
		return m != n && slices.ContainsFunc(steps, func(step *regexp.Regexp) bool {
			whom := step.FindStringSubmatch(said)
			return whom != nil && regexp.MustCompile(`\b`+m.id+`\b`).MatchString(whom[1])
		})
	}
	for _, m := range w.nodes {
		if w.runs[m.id] && named(stopsThem, m) {
			w.runs[m.id], stepped = false, true
		}
	}
	if stepped {
		return true
	}
	for _, m := range w.nodes {
		if !slices.Contains(n.evicts, m.id) && named(evictsThem, m) {
			n.evicts, stepped = append(n.evicts, m.id), true
		}
	}
	return stepped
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
		w.toldBeforehand(n, in)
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

// voidOf is what goes void in of m's rows at seq, nil where the answer names none of that.
func voidOf(in statelog.ReanchorInputs, m *fleetNode, seq uint64) *statelog.LostRecord {
	for _, r := range in.Voids {
		if seq <= r.Held.Seq && (r.Records == 0 || seq+r.Records > r.Held.Seq) &&
			slices.ContainsFunc(r.Holders, func(h statelog.LostHolder) bool { return h.Node == m.id }) {
			return &r
		}
	}
	return nil
}

// flagsAreNamed fails where the flags would take n, from the very facts that refused answers without one, past a node that runs,
// and that answer doesn't name the node and every record that its rows hold and neither n's nor the log do. ONE THAT IS EVICTED IS
// PASSED OVER ONLY where that came after the restore that took the record: then it was the consent. WHO RUNS, WHO IS EVICTED
// AND WHAT EACH HOLDS IS THE MODEL'S OWN, read off the rows: taken from in, a holder that in misses would be missed here too.
func (w *fleetWorld) flagsAreNamed(n *fleetNode, in statelog.ReanchorInputs, refused error) {
	w.t.Helper()
	plan, err := statelog.PermitReanchor(in, statelog.ReanchorGuard{Confirm: statelog.ConfirmationOf(in.StreamCreatedAt), Force: true, Discard: true})
	if err != nil || plan.Case == statelog.ReanchorServed {
		return
	}
	said := refused.Error()
	for _, m := range w.nodes {
		if m == n || !w.runs[m.id] {
			continue
		}
		evicted, since := w.evictedBefore(m, w.log.created, uint64(len(w.log.recs))+1) || w.evictedFrom(n, m), w.lastEvicted(m)
		lacks := w.lacks(n, m)
		for _, room := range w.rooms {
			if !slices.Contains(lacks, room.name) || evicted && (!room.lost || since >= room.answered) {
				continue
			}
			l := questionOf(in, m, room.seq)
			if l == nil {
				l = voidOf(in, m, room.seq)
			}
			if l == nil || !strings.Contains(said, l.Held.String()) || !strings.Contains(said, strconv.Quote(m.id)+" runs") {
				w.fails("the flags take %s past %s, which runs and holds %s at %d, and the answer without one doesn't say so: %s", n.id, m.id,
					room.name, room.seq, said)
			}
		}
	}
}

// forcing is what n's operator is told that the force flag goes past, nil where it's asked for nothing or doesn't help.
func (n *fleetNode) forcing(in statelog.ReanchorInputs) error {
	forcing, _ := in.Asked()
	return forcing
}

// toldBeforehand fails where n's operator isn't told beforehand of a node that the reanchor these facts lead to goes past, WHATEVER IS
// ASKED, or isn't told what the verb says to them: what they're asked for the force flag over, or that no flag helps.
func (w *fleetWorld) toldBeforehand(n *fleetNode, in statelog.ReanchorInputs) {
	w.t.Helper()
	forcing, barred := in.Asked()
	unforced, asked := statelog.PermitReanchor(in, fleetGuard(in, false))
	plan, forced := statelog.PermitReanchor(in, fleetGuard(in, true))
	said := fmt.Sprint(forcing, barred, in.Discarding())
	past := slices.Concat(plan.Unread, unforced.Unread)
	for _, given := range slices.Concat(plan.GivenUp, unforced.GivenUp) {
		past = append(past, given.Node)
	}
	for _, node := range past {
		if !regexp.MustCompile(`\b` + node + `\b`).MatchString(said) {
			w.fails("the reanchor takes %s past %s, and its operator isn't told of that one: %s", n.id, node, said)
		}
	}
	for _, peer := range in.Running {
		if w.register[peer.Node].unplaced && asked != nil && !regexp.MustCompile(`stop (it|them|[^.]*"`+peer.Node+`")`).MatchString(said) {
			w.fails("%s would go past %s, which runs and can't say where its rows are, and its operator isn't told to stop it: %s", n.id,
				peer.Node, said)
		}
	}
	switch {
	case asked == nil:
		if forcing != nil || barred != nil {
			w.fails("%s goes on without the force flag, and its operator is told %v and %v", n.id, forcing, barred)
		}
	case forced != nil:
		stopped := in
		stopped.Running = nil // what is left once every node is stopped that the flag won't go past
		_, still := statelog.PermitReanchor(stopped, fleetGuard(in, true))
		if still == nil || forced.Error() == asked.Error() { // the flag changes nothing of what the verb says now
			still = asked
		}
		if said, _ := statelog.Tell(still); forcing != nil || barred == nil || !strings.Contains(barred.Error(), said) {
			w.fails("no flag takes %s on (%v), and its operator is told %v and %v", n.id, still, forcing, barred)
		}
	case barred != nil || forcing == nil || forcing.Error() != asked.Error():
		w.fails("%s is asked for the force flag over %v, and its operator is told %v and %v", n.id, asked, forcing, barred)
	}
}

// doesAsShown fails where the verb refuses, over err, the very command that its status printed for n: it names the force flag, and the
// status asked for none, nor sent n's operator to readmit it first.
func (w *fleetWorld) doesAsShown(n *fleetNode, in statelog.ReanchorInputs, err error) {
	w.t.Helper()
	forcing, barred := in.Asked()
	if forcing == nil && barred == nil && in.OutFirst() == "" && errors.Is(err, statelog.ErrReanchorRefused) && strings.Contains(err.Error(), "force flag") {
		w.fails("%s is told to go on without the force flag, and that is refused: %v", n.id, err)
	}
}

// evictsAsTold is n's operator who evicts the peers past it, as its refusal says to, and asks on until n serves. What the log
// holds of rooms and n goes on without then was counted in the refusal before the first eviction.
func (n *fleetNode) evictsAsTold() {
	w := n.w
	w.t.Helper()
	in, err := n.inputs(w.t.Context())
	w.must(err)
	nodes := in.Evictees()
	if len(nodes) == 0 || slices.ContainsFunc(nodes, func(node string) bool { return w.runs[node] }) {
		return
	}
	told, onLog, before := in.AfterEviction, w.onLog(), w.beforeEvicting(n, in)
	for _, node := range nodes {
		if _, err := n.gates(node, false, w.op()); err != nil {
			return // and another way is named
		}
	}
	var asked []statelog.LostRecord
	for range 4 {
		then, err := n.inputs(w.t.Context())
		w.must(err)
		said, _, done := n.goesOnAnyhow()
		if then.Followed != nil {
			then.Voids = append(then.Voids, then.Followed.Held...)
		}
		for _, r := range then.Voids {
			if strings.Contains(said, r.Held.String()) {
				asked = append(asked, r)
			}
		}
		if n.up() || !done {
			if !done {
				w.fails("%s evicted %q as told, and no flag takes it on: %s", n.id, nodes, said)
			}
			break
		}
	}
	w.keptToItsWord(before, asked)
	var void []string
	for _, room := range onLog {
		if n.up() && !slices.Contains(n.rooms(), room) {
			void = append(void, room)
		}
	}
	if counted := told.Records + told.Evicted; !told.Uncounted && !told.AtLeast && counted < len(void) {
		w.fails("%s evicted %q as told, and %s are void: the refusal counted %d", n.id, nodes,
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

// evictedFrom is whether n's operator evicted m, the log holds that and NOBODY READMITTED m since. PENDING COUNTS: on a node that is
// stopped, where the answer asks for it, nothing is applied before it goes on.
func (w *fleetWorld) evictedFrom(n, m *fleetNode) (evicted bool) {
	for _, a := range w.accepted {
		if a.seq == 0 || a.seq > uint64(len(w.log.recs)) || w.log.recs[a.seq-1].id != a.op {
			continue
		}
		switch a.what {
		case "evict " + m.id:
			evicted = evicted || a.by == n.id
		case "readmit " + m.id:
			evicted = false
		}
	}
	return evicted
}

// lastEvicted is which of the gates accepted was the last to evict m.
func (w *fleetWorld) lastEvicted(m *fleetNode) int {
	for i, a := range slices.Backward(w.accepted) {
		if a.what == "evict "+m.id {
			return i
		}
	}
	return -1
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

// runsAll is that each of nodes runs from now on, and none beside them.
func (w *fleetWorld) runsAll(nodes []*fleetNode) {
	w.onlyRuns()
	for _, n := range nodes {
		w.runs[n.id] = true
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
			a.sync()
			a.adoptsFrom("b")
			b.takes("a", true)
			a.sync()
			b.sync()
			two := b.copied()
			b.replaced(one)
			b.takes("a", false)
			b.goesOn(true) // generation 3, with room-2 again
			a.sync()
			a.adoptsFrom("b")
			b.takes("a", true)
			a.sync()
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

// AN EVICTION GIVES UP NOTHING THAT CAME AFTER IT: b asks about what it had read itself, and a had read that too, once b had evicted
// it. b is told so though no flag was needed for a before, and both ways lead on: a is readmitted and goes on, or it's evicted once
// more, which gives it up.
//
// Mutations: ask only of a peer in a later generation whether it went on; leave out that it's readmitted first.
func TestOneEvictedBeforeTheLossIsNamed(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		runs, later bool
		reads       int // of the rooms that the log lost, a read so many
	}{
		"it runs":                        {runs: true, reads: 2},
		"it is away":                     {reads: 2},
		"it had read one of the two":     {runs: true, reads: 1},
		"it runs, in a later generation": {runs: true, later: true, reads: 2},
		"it is away, a later generation": {later: true, reads: 2},
	} {
		history := func(t *testing.T) (w *fleetWorld, a, b *fleetNode) {
			w = newFleetWorld(t, "a", "b")
			w.asksItself()
			a, b = w.nodes[0], w.nodes[1]
			b.opensRoom(1)
			a.sync()
			if tc.later {
				b.lostTo(2, a)
				b.opensRoom(3)
				b.sync()
				a.sync()
			}
			b.takes("a", false)
			b.sync()
			a.sync()
			keep, kept := len(w.log.recs), b.copied()
			for i := range 2 {
				b.opensRoom(8 + i)
				b.sync()
				if i < tc.reads {
					a.sync()
				}
			}
			w.goesAway(a)
			w.restored(keep)
			b.replaced(kept)
			b.sync()
			w.nodes = append(w.nodes, a)
			a.build()
			a.sync()
			w.onlyRuns("b")
			if tc.runs {
				w.onlyRuns("a", "b")
			}
			b.says(b.asksUnflagged(), `"a" is evicted, but nothing shows that this covers all it has read`, "retention readmit a -confirm a", "stop it and evict it again")
			return w, a, b
		}
		t.Run(name+", and is given up", func(t *testing.T) {
			t.Parallel()
			w, _, b := history(t)
			w.onlyRuns("b")
			b.takes("a", false)
			b.sync()
			if said, _, done := b.goesOnAnyhow(); !done {
				w.fails("a is evicted once more, and b can't go on: %s", said)
			}
		})
		t.Run(name+", and is readmitted", func(t *testing.T) {
			t.Parallel()
			w, a, b := history(t)
			w.onlyRuns("a", "b") // it was started, as b's answer says
			b.takesAnyhow("a")
			b.sync()
			// Where a's last record stood at the place of its readmission now, each way loses something, and a's is one.
			if said := b.asksUnflagged(); !strings.Contains(said, `run the verb on "a"`) && !strings.Contains(said, `re-anchor on "a"`) {
				w.fails("a counts again, and b is told %q, want a's rows among the ways to go on", said)
			}
			if said, _, done := a.goesOnAnyhow(); !done {
				w.fails("a can't go on, where b sent the operator: %s", said)
			}
			b.adoptsFrom("a")
			for i := range tc.reads {
				if room := "room-" + strconv.Itoa(8+i); !slices.Contains(b.rooms(), room) {
					w.fails("b holds %v once it took a's rows, want %s among them", b.rooms(), room)
				}
			}
		})
	}
}

// NOTHING OF THAT CHANGES WHERE THE LOG WAS DELETED AND BUILT AGAIN: what b read since it was evicted is in its rows alone. a names it
// and both ways lead on. One that read nothing since, or nothing that a didn't, isn't asked about.
//
// Mutations: ask about nobody once the log was built again; about one that read nothing since; about one whose record these rows hold.
func TestAnEvictedNodeIsNamedOnceTheLogIsDeleted(t *testing.T) {
	t.Parallel()
	history := func(t *testing.T, since string) (w *fleetWorld, a, b *fleetNode) {
		w = newFleetWorld(t, "a", "b", "c")
		a, b = w.nodes[0], w.nodes[1]
		c := w.nodes[2]
		every := func(nodes ...*fleetNode) {
			for _, n := range nodes {
				n.sync()
			}
		}
		a.opensRoom(1)
		every(a, b, c)
		if since == "nothing" {
			a.takes("b", false) // which b never hears of
			every(a, c)
		} else {
			a.takes("b", false)
			every(a, b, c)
			w.quiet["c"] = true // it dies before its next heartbeat
			c.opensRoom(9)
			b.sync()
			if since == "what a read too" {
				a.sync()
			}
		}
		w.goesAway(c)
		w.deleted()
		if since == "nothing" {
			w.onlyRuns("a")
			a.sync()
			return w, a, b
		}
		every(a, b)
		w.onlyRuns("a")
		return w, a, b
	}
	for _, since := range []string{"nothing", "what a read too"} {
		t.Run("it read "+since, func(t *testing.T) {
			t.Parallel()
			w, a, _ := history(t, since)
			if said := a.asksUnflagged(); said != "" {
				w.fails("a is told %q, want it to go on past b", said)
			}
		})
	}
	const readOn = `"b" is evicted, but nothing shows that this covers all it has read`
	t.Run("it read on, and is given up", func(t *testing.T) {
		t.Parallel()
		w, a, _ := history(t, "on")
		a.says(a.asksUnflagged(), readOn, "retention readmit b -confirm b", "stop it and evict it again")
		a.takes("b", false)
		a.sync()
		if said, _, done := a.goesOnAnyhow(); !done {
			w.fails("b is evicted once more, and a can't go on: %s", said)
		}
	})
	t.Run("it read on, and is readmitted", func(t *testing.T) {
		t.Parallel()
		w, a, b := history(t, "on")
		a.says(a.asksUnflagged(), readOn)
		w.onlyRuns("a", "b") // it was started, as that says
		a.takesAnyhow("b")
		a.sync()
		b.sync()
		if said, _, done := b.goesOnAnyhow(); !done {
			w.fails("b can't go on, where a sent the operator: %s", said)
		}
		a.adoptsFrom("b")
		w.holdsRooms(a, 1, 9)
	})
}

// NOBODY IS SENT TO AN EVICTED NODE TO GO ON THERE BEFORE IT'S READMITTED. a opened a generation without rooms 8 and 9, and is on an
// older copy of its database, so what b read since a evicted it is with b alone, or with b and c. With a evicted for that as well,
// neither could go on, nor readmit the other. As a's answer has it now, b's rows go on, and a has the rooms again.
//
// Mutations: send to it as to any other; leave out that it's readmitted first; say so of who isn't evicted.
func TestNobodyIsSentToAnEvictedNode(t *testing.T) {
	t.Parallel()
	const evictsItself = "evict this node (`crewlet retention evict a"
	for name, tc := range map[string]struct{ runs, beside bool }{
		"it is away": {},
		"it runs":    {runs: true},
		"it is away, beside one that isn't evicted": {beside: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b", "c")
			w.asksItself()
			a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
			every := func() {
				for _, n := range w.nodes {
					n.build()
					n.sync()
				}
			}
			if !tc.beside {
				w.goesAway(c)
			}
			a.opensRoom(1)
			every()
			a.takes("b", false)
			every()
			keep, kept := len(w.log.recs), a.copied()
			a.opensRoom(8)
			every()
			if tc.beside {
				w.goesAway(c) // before room-9, which leaves it behind b
			}
			a.opensRoom(9)
			every()
			w.restored(keep)
			every()
			w.onlyRuns("a", "b")
			a.goesOn(false)
			a.opensRoom(3)
			a.sync()
			b.sync()
			a.replaced(kept)
			w.onlyRuns("a")
			if tc.runs {
				w.onlyRuns("a", "b")
			}
			said := a.asksUnflagged()
			a.says(said, `"b" is evicted, but nothing shows that this covers all it has read`, "readmit it here FIRST (`crewlet retention readmit b -confirm b")
			if strings.Contains(said, evictsItself) {
				w.fails("a is told %q, which leaves both evicted", said)
			}

			w.onlyRuns("a", "b") // it was started, as that says
			a.takesAnyhow("b")
			a.sync()
			b.sync()
			if said = a.asksUnflagged(); strings.Contains(said, `"b" is evicted`) {
				w.fails("b counts again, and a is told %q", said)
			}
			a.takes("a", false) // as b's own answer has it
			b.sync()
			if said, _, done := b.goesOnAnyhow(); !done {
				w.fails("b can't go on, where a sent the operator: %s", said)
			}
			b.takesAnyhow("a")
			a.adoptsFrom("b")
			for _, room := range []string{"room-8", "room-9"} {
				if !slices.Contains(a.rooms(), room) {
					w.fails("a holds %v once it took b's rows, want %s among them", a.rooms(), room)
				}
			}
		})
	}
}

// NOR WHERE IT STANDS IN A LATER GENERATION, both run and neither follows the log: b, evicted, took c's rows of generation 1, and the
// log came back from before that and from before what a read last.
//
// Mutation: leave out that it's readmitted first, of one that isn't further along in a's own generation.
func TestAnEvictedNodeInALaterGenerationIsReadmittedFirst(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b", "c")
	a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
	a.opensRoom(1)
	b.sync()
	c.sync()
	a.takes("b", false)
	b.sync()
	c.sync()
	keep := len(w.log.recs)
	w.quiet["a"] = true // it goes away before its next heartbeat
	a.opensRoom(8)
	a.sync()
	w.goesAway(a)
	w.restored(keep)
	b.build()
	c.build()
	b.sync()
	c.sync()
	c.lostTo(20) // generation 1
	b.sync()
	if b.stands().gen == 0 {
		b.adoptsFrom("c")
	}
	c.opensRoom(21)
	b.sync()
	w.goesAway(c)
	w.nodes = append(w.nodes, a)
	delete(w.quiet, "a")
	w.restored(keep)
	for _, n := range w.nodes {
		n.build()
		n.sync()
	}
	w.onlyRuns("a", "b")
	if at := b.stands(); at.gen != 1 || b.up() || a.up() {
		w.fails("the premise: b stands at %+v, want it in generation 1, and neither to follow the log", at)
	}
	a.says(a.asksUnflagged(), `run the verb on "b"`, `"b" is evicted, but nothing shows that this covers all it has read`, "retention readmit b -confirm b")
}

// EACH WAY PAST AN EVICTED NODE LEADS ON FROM WHERE IT IS SAID, done as the answer says it and no further: its rows go on and a has
// them, or they're given up and a goes on. b, or b and e, read since their eviction what the log lost, and what a's rows lack. Where
// those are past the log's end, no gate of a's lands.
//
// SO DOES THE EVICTED NODE'S OWN ANSWER, which has it readmitted before it evicts anybody: two that are evicted lead nowhere. Where the
// log lost its beginning and nobody else is left, a new node leads nowhere either, and none is offered ([rowsAreLeft]).
//
// Mutations: name one of two to stop where none may run; send a to readmit where its gate doesn't land;
// send it to a new node that can't read on; leave out that the asked node is evicted.
func TestEachWayPastAnEvictedNodeLeadsOn(t *testing.T) {
	t.Parallel()
	const starts = "start a data node under another id"
	for name, tc := range map[string]struct {
		two, past, trimmed, away bool
	}{
		"one that runs":                                {},
		"one that is away":                             {away: true},
		"two that run":                                 {two: true},
		"one, and no gate lands":                       {past: true},
		"one that is away, and no gate lands":          {past: true, away: true},
		"two, and no gate lands":                       {two: true, past: true},
		"one, no gate lands, and a trim took a record": {past: true, trimmed: true},
		"two, no gate lands, and a trim took a record": {two: true, past: true, trimmed: true},
	} {
		history := func(t *testing.T) (w *fleetWorld, a *fleetNode, gone []string, said string) {
			w = newFleetWorld(t, "a", "b", "c", "e")
			a = w.nodes[0]
			b, c, e := w.nodes[1], w.nodes[2], w.nodes[3]
			every := func(nodes ...*fleetNode) {
				for _, n := range nodes {
					n.build()
					n.sync()
				}
			}
			if gone = []string{"b", "e"}; !tc.two {
				w.goesAway(e)
				gone = gone[:1]
			}
			a.opensRoom(1)
			every(w.nodes...)
			for _, node := range gone {
				a.takes(node, false)
				a.sync()
			}
			a.opensRoom(3)
			every(w.nodes...)
			keep, kept := len(w.log.recs), a.copied()
			if tc.past {
				c.opensRoom(4)
				every(w.nodes...)
				w.quiet["c"] = true // it dies before its next heartbeat
				c.opensRoom(9)
				b.sync()
				if tc.two {
					e.sync()
				}
				w.goesAway(c)
				w.restored(keep)
				if tc.trimmed {
					w.trimmedTo(2)
				}
				every(w.nodes...)
			} else { // a goes on without room-9, and is on an older copy of its database
				w.goesAway(c)
				a.opensRoom(9)
				every(w.nodes...)
				w.restored(keep)
				every(w.nodes...)
				w.onlyRuns(append([]string{"a"}, gone...)...)
				a.goesOn(false)
				a.opensRoom(5)
				every(w.nodes...)
				a.replaced(kept)
			}
			if w.onlyRuns("a"); !tc.away {
				w.onlyRuns(append([]string{"a"}, gone...)...)
			}
			said = a.asksUnflagged()
			a.says(said, ": an eviction gives up nothing of what came after it")
			if tc.two {
				a.says(said, "\"b\" and \"e\" are evicted, but nothing shows that this covers all they have read", " FIRST (`crewlet retention readmit <node> -confirm <node>")
			}
			if strings.Contains(said, " here FIRST (`crewlet retention readmit") == tc.past {
				w.fails("a is told %q, want it to say whether a itself readmits: %v", said, !tc.past)
			}
			return w, a, gone, said
		}
		t.Run(name+", and given up", func(t *testing.T) {
			t.Parallel()
			w, a, gone, said := history(t)
			w.onlyRuns("a") // they were stopped
			if !strings.Contains(said, "and re-run with the force flag") {
				for _, node := range gone {
					a.takes(node, false)
					a.sync()
				}
			} else if tc.two && !strings.Contains(said, `stop "b" and "e" and re-run`) {
				w.fails("a is told %q, want each that has to be stopped named", said)
			}
			if said, _, done := a.goesOnAnyhow(); !done {
				w.fails("a gave them up as it was told, and can't go on: %s", said)
			}
		})
		t.Run(name+", and readmitted", func(t *testing.T) {
			t.Parallel()
			w, a, gone, said := history(t)
			by, run := a, append([]string{"a"}, gone...)
			switch {
			case strings.Contains(said, "run the verb on it all the same"), strings.Contains(said, "run the verb on one of them all the same"): // to where the force flag is named, and nobody readmitted
				for _, n := range w.nodes {
					if n.id == gone[len(gone)-1] {
						n.says(n.asksUnflagged(), "If no node that counts is left to help it, re-run with the force flag")
						if said, _, done := n.goesOnAnyhow(); !done {
							w.fails("a sent the operator to %s, which can't go on: %s", n.id, said)
						}
						w.holdsRooms(n, 1, 3, 9)
					}
				}
				return
			case strings.Contains(said, starts):
				by, run = w.join("d"), append(run, "d")
				by.sync()
			}
			w.onlyRuns(run...) // each was started
			for _, node := range gone {
				by.takesAnyhow(node)
				by.sync()
			}
			for _, n := range w.nodes {
				n.sync()
			}
			next := a.asksUnflagged()
			on := gone[max(0, slices.IndexFunc(gone, func(node string) bool { return strings.Contains(next, `on "`+node+`"`) }))]
			for _, n := range w.nodes {
				if n.id != on {
					continue
				}
				if !tc.past {
					n.says(n.asksUnflagged(), `evict "a" on "a" itself`, `readmit "a" here (`+"`crewlet retention readmit a -confirm a")
					a.takes("a", false)
					n.sync()
				}
				if said, _, done := n.goesOnAnyhow(); !done {
					w.fails("a sent the operator to %s, which can't go on: %s\na said %s", on, said, next)
				}
				if !tc.past {
					n.takesAnyhow("a")
				}
			}
			a.adoptsFrom(on)
			w.holdsRooms(a, 1, 3, 9)
		})
		t.Run(name+", asked of the evicted one", func(t *testing.T) {
			t.Parallel()
			w, a, gone, _ := history(t)
			var b *fleetNode
			for _, n := range w.nodes {
				if n.id == gone[len(gone)-1] {
					b = n
				}
			}
			on, readmit := b.id, "`crewlet retention readmit "+b.id+" -confirm "+b.id
			if tc.away {
				w.onlyRuns(gone...) // b runs, and a doesn't
			}
			said := b.asksUnflagged()
			b.says(said, readmit)
			if at := strings.Index(said, "retention evict"); at >= 0 && at < strings.Index(said, readmit) {
				w.fails("%s, evicted, is told %q, which has it evict another before it's readmitted", on, said)
			}
			if tc.trimmed { // no node reads on that could, and the answer names the flag
				b.says(said, "re-run with the force flag")
				if said, _, done := b.goesOnAnyhow(); !done {
					w.fails("%s is told to force it, and can't go on: %s", on, said)
				}
				w.holdsRooms(b, 1, 3, 9)
				return
			}
			by, run := a, append([]string{"a"}, gone...)
			if tc.past { // a's own gate doesn't land there
				b.says(said, starts)
				by, run = w.join("d"), append(run, "d")
				by.sync()
			} else if tc.away {
				b.says(said, `start "a"`, "readmit it there FIRST")
			} else {
				b.says(said, `readmit it FIRST on "a"`)
			}
			w.onlyRuns(run...)
			by.takesAnyhow(on)
			by.sync()
			for _, n := range w.nodes {
				n.sync()
			}
			if said = b.asksUnflagged(); strings.Contains(said, "This node is evicted") || strings.Contains(said, readmit) {
				w.fails("%s was readmitted, and is told %q", on, said)
			}
			if !tc.past {
				b.says(said, `evict "a" on "a" itself`)
				a.takes("a", false)
				b.sync()
			}
			if said != "" { // it went on otherwise
				if said, _, done := b.goesOnAnyhow(); !done {
					w.fails("%s did all that it was told, and can't go on: %s", on, said)
				}
			}
			if !tc.past {
				b.takesAnyhow("a")
			}
			a.adoptsFrom(on)
			w.holdsRooms(a, 1, 3, 9)
		})
	}
	t.Run("the evicted one's own, and nobody else is left", rowsAreLeft)
}

// rowsAreLeft is b, evicted by a, over a generation that only c opened, which a evicted too, on a log that lost its beginning. a and c
// are gone. d, new and with an empty database, neither follows the log nor takes b's rows, and its readmission of b doesn't land.
func rowsAreLeft(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b", "c")
	a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
	every := func(nodes ...*fleetNode) {
		for _, n := range nodes {
			n.build()
			n.sync()
		}
	}
	a.opensRoom(1)
	every(a, b, c)
	w.quiet["a"] = true // its row stays below what the trim takes
	a.opensRoom(2)
	a.opensRoom(3)
	every(a, b, c)
	keep := len(w.log.recs)
	c.opensRoom(9)
	c.sync()
	w.restored(keep)
	every(c)
	c.goesOn(false)
	every(a)
	a.takes("c", false)
	a.takes("b", false)
	every(a, b)
	w.trimmedTo(3)
	w.goesAway(a)
	w.goesAway(c)
	d := w.join("d")
	w.onlyRuns("b", "d")
	every(b, d)
	if at := b.stands(); at.seq != 3 || at.gen != 0 || !at.stopped {
		w.fails("b stands at %+v, want it stopped at 3 in generation 0", at)
	}
	said := b.asksUnflagged()
	b.says(said, "`crewlet retention readmit b -confirm b -force`", "An empty node can't follow a log without its beginning. Keep a copy of this node's database and of the `-wal` file beside it before anything else")
	if strings.Contains(said, "start a data node under another id") || strings.Contains(said, "force flag") {
		w.fails("b is told %q, want no way named that leads nowhere", said)
	}
	d.beat(true, map[string]bool{"b": true})
	if at := d.stands(); at.seq != 0 || d.up() {
		w.fails("d, on an empty database beside a log without its beginning, stands at %+v and follows it", at)
	}
	for _, force := range []bool{false, true} {
		if res, err := d.gatesForced("b", true, force, w.op()); err == nil && res.Outcome == statelog.OutcomeApplied {
			w.fails("d readmitted b with the flag %v, so the answer leaves out a way that leads on", force)
		}
	}
	b.sync()
	if after, _, done := b.goesOnAnyhow(); done {
		w.fails("b went on, past what it was told: %s", after)
	}
}

// AN EVICTED NODE IS SENT TO NO OTHER EVICTED ONE, whose readmission every node drops. a evicted b and e. Where both read on and the log
// was deleted, e counts and reaches further than b. Where the log lost what b read and went on, e doesn't count, though it follows it.
// It does again once a, which lost records as well, opened a generation and e took its rows.
//
// Mutation: name an evicted node that follows the log, or whose gate would count otherwise.
func TestAnEvictedNodeIsReadmittedByOneThatCounts(t *testing.T) {
	t.Parallel()
	const deleted, wentOn, later = "the log was deleted", "it was restored and went on", "it went on in a generation"
	for _, name := range []string{deleted, wentOn, later} {
		for _, away := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, and who counts is away: %v", name, away), func(t *testing.T) {
				t.Parallel()
				w := newFleetWorld(t, "a", "b", "c", "e")
				a, b, c, e := w.nodes[0], w.nodes[1], w.nodes[2], w.nodes[3]
				every := func(nodes ...*fleetNode) {
					for _, n := range nodes {
						n.build()
						n.sync()
					}
				}
				a.opensRoom(1)
				every(a, b, c, e)
				a.takes("b", false)
				a.sync()
				a.takes("e", false)
				every(a, b, c, e)
				keep := len(w.log.recs)
				w.quiet["c"] = true // so that no row of c's shows what it wrote
				c.opensRoom(9)
				b.sync()
				if name == deleted {
					c.opensRoom(10)
					e.sync()
				}
				w.goesAway(c)
				if name == deleted {
					w.deleted()
					every(a, b, e)
				} else {
					w.restored(keep)
					w.onlyRuns("a")
					every(a)
					a.opensRoom(8)
					every(a, e, b)
				}
				if name == later {
					a.opensRoom(20)
					a.sync()
					w.restored(len(w.log.recs) - 1)
					every(a, b, e)
					if _, _, done := a.goesOnAnyhow(); !done {
						w.fails("a lost what it read, and opened no generation over that")
					}
					a.sync()
					every(e)
					if e.stands().gen == 0 {
						e.adoptsFrom("a")
					}
					a.opensRoom(21)
					every(a, e, b)
				}
				who := []string{"b", "e"}
				if !away {
					who = append(who, "a")
				}
				w.onlyRuns(who...)
				said, _, _ := strings.Cut(b.asksUnflagged(), ", and ask here again")
				if want := map[bool]string{false: `readmit it FIRST on "a" (`, true: `start "a"`}[away]; !strings.Contains(said, want) || strings.Contains(said, `"e"`) {
					w.fails("b, evicted, is told %q, want %q and nothing of e, which is evicted too", said, want)
				}
				in, err := b.inputs(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				at := slices.IndexFunc(in.Peers, func(p statelog.PeerStanding) bool { return p.Node == "e" })
				if counts := at >= 0; counts != (name != wentOn) || counts && (!in.Peers[at].Evicted || in.Peers[at].Serves != (name == later)) {
					w.fails("b weighs %+v, want e among them as evicted: %v, and following the log: %v", in.Peers, name != wentOn, name == later)
				}
				if res, err := e.gates("b", true, w.op()); err == nil && res.Outcome == statelog.OutcomeApplied {
					w.fails("e, evicted, readmitted b, so nobody has to be spared from asking it")
				}
				w.onlyRuns("a", "b", "e")
				a.takesAnyhow("b")
				every(a, b, e)
				if said := b.asksUnflagged(); strings.Contains(said, "This node is evicted") {
					w.fails("b was readmitted, and is told %q", said)
				}
			})
		}
	}
}

// THE FORCE FLAG IS NAMED FOR AN EVICTED NODE'S ROWS WHERE IT TAKES THEM ON, and nowhere else. The log was restored and then lost its
// first records, so no empty node can follow it. b's rows reach past its end, and the flag goes on with them, whether the log still
// holds the eviction or b's rows alone do. Where b's database was replaced by an older copy they don't, the log holds what they read
// next, and its eviction stands.
//
// Mutations: name the flag wherever it goes past the other nodes; in no such case; not where b's own rows say it; offer an empty node
// that can't follow the log.
func TestTheFlagIsNamedForAnEvictedNodeWhereItGoesOn(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		first    uint64
		replaced bool
	}{
		"its rows reach past the log": {2, false}, "the trim took its eviction": {4, false}, "its database was replaced": {2, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			w.asksItself()
			a, b := w.nodes[0], w.nodes[1]
			every := func() {
				for _, n := range w.nodes {
					n.build()
					n.sync()
				}
			}
			a.opensRoom(1)
			a.opensRoom(2)
			every()
			a.takes("b", false)
			every()
			a.opensRoom(3)
			every()
			keep, kept := len(w.log.recs), b.copied()
			a.opensRoom(8)
			every()
			w.restored(keep)
			w.trimmedTo(c.first)
			every()
			if c.replaced {
				b.replaced(kept)
				b.sync()
			}
			w.onlyRuns("b")
			said := b.asksUnflagged()
			b.says(said, "`crewlet retention readmit b -confirm b")
			named := strings.Contains(said, "If there's none, the force flag takes them on all the same") ||
				strings.Contains(said, "If no node that counts is left to help it, re-run with the force flag")
			after, _, done := b.goesOnAnyhow()
			if named != done || done == c.replaced {
				w.fails("the answer names the force flag for b's rows: %v, and it takes them on: %v, want both %v\nfirst %s\nthen %s", named, done,
					!c.replaced, said, after)
			}
			const keeps = "Keep a copy of this node's database and of the `-wal` file beside it before anything else"
			if c.replaced && (!strings.Contains(said, keeps) || !strings.Contains(after, keeps) ||
				strings.Contains(after, "start a data node under another id")) {
				w.fails("nobody can go on with b's rows, and it's told %q, and with the flags %q", said, after)
			}
		})
	}
}

// NOR DOES A LATER GENERATION HIDE IT. b, evicted, read c's room-9, which the log lost, and a re-anchored while the register had b's older
// row alone, so nobody gave that up. Once the log is restored again and b's row shows it, a asks, and both ways lead on. A record that
// a's rows went through isn't asked about.
//
// Mutations: ask only in a's own generation; ask about what a holds.
func TestWhatAnEvictedNodeReadAGenerationBackIsNamed(t *testing.T) {
	t.Parallel()
	history := func(t *testing.T, reads bool) (w *fleetWorld, a, b *fleetNode) {
		w = newFleetWorld(t, "a", "b", "c")
		a, b = w.nodes[0], w.nodes[1]
		c := w.nodes[2]
		every := func(nodes ...*fleetNode) {
			for _, n := range nodes {
				n.build()
				n.sync()
			}
		}
		a.opensRoom(1)
		every(a, b, c)
		a.takes("b", false)
		every(a, b, c)
		keep := len(w.log.recs)
		a.opensRoom(8)
		a.sync()
		w.quiet["b"], w.quiet["c"] = true, true
		c.sync()
		if !reads {
			b.sync()
		}
		c.opensRoom(9)
		if reads {
			b.sync()
		}
		w.goesAway(c)
		w.restored(keep)
		every(a, b)
		w.onlyRuns("a")
		if said, plan, done := a.goesOnAnyhow(); !done || len(plan.GivenUp) > 0 {
			w.fails("the premise: a goes on: %v, over %+v (%s), want it to, and b's rows unknown", done, plan.GivenUp, said)
		}
		delete(w.quiet, "b")
		b.sync()
		a.opensRoom(11)
		a.sync()
		w.restored(len(w.log.recs) - 1)
		every(a, b)
		w.onlyRuns("a")
		return w, a, b
	}
	const readOn = `"b" is evicted, but nothing shows that this covers all it has read`
	t.Run("a holds it", func(t *testing.T) {
		t.Parallel()
		w, a, _ := history(t, false)
		if said := a.asksUnflagged(); said != "" {
			w.fails("a is told %q, want it to go on past b", said)
		}
	})
	t.Run("given up", func(t *testing.T) {
		t.Parallel()
		w, a, _ := history(t, true)
		said := a.asksUnflagged()
		a.says(said, readOn)
		if !strings.Contains(said, "and re-run with the force flag") {
			a.takes("b", false)
			a.sync()
		}
		if said, _, done := a.goesOnAnyhow(); !done {
			w.fails("a gave b's rows up as it was told, and can't go on: %s", said)
		}
	})
	t.Run("readmitted", func(t *testing.T) {
		t.Parallel()
		w, a, b := history(t, true)
		said := a.asksUnflagged()
		a.says(said, readOn)
		by := a
		if strings.Contains(said, "start a data node under another id") {
			by = w.join("d")
			by.sync()
		}
		w.onlyRuns("a", "b", by.id)
		by.takesAnyhow("b")
		for _, n := range w.nodes {
			n.sync()
		}
		b.says(b.asksUnflagged(), `so stop "a", re-run here with the force flag`)
		w.onlyRuns("b", by.id)
		if by == a {
			w.onlyRuns("b")
		}
		if said, _, done := b.goesOnAnyhow(); !done {
			w.fails("b can't go on, where a sent the operator: %s", said)
		}
		w.holdsRooms(b, 9)
	})
}

// WHAT A TRIM TOOK, EVERY NODE THAT COUNTS HAD READ: an evicted node that read on and comes back behind the trim isn't told that its rows
// keep it from a snapshot, and takes one by itself as soon as somebody gives it.
//
// Mutation: say it wherever the log doesn't hold the newest record of its rows.
func TestAnEvictedNodeBehindATrimIsntToldThatItsRowsKeepItOut(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b", "c")
	a, b := w.nodes[0], w.nodes[1]
	synced := func(nodes ...*fleetNode) {
		for _, n := range nodes {
			n.sync()
		}
	}
	b.opensRoom(1)
	synced(w.nodes...)
	b.takes("a", false)
	b.opensRoom(2)
	synced(w.nodes...)
	w.onlyRuns("b", "c")
	for room := 3; room <= 9; room++ {
		b.opensRoom(room)
	}
	synced(w.nodes[1:]...)
	w.trimmedTo(a.stands().seq + 3)
	w.onlyRuns("a")
	a.build()
	in, err := a.inputs(t.Context())
	w.must(err)
	if in.OwnTail == nil || !in.TailGivenUp.Since {
		t.Fatalf("the premise: its own tail %v, given up %+v, want one that it read after its eviction and that the log doesn't hold", in.OwnTail, in.TailGivenUp)
	}
	for where, said := range map[string]string{"the status": in.OutFirst(), "the verb": a.asksUnflagged()} {
		if said == "" || strings.Contains(said, "adopts no snapshot by itself") || strings.Contains(said, "To give that up, evict it once more") {
			t.Errorf("%s says that its rows keep it out, or nothing at all: %q", where, said)
		}
	}
	w.onlyRuns("a", "b", "c")
	a.beat(true, w.runs)
	if !a.up() || len(a.rooms()) != 9 {
		t.Errorf("once another one gives a snapshot it's up: %v, with %v, want all nine rooms", a.up(), a.rooms())
	}
}

// ONE THAT READ FURTHER AND HOLDS NOTHING THE LOG LOST IS NOT ASKED ABOUT. b's rows went another way than the log, and a was evicted
// before that. It reads on what c writes there and gets past b's place, or a trim took the log since where it ends, which shows no
// loss. It runs, and c is gone. What else [statelog.Standings.Gone] goes by has its table there.
//
// Mutations: ask about it though the log holds its record; though a trim took that.
func TestAnEvictedNodeThatHoldsNothingLostIsNotAskedAbout(t *testing.T) {
	t.Parallel()
	for name, trimmed := range map[string]bool{"it is on the log": false, "a trim took the log where it ends": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b", "c")
			a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
			every := func(nodes ...*fleetNode) {
				for _, n := range nodes {
					n.build()
					n.sync()
				}
			}
			b.opensRoom(1)
			every(a, b, c)
			b.takes("a", false)
			every(a, b, c)
			keep := len(w.log.recs)
			b.opensRoom(8)
			b.sync()
			w.restored(keep)
			every(c)
			c.opensRoom(11)
			c.opensRoom(12)
			every(a)
			c.opensRoom(13)
			every(b, c)
			if trimmed {
				w.trimmedTo(uint64(keep) + 3)
			}
			if a.stands().seq != uint64(keep)+2 || b.stands().seq != uint64(keep)+1 {
				w.fails("the premise: a ends at %d and b at %d, want %d and %d", a.stands().seq, b.stands().seq, keep+2, keep+1)
			}
			w.goesAway(c)
			w.onlyRuns("a", "b") // or b is sent to c's snapshot, whoever else holds what
			// WITH EACH FLAG THAT IS ASKED FOR: the first answer is about what c wrote, and says nothing yet of who holds what.
			said, _, done := b.goesOnAnyhow()
			if said == "" || strings.Contains(said, `"a"`) || !done {
				w.fails("b went another way than the log, goes on: %v, and is told %q, want it to, by questions without a, which holds nothing lost",
					done, said)
			}
		})
	}
}

// AND FROM WHERE NEITHER CAN BE WRITTEN: the log ends before a's rows do, so a readmits and evicts nobody. b was evicted before c
// wrote what b alone had read, and the log was restored to in between. a's answer names a new data node for the readmission, and
// the force flag for the other way.
//
// Mutations: name the readmission alone; name the eviction though none lands.
func TestAnEvictionGivesUpNothingThatCameAfterIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ runs, others bool }{
		"it runs":                         {runs: true},
		"it is away":                      {},
		"it runs, and another evicted it": {runs: true, others: true},
	} {
		history := func(t *testing.T) (w *fleetWorld, a, b *fleetNode) {
			w = newFleetWorld(t, "a", "b", "c")
			a, b = w.nodes[0], w.nodes[1]
			c := w.nodes[2]
			every := func() {
				for _, n := range w.nodes {
					n.build()
					n.sync()
				}
			}
			a.opensRoom(1)
			every()
			by := a
			if tc.others {
				by = c
			}
			by.takes("b", false)
			a.opensRoom(3)
			every()
			keep := len(w.log.recs)
			c.opensRoom(4)
			every()
			w.quiet["c"] = true // it dies before its next heartbeat
			c.opensRoom(9)
			c.opensRoom(10)
			b.sync()
			w.goesAway(c)
			w.restored(keep)
			every()
			w.onlyRuns("a")
			if tc.runs {
				w.onlyRuns("a", "b")
			}
			a.says(a.asksUnflagged(), `"b" is evicted, but nothing shows that this covers all it has read`, "retention readmit b -confirm b",
				"start a data node under another id with an empty database for it", "stop it and re-run with the force flag")
			return w, a, b
		}
		t.Run(name+", and goes on", func(t *testing.T) {
			t.Parallel()
			w, a, b := history(t)
			d := w.join("d")
			d.build()
			d.sync()
			w.onlyRuns("a", "b", "d")
			d.takesAnyhow("b")
			b.sync()
			d.sync()
			if said, _, done := b.goesOnAnyhow(); !done {
				w.fails("b is readmitted, and can't go on: %s", said)
			}
			a.adoptsFrom("b")
			for _, room := range []string{"room-4", "room-9", "room-10"} {
				if !slices.Contains(a.rooms(), room) {
					w.fails("a holds %v once it took b's rows, want %s among them", a.rooms(), room)
				}
			}
		})
		t.Run(name+", and is given up", func(t *testing.T) {
			t.Parallel()
			w, a, _ := history(t)
			w.onlyRuns("a")
			said, plan, done := a.goesOnAnyhow()
			if !done || !slices.ContainsFunc(plan.GivenUp, func(g statelog.GivenUp) bool { return g.Node == "b" }) {
				w.fails("a goes on: %v, and gives up %v, want b's among them: %s", done, plan.GivenUp, said)
			}
		})
	}
}

// NOR ONE THAT IS BEHIND BY ITS NUMBER, where the two parted: b, evicted, read a record that a restore took, and a wrote others in
// its place before it lost its own last one. No number says that b holds something, and no reanchor asked anybody since.
//
// Mutation: ask only of an evicted node whose number is the higher one.
func TestAnEvictedNodeThatPartedIsNamed(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b", "c")
	a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
	a.opensRoom(1)
	b.sync()
	c.sync()
	a.takes("b", false)
	b.sync()
	c.sync()
	keep := len(w.log.recs)
	w.quiet["c"] = true // it dies before its next heartbeat
	c.opensRoom(9)
	b.sync()
	w.goesAway(c)
	w.restored(keep)
	b.build()
	b.sync()
	a.build()
	a.opensRoom(5)
	a.sync()
	keep = len(w.log.recs)
	a.opensRoom(6)
	a.sync()
	w.restored(keep)
	a.build()
	a.sync()
	w.onlyRuns("a")
	a.says(a.asksUnflagged(), `"b" is evicted, but nothing shows that this covers all it has read`)
	if said, plan, done := a.goesOnAnyhow(); !done || !slices.ContainsFunc(plan.GivenUp, func(g statelog.GivenUp) bool { return g.Node == "b" }) {
		w.fails("a goes on: %v, and gives up %v, want b's among them: %s", done, plan.GivenUp, said)
	}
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
				`run the verb on "a" for that`, `Going on from this node gives up what the rows of "a" hold and this node's lack: stop "a" and re-run here`,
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

// ALL THAT GOES IS NAMED, not the last record of it: a's rows alone hold six records in a row that the log lost, and b's database
// is replaced. Both answers say six, and that many rooms are gone once b goes on. The flag goes past a, which runs: each way loses something.
//
// Mutations: name the last record alone; send to the flag while a runs and holds more than is named.
func TestAChoiceNamesAllThatGoes(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	b.opensRoom(1)
	for z := 11; z <= 16; z++ {
		b.opensRoom(z)
	}
	b.sync()
	a.sync()
	w.restored(1)
	for _, n := range w.nodes {
		n.build()
		n.sync()
	}
	b.goesOn(false) // generation 1, over rows that hold rooms 11 to 16
	a.adoptsFrom("b")
	b.opensRoom(2)
	b.sync()
	a.sync()
	b.lostTo(3) // generation 2, which a never stood in
	b.opensRoom(4)
	b.sync()
	b.replaced(nil)
	w.onlyRuns("a", "b")
	const six = "6 records up to record 7 of generation 0, stored at "
	a.says(a.asksUnflagged(), `re-anchor on "b" instead, which then gives up `+six)
	b.says(b.asksUnflagged(), `"a" runs, and each way loses something. Going on here gives up `+six)
	had := a.rooms()
	if said, _, done := b.goesOnAnyhow(); !done {
		w.fails("b is left the choice, and can't go on: %s", said)
	}
	a.adoptsFrom("b")
	gone := slices.DeleteFunc(had, func(room string) bool { return slices.Contains(a.rooms(), room) })
	if want := []string{"room-11", "room-12", "room-13", "room-14", "room-15", "room-16"}; !slices.Equal(gone, want) {
		w.fails("b goes on, and %q are gone, want %q as the answer counted", gone, want)
	}
}

// ONE THAT WAS EVICTED WHILE IT WAS AWAY AND STILL COUNTS IS SENT TO WITH ITS PRICE, as any other that holds more: b's database is
// replaced since, and a holds a tail of its own. Asked on either, both ways are named, and no answer names a flag that is refused.
//
// Mutations: count what going on with its rows gives up only where nobody evicted it; take its last record for b's lost one, which
// had the same number; leave out this node's own tail where the other way is named.
func TestAnEvictedNodeThatCountsIsNamedWithItsPrice(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	for z := range 3 {
		a.opensRoom(1 + z)
	}
	a.sync()
	a.lostTo(4, b)
	w.quiet["a"] = true // it dies before its next heartbeat
	a.opensRoom(9)
	a.sync()
	w.goesAway(a)
	w.restored(4)
	b.build()
	b.sync()
	b.lostTo(5)
	b.opensRoom(6)
	b.takes("a", false)
	b.sync()
	b.opensRoom(7)
	b.sync()
	b.replaced(nil)
	w.nodes = []*fleetNode{a, b}
	delete(w.quiet, "a")
	a.build()
	a.sync()
	b.sync()
	w.onlyRuns("a", "b")
	b.staysOutBeside("Each way loses something, and which is for you to choose",
		`Going on with the rows of "a" gives up some of what the log holds, which isn't counted yet`)
	b.asksUnflagged()
	b.says(w.facts.Lacking().Error(), `no flag goes past it while it does`, `stop "a" first, and re-run with the force flag`)
	bs := w.facts.Kept[0].Held // which a never had: its own rows end at another record of that number

	said := a.asksUnflagged()
	own := w.facts.OwnTail.Held
	if own.Seq != bs.Seq || own.Generation != bs.Generation || statelog.SameRecord(own.StoredAt, bs.StoredAt) {
		w.fails("a's rows end at %s and b's ended at %s, want two records of one number", own, bs)
	}
	a.says(said, `re-anchor on "b" instead, which then gives up`, own.String())
	if strings.Contains(said, bs.String()) {
		w.fails("a is told %q, which names %s as its own", said, bs)
	}
}

// A TAIL OF ITS OWN IN AN EARLIER GENERATION IS NAMED TOO, whether its node runs or is away: only its rows hold it. Asked on
// either of two that run, the answer leaves the choice and says what the other's rows lack, and sends nobody round. Once its
// node is evicted, no later answer speaks of it, but goes on naming another one that holds the same and wasn't.
//
// Mutations: ask only about the asker's generation, in the register or among those further along; never say what this node's own
// rows end at; take that as held by the other; ask who is evicted only of those in the asker's generation or a later one; take one eviction
// for that of every node.
func TestATailInAnEarlierGenerationIsNamed(t *testing.T) {
	t.Parallel()
	history := func(t *testing.T, runs ...string) (w *fleetWorld, a, b *fleetNode) {
		w = newFleetWorld(t, "a", "b", "c")
		a, b = w.nodes[0], w.nodes[1]
		with := w.nodes[2:]
		if !slices.Contains(runs, "c") {
			w.nodes, with = w.nodes[:2], nil
		}
		a.opensRoom(1)
		a.sync()
		a.lostTo(2, append(with, b)...) // generation 1
		b.sync()
		for _, n := range append(with, a) {
			w.quiet[n.id] = true // it dies before its next heartbeat
		}
		a.opensRoom(9) // which b never reads
		for _, n := range append(with, a) {
			n.sync()
			w.goesAway(n)
		}
		w.restored(2)
		b.build()
		b.sync()
		b.opensRoom(31)
		b.opensRoom(32)
		b.sync()
		b.lostTo(33) // generation 2
		b.opensRoom(41)
		b.sync()
		kept := b.copied()
		b.lostTo(42) // generation 3
		b.opensRoom(43)
		b.sync()
		w.nodes = append([]*fleetNode{a, b}, with...)
		for _, n := range append(with, a) {
			delete(w.quiet, n.id)
			n.build()
			n.sync()
		}
		b.replaced(kept)
		b.sync()
		w.onlyRuns(runs...)
		return w, a, b
	}
	const bs = `"a" stands on record 3 of generation 1, which the log lost`
	beside := func(t *testing.T) (w *fleetWorld, a, b *fleetNode) {
		w, a, b = history(t, "a", "b")
		a.staysOutBeside(`"b" stands further than this node, but this node stands on record 3 of generation 1`,
			"nobody can tell whether those rows hold it. Each way may lose something", `run the verb on "b"`)
		b.staysOutBeside(bs, `To keep that instead, stop this node and re-anchor on "a"`)
		return w, a, b
	}
	t.Run("both run, and b's rows go on", func(t *testing.T) {
		t.Parallel()
		w, _, b := beside(t)
		_, err := b.gates("a", false, w.op())
		w.must(err)
		said, _, done := b.goesOnAnyhow()
		if !done || strings.Contains(said, bs) {
			w.fails("a is evicted. b goes on: %v, and is told of a's tail: %s", done, said)
		}
		b.lostTo(51) // unasked, though a's tail is still in its rows
	})
	t.Run("another one holds it too", func(t *testing.T) {
		t.Parallel()
		w, _, b := history(t, "a", "b", "c")
		b.staysOutBeside(bs, `"c" stands on record 3 of generation 1`)
		_, err := b.gates("a", false, w.op())
		w.must(err)
		b.staysOutBeside(`"c" stands on record 3 of generation 1`)
		_, err = b.gates("c", false, w.op())
		w.must(err)
		if said, _, done := b.goesOnAnyhow(); !done || strings.Contains(said, "record 3 of generation 1") {
			w.fails("a and c are evicted. b goes on: %v, and is told of their tail: %s", done, said)
		}
	})
	t.Run("both run, and a's rows go on", func(t *testing.T) {
		t.Parallel()
		w, a, b := beside(t)
		w.onlyRuns("a")
		if said, _, done := a.goesOnAnyhow(); !done {
			w.fails("b is stopped, as a was told, and a can't go on: %s", said)
		}
		w.holdsRooms(a, 1, 2, 9)
		w.onlyRuns("a", "b")
		b.adoptsFrom("a")
		w.holdsRooms(b, 1, 2, 9)
	})
	t.Run("a is away", func(t *testing.T) {
		t.Parallel()
		w, _, b := history(t, "b")
		b.says(b.asksUnflagged(), bs)
		said, plan, done := b.goesOnAnyhow()
		if !done || !slices.ContainsFunc(plan.GivenUp, func(g statelog.GivenUp) bool { return g.Node == "a" && g.Seq == 3 }) {
			w.fails("b goes on: %v, and gives up %v, want a's tail among it: %s", done, plan.GivenUp, said)
		}
	})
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

// NOTHING HAS TO BE LOST WHILE A NODE SERVES THAT HAS IT ALL: b does, a stopped at an earlier generation and holds one of the lost
// records, and c's database is replaced. c is told to take b's rows, and of no choice beside a's. IT'S NO DEAD END WHERE THAT
// SNAPSHOT CAN'T BE HAD: b is stopped, as the answer says, and evicted where c's rows can do that, as the next one says. Then the
// choice is named, and either way of it leads on, a's once b is evicted there.
//
// Mutations: go on to what each way loses; leave out what to do where this node can't adopt it.
func TestNoLossIsOfferedWhileANodeServesThatHasItAll(t *testing.T) {
	t.Parallel()
	const choice = `"a" runs, and each way loses something`
	history := func(t *testing.T, older bool) (w *fleetWorld, a, b, c *fleetNode) {
		w = newFleetWorld(t, "a", "b", "c")
		a, b, c = w.nodes[0], w.nodes[1], w.nodes[2]
		a.opensRoom(1)
		c.opensRoom(9)
		c.sync()
		var kept *fleetNode
		if older {
			kept = c.copied() // past what the restore leaves of the log
		}
		w.restored(1)
		for _, n := range w.nodes {
			n.build()
			n.sync()
		}
		c.goesOn(false)
		a.adoptsFrom("c")
		b.adoptsFrom("c")
		a.lostTo(2, b, c)
		b.sync()
		w.goesAway(a)
		c.lostTo(3, b)
		c.opensRoom(4)
		c.sync()
		b.sync()
		c.replaced(kept)
		w.nodes = []*fleetNode{a, b, c}
		a.sync()
		w.onlyRuns("a", "b", "c")
		said := c.asksUnflagged()
		c.says(said, "Adopt its snapshot, which holds all of it", `If this node can't adopt it, or "b" is to go for good, stop it first and re-run`)
		if strings.Contains(said, choice) || strings.Contains(said, "gives up") || strings.Contains(said, "flag") {
			w.fails("b serves and has it all, and c is told what to lose: %s", said)
		}
		c.staysOutBeside(`This node takes a snapshot of "b" by itself, so there's nothing to re-anchor here`)
		return w, a, b, c
	}
	for name, older := range map[string]bool{"an empty database": false, "an older copy, which can evict nobody": true} {
		without := func(t *testing.T) (w *fleetWorld, a, b, c *fleetNode) {
			w, a, b, c = history(t, older)
			w.onlyRuns("a", "c")
			if !older {
				c.says(c.asksUnflagged(), "gone for good is evicted (`crewlet retention evict b -confirm b`) before you re-run")
				c.takes("b", false)
			}
			c.says(c.asksUnflagged(), choice, `run the verb on "a" for that`)
			return w, a, b, c
		}
		t.Run(name+", and it takes the snapshot", func(t *testing.T) {
			t.Parallel()
			w, _, _, c := history(t, older)
			c.adoptsFrom("b")
			w.holdsRooms(c, 1, 9, 2, 3, 4)
		})
		t.Run(name+", and it goes on itself", func(t *testing.T) {
			t.Parallel()
			w, a, b, c := without(t)
			if said, _, done := c.goesOnAnyhow(); !done {
				w.fails("b is stopped, as c was told, and c can't go on: %s", said)
			}
			w.holdsRooms(c, 1, 4)
			w.onlyRuns("a", "b", "c")
			for _, n := range []*fleetNode{a, b} {
				n.adoptsFrom("c")
				w.holdsRooms(n, 1, 4)
			}
			if !older {
				c.takes("b", true)
			}
		})
		t.Run(name+", and a's rows go on", func(t *testing.T) {
			t.Parallel()
			w, a, _, _ := without(t)
			if older { // b still counts, and a can evict it where c can't
				a.says(a.asksUnflagged(), "evict a peer that's gone for good (`crewlet retention evict <node> -confirm <node>` for each)")
				a.takes("b", false)
			}
			if err := w.goOnTogether(a); err != nil {
				w.fails("c sends its operator to a, which is told no way on: %v", err)
			}
			w.holdsRooms(a, 1, 9, 2)
		})
	}
}

// TWO NODES WHOSE LAST RECORDS HAVE ONE NUMBER, both lost: neither holds more, and no reanchor keeps both. The answer names the
// other's rows, and both ways that it offers lead on: to go on there, or here once that node is evicted, without a flag, or with
// the flag where no node is left that can evict it.
//
// Mutations: send to the other's rows alone; count an evicted node's last record.
func TestTwoTailsAtOneNumberLeaveTheChoice(t *testing.T) {
	t.Parallel()
	history := func(t *testing.T) (w *fleetWorld, a, b *fleetNode) {
		w = newFleetWorld(t, "a", "b")
		a, b = w.nodes[0], w.nodes[1]
		a.opensRoom(1)
		a.sync()
		b.sync()
		for _, n := range []*fleetNode{a, b} {
			n.opensRoom(2 + slices.Index(w.nodes, n))
			n.sync()
			w.restored(1)
		}
		for _, n := range w.nodes {
			n.build()
			n.sync()
		}
		return w, a, b
	}
	for _, here := range []bool{true, false} {
		t.Run(fmt.Sprintf("goes on here %v", here), func(t *testing.T) {
			t.Parallel()
			w, a, b := history(t)
			w.onlyRuns("b")
			b.says(b.asksUnflagged(), `To go on with the rows of "a", re-anchor there instead. To go on with this node's, evict it`)
			on, other, own := b, a, 3
			b.evicts = []string{"a"}
			in, err := b.inputs(t.Context())
			w.must(err)
			if _, err := statelog.PermitReanchor(in, statelog.ReanchorGuard{Confirm: statelog.ConfirmationOf(in.StreamCreatedAt)}); err != nil {
				w.fails("a is evicted, as b was told, and b is still refused: %v", err)
			}
			if b.evicts = nil; !here {
				w.onlyRuns("a")
				on, other, own = a, b, 2
			}
			if said, _, done := on.goesOnAnyhow(); !done {
				w.fails("%s can't go on, as the answer offered: %s", on.id, said)
			}
			w.holdsRooms(on, 1, own)
			w.onlyRuns("a", "b")
			other.adoptsFrom(on.id)
			w.holdsRooms(other, 1, own)
		})
	}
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
	_, err := a.reanchorsAs(false, false, false)
	a.says(err.Error(), "readmit \"b\" here (`crewlet retention readmit b -confirm b -force`), then stop this node and re-anchor there instead")
	w.choiceLeadsOn(a, err) // or give that up with the flag
	a.takesAnyhow("b")
	w.onlyRuns("b")
	b.sync()
	if said, _, done := b.goesOnAnyhow(); !done || !slices.Contains(b.rooms(), "room-4") || !slices.Contains(b.rooms(), "room-5") {
		w.fails("b goes on: %v, with %q: %s", done, b.rooms(), said)
	}
}

// A LOSS BETWEEN TWO COPIES IS COUNTED WHOLE. The log comes back from a copy LONGER than the one it went on from, so it holds
// records that are older than the lost ones and no part of their history. Whether the rows are another node's, which the reanchor
// between the two tells, or the asked node's own, with no reanchor between: what the answer counts is never less than what goes.
//
// Mutations: go by the instants alone; leave out the reanchor whose record is gone, or take it for trimmed where the log begins
// after it; leave out what these rows' own ledger says.
func TestALossBetweenTwoCopiesIsCountedWhole(t *testing.T) {
	t.Parallel()
	const five, four = "at least 5 records up to record 6 of generation 1", "4 records up to record 5 of generation 0"
	t.Run("another node's, past a reanchor", func(t *testing.T) {
		t.Parallel()
		w := newFleetWorld(t, "a", "b")
		a, b := w.nodes[0], w.nodes[1]
		for room := 1; room <= 4; room++ {
			b.opensRoom(room)
		}
		b.sync()
		a.sync()
		longer := w.logCopy()
		w.restored(1)
		b.build()
		b.goesOn(false) // generation 1, its record at 2
		a.adoptsFrom("b")
		for room := 11; room <= 14; room++ {
			b.opensRoom(room)
		}
		b.sync()
		a.sync()
		w.goesAway(a)
		w.comesBack(longer, 4, 1)
		b.build()
		b.goesOn(false) // generation 2
		b.opensRoom(21)
		b.sync()
		b.replaced(nil)
		w.onlyRuns("b")
		b.says(b.asksUnflagged(), `"a" may still hold `+five)
		had := a.rooms()
		if said, _, done := b.goesOnAnyhow(); !done {
			w.fails("b can't go on: %s", said)
		}
		gone := slices.DeleteFunc(had, func(room string) bool { return slices.Contains(b.rooms(), room) })
		if want := []string{"room-11", "room-12", "room-13", "room-14"}; !slices.Equal(gone, want) {
			w.fails("b goes on, and %q are gone, want %q, which with the record of generation 1 are five", gone, want)
		}
	})
	for name, begins := range map[string]struct{ copied, trimmed uint64 }{
		"another node's, past a reanchor whose record the copy begins after": {4, 0},
		"another node's, past a reanchor, and a trim came after the copy":    {1, 4},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			for room := 1; room <= 6; room++ {
				b.opensRoom(room)
			}
			a.sync()
			b.sync()
			longer := w.logCopy()
			w.restored(2)
			a.build()
			b.build()
			b.goesOn(false) // generation 1, its record at 3
			a.adoptsFrom("b")
			for room := 11; room <= 14; room++ {
				b.opensRoom(room)
			}
			a.sync()
			b.sync()
			w.goesAway(a)
			w.onlyRuns("b")
			w.comesBack(longer, 6, begins.copied)
			b.build()
			b.goesOn(false) // generation 2
			b.opensRoom(21)
			b.sync()
			if begins.trimmed > 0 {
				w.trimmedTo(begins.trimmed)
			}
			b.replaced(nil)
			b.says(b.asksUnflagged(), `"a" may still hold at least 5 records up to record 7 of generation 1`)
		})
	}
	t.Run("its own, in one generation", func(t *testing.T) {
		t.Parallel()
		w := newFleetWorld(t, "a", "b", "c")
		a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
		c.opensRoom(1)
		a.sync()
		b.sync()
		for room := 2; room <= 4; room++ {
			c.opensRoom(room) // which c alone reads
		}
		longer := w.logCopy()
		w.goesAway(c)
		w.restored(1)
		a.build()
		b.build()
		w.quiet["a"] = true
		for room := 11; room <= 14; room++ {
			a.opensRoom(room) // which a alone reads
		}
		a.sync()
		kept := a.copied()
		w.comesBack(longer, 4, 1)
		b.build()
		b.sync()
		b.lostTo(5) // generation 1, over rows that never had a's
		delete(w.quiet, "a")
		a.build()
		a.adoptsFrom("b")
		a.opensRoom(41)
		b.sync()
		a.replaced(kept)
		w.onlyRuns("a", "b")
		a.says(a.asksUnflagged(), "This node's rows hold "+four)
	})
}

// NO SNAPSHOT IS SAID TO HOLD ALL OF IT WHERE IT LACKS WHAT THE ASKED NODE ALONE HOLDS, nor to be taken by itself: b's rows end at two
// rooms of c's that the log lost, and a, which serves, never had them. The answer names them, and both ways lead on.
//
// Mutations: go by what the question names alone, in the answer without a flag, or in the one with force; say that a node was given
// another database which was only readmitted, or that nothing shows it where its row had read further; leave the replaced database
// out; send a node whose rows were given up already to choose, by one evicted since or by its own eviction too; go by a reanchor of
// one that is gone; not say to one evicted before it read them that it takes another eviction.
func TestASnapshotThatLacksThisNodesOwnTailIsSaidTo(t *testing.T) {
	t.Parallel()
	const two = "2 records up to record 5 of generation 0"
	const kept = " back and start it again. KEEP WHAT YOU MOVED, which holds the rows of every log: the one put back may lack "
	const unshown, putBack = "Nothing shows whether its database was replaced too. If it was, stop this node, " + statelog.MoveAside +
		", put the replaced one" + kept, "If you still have the replaced database, stop this node, " + statelog.MoveAside + ", put that one" + kept
	// Its database is replaced by a copy without room-10 as when says: before the readmission, after it, or never.
	readmitted := func(when string) func(*testing.T) (w *fleetWorld, a, b *fleetNode) {
		return func(t *testing.T) (w *fleetWorld, a, b *fleetNode) {
			w = newFleetWorld(t, "a", "b", "c")
			a, b = w.nodes[0], w.nodes[1]
			c := w.nodes[2]
			a.opensRoom(1)
			b.sync()
			c.sync()
			a.takes("b", false)
			b.sync()
			w.quiet["b"] = true // what it reads on is heard of only after a re-anchored, or a asks about it
			c.opensRoom(4)
			a.sync()
			b.sync()
			c.sync()
			w.quiet["c"] = true // it dies before its next heartbeat
			c.opensRoom(9)
			b.sync()
			kept := b.copied()
			c.opensRoom(10)
			b.sync()
			w.goesAway(c)
			w.restored(2)
			a.build()
			b.build()
			w.onlyRuns("a", "b")
			a.goesOn(false) // generation 1, without room-9 and room-10
			delete(w.quiet, "b")
			b.sync()
			if when == "before" {
				b.replaced(kept)
			}
			a.takesAnyhow("b")
			a.sync()
			b.sync()
			if when == "after" {
				b.replaced(kept)
			}
			return w, a, b
		}
	}

	older := func(t *testing.T, known bool) (w *fleetWorld, a, b *fleetNode) {
		w = newFleetWorld(t, "a", "b")
		a, b = w.nodes[0], w.nodes[1]
		for room := 1; room <= 3; room++ {
			b.opensRoom(room)
		}
		a.sync()
		w.quiet["b"] = !known
		b.opensRoom(9)
		b.opensRoom(10)
		b.sync()
		kept := b.copied()
		w.restored(3)
		a.build()
		a.sync()
		w.onlyRuns("a")
		if known {
			a.opensRoom(31)
			a.sync()
			w.restored(3)
			a.build()
			a.goesOn(true) // the operator reads how far b had got, and gives that up
		} else {
			a.lostTo(31) // generation 1, without room-9 and room-10
		}
		delete(w.quiet, "b")
		b.build()
		b.adoptsFrom("a")
		b.opensRoom(41)
		a.sync()
		b.replaced(kept)
		w.onlyRuns("a", "b")
		return w, a, b
	}
	replaced := func(t *testing.T) (w *fleetWorld, a, b *fleetNode) { return older(t, false) }
	rowless := func(t *testing.T) (w *fleetWorld, a, b *fleetNode) {
		w, a, b = older(t, false)
		delete(w.register, "a") // until its next heartbeat only the log shows it
		return w, a, b
	}
	t.Run("given up already", func(t *testing.T) {
		t.Parallel()
		w, a, b := older(t, true)
		if by := b.givenUpBy(); !slices.Equal(by.By, []string{"a"}) {
			w.fails("the premise: b's rows were given up by %+v, want a", by)
		}
		const decided = "That gives up " + two
		said := b.asksUnflagged()
		b.says(said, "Adopt its snapshot: this node does so by itself", decided, `as was decided when "a" re-anchored`)
		if strings.Contains(said, "for you to choose") {
			w.fails("b is left a choice that was made: %s", said)
		}
		b.staysOutBeside(`This node takes a snapshot of "a" by itself`, decided)
		b.adoptsFrom("a")
		w.holdsRooms(a, 1, 2, 3, 41)
	})
	for name, tc := range map[string]struct {
		runs, stops bool // as c evicts a, and once b is asked
		decided     bool
	}{
		"given up already, by one evicted since while it ran":                 {true, false, true},
		"given up already, by one evicted since while it ran and stopped now": {true, true, true},
		"given up by one that was stopped, then evicted":                      {false, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b", "c")
			a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
			for room := 1; room <= 3; room++ {
				b.opensRoom(room)
			}
			a.sync()
			c.sync()
			b.opensRoom(9)
			b.opensRoom(10)
			b.sync()
			kept := b.copied()
			w.restored(3)
			a.build()
			w.onlyRuns("a")
			a.opensRoom(31)
			a.sync()
			w.restored(3)
			a.build()
			a.goesOn(true) // which gives up what b was known to hold
			c.build()
			c.adoptsFrom("a")
			b.build()
			b.adoptsFrom("a")
			b.opensRoom(41)
			a.sync()
			c.sync()
			if !tc.runs {
				w.goesAway(a)
			}
			c.takes("a", false)
			c.sync()
			b.sync()
			if tc.runs {
				a.sync()
			}
			w.onlyRuns("a", "b", "c")
			if tc.stops {
				w.onlyRuns("b", "c")
			}
			b.replaced(kept)
			if made := b.givenUpBy().Made(); made != tc.decided {
				w.fails("the premise: b's rows are given up: %v, want %v", made, tc.decided)
			}
			said := b.asksUnflagged()
			if !tc.decided {
				b.says(said, "So this node doesn't adopt", two, "for you to choose")
				b.staysOutBeside("This node's rows hold "+two, "by itself. Run the verb without a flag")
				return
			}
			b.says(said, "this node does so by itself", "That gives up "+two, `as was decided when "a" re-anchored`)
			if strings.Contains(said, "for you to choose") {
				w.fails("b is left a choice that was made: %s", said)
			}
			b.staysOutBeside("by itself, so there's nothing to re-anchor here", "That gives up "+two)
			b.adoptsFrom("c")
		})
	}
	const already = "This node is evicted already, but nothing shows that this covers all it has read. To give that up, evict it once more"
	t.Run("evicted on another database, and on its older one now", func(t *testing.T) {
		t.Parallel()
		w := newFleetWorld(t, "a", "b")
		a, b := w.nodes[0], w.nodes[1]
		for room := 1; room <= 3; room++ {
			b.opensRoom(room)
		}
		a.sync()
		w.quiet["b"] = true // so a doesn't hear of what b reads next
		b.opensRoom(9)
		b.opensRoom(10)
		b.sync()
		kept := b.copied()
		w.restored(3)
		a.build()
		a.sync()
		w.onlyRuns("a")
		a.lostTo(31) // generation 1, without room-9 and room-10
		delete(w.quiet, "b")
		b.build()
		b.adoptsFrom("a")
		b.opensRoom(41)
		a.sync()
		a.takes("b", false) // which knows of the rows that b took, and not of the older ones
		a.sync()
		b.sync()
		b.replaced(kept)
		w.onlyRuns("a", "b")
		b.says(b.asksUnflagged(), "This node's rows hold "+two, already, "stop this node. Then evict it, start it")

		a.takes("b", false) // as that says
		b.staysOutBeside(`This node takes a snapshot of "a" by itself`, "as was decided when this node was evicted")
		b.adoptsFrom("a")
		w.holdsRooms(b, 1, 41)
	})
	t.Run("evicted itself, once more for what it read since", func(t *testing.T) {
		t.Parallel()
		w := newFleetWorld(t, "a", "b", "c")
		a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
		a.opensRoom(1)
		b.sync()
		c.sync()
		a.takes("b", false)
		b.sync()
		c.sync()
		w.quiet["b"] = true // what it reads on is heard of only after a re-anchored, or a asks about it
		keep := len(w.log.recs)
		c.opensRoom(4)
		a.sync()
		b.sync()
		c.sync()
		w.quiet["c"] = true // it dies before its next heartbeat
		c.opensRoom(9)
		c.opensRoom(10)
		b.sync()
		w.goesAway(c)
		w.restored(keep)
		a.build()
		b.build()
		w.onlyRuns("a", "b")
		a.goesOn(false) // generation 1, without room-9 and room-10
		delete(w.quiet, "b")
		b.sync()
		if by := b.givenUpBy(); by.Made() || !by.Since {
			w.fails("the premise: b's rows were given up by %+v, want nobody, and an eviction that came before what it read", by)
		}
		b.staysOutBeside("so it takes no snapshot of theirs by itself. " + already)

		a.takes("b", false) // as that says
		if by := b.givenUpBy(); !by.Evicted {
			w.fails("evicted once more, b's rows were given up by %+v, want its eviction", by)
		}
		b.staysOutBeside(`This node takes a snapshot of "a" by itself`, "as was decided when this node was evicted")
		b.adoptsFrom("a")
	})
	for name, tc := range map[string]struct {
		history func(*testing.T) (w *fleetWorld, a, b *fleetNode)
		behind  string
		puts    string
		tail    string // room-4 is lost to the log as well where it was read before the restore
		holds   []int
		keeps   string // the way on over b's rows, where the register doesn't say that a serves
	}{
		"readmitted since": {readmitted("never"), "this node was readmitted since that was opened", unshown,
			"3 records up to record 5 of generation 0", []int{9, 10}, ""},
		"readmitted, on an older copy of its database before that": {readmitted("before"), "this node's database was replaced since",
			putBack, "2 records up to record 4 of generation 0", []int{9}, ""},
		"readmitted, on an older copy of its database after that": {readmitted("after"), "this node's database was replaced since",
			putBack, "2 records up to record 4 of generation 0", []int{9}, ""},
		"its older database now": {replaced, "this node's database was replaced since that was opened", putBack, two, []int{9, 10}, ""},
		"its older database now, and the register has no row of the other": {rowless,
			"this node's database was replaced since that was opened", putBack, two, []int{9, 10}, `stop "a" and re-run with the force flag`},
	} {
		beside := func(t *testing.T) (w *fleetWorld, a, b *fleetNode) {
			w, a, b = tc.history(t)
			said := b.asksUnflagged()
			b.says(said, tc.behind, tc.puts+tc.tail, "This node's rows hold "+tc.tail, `"a" isn't known to hold. So this node doesn't adopt its snapshot by itself`,
				cmp.Or(tc.keeps, `To keep what this node holds, stop "a" and re-run`))
			if strings.Contains(said, "holds all of it") || strings.Contains(said, "loses nothing") {
				w.fails("b is told that a's snapshot, or the replaced database, holds all of it: %s", said)
			}
			b.staysOutBeside("This node's rows hold "+tc.tail, `so it takes no snapshot of theirs by itself. Run the verb without a flag`)
			if by := b.givenUpBy(); by.Made() {
				w.fails("the premise: %+v gave b's rows up already", by)
			}
			return w, a, b
		}
		t.Run(name+", and its rows go on", func(t *testing.T) {
			t.Parallel()
			w, _, b := beside(t)
			w.onlyRuns("b")
			if said, _, done := b.goesOnAnyhow(); !done {
				w.fails("a is stopped, as b was told, and b can't go on: %s", said)
			}
			w.holdsRooms(b, tc.holds...)
		})
		t.Run(name+", and a's go on", func(t *testing.T) {
			t.Parallel()
			w, a, b := beside(t)
			a.takes("b", false)
			b.adoptsFrom("a") // as an evicted node does by itself
			a.takesAnyhow("b")
			b.sync()
			if !b.up() || !slices.Equal(b.rooms(), a.rooms()) {
				w.fails("b took a's snapshot as told: up %v with %q, and a has %q", b.up(), b.rooms(), a.rooms())
			}
		})
		if tc.puts == unshown {
			continue // it was never replaced
		}
		t.Run(name+", and the replaced one is put back", func(t *testing.T) {
			t.Parallel()
			_, _, b := beside(t)
			b.putsBack(tc.tail, 9, 10)
		})
	}
}

// putsBack is n's operator, who keeps the present database, puts the replaced one back, and the present one again where that lacks
// rooms. Then n's question names tail as before, and rooms are on n once it went on alone.
func (n *fleetNode) putsBack(tail string, rooms ...int) {
	w := n.w
	w.t.Helper()
	lacks := func() bool {
		return slices.ContainsFunc(rooms, func(room int) bool { return !slices.Contains(n.rooms(), fmt.Sprintf("room-%d", room)) })
	}
	n.replaced(n.was)
	n.sync()
	if lacks() {
		n.replaced(n.was)
		n.sync()
		if n.says(n.asksUnflagged(), tail); lacks() {
			w.fails("%s has the database it kept, and holds %q", n.id, n.rooms())
		}
	}
	w.onlyRuns(n.id)
	if said, _, done := n.goesOnAnyhow(); !done {
		w.fails("%s has its database back, and can't go on: %s", n.id, said)
	}
	w.holdsRooms(n, rooms...)
}

// NO NUMBER SHOWS THAT THE REPLACED DATABASE HOLDS WHAT THESE ROWS DO. b alone read rooms 9 and 10, which a restore took, then took a's
// rows without them, and its older database is back since. The register has b further along: in the same generation, where a wrote
// others in their place, or in the next one, where a is evicted since and no answer is about a's snapshot. Or the log was deleted and
// built again after that: how many records b's rows alone hold of the one before isn't known then, and up to which one is.
//
// Mutations: say that the replaced database loses nothing where it had read further, or beside rows of a deleted log; name nothing
// that it may lack.
func TestADatabaseThatReadFurtherMayLackWhatTheseRowsHold(t *testing.T) {
	t.Parallel()
	const tail = "2 records up to record 5 of generation 0"
	for name, tc := range map[string]struct {
		evicted, rebuilt bool
		lacks            string
	}{
		"in the same generation":                    {lacks: tail},
		"in the next one, and the other is evicted": {evicted: true, lacks: tail},
		"in the next one, on a log built again":     {evicted: true, rebuilt: true, lacks: "what the log lost up to record 5 of generation 0"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			for room := 1; room <= 3; room++ {
				b.opensRoom(room)
			}
			a.sync()
			w.quiet["b"] = true
			b.opensRoom(9)
			b.opensRoom(10)
			b.sync()
			older := b.copied()
			w.restored(3)
			a.build()
			a.sync()
			w.onlyRuns("a")
			switch {
			case tc.rebuilt:
				a.opensRoom(31)
				a.sync()
				w.deleted()
				a.sync()
				w.onlyRuns("a")
				a.goesOn(false)
			case tc.evicted:
				a.lostTo(31)
			}
			for room := 32; room <= 35; room++ {
				a.opensRoom(room)
			}
			a.sync()
			delete(w.quiet, "b")
			b.replaced(nil)
			b.adoptsFrom("a")
			b.sync()
			w.onlyRuns("a", "b")
			if tc.evicted {
				w.onlyRuns("b")
				b.takes("a", false)
				b.opensRoom(42)
				b.sync()
			}
			b.replaced(older)
			said := b.asksUnflagged()
			if b.says(said, "KEEP WHAT YOU MOVED, which holds the rows of every log: the one put back may lack "+tc.lacks); strings.Contains(said, "loses nothing") {
				w.fails("b, whose rows alone hold room-9 and room-10, is told that another database loses nothing: %s", said)
			}
			b.putsBack(tc.lacks, 9, 10)
		})
	}
}

// NOR DOES THE ANSWER PROMISE THAT WHERE THE LOG SHOWS NO TAIL. b's own reanchor brought rooms 9 and 10 along, which a restore had taken,
// and somebody gave them up later with the flag, over an empty database. A backup brings them back, and these rows end on the log. The
// replaced database lacks both.
//
// Mutation: say that putting it back loses nothing where these rows have no tail.
func TestRowsGivenUpAndBackAgainAreKeptAside(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "b")
	b := w.nodes[0]
	for room := 1; room <= 3; room++ {
		b.opensRoom(room)
	}
	b.sync()
	restores := func(rooms ...int) {
		keep := len(w.log.recs)
		for _, room := range rooms {
			b.opensRoom(room)
		}
		b.sync()
		w.restored(keep)
		b.build()
		b.sync()
	}
	restores(9, 10)
	b.goesOn(false)
	b.opensRoom(11)
	b.sync()
	backup := b.copied()
	b.replaced(nil)
	b.goesOn(true)
	b.opensRoom(13)
	b.sync()
	restores(14)
	had := func() bool { return slices.Contains(b.rooms(), "room-9") && slices.Contains(b.rooms(), "room-10") }
	if had() {
		w.fails("the premise: b holds rooms 9 and 10 still, which were given up")
	}
	b.replaced(backup)
	said := b.asksUnflagged()
	if !had() || w.facts.OwnTail != nil {
		w.fails("the premise: the backup holds %q and ends at %v, want rooms 9 and 10, and no tail", b.rooms(), w.facts.OwnTail)
	}
	if b.says(said, "KEEP WHAT YOU MOVED"); strings.Contains(said, "loses nothing") {
		w.fails("b, whose rows hold two rooms that the replaced database lacks, is told that it loses nothing: %s", said)
	}
	if b.replaced(b.was); had() {
		w.fails("the premise: the replaced database holds both rooms")
	}
	if b.replaced(b.was); !had() {
		w.fails("the moved database is put back, and holds %q", b.rooms())
	}
}

// givenUpBy is what the engine asks before n adopts by itself: who decided about its newest record. With nobody, a donor whose rows
// lack that record gives n nothing.
func (n *fleetNode) givenUpBy() statelog.RowsGivenUp {
	ctx := n.w.t.Context()
	cp, _ := n.checkpoint(ctx)
	newest, found, err := statelog.NewestConsumed(ctx, n.estate.Reader(), chatlet.Domain{})
	if n.w.must(err); !found {
		return statelog.RowsGivenUp{}
	}
	by, err := statelog.WhoGaveUp(ctx, chatlet.Domain{}, chatlet.Domain{}.Stream(), chatlet.GenerationRecord{}, n.estate.Reader(), n.standing(),
		n.id, cp, newest, func(ctx context.Context, node string) (bool, error) {
			out, goneErr := n.goneOn(ctx, false, node)
			return out[node], goneErr
		})
	n.w.must(err)
	return by
}

// AN EVICTED NODE WHOSE ROWS END AT A RECORD THAT THE LOG LOST NEVER READS ON, however far the log goes since. So b isn't sent to wait
// for it: only b's replaced database keeps what a trim took.
//
// Mutation: ask only where the log begins.
func TestAnEvictedNodeOffTheLogIsNotWaitedFor(t *testing.T) {
	t.Parallel()
	for name, grows := range map[string]bool{"the log ends before it": false, "the log went on past it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			for room := 1; room <= 3; room++ {
				a.opensRoom(room)
			}
			b.sync()
			b.lostTo(5)
			a.build()
			a.adoptsFrom("b")
			b.opensRoom(6)
			a.sync()
			b.sync()
			keep := len(w.log.recs)
			a.opensRoom(7)
			a.opensRoom(8)
			a.sync()
			w.restored(keep)
			b.build()
			b.sync()
			w.onlyRuns("b")
			w.quiet["a"] = true // or it counts again
			b.takes("a", false)
			b.sync()
			if grows {
				for room := 11; room <= 14; room++ {
					b.opensRoom(room)
				}
				b.sync()
			}
			w.trimmedTo(4)
			b.replaced(nil)
			said := b.asksUnflagged()
			b.says(said, `"a" is evicted`, "If there's no such node, only this node's replaced database keeps it: put it back, and keep the present one",
				"KEEP WHAT YOU MOVED") // though b's database is empty: it can't tell of the other logs
			if strings.Contains(said, "once it has read on") {
				w.fails("b is sent to wait for a, which never reads on: %s", said)
			}
			b.replaced(b.was)
			b.sync()
			w.holdsRooms(b, 1, 2, 3, 5, 6)
		})
	}
}

// ONE THAT ENDS WHERE A TRIM DID READS ON, as the trim leaves it: it waited for that node until its eviction. The answer says so, and
// a, once started, does what the answer said. Where the trim's row doesn't say which record it took last, or can't be read, the answer
// says what that leaves open, with both ways. One that ends further down never reads on.
//
// Mutations: say that only the replaced database keeps it; send b to wait for one that ends below the trim; say nothing of what a
// silent row leaves open, or of one that can't be read; leave out what a damaged one does.
func TestAnEvictedNodeThatEndsWhereTheTrimDidReadsOn(t *testing.T) {
	t.Parallel()
	const waits, only, lack, unknown = "once it has read on it counts again, and the answer then offers its snapshot",
		"only this node's replaced database keeps it: put it back, and keep the present one", "so they may lack some of what it took", "nothing says now whether"
	const rest = "What no node that reads on holds, only this node's replaced database keeps: put it back, and keep the present one."
	for name, tc := range map[string]struct {
		further               uint64 // how many records past a's end the trim took
		silent, down, damaged bool   // what of the trim's row can be read
		says, not             []string
	}{
		"the trim's row names it":             {0, false, false, false, []string{waits, rest}, []string{only, lack, unknown}},
		"the trim's row doesn't say which":    {0, true, false, false, []string{waits, lack, rest}, []string{only, unknown}},
		"the trim's row is damaged":           {0, true, false, true, []string{`re-run a minute after "a" started`, waits, lack, rest}, []string{only, unknown}},
		"the trim's row can't be read":        {0, false, true, false, []string{unknown, "Ask again in a minute", rest}, []string{only, waits, lack}},
		"the trim went one record further on": {1, false, false, false, []string{"If there's no such node, " + only}, []string{rest, waits, lack, unknown}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			for room := 1; room <= 3; room++ {
				a.opensRoom(room)
			}
			b.sync()
			b.lostTo(5)
			a.build()
			a.adoptsFrom("b")
			b.opensRoom(6)
			a.sync()
			b.sync()
			w.onlyRuns("b")
			w.quiet["a"] = true
			for range tc.further { // the trim leaves the eviction
				b.opensRoom(10)
			}
			b.takes("a", false)
			for room := 11; room <= 13; room++ {
				b.opensRoom(room)
			}
			b.sync()
			w.floorSilent = tc.silent
			w.trimmedTo(a.stands().seq + 1 + tc.further)
			b.replaced(nil)
			if w.floorDown = tc.down; tc.damaged {
				w.floorUnread = coord.ErrFloorUnreadable
			}
			said := b.asksUnflagged()
			w.floorUnread = nil
			b.says(said, append([]string{`"a" is evicted`}, tc.says...)...)
			for _, not := range tc.not {
				if strings.Contains(said, not) {
					w.fails("b is told %q, which doesn't hold here: %s", not, said)
				}
			}
			w.floorDown = false
			delete(w.quiet, "a")
			w.onlyRuns("a", "b")
			a.build()
			a.sync()
			if tc.further > 0 {
				if a.up() {
					w.fails("a goes on over a record that it never read")
				}
				return
			}
			b.adoptsFrom("a")
			w.holdsRooms(b, 1, 2, 3, 5, 6, 11, 12, 13)
		})
	}
}

// OF TWO EVICTED NODES THE ANSWER SAYS ONCE WHAT ONLY THE REPLACED DATABASE KEEPS: what neither holds that reads on. a ends where the
// trim did, and c one record below it, which never reads on, or one above. Whatever c holds in the first case, a holds too, and what a
// may lack in the second, c holds. b then takes a snapshot from the one that the answer named, and has it all. WHERE C RUNS, stopped
// where it is, the answer speaks of each by itself, and says of neither that only the replaced database keeps what it holds.
//
// Mutations: say that of one of the two; go by the nodes that a sentence is about alone.
func TestOfTwoEvictedNodesTheAnswerSaysOnceWhatNeitherKeeps(t *testing.T) {
	t.Parallel()
	const rest = "What no node that reads on holds, only this node's replaced database keeps: put it back, and keep the present one."
	const lack, unknown = `whether it took the record that the rows of "a" end at`, `nothing says now whether "a" can read on`
	for name, tc := range map[string]struct {
		above, silent, down bool // where c ends, and what the trim's row says
		waits               string
		says, not           []string
		runs                string // which of the two, its row as it was. Of a, b would take a snapshot
	}{
		"c below, the trim's row names a's record": {false, false, false, `"a"`, nil, []string{lack, unknown}, ""},
		"c below, it doesn't say which":            {false, true, false, `"a"`, []string{lack}, []string{unknown}, ""},
		"c below, it can't be read":                {false, false, true, "", []string{unknown}, []string{lack}, ""},
		"c above, the trim's row names a's record": {true, false, false, `"a" or "c"`, nil, []string{lack, unknown}, ""},
		"c above, it doesn't say which":            {true, true, false, `"a" or "c"`, []string{lack}, []string{unknown}, ""},
		"c above, it can't be read":                {true, false, true, `"c"`, []string{unknown}, []string{lack}, ""},
		"c below and running": {false, false, false, `"a"`, []string{`Evicted and running: "c"`, "what no node that reads on holds"},
			[]string{lack, unknown}, "c"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b", "c")
			a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
			for room := 1; room <= 3; room++ {
				a.opensRoom(room)
			}
			for _, n := range w.nodes {
				n.sync()
			}
			b.lostTo(5)
			first, second := c, a
			if tc.above {
				first, second = a, c
			}
			for _, n := range []*fleetNode{a, c} {
				n.build()
				n.adoptsFrom("b")
			}
			for i, n := range []*fleetNode{first, second} {
				b.opensRoom(6 + i)
				n.sync()
				w.quiet[n.id] = true
			}
			b.sync()
			w.onlyRuns("b")
			b.takes("a", false)
			b.takes("c", false)
			for room := 11; room <= 13; room++ {
				b.opensRoom(room)
			}
			b.sync()
			w.floorSilent = tc.silent
			w.trimmedTo(a.stands().seq + 1)
			b.replaced(nil)
			w.floorDown = tc.down
			if tc.runs != "" {
				w.onlyRuns("b", tc.runs)
			}
			said := b.asksUnflagged()
			if b.says(said, append(tc.says, rest)...); tc.waits != "" {
				b.says(said, "re-run a minute after "+tc.waits+" started")
			}
			if tc.runs == "" && strings.Count(said, "keep the present one") != 1 || strings.Contains(said, "replaced database keeps it") {
				w.fails("b is told more than once what only the replaced database keeps, or of one of the two alone: %s", said)
			}
			for _, not := range tc.not {
				if strings.Contains(said, not) {
					w.fails("b is told %q, which doesn't hold here: %s", not, said)
				}
			}
			w.floorDown = false
			clear(w.quiet)
			w.onlyRuns("a", "b", "c")
			for _, n := range []*fleetNode{a, c} {
				n.build()
				n.sync()
				if reads := n == a || tc.above; n.up() != reads {
					w.fails("%s, started, follows the log: %v, want %v", n.id, n.up(), reads)
				}
			}
			b.adoptsFrom(second.id)
			w.holdsRooms(b, 1, 2, 3, 5, 6, 7, 11, 12, 13)
		})
	}
}

// NOR IS ONE WAITED FOR WHOSE OWN REANCHOR THE LOG LOST before it read that record. The log came back twice from one copy, and the
// register with it. So a and b each opened generation 1, with records of their own in one place. a's rows end below that, at a record
// that both hold. It is evicted and stopped, and once started it doesn't follow the log.
//
// Mutation: judge a by the record that its rows end at alone.
func TestAnEvictedNodeWhoseReanchorTheLogLostIsNotWaitedFor(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	for room := 1; room <= 3; room++ {
		a.opensRoom(room)
	}
	a.sync()
	b.sync()
	keep := len(w.log.recs)
	a.opensRoom(4)
	a.sync()
	b.sync()
	w.restored(keep)
	for _, n := range w.nodes {
		n.build()
		n.sync()
	}
	a.goesOnUnread()
	a.publish()
	w.quiet["a"] = true
	w.onlyRuns("b")
	w.restored(keep)
	delete(w.register, "a")
	b.build()
	b.sync()
	b.goesOn(true)
	delete(w.quiet, "a") // a runs for a while, stopped where it is
	a.build()
	a.sync()
	a.publish()
	w.quiet["a"] = true
	own := w.register["a"].opener
	if there := w.log.recs[max(own.Seq, 1)-1]; own.Seq == 0 || a.up() || a.stands().gen != b.stands().gen || a.stands().seq >= own.Seq ||
		!strings.HasPrefix(there.subject, openerSubject) || statelog.SameRecord(own.StoredAt, there.at) {
		w.fails("the premise: a, which follows the log: %v, stands at %+v by its reanchor at %+v, and the log has %s stored at %s there; want b's",
			a.up(), a.stands(), own, there.subject, there.at)
	}
	b.takes("a", false)
	for room := 11; room <= 13; room++ {
		b.opensRoom(room)
	}
	b.sync()
	w.trimmedTo(a.stands().seq + 1)
	b.replaced(nil)
	said := b.asksUnflagged()
	b.says(said, `"a" is evicted`, "If there's no such node, only this node's replaced database keeps it: put it back, and keep the present one")
	if strings.Contains(said, "once it has read on it counts again") {
		w.fails("b is told to wait for a, which never reads on: %s", said)
	}
	delete(w.quiet, "a")
	w.onlyRuns("a", "b")
	a.build()
	if a.sync(); a.up() {
		w.fails("a goes on over a log that lost the record its rows go by")
	}
	b.replaced(b.was)
	b.sync()
	w.holdsRooms(b, 1, 2, 3, 11, 12, 13)
}

// AN EVICTED NODE THAT MAY HOLD WHAT THESE ROWS LACK IS NAMED, with its readmission: whether it was seen in the generation these rows
// go on over or was evicted before that was opened. It gives nothing up that counts, so the flag goes on without it. THE READMISSION IS
// NAMED WHERE IT LANDS: here while the log still holds what these rows read next, and on another node once a trim took that. With no
// other node, one that follows the log counts again once it has read on; else only the replaced database keeps it.
//
// Mutations: leave out who is evicted; list one as merely away; count its rows as given up; name the readmission here whatever the log
// begins at, or nowhere; say of either that the other's way is left.
func TestAnEvictedNodeThatMayHoldItIsNamed(t *testing.T) {
	t.Parallel()
	const elsewhere, back, readsOn = "on another node that isn't evicted and follows the log, since this node's rows can't",
		"If there's no such node, only this node's replaced database keeps it: put it back, and keep the present one",
		`If there's no such node, re-run a minute after "a" started: once it has read on it counts again`
	for name, tc := range map[string]struct {
		seen, runs, whole bool
		says              string
	}{
		"never seen there":                             {false, false, false, `"a" is evicted. If it can come back, start it FIRST`},
		"never seen there, and running":                {false, true, false, `Evicted and running: "a"`},
		"seen there":                                   {true, false, false, `"a" is evicted. If it can come back, start it FIRST`},
		"seen there, and running":                      {true, true, false, `Evicted and running: "a"`},
		"seen there, and no trim took it":              {true, false, true, `"a" is evicted. If it can come back, start it FIRST`},
		"seen there, and running, and no trim took it": {true, true, true, `Evicted and running: "a"`},
	} {
		// told is b, whose database is empty, as it is told of a. kept is the one it had.
		told := func(t *testing.T, nodes ...string) (w *fleetWorld, a, b, kept *fleetNode) {
			w = newFleetWorld(t, nodes...)
			a, b = w.nodes[0], w.nodes[1]
			for room := 1; room <= 3; room++ {
				a.opensRoom(room)
			}
			b.sync()
			if !tc.seen {
				b.takes("a", false)
				b.sync()
				a.sync()
			}
			b.lostTo(5, w.nodes[2:]...)
			if tc.seen {
				a.build()
				a.adoptsFrom("b")
				w.quiet["a"] = true // or it went on since, and counts again
				b.takes("a", false)
				b.sync()
			}
			b.opensRoom(6)
			for _, n := range w.nodes[1:] {
				n.sync()
			}
			if !tc.whole {
				w.trimmedTo(4)
			}
			kept = b.copied()
			b.replaced(nil)
			w.onlyRuns("b")
			if tc.runs {
				w.onlyRuns("a", "b")
			}
			return w, a, b, kept
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, _, b, _ := told(t, "a", "b")
			said := b.asksUnflagged()
			b.says(said, tc.says, "crewlet retention readmit a -confirm a")
			if !tc.seen {
				b.says(said, `"a" had read as far as what the trim removed`)
			}
			if strings.Contains(said, "none is known to hold") || strings.Contains(said, `"a" isn't seen running`) {
				w.fails("b is told that nobody may hold it, or that a needs only a start: %s", said)
			}
			if said, _, done := b.goesOnAnyhow(); !done || len(w.facts.Passes()) != 0 {
				w.fails("b goes on: %v, past %q, want past nobody who counts: %s", done, w.facts.Passes(), said)
			}
		})
		t.Run(name+", and is readmitted where the answer says", func(t *testing.T) {
			t.Parallel()
			w, a, b, kept := told(t, "a", "b")
			said := b.asksUnflagged()
			goesBack := func() { // a runs, and b takes its rows, with what the log lost
				w.t.Helper()
				delete(w.quiet, "a")
				w.onlyRuns("a", "b")
				a.build()
				a.sync()
				b.says(b.asksUnflagged(), "Adopt its snapshot")
				b.adoptsFrom("a")
				w.holdsRooms(b, 1, 2, 3, 5)
			}
			if tc.whole {
				if b.says(said, "readmit it", "(`crewlet retention readmit a -confirm a`), and re-run."); strings.Contains(said, "another node") {
					w.fails("b, whose readmission lands, is sent to another node: %s", said)
				}
				b.takesAnyhow("a")
				goesBack()
				return
			}
			left := back
			if tc.seen {
				left = readsOn
			}
			b.says(said, elsewhere, left)
			if strings.Contains(said, "readmit it here") {
				w.fails("b is sent to write a readmission that is refused: %s", said)
			}
			if res, err := b.readmitsAnyhow("a"); err == nil {
				w.fails("the premise: b's readmission of a is %s, want it refused", res.Outcome)
			}
			if tc.seen { // it reads on, as an evicted node does
				goesBack()
				return
			}
			b.replaced(kept)
			b.takesAnyhow("a")
			b.sync()
			w.holdsRooms(b, 1, 2, 3, 5)
			if !b.up() || b.rows()["a"] {
				w.fails("b's database is put back: up %v, and holds a evicted: %v", b.up(), b.rows()["a"])
			}
		})
		if tc.whole {
			continue
		}
		t.Run(name+", and another node readmits it", func(t *testing.T) {
			t.Parallel()
			w, _, b, _ := told(t, "a", "b", "c")
			c := w.nodes[2]
			b.says(b.asksUnflagged(), elsewhere, `"c" isn't seen running`)
			w.onlyRuns("b", "c")
			c.takesAnyhow("a")
			c.sync()
			if !c.up() || c.rows()["a"] {
				w.fails("c, which follows the log, is up %v and holds a evicted: %v", c.up(), c.rows()["a"])
			}
			b.says(b.asksUnflagged(), "Adopt its snapshot")
			b.adoptsFrom("c")
			w.holdsRooms(b, 1, 2, 3, 5)
		})
	}
}
