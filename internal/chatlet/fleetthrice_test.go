package chatlet_test

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/chatlet"
)

// A LOG RESTORED A THIRD TIME: the longer copy was the wrong one after all, and the shorter log is back, with the
// reanchor over it. What the one over the longer copy said of that was said of another log.

// neverHas fails where n holds room.
func (n *fleetNode) neverHas(room string) {
	n.w.t.Helper()
	if slices.Contains(n.rooms(), room) {
		n.w.fails("%s holds %v, want no %s", n.id, n.rooms(), room)
	}
}

// A REANCHOR WHOSE RECORD IS BACK SPEAKS AGAIN. b's write behind a's first one, or before it, was refused or given up.
// The longer copy ended that one, and then the shorter log is back: b's write stays out, of a's rows and of an empty
// database. Where a trim took the record of the first, its row shows that the log had it, or a is asked.
//
// Mutations: leave the row ended; clear that and don't write it; say it to nobody else; leave it ended where a trim took
// the record.
func TestAReanchorWhoseRecordIsBackSpeaksAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ given, trimmed, silent bool }{
		"a refused write":                    {},
		"one that was given up":              {given: true},
		"a trim took that reanchor's record": {trimmed: true},
		"and its row doesn't say so":         {trimmed: true, silent: true},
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
			for z := range 4 {
				a.opensRoom(3 + z)
			}
			a.sync()
			whole := w.logCopy()
			w.again(2)
			if tc.given {
				b.writesUnread(20) // at 3
				if _, err := a.reanchorsAs(false, false, true); err != nil {
					w.fails("a can't go on without room-20: %v", err)
				}
			} else {
				a.goesOn(false)    // at 3
				b.writesUnread(20) // at 4
			}
			a.opensRoom(21) // at 5
			a.sync()
			w.nodes = []*fleetNode{a}
			delete(w.register, "b")
			first := uint64(1)
			if tc.trimmed {
				first = 4
				w.trims(first)
			}
			short := w.logCopy()
			w.comesBack(whole, 6, 1)
			a.goesOnAsTold() // at 7
			a.opensRoom(30)
			a.sync()

			w.comesBack(short, 5, first)
			plan, err := a.reanchorsAs(true, false, false)
			if tc.silent {
				if err == nil || !strings.Contains(err.Error(), "discard flag") || !strings.Contains(err.Error(), `1 record by "b"`) {
					w.fails("by force a goes on (%v), want it asked about b's write", err)
				}
				plan, err = a.reanchorsAs(true, false, true)
			}
			if err != nil {
				w.fails("a can't go on: %v", err)
			}
			if named := plan.Refused != nil; named != (tc.trimmed && !tc.silent) {
				w.fails("a names %+v as refused, want b's write where the trim's row shows it", plan.Refused)
			}
			a.sync()
			a.hasRooms("room-1", "room-2", "room-6", "room-21", "room-30")
			a.neverHas("room-20")
			a.replaced(nil)
			a.goesOnAsTold()
			a.neverHas("room-20")
			a.hasRooms("room-21")
			w.agrees()
		})
	}
}

// AND WHAT IT HAD SAID OF AN OLDER ONE HOLDS AGAIN. a's second reanchor ended the first over the longer copy, the third
// found that one's record on the shorter log, and then the longer log is back with the second's: whoever starts over there
// reads the rooms that the first had called void.
//
// Mutations: go by the last word on the first; forget the earlier ones.
func TestWhatARevivedReanchorSaidOfAnOlderOneHoldsAgain(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	for z := range 6 {
		a.opensRoom(1 + z)
	}
	a.sync()
	whole := w.logCopy()
	w.again(2)
	a.goesOn(false) // at 3
	a.opensRoom(21)
	a.sync()
	short := w.logCopy()
	w.comesBack(whole, 6, 1)
	a.goesOnAsTold() // at 7
	a.opensRoom(30)
	a.sync()
	longer := w.logCopy()
	w.comesBack(short, 4, 1)
	a.goesOnAsTold()
	a.opensRoom(31)
	a.sync()
	w.comesBack(longer, 8, 1)
	a.goesOnAsTold()
	a.opensRoom(32)
	a.sync()
	a.replaced(nil)
	a.goesOnAsTold()
	a.hasRooms("room-1", "room-2", "room-3", "room-4", "room-5", "room-6", "room-30", "room-32")
	w.agrees()
}

// A REANCHOR THAT IS OFF THE LOG LIMITS NO OLDER ONE. The second was over a shorter copy than the first, so its record
// was lower. The log of the first is back, whole or from some record on, and what that one refused stays out, though it
// lies past the second's number.
//
// Mutation: let one that ended say where an older one stops judging.
func TestAReanchorOffTheLogLimitsNoOlderOne(t *testing.T) {
	t.Parallel()
	for _, first := range []uint64{1, 3, 5, 6} {
		t.Run(fmt.Sprintf("it begins at %d", first), func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			for z := range 4 {
				a.opensRoom(1 + z)
			}
			a.sync()
			b.sync()
			a.opensRoom(5)
			a.sync()
			w.again(4)
			a.goesOn(false)    // at 5
			b.writesUnread(20) // at 6
			a.opensRoom(21)
			a.sync()
			older := w.logCopy()
			w.nodes = []*fleetNode{a}
			delete(w.register, "b")
			w.again(2)
			a.goesOnAsTold() // at 3
			a.opensRoom(22)
			a.sync()
			w.comesBack(older, 7, first)
			a.goesOnAsTold()
			a.hasRooms("room-1", "room-4", "room-21")
			a.neverHas("room-20")
			a.replaced(nil)
			a.goesOnAsTold()
			a.neverHas("room-20")
			a.hasRooms("room-21")
			w.agrees()
		})
	}
}

// WHAT A TRIMMED REANCHOR LEAVES OUT IS ASKED ABOUT AFTER A RESTORE TOO, also where a holds a newer record than that. a had
// begun empty past a trim, so it holds room 8 alone. The log was restored to 3, and a trim took the record of a's reanchor
// there. Then rooms 6 to 8 are back.
//
// Mutation: look behind it only where a trim passed the rows.
func TestWhatLiesBelowTheNewestThatIsHeldIsAskedAbout(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	for z := range 8 {
		b.opensRoom(1 + z)
	}
	whole := w.logCopy()
	w.trimmedTo(8)
	w.nodes = []*fleetNode{a}
	delete(w.register, "b")
	a.goesOnAsTold() // at 9
	w.comesBack(whole, 3, 1)
	a.goesOnAsTold() // at 4
	a.opensRoom(30)
	a.opensRoom(31)
	a.sync()
	w.trimmedTo(6)
	w.comesBack(whole, 8, 6)
	_, err := a.reanchorsAs(true, false, false)
	if err == nil {
		w.fails("by force alone a goes on without rooms 6 and 7: it holds %v", a.rooms())
	}
	a.says(err.Error(), "discard flag", `2 records by "b"`, "at sequence 7")
	a.goesOnAsTold()
	a.hasRooms("room-8")
	a.replaced(nil)
	a.goesOnAsTold()
	w.agrees()
}

// WHAT ONLY THE LONGER COPY HELD IS ASKED ABOUT where the rows that hold it are gone too, as after any restore.
//
// Mutation: none of its own; it holds that the way back asks as any other does.
func TestWhatOnlyTheLongerCopyHeldIsAskedAbout(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	for z := range 6 {
		a.opensRoom(1 + z)
	}
	a.sync()
	whole := w.logCopy()
	w.again(2)
	a.goesOn(false) // at 3
	a.opensRoom(21)
	a.sync()
	short := w.logCopy()
	w.comesBack(whole, 6, 1)
	a.goesOnAsTold() // at 7
	a.opensRoom(30)
	a.sync()
	w.comesBack(short, 4, 1)
	a.replaced(nil)
	_, err := a.reanchorsAs(true, false, false)
	if err == nil {
		w.fails("by force alone a goes on, want it asked about what it had read on the longer copy")
	}
	a.says(err.Error(), "record 8 of generation 2", "discard flag")
}

// A TRIMMED REANCHOR HIDES NO OLDER ONE, AND NEITHER DOES ONE THAT NOBODY CAN NAME. A trim took the record of a's first
// one, and a's rows from right after it, or from before it, were put back, so a reanchored once more. Then the longer copy
// is back: what a holds past that number shows that the first one is over. Whoever starts over reads it too.
//
// Mutations: stop at a reanchor that nothing shows an end of; judge none that has no instant.
func TestATrimmedReanchorHidesNoOlderOne(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		before bool   // the rows put back are from before the first restore
		first  uint64 // where the longer copy begins
	}{
		"rows from right after it":             {first: 7},
		"and the longer copy is whole":         {first: 1},
		"rows from before it":                  {before: true, first: 6},
		"from before, the longer copy a whole": {before: true, first: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a")
			a := w.nodes[0]
			for z := range 8 {
				a.opensRoom(1 + z)
			}
			a.sync()
			kept, whole := a.copied(), w.logCopy()
			w.again(2)
			a.goesOn(false) // at 3
			if !tc.before {
				kept = a.copied()
			}
			a.opensRoom(20)
			a.opensRoom(21) // at 5
			a.sync()
			w.trimmedTo(5)
			a.replaced(kept)
			a.goesOnAsTold()
			a.opensRoom(22)
			a.sync()
			w.comesBack(whole, 8, tc.first)
			if !a.up() {
				a.goesOnAsTold()
			}
			a.opensRoom(23)
			a.sync()
			a.hasRooms("room-7", "room-8", "room-23")
			a.replaced(nil)
			a.goesOnAsTold()
			for z := int(tc.first); z <= 8; z++ {
				a.hasRooms(fmt.Sprintf("room-%d", z))
			}
			a.hasRooms("room-23")
			w.agrees()
		})
	}
}

// WHAT A REANCHOR THAT NOTHING ENDS LEAVES OUT IS ASKED ABOUT, though another record is at its place. b's rooms 5 to 8 are
// back, which a had read before its database was replaced. A newer reanchor had cut off the one at 5, and a trim took that
// one's record: nothing shows whether this log is of it, and a doesn't go on without those rooms unasked.
//
// Mutation: count only those whose record lay below the log.
func TestWhatAnUndecidedReanchorLeavesOutIsAskedAbout(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		unnamed bool // a's rows are from before the newer one
		rooms   int  // opened after the newer one, before the trim
		says    string
		left    string
		newest  int
	}{
		"the newer one is known": {rooms: 3, says: "was opened at 3, and a trim removed that record", left: `4 records by "b"`, newest: 8},
		"only by a trim's floor": {unnamed: true, rooms: 3, says: "was opened at 4 or before, and a trim removed that record",
			left: `4 records by "b"`, newest: 8},
		// It can have lain at 8 for all a knows, so those at 6 and 7 are left out by the older one at 5 alone.
		"by a floor past it all": {unnamed: true, rooms: 7, says: "was opened at 8 or before, and a trim removed that record",
			left: `2 records by "b"`, newest: 7},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			for z := range 4 {
				a.opensRoom(1 + z)
			}
			a.sync()
			b.sync()
			for z := range 4 {
				b.opensRoom(5 + z)
			}
			a.sync()
			whole := w.logCopy()
			w.nodes = []*fleetNode{a}
			delete(w.register, "b")
			w.again(4)
			a.goesOn(false) // at 5
			a.opensRoom(20)
			a.sync()
			a.replaced(nil)
			a.goesOnAsTold()
			a.neverHas("room-5")
			kept := a.copied()
			w.again(2)
			a.goesOnAsTold() // at 3
			for z := range tc.rooms {
				a.opensRoom(21 + z)
			}
			a.sync()
			w.trimmedTo(uint64(2 + tc.rooms))
			if tc.unnamed {
				a.replaced(kept)
				a.goesOnAsTold()
			}
			w.comesBack(whole, 8, 5)
			if a.up() {
				w.fails("a goes on by itself, without b's rooms: %v", a.rooms())
			}
			_, err := a.reanchorsAs(true, false, false)
			if err == nil {
				w.fails("by force alone a goes on, want it asked about b's rooms: it holds %v", a.rooms())
			}
			a.says(err.Error(), "discard flag", tc.says, tc.left, fmt.Sprintf("at sequence %d", tc.newest))
			a.goesOnAsTold()
			a.replaced(nil)
			a.goesOnAsTold()
			w.agrees()
		})
	}
}

// WITH THE WHOLE LOG BACK NOTHING IS UNDECIDED. A trim had taken the record of a's second reanchor, and a, whose rows are from
// before that one, knows only that it lay at 8 or below. The log from before both begins at 1 and has none of its records,
// so both are over, and whoever starts over has room 3.
//
// Mutation: judge one that no record names by what a's rows hold alone.
func TestAReanchorNobodyCanNameIsOverOnAWholeLog(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	for z := range 7 {
		a.opensRoom(1 + z)
	}
	a.sync()
	whole := w.logCopy()
	w.again(1)
	a.goesOn(false) // at 2
	a.opensRoom(21)
	a.opensRoom(22)
	a.sync()
	kept := a.copied()
	a.opensRoom(23)
	a.sync()
	w.again(4)
	a.goesOn(false) // at 5
	for z := range 4 {
		a.opensRoom(24 + z) // at 6 to 9
	}
	a.sync()
	w.trimmedTo(9)
	a.replaced(kept)
	a.goesOnAsTold()
	w.comesBack(whole, 3, 1)
	a.goesOnAsTold()
	a.opensRoom(30)
	a.sync()
	a.replaced(nil)
	a.goesOnAsTold()
	a.hasRooms("room-1", "room-2", "room-3", "room-30")
	w.agrees()
}

// A REANCHOR ENDS WHERE IT HAD FOUND THAT ITS LOG PARTS FROM THE ONE THAT IS BACK. a's second one gave up what b had written
// at 7 and 8 on the longer log, and a's database was replaced there. The shorter log had rooms at 7 and 8 too, which nobody
// was asked about: the log ends below that reanchor's record, and none of a's rows is on it. The next one's record says so.
//
// Mutations: go by the log's records alone; leave out what it had found of the one that the log is of.
func TestAReanchorEndsWhereItsLogParted(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	for z := range 6 {
		a.opensRoom(1 + z)
	}
	a.sync()
	b.sync()
	whole := w.logCopy()
	w.again(2)
	a.goesOn(false) // at 3
	for z := range 5 {
		a.opensRoom(20 + z) // at 4 to 8
	}
	a.sync()
	short := w.logCopy()
	w.comesBack(whole, 6, 1)
	b.writesUnread(40)
	b.writesUnread(41)
	w.nodes = []*fleetNode{a}
	delete(w.register, "b")
	a.goesOnAsTold() // at 9
	a.replaced(nil)
	a.goesOnAsTold()
	a.neverHas("room-40")
	a.neverHas("room-20")
	w.comesBack(short, 8, 1)
	a.staysOutUnasked("at sequence 8,", "discard flag")
	a.goesOnAsTold() // into 4
	if said := a.saysEnded(2); said != `[{"from":3,"by":4}]` {
		w.fails("generation 4 says %s of where generation 2 ends, want from the record at 3 on", said)
	}
}

// saysEnded is where a later reanchor of n's rows says that the one of generation gen ends.
func (n *fleetNode) saysEnded(gen uint32) (ended string) {
	n.w.t.Helper()
	ctx := n.w.t.Context()
	n.w.must(n.estate.Read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT ended FROM statelog_reanchored WHERE stream = ? AND generation = ?`,
			chatlet.Domain{}.Stream().Name, gen).Scan(&ended)
	}))
	return ended
}

// AN OLDER ONE'S RECORD GONE FROM ITS PLACE ENDS NOTHING where a newer one lay below it, whose record a trim took: that one
// had cut the log there. a's second reanchor did, and the third gave up what b had written since. The log goes back to
// right before the third: what a had given up stays out, of an empty database too.
//
// Mutation: let an older reanchor's end count though a newer one is undecided.
func TestAReanchorThatWasCutOffEndsNoNewerOne(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	w.floorSilent = true
	a, b := w.nodes[0], w.nodes[1]
	for z := range 9 {
		a.opensRoom(1 + z)
	}
	a.sync()
	w.again(8)
	a.goesOn(false) // at 9
	a.opensRoom(20)
	a.sync()
	w.again(3)
	a.goesOnAsTold() // at 4
	b.adopts(a)
	b.sync()
	for z := range 3 {
		a.opensRoom(21 + z) // at 5 to 7
	}
	a.sync()
	b.sync()
	for z := range 5 {
		a.opensRoom(24 + z)
	}
	a.sync()
	w.again(7)
	for z := range 4 {
		b.writesUnread(40 + z) // at 8 to 11
	}
	lost := w.logCopy()
	w.nodes = []*fleetNode{a}
	delete(w.register, "b")
	a.goesOnAsTold() // at 12
	a.opensRoom(30)
	a.sync()
	a.neverHas("room-40")
	w.comesBack(lost, 11, 6)
	a.goesOnAsTold()
	for _, step := range []string{"its rows", "an empty database"} {
		w.say("  WITH %s", step)
		a.neverHas("room-40")
		a.neverHas("room-43")
		a.hasRooms("room-22", "room-23")
		if step == "its rows" {
			a.replaced(nil)
			a.goesOnAsTold()
		}
	}
	w.agrees()
}

// WHAT A REANCHOR IS DECIDED FROM IS READ IN ONE WALK of a log that is back, and in a few reads where a's rows lack nothing:
// whoever looks at a status waits for it. One read is of each record that lies past the first that a had given up.
//
// Mutations: judge the rows twice; look down to the record of a reanchor that lacked nothing; look past the first record of
// the generation that a trimmed one opened, which only a trim's row that is silent shows.
func TestALogThatIsBackIsWalkedOnce(t *testing.T) {
	t.Parallel()
	const long = 120
	for name, tc := range map[string]struct {
		given   bool
		trimmed bool // the log isn't restored again: a trim took the record of a's reanchor, and a is where it was then
		silent  bool // and the trim's row doesn't say so
		most    int
	}{
		"nothing was given up":   {most: 30},
		"a gave up b's rooms":    {given: true, most: long + long/2},
		"a trim took a's record": {trimmed: true, most: 2*long + 30}, // what it left out is counted, and what a skips
		"and its row is silent":  {trimmed: true, silent: true, most: 2*long + 30},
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
			for z := range long {
				a.writesUnread(3 + z)
			}
			a.sync()
			whole := w.logCopy()
			w.again(2)
			for z := range long - 10 {
				if tc.given {
					b.writesUnread(200 + z)
				}
			}
			w.nodes = []*fleetNode{a}
			delete(w.register, "b")
			a.goesOnAsTold()
			kept := a.copied()
			a.opensRoom(400)
			a.sync()
			if tc.trimmed {
				for z := range long {
					a.writesUnread(401 + z)
				}
				a.sync()
				w.trimmedTo(5)
				a.replaced(kept)
			} else {
				w.comesBack(whole, long+2, 1)
			}
			w.log.reads = 0
			if _, err := a.inputs(t.Context()); err != nil {
				t.Fatal(err)
			}
			if w.log.reads > tc.most {
				t.Errorf("%d records were read of a log of %d, want at most %d", w.log.reads, long+2, tc.most)
			}
			a.goesOnAsTold()
			w.agrees()
		})
	}
}

// A LOG WITH NOTHING VOID BEHIND A TRIMMED REANCHOR IS ASKED ABOUT NOTHING, whether a restore follows or not, and nothing is
// named: what lies there was written in that generation, by who had read of it. Nor is there a word on an older one, whose
// place another record has, where a newer one that a stands after had cut it off.
//
// Mutation: count what the reanchor doesn't make void.
func TestNothingVoidBehindATrimmedReanchorIsAskedAboutNothing(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ twice, restored bool }{
		"it goes on":                     {},
		"a restored log":                 {restored: true},
		"an older one was cut off by it": {twice: true},
		"that and a restored log":        {twice: true, restored: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a")
			a := w.nodes[0]
			for z := range 6 {
				a.opensRoom(1 + z)
			}
			a.sync()
			if tc.twice {
				w.again(4)
				a.goesOn(false) // at 5
				a.opensRoom(20)
				a.sync()
			}
			w.again(2)
			a.goesOn(false) // at 3
			kept := a.copied()
			for z := range 5 {
				a.opensRoom(30 + z) // at 4 to 8
			}
			a.sync()
			w.trimmedTo(5)
			if tc.restored {
				w.again(7)
			} else {
				a.replaced(kept)
			}
			plan, err := a.reanchorsAs(!tc.restored, false, false)
			if err != nil || plan.Refused != nil || plan.Discarded != nil {
				w.fails("a goes on with %+v (%v), want nothing named or asked", plan, err)
			}
			w.agrees()
		})
	}
}

// WHAT WAS DECIDED BEHIND AN OLDER REANCHOR ISN'T DECIDED AGAIN. b's write was refused behind a's first one, whose record a
// trim took, and a's second named it. While the log holds that one's record, the third says nothing of the write.
//
// Mutation: look at the older ones too.
func TestWhatANewerReanchorDecidedIsntAskedAgain(t *testing.T) {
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
	kept := a.copied()
	a.opensRoom(21)
	b.writesUnread(20) // at 5
	a.opensRoom(22)
	a.sync()
	w.nodes = []*fleetNode{a}
	delete(w.register, "b")
	w.trimmedTo(5)
	a.replaced(kept)
	plan, err := a.reanchorsAs(true, false, false) // at 7
	if err != nil || plan.Refused == nil {
		w.fails("a's second reanchor answers %+v (%v), want b's write named", plan, err)
	}
	a.sync()
	a.opensRoom(23)
	a.opensRoom(24)
	a.sync()
	w.again(8)
	plan, err = a.reanchorsAs(false, false, false)
	if err != nil || plan.Refused != nil {
		w.fails("a's third answers %+v (%v), want nothing named", plan, err)
	}
	a.sync()
	a.neverHas("room-20")
	w.agrees()
}

// WHAT A REANCHOR ABANDONED IS ASKED ABOUT WHERE A LONGER COPY BRINGS IT BACK. a wrote room 23 in generation 2, and then
// opened 3 over a shorter log that never had 2, which gave 2 up. The log with room 23 is back and shows nothing of 3. No node
// that went on over 3 applies the room, so a doesn't go on without it unasked, and its answer names it.
//
// Mutations: ask only about what lies behind a reanchor that nothing ends; count what no reanchor abandoned; name another
// generation.
func TestWhatWasAbandonedIsAskedAboutOnceItIsBack(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	for z := range 4 {
		a.opensRoom(1 + z)
	}
	a.sync()
	w.again(2)
	a.goesOn(false) // into 1, at 3
	short := w.logCopy()
	for z := range 3 {
		a.opensRoom(20 + z) // at 4 to 6
	}
	a.sync()
	w.trimmedTo(6)
	a.opensRoom(23)
	a.sync()
	w.again(6)
	a.goesOn(false) // into 2, at 7
	a.opensRoom(30)
	a.sync()
	whole := w.logCopy()
	w.comesBack(short, 3, 1)
	a.replaced(nil)
	a.goesOnAsTold() // into 3, at 4
	if at := a.stands(); at.gen != 3 {
		w.fails("a stands at %+v, want it in generation 3", at)
	}
	w.comesBack(whole, 8, 6)
	_, err := a.reanchorsAs(true, false, false)
	if err == nil {
		w.fails("by force alone a goes on, want it asked about room-30: it holds %v", a.rooms())
	}
	a.says(err.Error(), "discard flag", `1 record by "a" of generations that were given up when generation 3 was opened`, "at sequence 8")
	plan, err := a.reanchorsAs(true, false, true)
	if err != nil || plan.Discarded == nil || plan.Discarded.Seq != 8 {
		w.fails("on every word a goes on with %+v (%v), want record 8 named", plan, err)
	}
	a.sync()
	a.neverHas("room-30")
	w.agrees()
}

// A GENERATION ABANDONED LONG AGO IS NO NEW QUESTION on the log that shows who abandoned it, nor once a trim took that record,
// since it took theirs before.
//
// Mutation: count what every reanchor abandoned.
func TestWhatWasAbandonedOnThisLogIsntAskedAgain(t *testing.T) {
	t.Parallel()
	for name, trimmed := range map[string]bool{"its record is there": false, "a trim took it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t)
			a.lostTo(2, b) // into 1
			a.opensRoom(3)
			w.nodes = []*fleetNode{c}
			c.sync()
			c.takes("a", false)
			c.takes("b", false)
			if plan := c.goesOnUnasked(); plan.VoidOfEvicted == 0 {
				w.fails("c's reanchor says %+v, want it to abandon what a wrote in generation 1", plan)
			}
			opened := uint64(len(w.log.recs))
			for z := range 4 {
				c.opensRoom(20 + z)
			}
			c.sync()
			if trimmed {
				w.trimmedTo(opened + 2)
			}
			w.again(len(w.log.recs) - 1)
			plan, err := c.reanchorsAs(false, false, false)
			if err != nil || plan.Discarded != nil || plan.Refused != nil {
				w.fails("c's ordinary reanchor answers %+v (%v), want nothing named or asked", plan, err)
			}
			c.sync()
			w.agrees()
		})
	}
}

// AFTER ONE RESTORE IT WAS NEVER AWAY: the log is restored to right below the record of c's reanchor, so what that abandoned
// is there and the record isn't. c is asked, in words that are true of this too.
//
// Mutation: say that a longer copy brought it back.
func TestWhatWasAbandonedIsAskedAboutWhereOnlyTheReanchorIsGone(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	a.lostTo(2, b) // into 1
	a.opensRoom(3)
	w.nodes = []*fleetNode{c}
	c.sync()
	c.takes("a", false)
	c.takes("b", false)
	c.goesOnUnasked() // into 2
	w.again(len(w.log.recs) - 1)
	_, err := c.reanchorsAs(true, false, false)
	if err == nil {
		w.fails("by force alone c goes on, want it asked about what a wrote in generation 1: it holds %v", c.rooms())
	}
	c.says(err.Error(), "discard flag", "of generations that were given up when generation 2 was opened",
		"a restore took that record, or brought these back")
	c.goesOnAsTold()
	w.agrees()
}

// A REANCHOR THAT HAD ENDED IS JUDGED BY WHAT THE ROWS TOOK SINCE, also past a record of its own generation. The longer copy
// is back from room 6 on. b, which followed a's first reanchor, writes onto it before it looks at it, and c writes behind
// that without having read of either. a holds room 6, so its first reanchor is over, and it reads both. A trim takes room 6,
// and a's second reanchor is lost with the log's end: what a holds is c's room, so whoever starts over reads that too.
//
// Mutation: stop at the first record of its generation, as for one that never ended.
func TestWhatRowsTookSinceAReanchorEndedStillEndsIt(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b", "c")
	a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
	a.opensRoom(1)
	a.opensRoom(2)
	a.sync()
	c.sync()
	for z := range 4 {
		a.opensRoom(3 + z)
	}
	a.sync()
	whole := w.logCopy()
	w.nodes = []*fleetNode{a}
	delete(w.register, "b")
	delete(w.register, "c")
	w.again(2)
	a.goesOn(false) // into 1, at 3
	b.replaced(a.copied())
	w.comesBack(whole, 6, 6)
	b.writesUnread(20) // of generation 1, at 7
	c.writesUnread(30) // of generation 0, at 8
	a.goesOnAsTold()   // into 2, at 9
	a.hasRooms("room-6", "room-20", "room-30")
	w.trimmedTo(7)
	w.comesBack(w.logCopy(), 8, 7)
	a.goesOnAsTold() // into 3, at 9
	a.hasRooms("room-6", "room-20", "room-30")
	a.replaced(nil)
	a.goesOnAsTold()
	a.hasRooms("room-20", "room-30")
	w.agrees()
}

// WHAT GOES ON OVER A GENERATION THAT A TRIM TOOK SAYS WHERE THE OLDER ONES END on this log, as any other does. a's rows
// are from its first reanchor, which had left out b's rooms at 6 to 8, and the log with a's own rooms there is back. a wrote
// onto it in generation 2, whose record it doesn't show.
//
// Mutation: take the older ones as the rows have them.
func TestAReanchorOverATrimmedOneSaysWhereTheOlderEnds(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	for z := range 5 {
		a.opensRoom(1 + z)
	}
	a.sync()
	b.sync()
	for z := range 7 {
		a.opensRoom(6 + z)
	}
	a.sync()
	whole := w.logCopy()
	w.again(5)
	for z := range 3 {
		b.writesUnread(40 + z)
	}
	w.nodes = []*fleetNode{a}
	delete(w.register, "b")
	a.goesOnAsTold() // into 1, at 9
	kept := a.copied()
	w.comesBack(whole, 12, 1)
	a.goesOnAsTold() // into 2, at 13
	for z := range 3 {
		a.opensRoom(20 + z)
	}
	a.sync()
	w.trimmedTo(15)
	w.comesBack(whole, 12, 3)
	a.writesUnread(50)
	a.replaced(kept)
	a.goesOnAsTold() // into 3
	if said := a.saysEnded(1); said != `[{"from":6,"by":3}]` {
		w.fails("generation 3 says %s of where generation 1 ends, want from the record at 6 on", said)
	}
	w.agrees()
}
