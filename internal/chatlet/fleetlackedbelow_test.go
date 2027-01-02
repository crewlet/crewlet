package chatlet_test

import (
	"database/sql"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// WHAT THE LOG HOLDS BELOW THE PLACE WHERE ROWS STAND IS ASKED ABOUT WHERE THEY LACK IT, as they go on after that place a second
// time: a, alone by then, went another way after its first record, lost its database, and took its place from a log that a
// trim had cut. The copy that is back holds four that it lacks. WHERE ITS ROWS HOLD THEM nobody is asked, and what lies past
// that place is asked about by the sentence it had. A LEDGER THAT MAY HAVE LOST NAMES is said with them, as the rows may hold
// them after all.
//
// Mutations: look at nothing below that place, or only as far as an earlier reanchor gave records up; name what the rows
// hold as well, what they read on to, or what another sentence asks about; stop at the first that they lack; leave out one
// whose writer a holds evicted; or say nothing of the doubt, or ask about nothing where there is any.
func TestWhatRowsLackBelowTheirPlaceIsAskedAbout(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		keeps, reads, evicts bool
		first                bool // c opened no generation, so none of a's reanchors gave any record up
		writes               bool // a writes past that place before it looks at the log
		unsure               bool // its ledger may have lost the names of them all
		ends                 int
		says                 []string // nil where nobody is asked
	}{
		"the copy ends at that place": {ends: 6, says: []string{`holds 4 records by "a", "b" and "c" that this node's rows lack, ` +
			"up to record 6", "at sequence 5,", "To keep them, stop this node", "it reads the log from its beginning"}},
		"one of their writers is evicted": {ends: 6, evicts: true, says: []string{`"b" (evicted at `, `"a" and "c" that this ` +
			"node's rows lack, up to record 6", "at sequence 5,"}},
		"it goes on past it": {ends: 13, says: []string{`holds 7 records by "c" given up when generation 2 was opened`, "at sequence 13,",
			`holds 4 records by "a", "b" and "c" that this node's rows lack, up to record 6`}},
		"its ledger may have lost names": {ends: 6, unsure: true, says: []string{`holds 4 records by "a", "b" and "c" that this ` +
			"node's rows lack, up to record 6", "ledger may have lost names from before 2027-01-01T00:00:00Z",
			"its rows may hold those after all"}},
		"it had written past it": {ends: 6, writes: true, says: []string{"written in a generation another node opened", "at sequence 7,",
			`holds 4 records by "a", "b" and "c" that this node's rows lack, up to record 6`, "at sequence 5,"}},
		// Of what c wrote, the 6 was asked about as one that the trim had taken, and a reads on from the 7.
		"no reanchor of theirs gave any up": {ends: 11, first: true, says: []string{`holds 1 record by "c" again that a trim had ` +
			"removed", "at sequence 6,", `holds 4 records by "a", "b" and "c" that this node's rows lack, up to record 6`,
			"at sequence 5,"}},
		"these rows had read on":    {ends: 6, reads: true, says: []string{"was restored from an older copy"}},
		"these rows hold all of it": {ends: 6, keeps: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b", "c")
			a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
			for z := range 5 {
				w.nodes[z%3].opensRoom(1 + z)
				for _, n := range w.nodes {
					n.sync()
				}
			}
			kept := a.copied()
			c.opensRoom(6)
			c.sync()
			if !tc.first {
				w.again(5)
				c.goesOn(false) // at 6, generation 1
			}
			for z := range 7 {
				c.opensRoom(7 + z)
				c.sync()
			}
			whole := w.logCopy()
			w.nodes = []*fleetNode{a}
			a.replaced(kept)
			w.again(1)
			a.goesOn(true) // at 2, generation 2
			if tc.evicts {
				a.gone(b, false)
			} else {
				a.opensRoom(20)
			}
			a.opensRoom(21)
			a.sync() // to 4
			if !tc.keeps {
				a.replaced(nil)
				a.goesOn(true)
			}
			delete(w.register, "b")
			delete(w.register, "c")
			w.comesBack(whole, 11, 7)
			if _, err := a.reanchorsAs(true, false, true); err != nil {
				w.fails("a can't go on with both flags: %v", err)
			}
			if tc.reads {
				a.sync()
			}
			w.comesBack(whole, tc.ends, 1)
			delete(w.register, "b")
			delete(w.register, "c")
			if tc.writes {
				a.writesUnread(50)
			}
			if tc.unsure {
				w.must(a.estate.Tx(t.Context(), func(tx *sql.Tx) error {
					_, err := tx.ExecContext(t.Context(), `INSERT INTO statelog_ops_lost (ops_table, lost_before) VALUES (?, ?)`,
						chatlet.Domain{}.OpsTable(), store.EncodeTime(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)))
					return err
				}))
			}
			if tc.says == nil {
				a.goesOnUnasked()
				return
			}
			a.staysOutUnasked(append(tc.says, "discard flag")...)
			if unsure := !w.facts.Behind.Unsure.IsZero(); unsure != tc.unsure {
				w.fails("a's rows may hold them after all: %v, want %v", unsure, tc.unsure)
			}
			if which, _, err := w.facts.Case(); err != nil || (which == statelog.ReanchorRepeated) == tc.reads {
				w.fails("a's case is %s (%v)", which, err)
			}
			plan, err := a.reanchorsAs(false, false, true)
			if err != nil || plan.Discarded == nil {
				w.fails("with the discard flag a's answer is %+v (%v), want what it gives up", plan, err)
			}
		})
	}
}
