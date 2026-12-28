package chatlet_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// WHERE THE LOG STILL SAYS WHERE ROWS PARTED FROM IT, no more is named than was removed past that place. b went on
// along the tail a restore took, from 2, and a trim removed what was written there instead. a's generation record says
// from where a's rows, which had read what b's had, went without. ONE OF A LATER GENERATION says nothing of b's rows, so
// then all that was removed is named.
//
// Mutations: name everything the trim removed; leave out what the restored log's reanchor gave up; go by a record
// that was opened over other rows.
func TestRowsThatPartedWhereARecordSaysAreToldOfNoMore(t *testing.T) {
	t.Parallel()
	for name, later := range map[string]bool{"the record of the next generation is left": false, "only a later one's is": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			a.opensRoom(1)
			a.sync()
			older := a.copied()
			for z := range 5 {
				a.opensRoom(2 + z)
			}
			a.sync()
			b.sync()
			ahead := a.copied()
			w.again(1)
			a.replaced(older)
			a.opensRoom(10)
			a.opensRoom(11) // at 2 and 3
			a.sync()
			a.replaced(ahead)
			a.goesOn(false) // at 4
			a.opensRoom(12)
			a.sync()
			want := statelog.GoneRecords{From: 2, To: 3}
			if later {
				a.opensRoom(13)
				a.opensRoom(15)
				a.sync()
				w.again(6)
				a.goesOn(false) // at 7
				want = statelog.GoneRecords{From: 1, To: 5}
			}
			a.opensRoom(14)
			a.sync()
			w.trimmedTo(want.To + 1)
			w.say("  a IS GONE FOR GOOD")
			w.nodes = []*fleetNode{b}
			plan, err := b.reanchorsAs(true, false, true)
			if b.sync(); err != nil || !b.up() || plan.Gone == nil || *plan.Gone != want {
				w.fails("with both flags b goes on: %v (%v), without %v, want %v named", b.up(), err, plan.Gone, want)
			}
		})
	}
}

// ONCE A BETTER COPY WAS GONE ON WITH, WHAT THE ROWS BEFORE IT LACKED IS IN THE OPEN GENERATION, and a restore can bring it
// back to the log too. A node that starts empty reads it there. Rows that still lack it open the next generation, never go
// on under the number of rows that have it, and the answer names the newest of what that gives up.
//
// Mutations: say of every earlier reanchor what its rows went on without; go on in the open generation; leave what the
// log holds again out of the answer; ask for the force flag as for records that are gone.
func TestWhatABetterCopyHeldIsReadAgainFromARestoredLog(t *testing.T) {
	t.Parallel()
	story := func(t *testing.T) (a, lacks *fleetNode) {
		w := newFleetWorld(t, "a")
		a, lacks, held := beganPastATrim(w)
		a.replaced(held)
		a.goesOn(true)
		a.opensRoom(14)
		a.sync()
		w.log.first = 1
		w.again(len(w.log.recs))
		return a, lacks
	}
	t.Run("started empty", func(t *testing.T) {
		t.Parallel()
		a, _ := story(t)
		a.replaced(nil)
		if a.sync(); !a.up() {
			a.goesOnAsTold()
		}
		a.hasRooms("room-0", "room-1", "room-10", "room-11", "room-12", "room-13", "room-14", "room-2")
		a.w.agrees()
	})
	t.Run("rows that lack it", func(t *testing.T) {
		t.Parallel()
		a, lacks := story(t)
		opened := a.stands().gen
		a.replaced(lacks)
		a.staysOutUnasked(`holds 2 records by "a" again`, "at sequence 2,", "discard flag")
		plan, err := a.reanchorsAs(false, false, true) // nothing is gone that the log holds
		if a.sync(); err != nil || !a.up() || plan.Generation != opened+1 || plan.Discarded == nil || plan.Discarded.Seq != 2 {
			a.w.fails("a goes on in generation %d (%v), with %v given up, want %d and the record at 2", plan.Generation, err,
				plan.Discarded, opened+1)
		}
		if held := a.rooms(); slices.Contains(held, "room-0") || slices.Contains(held, "room-1") {
			a.w.fails("a holds %v, want neither room that was given up", held)
		}
		a.w.agrees()
	})
}

// WHAT AN EARLIER REANCHOR HAD MADE VOID ISN'T LOST AGAIN where a restore brings back what a trim had taken: the question
// counts what these rows went on without and some node applied, not what b wrote before it had read of a's generation, nor
// the record that opened that one, which holds no row.
//
// Mutations: count every record of the range; count a generation record.
func TestARecordThatWasVoidBeforeTheTrimIsNotAskedAboutAgain(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.opensRoom(2)
	b.sync()
	a.opensRoom(3)
	a.sync()
	w.again(2)
	a.goesOn(false) // at 3
	b.writesUnread(20)
	w.nodes = []*fleetNode{a}
	delete(w.register, "b")
	a.opensRoom(10)
	a.opensRoom(11)
	a.sync()
	w.again(5)
	a.goesOn(false) // at 6
	a.opensRoom(12)
	a.sync()
	w.trimmedTo(6)
	a.replaced(nil)
	a.goesOn(true) // at 8
	a.opensRoom(13)
	a.sync()
	w.log.first = 1
	w.again(7)
	a.staysOutUnasked(`holds 3 records by "a" again`, "at sequence 5,", "discard flag")
}

// A NODE THAT GOES PAST A TRIM ALONE COUNTS ITSELF AGAIN, though the log still holds its eviction: the peer that evicted it
// is gone for good, and nobody else is left to readmit it. It writes at once, and reads its own writes.
//
// Mutation: leave its rows as they are, to read that eviction.
func TestANodeThatGoesPastATrimAloneIsBack(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.sync()
	b.sync()
	kept := b.copied()
	for z := range 4 {
		a.opensRoom(2 + z)
	}
	a.takes("b", false) // at 6
	a.opensRoom(6)
	a.sync()
	b.sync()
	w.trimmedTo(5)
	w.say("  a IS GONE FOR GOOD")
	w.nodes = []*fleetNode{b}
	b.replaced(kept)
	if err := b.reanchors(true); err != nil {
		w.fails("b can't go on past the trim: %v", err)
	}
	b.sync()
	b.reads()
	if op := b.opensRoom(30); op == "" {
		w.fails("b can't write")
	}
	b.sync()
	b.hasRooms("room-1", "room-30", "room-5", "room-6")
	b.runs()
}

// WHERE A TRIM CAME BEFORE THE OLDER OF TWO REANCHORS, a copy from before both isn't told that what it lacks begins at that
// one's record: rooms 10 and 11 were written below it, and the copy, from the tail that the restore took, lacks them too.
// So it is asked for more than the force flag, and what the log still holds of the older generation is named.
//
// Mutation: go on from the log's first record whatever opened the older one, naming what was removed from its record on.
func TestACopyFromBeforeAReanchorPastATrimIsAskedForMore(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	a.opensRoom(0)
	a.opensRoom(1)
	a.sync()
	older := a.copied()
	for z := range 6 {
		a.opensRoom(2 + z)
	}
	a.sync()
	before := a.copied() // at 8
	w.restored(5)
	a.replaced(older)
	a.opensRoom(10)
	a.opensRoom(11) // at 6 and 7
	a.sync()
	w.trimmedTo(5)
	a.replaced(older)
	a.goesOn(true) // at 8, over records 3 and 4
	for z := range 3 {
		a.opensRoom(12 + z)
	}
	a.sync()
	w.again(10)
	a.goesOn(false) // at 11
	a.opensRoom(15)
	a.sync()
	w.trimmedTo(10)
	a.replaced(before)
	a.staysOutUnasked("had read up to record 11 of generation 1", "force flag")
	if _, err := a.reanchorsAs(true, false, false); err == nil {
		w.fails("a goes on with the force flag alone")
	} else {
		a.says(err.Error(), `holds 1 record by "a"`, "at sequence 10,", "discard flag")
	}
	plan, err := a.reanchorsAs(true, false, true)
	if a.sync(); err != nil || !a.up() || plan.Discarded == nil || plan.Discarded.Seq != 10 {
		w.fails("with both flags a goes on: %v (%v), without %v, want the record at 10 named", a.up(), err, plan.Discarded)
	}
	a.hasRooms("room-0", "room-1", "room-15", "room-2", "room-3", "room-4", "room-5", "room-6", "room-7")
	w.agrees()
}

// WHAT NOBODY EVER ACCEPTED IS ASKED ABOUT by every reanchor that the open generation's rows went through, not the newest
// alone: that one was opened from an empty database and stopped before it committed. So rows that lack what the generation
// before it held are told of that.
//
// Mutation: ask the newest one alone.
func TestWhatAStoppedReanchorsGenerationHeldIsAskedAbout(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a, lacks, held := beganPastATrim(w)
	a.replaced(held)
	a.goesOn(true) // over what holds the rooms 0 and 1
	a.opensRoom(14)
	a.sync()
	a.replaced(nil)
	_ = a.reanchorsUntil(true, true) // its record lands, and nothing else
	a.replaced(lacks)
	a.staysOutUnasked("The trim removed records 1 to 2 from the log", "force flag")
}

// ROWS THAT READ WHAT A RESTORED LOG'S REANCHOR MADE VOID HOLD MORE than the generation that stands open, also where a
// trim took those records since, right up to where the rows end, and that reanchor's own rows are nobody's any more. They
// open the next generation: under the same number there would be two databases.
//
// Mutation: go by the reanchors that the open generation's rows went through alone.
func TestRowsThatReadWhatWasMadeVoidOpenTheNextPastATrim(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	a.opensRoom(0)
	a.sync()
	older := a.copied()
	for z := range 3 {
		a.opensRoom(1 + z)
	}
	a.sync()
	ahead := a.copied()
	w.again(1)
	a.replaced(older)
	for z := range 3 {
		a.opensRoom(10 + z)
	}
	a.sync()
	read := a.copied() // at 4
	a.replaced(ahead)
	a.goesOn(false) // at 5, which makes the rooms 10 to 12 void
	a.opensRoom(13)
	a.sync()
	a.replaced(older)
	a.goesOn(true) // at 7
	a.opensRoom(14)
	a.sync()
	opened := a.stands().gen
	w.trimmedTo(5)
	a.replaced(read)
	plan, err := a.reanchorsAs(true, false, true)
	if a.sync(); err != nil || !a.up() || plan.Generation != opened+1 {
		w.fails("a goes on in generation %d (%v), up %v, want %d", plan.Generation, err, a.up(), opened+1)
	}
	a.hasRooms("room-0", "room-10", "room-11", "room-12", "room-13", "room-14")
	w.agrees()
}

// WHERE A TRIM PASSED THE ROWS THEMSELVES, the force flag alone doesn't take them past a generation they never stood in:
// what the log still holds of that is counted and named, as anywhere else.
//
// Mutation: count what a reanchor skips in every case but this one.
func TestAPassedCopyIsAskedAboutTheGenerationsItSkips(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	for z := range 4 {
		a.opensRoom(1 + z)
	}
	a.sync()
	b.sync()
	w.again(1)
	a.goesOn(false) // at 2
	for z := range 6 {
		a.opensRoom(10 + z)
	}
	a.sync()
	w.trimmedTo(6)
	w.say("  a IS GONE FOR GOOD")
	w.nodes = []*fleetNode{b}
	_, err := b.reanchorsAs(true, false, false)
	if err == nil {
		w.fails("b goes on with the force flag alone")
	}
	b.says(err.Error(), `holds 3 records by "a"`, "at sequence 8,", "THAT GIVES UP MORE THAN THOSE RECORDS", "discard flag")
	plan, err := b.reanchorsAs(true, false, true)
	if err != nil || plan.Case != statelog.ReanchorPassed || plan.Discarded == nil || plan.Discarded.Seq != 8 {
		w.fails("with both flags b goes on (%s) without %v: %v, want the record at 8 named", plan.Case, plan.Discarded, err)
	}
}

// WHAT WAS WRITTEN WHERE A TRIM HAD ONCE TAKEN OTHER RECORDS IS NOT CALLED BROUGHT BACK. The rows went on without 1 to 6, and
// a restore cut the log at 3. What others then wrote from 4 on is new: it is asked about as that, and only as that.
//
// Mutations: go by the sequences alone; keep the list whole where the log was written anew.
func TestWhatIsWrittenWhereATrimHadTakenIsNotCalledBroughtBack(t *testing.T) {
	t.Parallel()
	for name, followed := range map[string]bool{"by one that hadn't read of a's generation": false,
		"by one that had, whose record says a later instant": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a")
			a := w.nodes[0]
			for z := range 3 {
				a.opensRoom(z)
			}
			a.sync()
			older := a.copied()
			for z := range 5 {
				a.opensRoom(3 + z)
			}
			a.sync()
			w.trimmedTo(7)
			a.replaced(nil)
			if followed {
				w.log.skew = time.Hour
			}
			a.goesOn(true)               // without 1 to 6
			w.log.skew = time.Nanosecond // none at all has the broker give out no instant before that one
			a.opensRoom(20)
			a.sync()
			lacks := a.copied()
			w.log.first = 1
			w.again(3)
			if !followed {
				a.replaced(older)
			}
			for z := range 5 {
				a.writesUnread(30 + z) // from 4 on
			}
			w.trimmedTo(5)
			a.replaced(lacks)
			_, err := a.reanchorsAs(true, false, false)
			if err == nil {
				w.fails("a goes on with the force flag alone, without what was written since the restore")
			}
			a.says(err.Error(), "holds records this node's rows don't", "at sequence 8,", "discard flag")
			if strings.Contains(err.Error(), "that a restore brought back") {
				w.fails("a is told %q, though nothing of that came back", err)
			}
		})
	}
}
