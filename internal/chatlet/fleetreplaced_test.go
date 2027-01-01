package chatlet_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/statelog"
)

// replaced is n's database as it stood in kept, or an empty one for nil.
func (n *fleetNode) replaced(kept *fleetNode) {
	w := n.w
	w.say("  %s's DATABASE IS REPLACED", n.id)
	if kept == nil {
		kept = w.join("nothing")
		w.nodes = slices.DeleteFunc(w.nodes, func(m *fleetNode) bool { return m == kept })
		delete(w.register, kept.id)
	}
	was, had := n.copied(), maps.Clone(n.had)
	if had == nil {
		had = map[string]bool{}
	}
	for _, room := range w.rooms {
		if n.holdsOp(room.op) || slices.Contains(n.rooms(), room.name) {
			had[room.op] = true
		}
	}
	n.adopts(kept)
	n.was, n.had = was, had
	n.sync()
}

// recordsSayNoRows makes each generation record on the log one an older build wrote, which says
// nothing of the reanchors its rows stand after.
func (w *fleetWorld) recordsSayNoRows() {
	for i, rec := range w.log.recs {
		if !strings.HasPrefix(rec.subject, openerSubject) {
			continue
		}
		body, err := statelog.OpenRecord(w.verifier, rec.frame)
		w.must(err)
		var mutation map[string]any
		w.must(json.Unmarshal(body, &mutation))
		delete(mutation["mutation"].(map[string]any), "rows")
		body, err = json.Marshal(mutation)
		w.must(err)
		w.log.recs[i].frame = w.signer.Seal(body)
	}
}

// copied is n's rows as they stand now, on no node of the fleet.
func (n *fleetNode) copied() *fleetNode {
	w := n.w
	kept := w.join("copy-of-" + n.id)
	kept.adopts(n)
	w.nodes = slices.DeleteFunc(w.nodes, func(m *fleetNode) bool { return m == kept })
	delete(w.register, kept.id)
	w.copies = append(w.copies, kept)
	return kept
}

// rooms is the names of the rooms in n's rows, in order.
func (n *fleetNode) rooms() (names []string) {
	ctx := n.w.t.Context()
	n.w.must(n.estate.Read(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT name FROM chat_channels ORDER BY name`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				return err
			}
			names = append(names, name)
		}
		return rows.Err()
	}))
	return names
}

// alike is every two nodes that stand at one record of one generation with other rooms: that is
// what a generation's number promises never happens, and nothing else would show it.
func (w *fleetWorld) alike() (found []string) {
	for i, n := range w.nodes {
		at := n.stands()
		if !n.up() || n.astray {
			continue
		}
		for _, m := range w.nodes[:i] {
			if its := m.stands(); m.up() && !m.astray && its.gen == at.gen && its.seq == at.seq &&
				!slices.Equal(m.rooms(), n.rooms()) {
				found = append(found, fmt.Sprintf("NOT ALIKE: at %d of generation %d %s holds %q and %s holds %q", at.seq, at.gen,
					m.id, m.rooms(), n.id, n.rooms()))
			}
		}
	}
	return found
}

// asBefore is every room the log holds that a node which went on after its database was replaced
// has, and the rows it had before don't, or the other way: both read the same records of the same
// generation, so what each dropped has to be the same.
func (w *fleetWorld) asBefore() (found []string) {
	for _, n := range w.nodes {
		if n.was == nil || !n.follows || !n.up() {
			continue
		}
		now, then := n.stands(), n.was.stands()
		if now.gen < then.gen || n.past()[then.gen] || !then.live {
			continue
		}
		for seq := w.log.first; seq <= min(now.seq, then.seq, uint64(len(w.log.recs))); seq++ {
			rec := w.log.recs[seq-1]
			if strings.HasPrefix(rec.subject, openerSubject) || strings.HasPrefix(rec.subject, gateSubject("")) {
				continue
			}
			if slices.ContainsFunc(w.rooms, func(room *fleetRoom) bool { return room.op == rec.id && room.given }) {
				continue
			}
			has, had := n.holdsOp(rec.id), n.was.holdsOp(rec.id)
			if had && !has || has && !had && !n.was.astray {
				found = append(found, fmt.Sprintf("UNLIKE BEFORE: %s holds the room at %d: %v, and before its database was replaced: %v",
					n.id, seq, has, had))
			}
		}
	}
	return found
}

// goesOnUnasked is n's re-anchor, which has to be done with no flag, and the applier after it.
func (n *fleetNode) goesOnUnasked() statelog.ReanchorPlan {
	n.w.t.Helper()
	plan, err := n.reanchorsAs(false, false, false)
	if err != nil {
		n.w.fails("%s can't re-anchor without a word: %v", n.id, err)
	}
	n.sync()
	return plan
}

// staysOutUnasked is n's re-anchor with no flag, which has to be refused, saying says.
func (n *fleetNode) staysOutUnasked(says ...string) {
	n.w.t.Helper()
	_, err := n.reanchorsAs(false, false, false)
	if !errors.Is(err, statelog.ErrReanchorRefused) {
		n.w.fails("%s re-anchors (%v), want it refused", n.id, err)
	}
	n.says(err.Error(), says...)
}

// lostTo is the log restored to where it stands, after n wrote one room past that which only
// n read, and re-anchored by n. The nodes that adopt then hold n's rows.
func (n *fleetNode) lostTo(room int, adopts ...*fleetNode) {
	w := n.w
	keep := len(w.log.recs)
	n.opensRoom(room)
	n.sync()
	w.restored(keep)
	for _, m := range w.nodes {
		m.build()
		m.sync()
	}
	n.goesOn(false)
	for _, m := range adopts {
		m.adoptsFrom(n.id)
	}
}

// A REPLACED DATABASE GOES ON IN THE GENERATION THAT IS OPEN, with every record the log holds,
// whoever opened it, and says what the log doesn't. Two nodes, one of them gone for good.
//
// Mutations: abandon a generation this node opened because the evicted one stood in it; take no
// evicted node's record; ask about nothing; ask over a log that holds it all; go on past a node
// that counts.
func TestAReplacedDatabaseGoesOnWhereItWas(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		opens string // who re-anchored the restored log, or "past b" for a that went past b's
		copy  bool
		asks  []string
	}{
		"it had gone past the other, and is empty":         {opens: "past b"},
		"it had gone past the other, and is an older copy": {opens: "past b", copy: true},
		"it had re-anchored, and is empty": {opens: "a",
			asks: []string{"record 2 of generation 0", "put that one back", "force flag"}},
		"it had re-anchored, and is an older copy": {opens: "a", copy: true,
			asks: []string{"record 2 of generation 0", "put that one back", "force flag"}},
		"the other had, and it is empty": {opens: "b",
			asks: []string{"record 2 of generation 0", "put that one back", "force flag"}},
		"the other had, and it is an older copy": {opens: "b", copy: true,
			asks: []string{"record 2 of generation 0", "put that one back", "force flag"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			ops := []string{a.opensRoom(1)}
			a.sync()
			b.sync()
			var kept *fleetNode
			if tc.copy {
				kept = a.copied()
			}
			switch tc.opens {
			case "a":
				a.lostTo(2, b)
			case "b":
				b.lostTo(2, a)
			default:
				b.lostTo(2)
				w.say("  b IS GONE FOR GOOD")
				w.nodes = []*fleetNode{a}
				a.sync()
				a.takes("b", false)
				a.goesOnUnasked()
			}
			ops = append(ops, a.opensRoom(3), a.opensRoom(4))
			if tc.opens != "past b" {
				b.sync()
				ops = append(ops, b.opensRoom(5))
				a.sync()
				if tc.opens == "a" {
					// WHILE THE OTHER COUNTS ITS ROWS ARE THE ONES TO TAKE.
					a.replaced(kept)
					a.staysOutUnasked(`"b" has rows of generation 1`, "Adopt its snapshot")
				}
				w.say("  b IS GONE FOR GOOD")
				w.nodes = []*fleetNode{a}
			}
			a.replaced(kept)
			if tc.opens != "past b" {
				a.takes("b", false)
			}
			opened := len(w.opened)
			if len(tc.asks) > 0 {
				a.staysOutUnasked(tc.asks...)
				a.goesOn(true)
			} else {
				a.goesOnUnasked()
			}
			if len(w.opened)-opened != min(len(tc.asks), 1) {
				w.fails("a opened %d more generations, want one where something is lost and none otherwise", len(w.opened)-opened)
			}
			for i, op := range ops {
				if !a.holdsOp(op) {
					w.fails("a lacks room %d of %d, which the log holds", i+1, len(ops))
				}
			}
			a.runs()
		})
	}
}

// THE SAME WITH NOBODY ELSE, AFTER TWO REANCHORS: the newest record says both, so the rooms
// between them are there too, and what each lost is named.
//
// Mutations: say this reanchor alone; ask over the newest alone.
func TestADatabaseReplacedAfterTwoReanchorsGoesThroughBoth(t *testing.T) {
	t.Parallel()
	for _, copied := range []bool{false, true} {
		t.Run(fmt.Sprintf("older copy %v", copied), func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a")
			a := w.nodes[0]
			first := a.opensRoom(1)
			a.sync()
			var kept *fleetNode
			if copied {
				kept = a.copied()
			}
			a.lostTo(2)
			between := a.opensRoom(3)
			a.sync()
			a.lostTo(4)
			after := a.opensRoom(5)
			a.sync()
			a.replaced(kept)
			a.staysOutUnasked("record 2 of generation 0", "record 4 of generation 1", "force flag")
			a.goesOn(true)
			for _, op := range []string{first, between, after} {
				if !a.holdsOp(op) {
					w.fails("a lacks %s, which the log holds", op)
				}
			}
			a.runs()
		})
	}
}

// A NODE THAT WAS LEFT BEHIND IS ASKED NOTHING NEW: only the evicted ones wrote in the
// generation it goes past, and evicting them gave that up. It is told how many there were.
func TestANodeLeftBehindIsAskedNothingAboutTheEvicted(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	a.lostTo(2, b)
	a.opensRoom(3)
	b.sync()
	b.opensRoom(4)
	w.nodes = []*fleetNode{c}
	c.sync()
	c.takes("a", false)
	c.takes("b", false)
	if plan := c.goesOnUnasked(); plan.VoidOfEvicted != 3 || plan.Discarded != nil {
		w.fails("c's reanchor says %d records of evicted nodes are void, discarding %v, want 3 (a's opener and two rooms) and none",
			plan.VoidOfEvicted, plan.Discarded)
	}
}

// A RECORD THAT LANDS BETWEEN THE COUNT AND THE REANCHOR'S OWN IS ASKED ABOUT TOO: c took the
// evicted node's rows, its row on the register still says the generation before, and what it
// writes there it was told is applied.
//
// Mutations: count once, before the record; count again from the newest one counted, that one
// left out by name and not by place.
func TestARecordWrittenWhileANodeReanchorsIsAskedAbout(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	b.lostTo(2)
	b.opensRoom(3)
	b.sync()
	stale := w.register["c"]
	c.adopts(b)
	c.sync()
	w.say("  b IS GONE FOR GOOD, and c's row is from before it took b's")
	w.nodes = []*fleetNode{a, c}
	a.takes("b", false)
	w.register["c"] = stale
	var late string
	w.log.before = func() {
		late = c.opensRoom(9)
		c.sync()
	}
	a.staysOutUnasked("c wrote to", "nothing was committed", "discard flag")
	if !c.holdsOp(late) {
		w.fails("c wasn't told that its room is applied")
	}
	// NOW IT IS COUNTED BEFORE, and the word gives it up by name.
	w.register["c"] = stale
	a.staysOutUnasked(`1 record by "c"`, "discard flag")
	plan, err := a.reanchorsAs(false, false, true)
	if err != nil || plan.Discarded == nil || plan.Discarded.Writer != "c" {
		w.fails("on the word a's reanchor gives up %v (%v), want c's room", plan.Discarded, err)
	}
	a.sync()
	a.runs()
}

// WHAT STOPS IT STOPS NOBODY ELSE: a commits nothing over c's late room, so c serves on, and the operator can
// still keep that room by a's taking c's rows.
//
// Mutation: put a's record on the log and ask afterwards.
func TestWhatLandedWhileANodeReanchorsIsKeptFromTheOtherNode(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	b.lostTo(2)
	b.opensRoom(3)
	b.sync()
	stale := w.register["c"]
	c.adopts(b)
	c.sync()
	w.say("  b IS GONE FOR GOOD, and c's row is from before it took b's")
	w.nodes = []*fleetNode{a, c}
	a.takes("b", false)
	w.register["c"] = stale
	var late string
	w.log.before = func() {
		late = c.opensRoom(9)
		c.sync()
	}
	a.staysOutUnasked("c wrote to", "nothing was committed", "stop it first")
	c.sync()
	if a.up() || !c.up() {
		w.fails("a serves %v and c serves %v, want c alone", a.up(), c.up())
	}
	a.adoptsFrom("c")
	for _, n := range []*fleetNode{a, c} {
		n.sync()
		n.runs()
		if !n.holdsOp(late) {
			w.fails("%s doesn't hold the room written meanwhile", n.id)
		}
	}
	w.agrees()
}

// A NODE GOES ON WHERE IT WAS READMITTED, though it wrote nothing there: it was evicted until
// then, so with that generation void its own eviction of the gone one would count for nothing.
//
// Mutations: ask for a record it wrote there; weigh that eviction as a reanchor does which makes
// the generation void.
func TestAReplacedDatabaseGoesOnWhereItsNodeWasReadmitted(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.sync()
	b.sync()
	w.deleted()
	kept := a.copied()
	b.takes("a", false)
	b.goesOn(false)
	a.adopts(b)
	b.takes("a", true)
	op := b.opensRoom(2)
	a.sync()
	a.runs()
	w.say("  b IS GONE FOR GOOD")
	w.nodes = []*fleetNode{a}
	a.replaced(kept)
	a.takes("b", false)
	opened := len(w.opened)
	a.goesOnUnasked()
	if len(w.opened) != opened || !a.holdsOp(op) {
		w.fails("a opened %d more generations and holds b's room: %v, want none and the room", len(w.opened)-opened, a.holdsOp(op))
	}
	a.runs()
}

// WHAT WAS SAID IN THE GENERATION IT GOES ON OVER STILL COUNTS for a node that opens the next one:
// the peer it goes past had evicted it, and readmitted it there. Without that, its own eviction of
// the peer counts for nothing, which it would find out only once its record is on the log.
//
// Mutation: ask whether the peer is gone as a reanchor does that makes that generation void.
func TestAReplacedNodeGoesPastThePeerThatReadmittedIt(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.sync()
	kept := a.copied()
	a.opensRoom(2)
	a.sync()
	b.sync()
	w.deleted()
	a.goesOn(false)
	b.sync()
	b.takes("a", false)
	b.goesOn(false)
	b.takes("a", true)
	a.adopts(b)
	op := b.opensRoom(3)
	a.sync()
	a.runs()
	stood := a.stands().gen
	w.say("  b IS GONE FOR GOOD")
	w.nodes = []*fleetNode{a}
	a.replaced(kept)
	a.takes("b", false)
	a.staysOutUnasked("FINAL")
	a.goesOn(true)
	if at := a.stands(); at.gen != stood+1 || !a.holdsOp(op) || !a.rows()["b"] {
		w.fails("a stands at %d, holds b's room %v and b evicted %v, want %d and both", at.gen, a.holdsOp(op), a.rows()["b"], stood+1)
	}
	a.runs()
}

// THE SAME WHERE THE PEER OPENED THE GENERATION, so that being readmitted there is all that says
// this node was in it: it wrote nothing there, and its rows lack what the peer's held. Passed over,
// that generation would be void, and b's room with it. WHERE ITS ROW SAYS NOTHING of it, nobody can tell whether its database was
// replaced too, and the question says that.
//
// Mutations: go by what this node wrote there alone; leave its replaced database out where only the readmission shows it.
func TestAReplacedNodeGoesOnOverTheGenerationItWasReadmittedIn(t *testing.T) {
	t.Parallel()
	const readmitted = "Nothing shows whether its database was replaced too. If it was, stop this node, " + statelog.MoveAside +
		", put the replaced one back" // which may lack what these rows hold of the deleted log
	for name, tc := range map[string]struct {
		quiet string // since when its heartbeats stay away
		says  []string
	}{
		"its row says so too": {"never", []string{"database was replaced since generation 1"}},
		"its heartbeats stayed away, and its row had read further than the copy": {"its readmission",
			[]string{"database was replaced since generation 1"}},
		"its heartbeats stayed away since the copy": {"the copy", []string{"this node was readmitted since generation 1", readmitted}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			a.opensRoom(1)
			a.sync()
			kept := a.copied()
			w.quiet["a"] = tc.quiet == "the copy"
			a.opensRoom(2)
			a.sync()
			b.sync()
			w.deleted()
			b.takes("a", false)
			b.goesOn(false)
			b.takesAnyhow("a")
			w.quiet["a"] = tc.quiet != "never"
			a.adopts(b)
			op := b.opensRoom(3)
			a.sync()
			a.runs()
			stood := a.stands().gen
			w.say("  b IS GONE FOR GOOD")
			w.nodes = []*fleetNode{a}
			a.replaced(kept)
			a.takes("b", false)
			a.staysOutUnasked(append(tc.says, "FINAL")...)
			a.goesOn(true)
			if at := a.stands(); at.gen != stood+1 || !a.holdsOp(op) || !a.rows()["b"] {
				w.fails("a stands at %d, holds b's room %v and b evicted %v, want %d and both", at.gen, a.holdsOp(op), a.rows()["b"], stood+1)
			}
			a.runs()
		})
	}
}

// WHAT A GENERATION WAS OPENED WITH IS LOST WITH ITS RECORD, and where a trim took that, the question says so. a
// re-anchored twice, each time without the room before, then a copy from before both is put back. What the log holds
// of that generation is kept. Where the record is still there, those rows are named as ever.
//
// Mutations: name the records alone; say it of a generation whose opening record is there.
func TestWhatASkippedGenerationWasOpenedWithIsAskedAbout(t *testing.T) {
	t.Parallel()
	for name, trimmed := range map[string]bool{"its record is trimmed": true, "its record is there": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a")
			a := w.nodes[0]
			a.opensRoom(1)
			a.opensRoom(2)
			a.sync()
			kept := a.copied()
			for z := range 2 {
				w.restored(1)
				a.build()
				a.sync()
				a.goesOn(false)
				a.opensRoom(5 + z)
				a.sync()
			}
			a.opensRoom(9)
			a.sync()
			if trimmed {
				w.trimmedTo(3)
			}
			a.replaced(kept)
			more := "the one that opened generation 2"
			if !trimmed {
				_, err := a.reanchorsAs(false, false, false)
				if !errors.Is(err, statelog.ErrReanchorRefused) || strings.Contains(err.Error(), more) {
					w.fails("a is told %v, want the rows that generation 2 was opened with named", err)
				}
				a.says(err.Error(), "record 3 of generation 1", "force flag")
				return
			}
			a.staysOutUnasked(more, "force flag")
			if plan, err := a.reanchorsAs(true, false, false); err != nil || plan.OpenerGone != 2 || plan.Discarded != nil {
				w.fails("with the force flag a goes on (%v), and names generation %d, want 2", err, plan.OpenerGone)
			}
			a.sync()
			a.runs()
			a.hasRooms("room-1", "room-2", "room-6", "room-9")
		})
	}
}

// AN EVICTION IN A GENERATION IT SKIPS LETS IT PAST NOBODY: with that void the peer counts again, and
// the node is told so before it writes a record, never after. a wrote in d's generation before it
// read of b's, so d's is the one it goes on over and b's the one it skips.
//
// THE ANSWER LISTS WHAT THE SKIPPED ONE WAS OPENED OVER, which only the evicted had.
//
// Mutations: weigh the peers past the generation it goes on over as the log stands; leave that out of the answer.
func TestAnEvictionInASkippedGenerationLetsAReplacedNodePastNobody(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t, "d")
	d := w.nodes[3]
	d.opensRoom(1) // which b never read, so it can't go on in d's generation
	d.sync()
	w.deleted()
	d.goesOn(false)
	before := maps.Clone(w.register)
	a.adoptsFrom("d")
	c.adoptsFrom("d")
	stood := w.register["c"]
	w.register["a"], w.register["c"] = before["a"], before["c"] // their rows don't say so yet
	b.takes("d", false)
	held, _ := b.checkpoint(t.Context())
	b.goesOn(false)
	a.writesUnread(2)
	w.register["c"] = stood
	b.takes("c", false)
	w.say("  b AND d ARE GONE FOR GOOD")
	w.nodes = []*fleetNode{a, c}
	a.replaced(nil)
	a.takes("b", false)
	a.takes("d", false)
	landed := len(w.log.recs)
	a.staysOut(true, `"c"`)
	if len(w.log.recs) != landed {
		w.fails("a was refused with %d records more on the log, want none", len(w.log.recs)-landed)
	}
	a.takes("c", false)
	w.nodes = []*fleetNode{a}
	plan, err := a.reanchorsAs(true, false, true)
	lost := statelog.HeldRecord{Generation: held.At.Generation, Seq: held.At.Seq, StoredAt: held.StoredAt, StreamCreatedAt: held.KeyedTo}
	if err != nil || plan.Case != statelog.ReanchorReplaced || !holdsRecord(plan.Lost, lost) {
		w.fails("a goes on as %s without %+v (%v), want what b opened the skipped generation over among it, %s", plan.Case, plan.Lost, err, lost)
	}
	a.sync()
	a.runs()
}

// A RECORD OF A WRITER EVICTED IN THE GENERATION IT GOES ON IN IS ASKED ABOUT: no node there applies
// it, and c was evicted before it read of that. Said before anything is given up, with whose it is.
//
// Mutation: count by the generation's number alone.
func TestARecordOfAWriterEvictedInAPeersGenerationIsAskedAbout(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	w.deleted()
	b.goesOn(false)
	b.takes("c", false)
	c.writesUnread(9)
	w.say("  b AND c ARE GONE FOR GOOD")
	w.nodes = []*fleetNode{a}
	a.takes("b", false)
	a.staysOutUnasked(`by "c"`, "their writers were evicted in it", "discard flag")
	plan, err := a.reanchorsAs(false, false, true)
	if err != nil || plan.Generation != 1 || plan.Opens || plan.Discarded == nil || plan.Discarded.Writer != "c" ||
		len(plan.Evicted) != 1 || plan.Evicted[0].Node != "c" || plan.Evicted[0].By != "b" {
		w.fails("a's reanchor is %+v (%v), want it to go on in generation 1 without c's record and to name c as evicted by b", plan, err)
	}
	a.sync()
	a.runs()
}

// AN OLDER COPY READS A LOG BUILT AGAIN BY WHO WAS EVICTED THERE, not by its own rows: what c wrote on
// the new log before the reanchor that keeps it out counts on every node.
//
// Mutation: leave the copy's evictions as they are.
func TestAnOlderCopyReadsARebuiltLogByWhoWasEvictedThere(t *testing.T) {
	t.Parallel()
	w, a, _, c := fleetOf(t)
	a.takes("c", false)
	a.sync()
	kept := a.copied()
	w.deleted()
	var ops []string
	for z := range 4 {
		ops = append(ops, c.writesUnread(z+1))
	}
	w.nodes = []*fleetNode{a}
	a.build()
	a.takes("b", false)
	a.goesOn(false)
	ops = append(ops, a.opensRoom(9)) // so that reanchor didn't die
	a.sync()
	held := a.rooms()
	a.replaced(kept)
	a.goesOnUnasked()
	if now := a.rooms(); !slices.Equal(now, held) || len(held) != len(ops) {
		w.fails("a holds %q, want the %d rooms it held before: %q", now, len(ops), held)
	}
	a.runs()
}

// A RECORD THAT GOES ON OVER ANOTHER GENERATION SAYS WHICH ONES ITS ROWS WENT THROUGH, that one
// too: a node that stood there would else wait for a decision already made.
//
// Mutation: say none.
func TestARecordOverAnotherGenerationSaysWhatItWentThrough(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	a.takes("z1", false)
	a.lostTo(0)
	a.replaced(nil)
	a.goesOn(true)
	rec := w.log.recs[len(w.log.recs)-1]
	body, err := statelog.OpenRecord(w.verifier, rec.frame)
	w.must(err)
	says, err := chatlet.GenerationRecord{}.GenerationDecided(body)
	if err != nil || !strings.HasPrefix(rec.subject, openerSubject) || !slices.Equal(says.From, []uint32{0, 1}) {
		w.fails("the newest record is on %s and says its rows went through %v (%v), want 0 and 1", rec.subject, says.From, err)
	}
}

// ROWS OPENED OVER THE START OF A GENERATION LOST NOTHING BY THAT: the reanchor which began it is
// asked itself. The restore here took that record before a had read it.
//
// Mutation: ask about every reanchor whose rows had read no record of this log.
func TestRowsAtTheStartOfAGenerationLackNothing(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	a.takes("z1", false)
	a.sync()
	kept := a.copied()
	w.deleted()
	a.goesOnUnread()
	w.restored(0)
	a.build()
	a.goesOn(false)
	a.replaced(kept)
	a.goesOnUnasked()
	a.runs()
}

// TWO NODES OPEN ONE GENERATION ONCE, whose rows would be others under the same number: the log takes
// one record of it, by its place there, and the other node is told whose it is and takes those rows.
//
// Mutation: append the record with no expectation.
func TestTwoNodesAtOnceOpenAGenerationOnce(t *testing.T) {
	t.Parallel()
	for name, replaced := range map[string]bool{"over one they both stood in, each database replaced": true,
		"over one that an evicted node held": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t)
			keep := len(w.log.recs)
			c.opensRoom(2)
			c.sync()
			part := b
			if replaced {
				b.sync()
				part = b.copied()
			}
			c.opensRoom(3)
			c.sync()
			w.restored(keep)
			for _, m := range w.nodes {
				m.build()
				m.sync()
			}
			c.goesOn(false)
			if replaced {
				a.adoptsFrom("c")
				b.adoptsFrom("c")
			}
			a.takes("c", false)
			w.say("  c IS GONE FOR GOOD")
			w.nodes = []*fleetNode{a, b}
			if replaced {
				a.replaced(nil)
				b.replaced(part)
			}
			ran := false
			w.log.before = func() {
				ran = true
				if replaced {
					a.takes("b", false)
				}
				a.goesOn(true)
			}
			err := b.reanchors(true)
			w.log.before = nil
			if !errors.Is(err, statelog.ErrReanchorRefused) || !ran {
				w.fails("b re-anchors (%v) while a does (%v), want a to be first and b refused", err, ran)
			}
			b.says(err.Error(), "a")
			if at := a.stands(); at.gen != 2 || len(w.opened) != 2 {
				w.fails("a stands in generation %d of %d opened, want 2 of 2", at.gen, len(w.opened))
			}
			if !replaced {
				b.adoptsFrom("a")
				w.agrees()
			}
			a.runs()
		})
	}
}

// THE FLAG IS FOR WHAT IS LOST WHEN IT RUNS, and the answer names that: a trim can take more after
// the refusal that the operator answers, and a peer can come back, whom the flag never goes past.
//
// Mutations: name nothing; name what the refusal did.
func TestAForcedReanchorNamesWhatIsLostWhenItRuns(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	a.takes("z1", false)
	a.lostTo(0, b)
	a.opensRoom(1)
	a.sync()
	b.sync()
	a.replaced(nil)
	a.takes("b", false)
	a.staysOutUnasked("record 2 of generation 0", "force flag")
	a.takes("b", true)
	a.staysOut(true, `"b" has rows of generation 1`)
	a.takes("b", false)
	w.say("  b IS GONE FOR GOOD")
	w.nodes = []*fleetNode{a}
	a.staysOutUnasked("record 2 of generation 0", "force flag")
	w.trimmedTo(2)
	plan, err := a.reanchorsAs(true, false, false)
	if err != nil || len(plan.Lost) != 1 || plan.Lost[0].Seq != 2 || plan.Lost[0].Generation != 0 ||
		plan.Gone == nil || *plan.Gone != (statelog.GoneRecords{From: 1, To: 1}) {
		w.fails("a's reanchor gives up %v and %v (%v), want record 2 of generation 0 and the first, which the trim took",
			plan.Lost, plan.Gone, err)
	}
	a.sync()
	a.runs()
}

// WHAT A TRIM TAKES WHILE THE NODE RE-ANCHORS nobody was asked about, so it stops with its rows as
// they were, says so, and the next run asks.
//
// Mutation: place the checkpoint below the log's first record.
func TestATrimWhileAReplacedNodeReanchorsIsAskedAbout(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	a.takes("z1", false)
	a.lostTo(0)
	a.opensRoom(1)
	a.sync()
	a.replaced(nil)
	w.log.before = func() { w.trimmedTo(2) }
	a.staysOut(true, "begins at 2 now", "re-run")
	w.log.before = nil
	a.staysOut(false, "The log begins at 2 now", "force flag")
	a.goesOn(true)
	a.runs()
	if !slices.Equal(a.rooms(), []string{"room-1"}) {
		w.fails("a holds %q, want the room the log still holds", a.rooms())
	}
}

// EVERY EVICTION IS BACK, whichever side of the reanchor it was written on and whatever the log
// lost of them since, and one that was taken back stays so. Each time again, by whatever stands
// open then.
//
// Mutations: leave the rows' own evictions as the older copy has them; take none from the record of
// a reanchor these rows read past; say in the next generation's record nothing of the one before.
func TestAReplacedDatabaseHasEveryEvictionBack(t *testing.T) {
	t.Parallel()
	const before, part, last = 1, 3, 5
	for name, tc := range map[string]struct {
		copied  int  // the record that the copy had read up to, 0 for an empty database
		rebuilt bool // the log was built again, or else restored to its first record
	}{
		"an empty database":                              {},
		"an empty database, the log built again":         {rebuilt: true},
		"a copy from before what the restore took":       {copied: before},
		"a copy with part of it":                         {copied: part},
		"a copy with all of it, which names no loss":     {copied: last},
		"a copy of the deleted log's, with part of them": {copied: part, rebuilt: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a")
			a := w.nodes[0]
			var kept *fleetNode
			for i, gate := range []struct {
				node  string
				again bool
			}{{"z1", false}, {"z2", false}, {"z3", false}, {"z2", true}, {"z4", false}} {
				a.takes(gate.node, gate.again)
				if i+1 == tc.copied {
					kept = a.copied()
				}
			}
			if tc.rebuilt {
				w.deleted()
			} else {
				w.restored(1)
				a.build()
			}
			a.sync()
			a.goesOn(false)
			a.takes("z5", false)
			for range 2 {
				a.replaced(kept)
				a.goesOn(true)
				if rows := a.rows(); !rows["z1"] || rows["z2"] || !rows["z3"] || !rows["z4"] || !rows["z5"] {
					w.fails("a's rows evict %v, want all but z2", rows)
				}
				a.runs()
			}
		})
	}
}

// WHAT A REANCHOR GAVE UP STAYS GONE from a database that was replaced since: the log holds it
// still, and nobody who went on with that reanchor has it.
//
// Mutation: say nothing of it in the generation's record.
func TestAReplacedDatabaseTakesNothingAReanchorGaveUp(t *testing.T) {
	t.Parallel()
	for name, older := range map[string]bool{"an older copy": true, "an empty database": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			a.opensRoom(1)
			a.sync()
			b.sync()
			var kept *fleetNode
			if older {
				kept = a.copied()
			}
			a.opensRoom(2)
			a.sync()
			w.restored(1)
			for _, m := range w.nodes {
				m.build()
				m.sync()
			}
			given := b.opensRoom(3)
			b.sync()
			a.goesOn(false)
			b.adoptsFrom("a")
			op := b.opensRoom(4)
			b.sync()
			a.sync()
			w.agrees()
			w.say("  b IS GONE FOR GOOD")
			w.nodes = []*fleetNode{a}
			a.replaced(kept)
			a.takes("b", false)
			a.goesOn(true)
			if a.holdsOp(given) || !a.holdsOp(op) || !slices.Equal(a.rooms(), []string{"room-1", "room-4"}) {
				w.fails("a holds %q, want the room b opened since and not the one a gave up", a.rooms())
			}
			a.runs()
		})
	}
}

// AN EVICTED NODE'S OWN EVICTIONS STAND in the generation it opened, and so does what they void. What
// landed there since and no node of it applies is named before this node goes on in it, whoever wrote
// it and why ever it is dropped. Where nothing did, the answer names who stays out.
//
// Mutations: count this node's own rows alone; take only the evicted ones' records; say nothing of
// who is kept out; name those this node had evicted itself.
func TestGoingOnInAnEvictedOnesGenerationSaysWhatItsEvictionsVoid(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		evicts, writes, byItself bool
	}{
		"it evicted b, which wrote on":         {evicts: true, writes: true},
		"it evicted b, which wrote nothing":    {evicts: true},
		"b wrote on before it read of that":    {writes: true},
		"this node had evicted b, which wrote": {writes: true, byItself: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b", "c")
			a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
			a.opensRoom(1)
			for _, m := range w.nodes {
				m.sync()
			}
			a.opensRoom(2)
			a.sync()
			c.sync() // so that nothing a's reanchor was opened over is lost to c
			w.restored(1)
			for _, m := range w.nodes {
				m.build()
				m.sync()
			}
			a.goesOn(false)
			c.sync() // rows past the log's end evict nobody until they know that a went past them
			if tc.evicts {
				a.takes("b", false)
			}
			if tc.byItself {
				c.takes("b", false)
			}
			var lost string
			if tc.writes {
				lost = b.writesUnread(4)
			}
			c.takes("a", false)
			w.say("  a AND b ARE GONE FOR GOOD")
			w.nodes = []*fleetNode{c}
			if tc.writes && !tc.byItself {
				c.staysOutUnasked("1 record by \"b\" that landed after a opened generation 1", "discard flag")
			}
			plan, err := c.reanchorsAs(false, false, true)
			w.must(err)
			c.sync()
			c.runs()
			if (plan.Discarded != nil) != (tc.writes && !tc.byItself) || tc.byItself != (plan.VoidOfEvicted == 1) {
				w.fails("c answers %+v", plan)
			}
			out := []statelog.EvictedThere(nil)
			if tc.evicts {
				out = []statelog.EvictedThere{{Node: "b", By: "a", Seq: 3}}
			}
			if !slices.Equal(plan.Evicted, out) {
				w.fails("c says that %+v stay out, want %+v", plan.Evicted, out)
			}
			if tc.writes && c.holdsOp(lost) {
				w.fails("c holds what it said was lost")
			}
		})
	}
}

// WHAT A LOG BUILT AGAIN TWICE WAS RE-ANCHORED OVER IS ASKED ABOUT, also where nothing was written
// between: those rows had read nothing of the second log, and held all of the first one's.
//
// Mutation: take rows that stand at 0 for empty ones, whatever their generation.
func TestALogBuiltAgainTwiceStillAsksForTheFirstOnesRows(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	a.opensRoom(1)
	a.sync()
	w.deleted()
	a.goesOnUnread()
	between := a.copied()
	w.deleted()
	a.goesOn(false)
	a.replaced(nil)
	a.staysOutUnasked("this node's database was replaced", "force flag")
	// AND THE VERY ROWS IT WAS OPENED OVER lose nothing.
	a.replaced(between)
	if plan := a.goesOnUnasked(); plan.Opens || !slices.Equal(a.rooms(), []string{"room-1"}) {
		w.fails("a holds %q, opens the next generation %v", a.rooms(), plan.Opens)
	}
	a.runs()
}

// ROWS THAT HOLD MORE OPEN THE NEXT GENERATION, and nobody is asked: nothing is lost by it, and
// two nodes never hold other rows under one number.
//
// Mutation: go on in the open generation, as rows that hold the same do.
func TestRowsThatHoldMoreOpenTheNextGeneration(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	a.opensRoom(1)
	a.sync()
	kept := a.copied()
	w.restored(0)
	a.replaced(nil)
	w.deleted()
	a.sync()
	a.goesOn(false)
	a.opensRoom(2)
	a.sync()
	a.replaced(kept)
	plan := a.goesOnUnasked()
	if !plan.Opens || plan.Generation != plan.From+1 {
		w.fails("a goes on in generation %d, opened by it %v, want the next one", plan.Generation, plan.Opens)
	}
	if !plan.HoldsMore || !slices.Equal(a.rooms(), []string{"room-1", "room-2"}) {
		w.fails("a holds %q and answers %+v, want the room of the lost log beside the open one's", a.rooms(), plan)
	}
	a.runs()
	// WHERE THE OPEN ONE'S RECORDS AREN'T ALL THERE any more it is the ordinary question.
	a.opensRoom(3)
	a.sync()
	w.trimmedTo(uint64(len(w.log.recs)) - 1)
	a.replaced(kept)
	a.staysOutUnasked("The log begins at", "force flag")
}

// WHAT WAS GIVEN UP ONCE IS NOT ASKED ABOUT AGAIN: nobody in the generation opened without it has
// it, so rows that had it no more than those lose nothing by going on there.
//
// Mutation: ask about every reanchor these rows don't know.
func TestWhatAnOperatorGaveUpIsNotAskedAboutAgain(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	a.opensRoom(1)
	a.sync()
	kept := a.copied()
	a.lostTo(2)
	a.opensRoom(3)
	a.sync()
	a.replaced(nil)
	a.staysOutUnasked("record 2 of generation 0", "FINAL")
	a.goesOn(true)
	a.opensRoom(4) // without which nobody could tell that the reanchor was done
	a.sync()
	a.replaced(kept)
	if plan := a.goesOnUnasked(); plan.Generation != 2 || plan.Opens {
		w.fails("a goes on in generation %d, opened by it %v, want the second as it stands", plan.Generation, plan.Opens)
	}
	if !slices.Equal(a.rooms(), []string{"room-1", "room-3", "room-4"}) {
		w.fails("a holds %q", a.rooms())
	}
	a.runs()
}

// A RECORD THAT NAMES NO WRITER IS NOBODY'S, so no nameless node is said to hold what is lost.
//
// Mutation: name whoever wrote there as the records have it.
func TestARecordWithNoWriterNamesNobodyToAsk(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	a.opensRoom(1)
	a.sync()
	a.lostTo(2)
	a.opensRoom(3)
	last := &w.log.recs[len(w.log.recs)-1]
	body, err := statelog.OpenRecord(w.verifier, last.frame)
	w.must(err)
	rec, err := chatlet.Decode(body)
	w.must(err)
	rec.Writer = ""
	body, err = chatlet.Encode(rec)
	w.must(err)
	last.frame = w.signer.Seal(body)
	a.sync()
	a.replaced(nil)
	a.staysOutUnasked("No other node is known to hold it.")
	a.goesOn(true)
	a.runs()
}

// A COPY THAT HOLDS PART OF WHAT A RESTORE TOOK KEEPS IT, is asked about the rest, and goes on
// where the generation stands open.
//
// Mutations: ask nothing; go on from the copy's own checkpoint, which names another record now.
func TestACopyWithPartOfTheLostTailKeepsIt(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	var ops []string
	var kept *fleetNode
	for z := range 5 {
		ops = append(ops, a.opensRoom(z))
		a.sync()
		if z == 2 {
			kept = a.copied()
		}
	}
	w.restored(1)
	a.build()
	a.sync()
	a.goesOn(false)
	for z := range 3 {
		ops = append(ops, a.opensRoom(10+z))
	}
	a.sync()
	a.replaced(kept)
	a.staysOutUnasked("record 5 of generation 0", "put that one back", "force flag")
	a.goesOn(true)
	for i, op := range ops {
		if lost := i == 3 || i == 4; a.holdsOp(op) == lost {
			w.fails("a holds room %d of %d: %v, want the two alone gone that neither the copy nor the log has", i+1, len(ops), !lost)
		}
	}
	a.runs()
}

// A REANCHOR THAT DIED AFTER ITS RECORD IS DONE AGAIN under its number, by the rows it was opened
// over. Any others are a database that was replaced.
//
// Mutations: take whoever finds its own record for one whose reanchor died; take the record of
// the one that died for the generation to go on in.
func TestAReanchorThatDiedIsNoReplacedDatabase(t *testing.T) {
	t.Parallel()
	for name, replaced := range map[string]bool{"the same database": false, "another one": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a")
			a := w.nodes[0]
			a.opensRoom(1)
			a.opensRoom(2)
			a.sync()
			w.restored(1)
			a.build()
			a.sync()
			if _, err := a.reanchorsAs(false, true, false); err == nil {
				w.fails("a's reanchor is done, and it was to die after its record")
			}
			opened := len(w.opened)
			if replaced {
				a.replaced(nil)
				a.staysOutUnasked("record 2 of generation 0", "put that one back")
				if _, err := a.reanchorsAs(true, true, false); err == nil {
					w.fails("a's second reanchor is done, and it was to die after its record")
				}
				a.staysOutUnasked("record 2 of generation 0", "put that one back")
				a.goesOn(true)
				opened++
			} else if plan := a.goesOnUnasked(); plan.Case != statelog.ReanchorRestored {
				w.fails("a goes on as %s, want its own reanchor done again", plan.Case)
			}
			if at := a.stands(); int(at.gen) != opened || len(w.opened) != opened {
				w.fails("a stands in generation %d of %d, want %d, the one its own record opened", at.gen, len(w.opened), opened)
			}
			a.runs()
		})
	}
}

// WHAT A TRIM TOOK FROM UNDER REPLACED ROWS IS ASKED ABOUT, by where the log begins now, and
// nothing is where they had read up to there. Once it took the generation's record too, nothing
// says what those rows held, and what this node wrote there is asked about instead.
//
// Mutations: ask by the record they were re-anchored at alone; ask about a trim only where a
// record is lost too.
func TestATrimUnderAReplacedDatabaseIsAskedAbout(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	a.takes("z1", false)
	a.lostTo(0)
	a.opensRoom(1)
	a.sync()
	kept := a.copied()
	a.opensRoom(2)
	a.sync()
	w.trimmedTo(2)
	a.replaced(nil)
	a.staysOutUnasked("The log begins at 2 now", "force flag")
	a.replaced(kept)
	a.runs()
	a.replaced(nil)
	a.goesOn(true)
	a.runs()
	if !slices.Equal(a.rooms(), []string{"room-1", "room-2"}) {
		w.fails("a holds %q, want both rooms the log still holds", a.rooms())
	}
	// WITH NOTHING ELSE LOST: these are the very rows that generation was opened over.
	w.trimmedTo(4)
	a.replaced(nil)
	a.staysOutUnasked("The log begins at 4 now", "force flag")
	a.goesOn(true)
	if !slices.Equal(a.rooms(), []string{"room-2"}) {
		w.fails("a holds %q, want the room the log still holds", a.rooms())
	}
	a.opensRoom(3)
	a.sync()
	w.trimmedTo(uint64(len(w.log.recs)))
	a.replaced(nil)
	// ITS RECORD GONE AS WELL, a goes on over it by what it wrote there.
	a.staysOutUnasked("with them the one that opened generation 3", "force flag")
	a.goesOn(true)
	if !slices.Equal(a.rooms(), []string{"room-3"}) {
		w.fails("a holds %q, want the room the log still holds", a.rooms())
	}
}

// ROWS PAST THE LOG'S END GO ON BESIDE A PEER THEY CAN'T EVICT, where they're all its generation
// was opened over: the force flag then gives up nothing. With fewer they go past it into the next
// one, or two nodes would hold other rows under one number, and it's told what that gives up.
//
// Mutations: refuse either; go on in the open generation with fewer.
func TestRowsPastTheLogsEndGoOnOnlyWhole(t *testing.T) {
	t.Parallel()
	for name, whole := range map[string]bool{"all the generation was opened over": true, "fewer": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			kept := map[bool]*fleetNode{}
			for z := range 5 {
				a.opensRoom(z)
				a.sync()
				kept[z == 4] = a.copied()
			}
			b.sync()
			w.restored(1)
			for _, m := range w.nodes {
				m.build()
				m.sync()
			}
			a.goesOn(false)
			b.adoptsFrom("a")
			op := a.opensRoom(8)
			a.sync()
			w.say("  b IS GONE FOR GOOD")
			w.nodes = []*fleetNode{a}
			a.replaced(kept[whole])
			if !whole {
				a.staysOutUnasked(`"b" has rows of generation 1`, `stop "b"`, "FINAL", "record 5 of generation 0")
				a.goesOn(true)
				if at := a.stands(); at.gen != 2 || !a.holdsOp(op) {
					w.fails("a stands in generation %d and holds its room: %v, want the next one and the room", at.gen, a.holdsOp(op))
				}
				a.runs()
				w.nodes = append(w.nodes, b)
				b.sync()
				b.adoptsFrom("a")
				w.agrees()
				return
			}
			a.staysOutUnasked(`"b" has rows of generation 1`, "force flag, which gives up nothing")
			opened := len(w.opened)
			a.goesOn(true)
			if len(w.opened) != opened || !a.holdsOp(op) {
				w.fails("a opened %d more generations and holds its room: %v, want none and the room", len(w.opened)-opened,
					a.holdsOp(op))
			}
			a.runs()
		})
	}
}

// WHO READ WHAT A LOG BUILT AGAIN HAS LOST SINCE ISN'T GONE PAST UNNAMED by a node whose rows are of the deleted one, WHATEVER THE PLAN
// SAYS: what only e's rows hold is counted among the rooms. While e runs no flag goes past it, and a goes on with e's rows once its own
// are moved aside. Once it's stopped e is named before the flag and in the answer, and takes a's rows when it's back.
//
// Mutation: take the peers that had read more from those on the log of a's rows alone.
func TestNobodyGoesPastWhoReadWhatALogBuiltAgainLost(t *testing.T) {
	t.Parallel()
	for name, aside := range map[string]bool{"a's rows are moved aside": true, "e is stopped": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, _, _ := fleetOf(t)
			w.deleted()
			e := w.join("e")
			ops := []string{e.opensRoom(1), e.opensRoom(2)}
			e.takes("z1", false)
			w.trimmedTo(3)
			for _, op := range ops {
				if !e.holdsOp(op) || a.holdsOp(op) || w.log.first <= 2 {
					w.fails("e holds %s: %v, a: %v, and the log begins at %d, want it on e alone", op, e.holdsOp(op), a.holdsOp(op), w.log.first)
				}
			}
			w.runs = map[string]bool{"a": true, "e": true}
			if _, err := a.reanchorsAs(true, false, true); !errors.Is(err, statelog.ErrReanchorRefused) {
				w.fails("a goes past e, which runs and holds rooms 1 and 2 alone: %v", err)
			} else {
				a.says(err.Error(), "e is running", "it takes no snapshot by itself", statelog.MoveAside, "stop it first and re-run")
			}
			if aside {
				a.replaced(nil)
				a.adoptsFrom("e")
				a.goesOnByWord("room-1", "room-2")
				return
			}
			w.runs["e"] = false
			if _, err := a.reanchorsAs(false, false, true); err == nil {
				w.fails("a goes past e unasked")
			} else {
				a.says(err.Error(), `"e" had read more of them than this node`, "force flag")
			}
			plan, err := a.reanchorsAs(true, false, true)
			if err != nil || !slices.ContainsFunc(plan.GivenUp, func(g statelog.GivenUp) bool { return g.Node == "e" }) {
				w.fails("a's answer names %+v (%v), want e among them", plan.GivenUp, err)
			}
			a.sync()
			e.adoptsFrom("a")
			w.runs["e"] = true
			a.runs()
			e.runs()
		})
	}
}

// A NODE THAT HAS TO PASS ITS OWN REANCHOR IS ASKED ABOUT WHAT THAT ONE HOLDS: it was evicted
// since, on a log a trim shortened, so the record it left stands and opens nothing. The force
// flag goes past the peers and not past those records. Its record is one of a build that said
// nothing of the rows it was opened over, or the replaced rows would go on in it.
//
// Mutation: keep the count made before the reanchor knew that it opens one more.
func TestANodePastItsOwnReanchorIsAskedWhatThatHolds(t *testing.T) {
	t.Parallel()
	for name, before := range map[string]bool{"trimmed since": false, "trimmed before it, so no floor names it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, _ := fleetOf(t)
			w.deleted()
			e := w.join("e")
			e.sync()
			e.takes("z1", false)
			e.takes("z2", false)
			if before {
				w.trimmedTo(2)
			}
			a.goesOn(before)
			w.recordsSayNoRows()
			ops := []string{a.opensRoom(3), a.opensRoom(4)}
			b.adoptsFrom("a")
			ops = append(ops, b.opensRoom(5))
			a.sync()
			e.takes("a", false)
			if !before {
				w.trimmedTo(2)
			}
			w.say("  b, c AND e ARE GONE FOR GOOD, b's row too")
			w.nodes = []*fleetNode{a}
			delete(w.register, "b")
			a.replaced(nil)
			_, err := a.reanchorsAs(true, false, false)
			if !errors.Is(err, statelog.ErrReanchorRefused) {
				w.fails("under the force flag alone a re-anchors (%v), and drops %d rooms unsaid", err, len(ops))
			}
			a.says(err.Error(), `records by "a"`, "had read this log up to", "discard flag")
			if plan, err := a.reanchorsAs(true, false, true); err != nil || plan.Discarded == nil || plan.Generation != 2 {
				w.fails("on the word a's reanchor into %d gives up %v (%v), want the newest of them", plan.Generation, plan.Discarded, err)
			}
			a.sync()
			a.runs()
		})
	}
}

// NO REANCHOR GOES PAST A RUNNING NODE THAT HOLDS WHAT IT GIVES UP, one of an earlier generation included: a's rows are a
// copy from the first reanchor, which was opened over a room that the log has lost, and b's are gone. b sends to a, whose
// rows go on. Where a is away, b's question names it.
//
// Mutations: leave out a peer whose own record is on the log; name only those seen in the newest generation.
func TestNobodyGoesPastAnEarlierGenerationThatHoldsWhatIsLost(t *testing.T) {
	t.Parallel()
	for name, away := range map[string]bool{"it runs": false, "it is away": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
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
			w.runs = map[string]bool{"a": !away, "b": true}
			if away {
				b.staysOutUnasked(`"a" may still hold record 2 of generation 0`, "start it FIRST")
				return
			}
			if _, err := b.reanchorsAs(false, false, false); err == nil {
				w.fails("b goes on without what a holds, unasked")
			} else {
				b.says(err.Error(), `no flag gives up the rows of "a" while it runs. "a" holds more than this node, so go on with those rows: run `+
					`the verb on "a". Its answer says whether this node is evicted first and readmitted afterwards. This node then `+
					"takes its snapshot. That's by the positions they last published")
			}
			if _, err := b.reanchorsAs(true, false, true); err == nil {
				w.fails("b goes past a, which runs and holds room-2")
			} else {
				b.says(err.Error(), `no flag gives up the rows of "a" while it runs`, `run the verb on "a"`)
			}
			a.takes("b", false)
			a.goesOnByWord("room-1", "room-2")
		})
	}
}

// A PEER WITH FULLER ROWS THAT COMES BACK AFTER THE LOSS WAS ACCEPTED takes the rows that went on
// without it, readmitted or not: then every node holds the same again. Were the fewer rows to go on
// in the open generation, both would stand at one record of it with other rooms, and nothing would
// show that. Before the operator accepts the loss it's told who may still hold what is lost.
//
// Mutation: go on in the open generation with something lost.
func TestAPeerThatComesBackAfterALossTakesTheRowsThatWentOn(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.sync()
	a.lostTo(2, b)
	b.opensRoom(3)
	b.sync()
	a.sync()
	w.agrees()
	a.replaced(nil)
	a.takes("b", false)
	a.staysOutUnasked(`"b" may still hold record 2 of generation 0`, "crewlet retention readmit b -confirm b", "FINAL")
	a.goesOn(true)
	if at := a.stands(); at.gen != 2 || !slices.Equal(a.rooms(), []string{"room-1", "room-3"}) {
		w.fails("a stands in generation %d with %q, want the next one and all that the log holds", at.gen, a.rooms())
	}
	b.sync()
	b.adoptsFrom("a")
	a.takes("b", true)
	b.sync()
	w.agrees()
	if !slices.Equal(a.rooms(), b.rooms()) {
		w.fails("a holds %q and b holds %q", a.rooms(), b.rooms())
	}
}

// leftAlone is a peer that re-anchored a log it lost a room from, wrote on, and is gone for good:
// by evicts it, n where nobody else does, and goes too. A node whose rows end past the log can
// evict nobody.
func (n *fleetNode) leftAlone(peer string, by *fleetNode) {
	w := n.w
	w.say("  %s IS GONE FOR GOOD", peer)
	w.nodes = slices.DeleteFunc(w.nodes, func(m *fleetNode) bool { return m.id == peer })
	by.takes(peer, false)
	if by != n {
		w.nodes = slices.DeleteFunc(w.nodes, func(m *fleetNode) bool { return m == by })
		delete(w.register, by.id)
	}
}

// WHERE NOTHING IS LOST ANY NODE GOES ON in the generation an evicted one opened, with all that was
// written there: its rows had read exactly what that one was opened over. No operator is asked.
//
// Mutation: go on only where the node had a part in it.
func TestANodeGoesOnInAnEvictedOnesGenerationWhereNothingIsLost(t *testing.T) {
	t.Parallel()
	for name, rebuilt := range map[string]bool{"a log built again": true, "a restored one": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b", "c")
			a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
			a.opensRoom(1)
			c.sync()
			a.opensRoom(2)
			a.sync()
			b.sync()
			if rebuilt {
				w.deleted()
			} else {
				w.restored(1)
				for _, m := range w.nodes {
					m.build()
					m.sync()
				}
			}
			a.goesOn(false)
			op := a.opensRoom(3)
			a.sync()
			b.leftAlone("a", c)
			plan := b.goesOnUnasked()
			if plan.Generation != 1 || plan.Opens || len(w.opened) != 1 || !b.holdsOp(op) {
				w.fails("b goes on in generation %d of %d and holds a's room: %v, want the one that a opened and the room",
					plan.Generation, len(w.opened), b.holdsOp(op))
			}
			b.runs()
			if !slices.Equal(b.rooms(), []string{"room-1", "room-2", "room-3"}) {
				w.fails("b holds %q", b.rooms())
			}
			w.agrees()
		})
	}
}

// ROWS OF ANOTHER HISTORY DON'T PASS FOR THE SAME because they reach just as far: what they had
// read is another record of the same number. They open a generation of their own.
//
// Mutation: compare how far both had read by number.
func TestRowsOfAnotherHistoryGoOnInNoGenerationOfAnEvictedNode(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b", "c")
	a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
	a.opensRoom(1)
	for _, m := range w.nodes {
		m.sync()
	}
	a.opensRoom(2)
	a.sync()
	w.restored(1)
	b.opensRoom(3)
	b.sync()
	if at, its := a.stands(), b.stands(); at.seq != its.seq || at.gen != its.gen {
		w.fails("a stands at %d and b at %d, want the same number for this case to say anything", at.seq, its.seq)
	}
	w.restored(1)
	for _, m := range w.nodes {
		m.build()
		m.sync()
	}
	a.staysOut(false, "\"b\" stands on record 2", "went through another one there")
	a.goesOn(true)
	b.leftAlone("a", c)
	b.goesOn(false)
	if at := b.stands(); at.gen != 2 || !slices.Equal(b.rooms(), []string{"room-1", "room-3"}) {
		w.fails("b stands in generation %d with %q, want one of its own over its own rooms", at.gen, b.rooms())
	}
}

// ROWS OF A GENERATION THAT THE OPEN ONE MADE VOID never go on in the open one: every node there
// dropped what they applied.
//
// Mutation: don't ask which reanchors the rows stand after.
func TestRowsOfAVoidGenerationGoOnInNoneOfAnEvictedNode(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b", "c")
	a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
	a.opensRoom(1)
	for _, m := range w.nodes {
		m.sync()
	}
	w.deleted()
	c.goesOn(false)
	b.adoptsFrom("c")
	c.opensRoom(2)
	c.sync()
	b.sync()
	w.say("  b IS AWAY, and its row with it")
	w.nodes = []*fleetNode{a, c}
	delete(w.register, "b")
	a.leftAlone("c", a)
	w.recordsSayNoRows()
	a.goesOn(false)
	if at := a.stands(); at.gen != 2 {
		w.fails("a stands in generation %d, want its own past c's", at.gen)
	}
	w.nodes = []*fleetNode{a, b}
	b.sync()
	b.leftAlone("a", b)
	b.goesOn(false)
	if at := b.stands(); at.gen != 3 {
		w.fails("b stands in generation %d, want one of its own: a's made void what its rows hold", at.gen)
	}
	b.runs()
}

// A READ THAT FAILS IS NOT "NOTHING LOST": the reanchor stops and opens nothing, whichever read
// it is, and once all of them answer the node goes on in the generation that is open.
//
// Mutation: take what couldn't be read for a generation the node goes past.
func TestWhatCouldntBeReadOpensNoGeneration(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.sync()
	b.sync()
	w.deleted()
	a.goesOn(false)
	a.opensRoom(2)
	a.sync()
	b.leftAlone("a", b)
	failed := 0
	for answers := 1; ; answers++ {
		w.log.answers = answers
		_, err := b.reanchorsAs(false, false, false)
		if len(w.opened) != 1 {
			w.fails("b opened a generation after %d answers", answers)
		}
		if err == nil {
			break
		}
		if failed++; failed > 200 {
			w.fails("b never goes on: %v", err)
		}
	}
	if b.sync(); failed == 0 || b.stands().gen != 1 {
		w.fails("%d reads failed and b stands in generation %d, want some and 1", failed, b.stands().gen)
	}
	b.runs()
}
