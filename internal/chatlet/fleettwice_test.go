package chatlet_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// A LOG RESTORED TWICE, first from a copy that is too old, gone on with there, and then from a longer one. What a
// reanchor over the first said of the log's sequences was said of other records than the ones that are back on them.

// fleetLogCopy is a copy of the log, with what the trim had published by then and where it began at each length.
type fleetLogCopy struct {
	created time.Time
	recs    []fleetRecord
	ids     map[string]uint64
	first   uint64
	floors  []fleetFloor
	begins  map[int]uint64
}

// logCopy is a copy of the log, with what the trim had published by then and where the log began.
func (w *fleetWorld) logCopy() fleetLogCopy {
	return fleetLogCopy{created: w.log.created, recs: slices.Clone(w.log.recs), ids: maps.Clone(w.log.ids), first: w.log.first,
		floors: slices.Clone(w.floors)}
}

// comesBack is the log restored from c, up to seq and beginning at first, under every node. The register comes back with
// it, unless it stays.
func (w *fleetWorld) comesBack(c fleetLogCopy, seq int, first uint64) {
	w.say("  THE LOG IS RESTORED FROM A LONGER COPY AT %d, unlike this one from %d on", seq, alikeUpTo(c.recs, w.log.recs)+1)
	w.log.clock = w.log.clock.Add(time.Second)
	if !w.floorStays {
		w.floors = slices.Clone(c.floors)
		if last := len(c.floors) - 1; last >= 0 {
			w.floor, w.floorBy = c.floors[last].fleetStands, c.floors[last].by
		}
	}
	ids := maps.Clone(c.ids)
	maps.DeleteFunc(ids, func(_ string, at uint64) bool { return at > uint64(seq) })
	w.shorten(slices.Clone(c.recs[:seq]), ids, first)
	for _, m := range w.nodes {
		m.sync()
	}
}

// WHAT A LONGER COPY BRINGS BACK IS READ BY WHOEVER STARTS OVER, as by the node that held it all along. a went on at 3 over
// a copy that ends at 2, and then the rooms at 3 to 6 are back, and no longer after a's record. A database that is lost
// after that reads them, whichever way a went on.
//
// Mutations: let the reanchor over the shorter copy judge the longer one; end that only where the next one is of a
// restored log, or where a trim didn't take its record; leave its end past its record once that is another one.
func TestARoomThatALongerCopyBringsBackIsReadByAll(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		trimmed uint64 // where the longer copy begins
		older   int    // the database comes back from where it had read up to that record, 0 for an empty one
		strays  bool   // a writes a room at 3 onto the shorter copy before it looks at that, and gives it up
		unread  bool   // the longer copy goes one room further than a had read
		again   bool   // that copy is restored once more, with its beginning
	}{
		"an empty database":                   {},
		"an older copy":                       {older: 2},
		"one that ends where a had strayed":   {older: 3, strays: true},
		"and where a trim took the rest":      {older: 3, strays: true, trimmed: 3},
		"an empty database, of a trimmed one": {trimmed: 3},
		"a trim took a's record":              {trimmed: 4},
		"and what a had read there":           {trimmed: 6},
		"and a goes on past that":             {trimmed: 6, unread: true},
		"and then all of it is back":          {trimmed: 6, unread: true, again: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a")
			a := w.nodes[0]
			a.opensRoom(1)
			a.opensRoom(2)
			a.sync()
			older, last := a.copied(), 6
			for z := range 4 {
				a.opensRoom(3 + z)
				if a.sync(); tc.older == 3+z {
					older = a.copied()
				}
			}
			had := a.copied()
			if tc.unread {
				last = 7
				a.opensRoom(7)
			}
			whole := w.logCopy()
			w.again(2)
			if tc.unread {
				a.replaced(had)
			}
			if tc.strays {
				a.writesUnread(30) // at 3
				if _, err := a.reanchorsAs(false, false, true); err != nil {
					w.fails("a can't go on without room-30: %v", err)
				}
				a.sync()
			} else {
				a.goesOn(false) // at 3
			}
			a.opensRoom(20)
			a.sync()
			w.comesBack(whole, last, max(tc.trimmed, 1))
			if !a.up() {
				a.goesOnAsTold()
			}
			a.opensRoom(21)
			a.sync()
			a.hasRooms("room-1", "room-2", "room-3", "room-4", "room-5", fmt.Sprintf("room-%d", last), "room-21")
			first := int(max(tc.trimmed, 1))
			if tc.again {
				first = 1
				w.comesBack(whole, last, 1)
				a.goesOnAsTold()
			}
			if tc.older == 0 {
				older = nil
			}
			a.replaced(older)
			if !a.up() {
				a.goesOnAsTold()
			}
			if tc.older > 0 {
				first = 1 // that one holds the beginning
			}
			for z := first; z <= last; z++ {
				a.hasRooms(fmt.Sprintf("room-%d", z))
			}
			if !tc.again {
				a.hasRooms("room-21")
			}
			w.agrees()
		})
	}
}

// WHAT THESE ROWS HOLD IS NEVER ASKED ABOUT AS WHAT THEY LACK. On the shorter copy a trim took the record at 3 before a
// read it. The longer one holds another there, which a had all along: a goes on without a flag, and whoever starts over
// reads it, as does a database from before all that.
//
// Mutations: go by the numbers that a's reanchor says it lacks; place older rows by that reanchor although it is over.
func TestARecordTheRowsHoldIsNotWhatATrimTook(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	var early *fleetNode
	for z := range 4 {
		a.opensRoom(1 + z)
		if a.sync(); z == 2 {
			early = a.copied()
		}
	}
	whole := w.logCopy()
	w.again(1)
	a.goesOn(false) // at 2
	kept := a.copied()
	a.opensRoom(20)
	a.opensRoom(21)
	a.sync()
	w.trimmedTo(4)
	a.replaced(kept)
	a.goesOn(true) // at 5, without the record at 3
	a.opensRoom(22)
	a.sync()
	w.comesBack(whole, 4, 1)
	plan, err := a.reanchorsAs(false, false, false)
	if a.sync(); err != nil || !a.up() || plan.Discarded != nil {
		w.fails("a goes on: %v (%v), with %v given up, want nothing asked", a.up(), err, plan.Discarded)
	}
	a.replaced(nil)
	if !a.up() {
		a.goesOnAsTold()
	}
	a.hasRooms("room-1", "room-2", "room-3", "room-4")
	a.replaced(early)
	if !a.up() {
		a.goesOnAsTold()
	}
	a.hasRooms("room-1", "room-2", "room-3", "room-4")
	w.agrees()
}

// WHAT ROWS LACK OF ONE HISTORY IS NOTHING THEY LACK OF THE NEXT. a had gone on without the records at 2 and 3, which a
// trim took. The log was restored from a copy that ends at 1, and those at 3 and 4 are rooms of the generation after it.
// A database from before that reads them.
//
// Mutation: go by the numbers whichever log they are of.
func TestWhatRowsLackIsOfTheirHistoryAlone(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	a.opensRoom(1)
	a.sync()
	kept := a.copied()
	for z := range 3 {
		a.opensRoom(2 + z)
	}
	a.sync()
	w.trimmedTo(4)
	a.replaced(kept)
	a.goesOn(true) // at 5, without those at 2 and 3
	older := a.copied()
	a.opensRoom(5)
	a.sync() // so the older rows open a generation of their own later
	w.log.first = 1
	w.again(1)
	a.goesOn(false) // at 2
	a.opensRoom(20)
	a.opensRoom(21)
	a.sync()
	a.replaced(older)
	if !a.up() {
		a.goesOnAsTold()
	}
	a.hasRooms("room-1", "room-20", "room-21")
	w.agrees()
}

// A RECORD THAT A TRIM HAD TAKEN IS ASKED ABOUT WHEN A LONGER COPY BRINGS IT BACK, also where a shorter one came between
// and its reanchor could name no more than that copy held. The rooms at 1 to 4 were gone, and a went on without them. On
// the shorter copy a gives up those at 1 and 2 by name. Those at 3 and 4 are back later, and nobody has said a word of them.
//
// Mutations: go by the list of the newest reanchor alone; go by its stored instant for every list; name once more what was
// given up by name, and what a took part in giving up since; leave out of a generation record what an older one says.
func TestWhatATrimTookIsAskedAboutAfterTheSecondRestoreToo(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	for z := range 6 {
		a.opensRoom(1 + z)
	}
	a.sync()
	whole := w.logCopy()
	w.trimmedTo(5)
	a.replaced(nil)
	a.goesOn(true) // at 7
	a.opensRoom(20)
	a.sync()
	gone := a.copied()
	w.log.first = 1
	w.again(2)
	a.staysOutUnasked(`holds 2 records by "a" again`, "at sequence 2,", "discard flag")
	if _, err := a.reanchorsAs(false, false, true); err != nil { // at 3
		w.fails("a can't go on without the two: %v", err)
	}
	a.sync()
	short := w.logCopy()
	w.comesBack(whole, 6, 1)
	a.staysOutUnasked(`records by "a" again`, "at sequence 4,", "discard flag")
	w.say("  AND BY ROWS THAT KNOW IT FROM THE GENERATION RECORD ALONE")
	kept := a.copied()
	w.comesBack(short, 3, 1)
	a.replaced(gone)
	if !a.up() {
		a.goesOnAsTold()
	}
	w.comesBack(whole, 6, 1)
	a.staysOutUnasked(`holds 2 records by "a" again`, "at sequence 4,", "discard flag")
	a.replaced(kept)
	plan, err := a.reanchorsAs(false, false, true)
	if a.sync(); err != nil || !a.up() || plan.Discarded == nil || plan.Discarded.Seq != 4 {
		w.fails("a goes on: %v (%v), with %v given up, want the record at 4", a.up(), err, plan.Discarded)
	}
	a.opensRoom(21)
	a.sync()
	a.hasRooms("room-5", "room-6", "room-21")
	w.agrees()
}

// AND SO IS ONE WHOSE NUMBER ANOTHER RECORD HAD WHEN IT WAS GIVEN UP. The rooms at 1 to 4 were gone. On the shorter copy
// somebody had written at 3 before a looked at that, which a gave up with those at 1 and 2. The room that was at 3 is back
// later, and nobody was asked about it. A WRONG CLOCK ON THE RECORD THAT OPENED a's GENERATION LOSES NONE: one that is behind
// has a asked once more about those at 1 and 2. Only of a writer that hadn't read of that generation do the instants alone
// say that it wrote since.
//
// Mutations: end a's reanchor over the shorter copy at its own record; end the older one alone where that was written; go by
// the instants alone for what was written since, or by the generations.
func TestWhatIsBackUnderAGivenUpNumberIsAskedAbout(t *testing.T) {
	t.Parallel()
	const right = time.Nanosecond // none at all has the broker give out no instant twice
	for name, tc := range map[string]struct {
		skew   time.Duration
		later  time.Duration // and on the shorter copy
		unread bool          // who wrote at 3 hadn't read of a's generation
		again  int           // how many records are asked about
	}{
		"a right clock":                       {skew: right, later: right, again: 2},
		"one ahead":                           {skew: time.Hour, later: right, again: 2},
		"one behind":                          {skew: -time.Hour, later: right, again: 4},
		"one behind on the shorter copy":      {skew: right, later: -time.Hour, again: 4},
		"written by one that hadn't followed": {skew: right, later: right, unread: true, again: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a")
			a := w.nodes[0]
			by := a
			for z := range 6 {
				a.opensRoom(1 + z)
				if a.sync(); tc.unread && z == 1 {
					by = a.copied()
				}
			}
			whole := w.logCopy()
			w.trimmedTo(5)
			a.replaced(nil)
			w.log.skew = tc.skew
			a.goesOn(true) // at 7
			w.log.skew = right
			a.opensRoom(20)
			a.sync()
			w.log.first = 1
			w.again(2)
			by.writesUnread(30) // at 3
			w.log.skew = tc.later
			if _, err := a.reanchorsAs(false, false, true); err != nil { // at 4
				w.fails("a can't go on without the three: %v", err)
			}
			w.log.skew = right
			a.sync()
			w.comesBack(whole, 6, 1)
			a.staysOutUnasked(fmt.Sprintf(`holds %d records by "a" again`, tc.again), "at sequence 4,", "discard flag")
		})
	}
}

// A WRITE THAT WAS REFUSED STAYS OUT, ALSO ONCE THE RECORD IT WAS REFUSED BY IS TRIMMED, on a log that is back. b wrote at 5
// behind a's first reanchor, at 3. A shorter copy ended that one, and a went on at 2. Then the first log is back from 5 on.
// Of what a says now, only its newest reanchor speaks of the 5, up to the room at 6 that a holds.
//
// Mutation: end that one where the older one had ended.
func TestAWriteThatWasRefusedStaysOutOfALogThatIsBack(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.opensRoom(2)
	a.sync()
	b.sync()
	a.opensRoom(3)
	a.sync()
	w.again(2)
	a.goesOn(false) // at 3
	a.opensRoom(10)
	b.writesUnread(20) // at 5
	a.opensRoom(11)
	a.sync()
	whole := w.logCopy()
	w.nodes = []*fleetNode{a}
	delete(w.register, "b")
	w.again(1)
	a.goesOnAsTold() // at 2
	a.opensRoom(21)
	a.sync()
	w.comesBack(whole, 6, 5)
	a.goesOnAsTold()
	for _, step := range []string{"with its rows", "with an empty database"} {
		if slices.Contains(a.rooms(), "room-20") {
			w.fails("%s a holds %v, want nothing that was refused", step, a.rooms())
		}
		a.hasRooms("room-11")
		if step == "with its rows" {
			a.replaced(nil)
			a.goesOnAsTold()
		}
	}
	w.agrees()
}

// A TRIM'S ROW THAT OUTLIVES A SECOND RESTORE SAYS NOTHING OF THE LOG THAT IS BACK. The shorter copy was written to and
// trimmed up to 5, and the right one starts there too, trimmed by itself before. a's rows end at the 4 that this one held,
// which the row doesn't know: a reads on. Where the shorter history is still the one on the log, the row holds.
//
// Mutation: go by the row's instant whatever the log's first record is.
func TestARowOfTheShorterHistoryStopsNobody(t *testing.T) {
	t.Parallel()
	for name, back := range map[string]bool{"the right copy is back": true, "the shorter history is still there": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a")
			a := w.nodes[0]
			for z := range 4 {
				a.opensRoom(1 + z)
			}
			a.sync()
			kept := a.copied()
			a.opensRoom(5)
			a.opensRoom(6)
			a.sync()
			whole := w.logCopy()
			w.again(1)
			a.goesOn(false) // at 2
			for z := range 4 {
				a.opensRoom(20 + z) // at 3 to 6
			}
			a.sync()
			w.trimmedTo(5)
			w.floorStays = true
			if back {
				w.comesBack(whole, 6, 5)
			}
			a.replaced(kept)
			if a.up() != back {
				w.fails("a reads on from 4: %v (%v), want %v", a.up(), a.runner.Stopped(), back)
			}
			if back {
				a.hasRooms("room-4", "room-5", "room-6")
			}
		})
	}
}

// WHAT LIES BEHIND A REANCHOR'S RECORD THAT A TRIM TOOK is left out either way, and asked about unless the trim's row shows
// that this log had held that record: then those are writes that were refused. a's rows end right below the record, at 3.
// Where a longer copy brought rooms back, or b wrote on once it had, they were accepted. Rows that hold them keep them.
//
// Mutations: end that reanchor with a passed one; leave it unsaid; ask where the row shows it; take the instants for what
// shows it; take a record of that generation for it, which a writes onto the longer copy before it looks again; go by the
// trim of a node whose own record isn't on the log, or by a row about another first record.
func TestWhatLiesBehindATrimmedReanchorIsAskedAboutUnlessItWasRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		longer  int  // where the longer copy ends, 0 for none
		wrote   int  // rooms a opens in generation 1, before that copy
		strays  bool // and one more on that copy, before it looks at it
		writes  int  // rooms b opens, from rows that never read of generation 1
		silent  bool // the trim's row doesn't say what it left
		row     func(*fleetStands)
		says    []string
		refused int
	}{
		"refused, as the trim's row shows": {wrote: 1, writes: 1, refused: 1},
		"nothing shows it":                 {wrote: 1, writes: 1, silent: true, says: []string{`1 record by "b" stored after it`}},
		"the row names another reanchor there": {wrote: 1, writes: 1, says: []string{`1 record by "b" stored after it`},
			row: func(f *fleetStands) { f.opened.StoredAt = f.opened.StoredAt.Add(time.Hour) }},
		"and another record left": {wrote: 1, writes: 1, says: []string{`1 record by "b" stored after it`},
			row: func(f *fleetStands) { f.left = f.left.Add(time.Hour) }},
		"a longer copy brought them back": {longer: 6, says: []string{`2 records by "a" stored before it`}},
		"a wrote on there":                {longer: 6, wrote: 3, strays: true, says: []string{`2 records by "a" stored before it`}},
		"written once it was back":        {longer: 3, writes: 2, says: []string{`1 record by "b" stored after it`}},
		"some of each":                    {longer: 6, writes: 1, says: []string{`2 records by "a" stored before it`, `1 record by "b" stored after it`}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			w.floorSilent = tc.silent
			a, b := w.nodes[0], w.nodes[1]
			a.opensRoom(1)
			a.opensRoom(2)
			a.sync()
			b.sync()
			older := a.copied()
			for z := range 4 {
				a.opensRoom(3 + z)
			}
			a.sync()
			held, whole := a.copied(), w.logCopy()
			w.again(2)
			a.replaced(older)
			a.opensRoom(7) // at 3
			a.sync()
			w.again(2)
			a.goesOnUnread() // at 3
			kept := a.copied()
			a.sync()
			for z := range tc.wrote {
				a.opensRoom(21 + z)
			}
			a.sync()
			first := uint64(4)
			if tc.longer > 0 {
				w.comesBack(whole, tc.longer, 1)
				first = 5
			}
			for z := range tc.writes {
				b.writesUnread(20 - z)
			}
			lost := uint64(len(w.log.recs))
			if tc.strays {
				a.writesUnread(30)
			}
			if w.trims(first); tc.row != nil {
				tc.row(&w.floor)
			}
			w.nodes = []*fleetNode{a}
			delete(w.register, "b")
			last := uint64(len(w.log.recs))
			a.replaced(kept)
			plan, err := a.reanchorsAs(true, false, false)
			if tc.refused > 0 {
				if err != nil || plan.Refused == nil || plan.Refused.Records != tc.refused || !slices.Equal(plan.Refused.Writers, []string{"b"}) ||
					plan.Refused.Opened != 1 || plan.Discarded != nil {
					w.fails("by force a goes on: %v, and names %+v as refused, %v as given up", err, plan.Refused, plan.Discarded)
				}
			} else {
				if !errors.Is(err, statelog.ErrReanchorRefused) {
					w.fails("by force alone a goes on (%v), want it asked", err)
				}
				a.says(err.Error(), append(tc.says, "generation 1 of", "was opened at 3,", "discard flag")...)
				if len(tc.says) == 1 && strings.Count(err.Error(), " stored after it")+strings.Count(err.Error(), " stored before it") != 1 {
					w.fails("it names two kinds where there is one: %v", err)
				}
				if plan, err = a.reanchorsAs(true, false, true); err != nil || plan.Discarded == nil || plan.Discarded.Seq != lost || plan.Refused != nil {
					w.fails("with both flags a goes on: %v, with %v given up, want the record at %d", err, plan.Discarded, lost)
				}
			}
			if a.sync(); !a.up() || slices.Contains(a.rooms(), "room-20") || slices.Contains(a.rooms(), "room-4") {
				w.fails("a is up: %v, and holds %v, want none of what lies there", a.up(), a.rooms())
			}
			if tc.wrote == 1 {
				a.hasRooms("room-21")
			}
			w.agrees()
			if tc.longer < 6 {
				return
			}
			w.say("  AND WITH THE ROWS THAT HOLD THEM, before that")
			w.log.recs = w.log.recs[:last]
			maps.DeleteFunc(w.log.ids, func(_ string, at uint64) bool { return at > last })
			a.replaced(held)
			if tc.strays {
				// ITS OWN RECORD OF GENERATION 1 is behind them, which these rows never went through.
				if _, err := a.goesByWord(); err != nil {
					w.fails("no answer a gets names a way on: %v", err)
				}
			}
			a.runs()
			a.hasRooms("room-3", "room-4", "room-5", "room-6")
		})
	}
}
