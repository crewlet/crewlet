package chatlet_test

import (
	"errors"
	"slices"
	"testing"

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
	n.adopts(kept)
	n.sync()
}

// copied is n's rows as they stand now, on no node of the fleet.
func (n *fleetNode) copied() *fleetNode {
	w := n.w
	kept := w.join("copy-of-" + n.id)
	kept.adopts(n)
	w.nodes = slices.DeleteFunc(w.nodes, func(m *fleetNode) bool { return m == kept })
	delete(w.register, kept.id)
	return kept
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

// A REANCHOR SAYS WHAT IT MAKES VOID of what this node took before its database was replaced,
// and gives it up on the word alone. Two nodes, one of them gone for good and evicted.
//
// Mutations: abandon a generation this node opened because the evicted one stood in it; ask
// about no record of a skipped generation; ask only about those this node didn't write.
func TestAReplacedDatabaseLosesNothingUnsaid(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		opens, copy bool
		refuses     []string
	}{
		// THE LOG STILL HOLDS IT ALL, and this node opened the generation: it goes on in it.
		"it had re-anchored, and is empty": {opens: true},
		// NOTHING BRINGS ROWS THAT OLD ON, and it is told so.
		"it had re-anchored, and is an older copy": {opens: true, copy: true,
			refuses: []string{"this node's own record", "put the replaced database back"}},
		"the other had, and it is empty": {
			refuses: []string{`2 records by "a"`, "the replaced database", "discard flag"}},
		"the other had, and it is an older copy": {copy: true,
			refuses: []string{`2 records by "a"`, "the replaced database", "discard flag"}},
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
			if tc.opens {
				a.lostTo(2, b)
			} else {
				b.lostTo(2, a)
			}
			ops = append(ops, a.opensRoom(3), a.opensRoom(4))
			b.sync()
			ops = append(ops, b.opensRoom(5))
			a.sync()
			w.say("  b IS GONE FOR GOOD")
			w.nodes = []*fleetNode{a}
			a.replaced(kept)
			a.takes("b", false)
			if len(tc.refuses) > 0 {
				a.staysOutUnasked(tc.refuses...)
				return
			}
			a.goesOnUnasked()
			for i, op := range ops {
				if !a.holdsOp(op) {
					w.fails("a lacks room %d of %d, which the log holds", i+1, len(ops))
				}
			}
			a.runs()
		})
	}
}

// THE SAME WITH NOBODY ELSE: an empty database after two reanchors takes the generation between
// them for one nobody stood in.
func TestAnEmptyDatabaseAfterTwoReanchorsIsAskedAbout(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	a.opensRoom(1)
	a.sync()
	a.lostTo(2)
	between := a.opensRoom(3)
	a.sync()
	a.lostTo(4)
	after := a.opensRoom(5)
	a.sync()
	a.replaced(nil)
	a.staysOutUnasked(`1 record by "a"`, "the replaced database", "discard flag")
	a.goesOn(false) // this model's operator gives the word
	if a.holdsOp(between) || !a.holdsOp(after) {
		w.fails("a holds the room between the reanchors %v and the one after %v, want the last alone",
			a.holdsOp(between), a.holdsOp(after))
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
	a.staysOutUnasked("landed below it after the log was read", "written by c", "discard flag")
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

// THE RECORD THAT ASKS HAS STOPPED WHOEVER WROTE THOSE RECORDS, so nobody serves the log until
// an operator decides, and the way to keep them ends with both nodes up and every room on both.
//
// Mutation: leave out the other node's reanchor.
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
	a.staysOutUnasked("NO NODE SERVES THIS LOG", "evict a -confirm a", "re-anchor the log there", "readmit it")
	c.sync()
	if a.up() || c.up() {
		w.fails("a serves %v and c serves %v, want neither", a.up(), c.up())
	}
	c.takes("a", false)
	c.sync()
	if c.up() {
		w.fails("c serves again before its reanchor, which the refusal asks for")
	}
	c.goesOnUnasked()
	a.adoptsFrom("c")
	c.takes("a", true)
	for _, n := range []*fleetNode{a, c} {
		n.sync()
		n.runs()
		if !n.holdsOp(late) {
			w.fails("%s doesn't hold the room written meanwhile", n.id)
		}
	}
	w.agrees()
}

// A NODE THAT HAS TO PASS ITS OWN REANCHOR IS ASKED ABOUT WHAT THAT ONE HOLDS: it was evicted
// since, on a log a trim shortened, so the record it left stands and opens nothing. The force
// flag goes past the peers and not past those records.
//
// Mutation: keep the count made before the reanchor knew that it opens one more.
func TestANodePastItsOwnReanchorIsAskedWhatThatHolds(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	w.deleted()
	c.takes("z1", false)
	c.takes("z2", false)
	a.goesOn(false)
	ops := []string{a.opensRoom(3), a.opensRoom(4)}
	b.adoptsFrom("a")
	ops = append(ops, b.opensRoom(5))
	a.sync()
	c.takes("a", false)
	w.trimmedTo(2)
	w.say("  b AND c ARE GONE FOR GOOD, b's row too")
	w.nodes = []*fleetNode{a}
	delete(w.register, "b")
	a.replaced(nil)
	_, err := a.reanchorsAs(true, false, false)
	if !errors.Is(err, statelog.ErrReanchorRefused) {
		w.fails("under the force flag alone a re-anchors (%v), and drops %d rooms unsaid", err, len(ops))
	}
	a.says(err.Error(), `records by "a"`, "discard flag")
	if plan, err := a.reanchorsAs(true, false, true); err != nil || plan.Discarded == nil {
		w.fails("on the word a's reanchor gives up %v (%v), want the newest of them", plan.Discarded, err)
	}
	a.sync()
	a.runs()
}
