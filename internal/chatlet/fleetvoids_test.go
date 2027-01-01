package chatlet_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// voidSaid is how the verb says what a generation that goes void was opened over.
const voidSaid = voidOver + ". This node's rows lack "

// voidOver is its first sentence, which one of a node that runs can come after.
const voidOver = "were opened over more than the log still holds"

// WHAT A GENERATION WAS OPENED OVER GOES WITH IT, and only the rows of whoever took it still have it once the log lost it. So who goes
// past that generation is asked about it by record where a node that isn't evicted may still hold it, stopped or with a row that can't
// be read, also where that is all it's asked about. NOT ABOUT WHAT ISN'T LOST, a record that its own rows hold, nor about what nodes
// alone have that were evicted since: the answer lists that. No node that goes past it was evicted itself.
//
// Mutations: name nothing; name what its rows hold; name it and go on without the discard flag; ask about what evicted ones alone
// hold; leave it out of the answer.
func TestWhatAGenerationThatGoesVoidWasOpenedOverIsNamed(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		own    bool     // the log lost a record that the node itself holds, so it goes past nodes that count
		writes bool     // somebody wrote in that generation too
		holds  bool     // the node that goes past it had read the lost record
		out    []string // whom it evicts, after the loss
		before bool     // b was evicted while the log still had the record, and d opened the generation
		unread bool     // d's row can't be read
		asked  bool
	}{
		"nobody is evicted":                      {own: true, asked: true},
		"and somebody wrote in it":               {own: true, writes: true, asked: true},
		"who opened it is, the other can't say":  {out: []string{"b"}, unread: true, asked: true},
		"everybody who may hold it is":           {out: []string{"b", "d"}},
		"everybody is, and somebody wrote in it": {writes: true, out: []string{"b", "d"}},
		"one was before too, and is once more":   {out: []string{"b", "d"}, before: true},
		"its own rows hold it":                   {writes: true, holds: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t, "d")
			d := w.nodes[3]
			w.goesAway(c)
			a.opensRoom(1)
			for _, n := range w.nodes {
				n.sync()
			}
			keep := len(w.log.recs)
			if tc.own {
				a.opensRoom(5)
				a.sync()
				w.restored(keep)
				b.build()
				d.build()
			}
			b.opensRoom(2)
			b.sync()
			if tc.holds {
				a.sync()
			}
			opens := b
			if tc.before {
				opens = d
				d.sync()
				d.takes("b", false)
				d.sync()
			}
			cp, _ := opens.checkpoint(t.Context()) // it opens the generation over what it had read up to here
			lost := statelog.HeldRecord{Generation: cp.At.Generation, Seq: cp.At.Seq, StoredAt: cp.StoredAt, StreamCreatedAt: cp.KeyedTo}
			w.restored(keep)
			w.onlyRuns("b", "d")
			if said, _, done := opens.goesOnAnyhow(); !done {
				w.fails("%s doesn't open generation 1: %s", opens.id, said)
			}
			if !tc.before {
				d.adoptsFrom("b")
			}
			if tc.writes {
				d.opensRoom(3)
				d.sync()
			}
			w.onlyRuns("a")
			a.build()
			for _, node := range tc.out {
				a.takes(node, false)
			}
			if tc.unread {
				w.damaged = []string{"d"}
			}
			var plan statelog.ReanchorPlan
			if len(tc.out) > 0 && !tc.unread {
				plan = a.goesOnUnasked()
			} else {
				if tc.asked {
					if _, err := a.reanchorsAs(true, false, false); !errors.Is(err, statelog.ErrReanchorRefused) {
						w.fails("a goes past generation 1 without the discard flag: %v", err)
					}
				}
				said, went, done := a.goesOnAnyhow()
				if plan = went; !done || strings.Contains(said, voidSaid) != tc.asked ||
					tc.asked && !strings.Contains(said, lost.String()+`, which "b" and "d" may still hold`) {
					w.fails("a goes on %v, want it asked %v about %s by name: %s", done, tc.asked, lost, said)
				}
			}
			for _, r := range plan.Lost {
				if r.Asked != tc.asked {
					w.fails("the answer has %s as asked about %v, want %v", r, r.Asked, tc.asked)
				}
			}
			if holdsRecord(plan.Lost, lost) == tc.holds || tc.holds && len(plan.Lost) > 0 {
				w.fails("a goes on without %s, want %s among it unless it holds that: %v", plan.Lost, lost, tc.holds)
			}
		})
	}
}

// AN EVICTION GAVE UP WHAT THAT NODE ALONE HAD, NOT WHAT THE LOG STILL HELD THEN. So b, evicted before the log lost room-2, makes the
// next reanchor ask about it, whether the log kept that eviction or the generation record brought it along, and is named with its
// ways: evicted once more it asks nobody, and readmitted it goes on with the room. One evicted after the loss, though before the
// generation was opened, asks nobody at once.
//
// Mutations: take every eviction for a consent; go by the generation record, not by the first record its rows lacked; count one that
// the log lost.
func TestAnEvictionOlderThanTheLossIsNoConsent(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		when string // b is evicted before room-2 is written, once it was, or once the log lost it
		more bool   // and another node right before it
		asks bool
	}{
		"before it was written":                    {when: "before", asks: true},
		"while the log held it":                    {when: "while", asks: true},
		"after the log lost it":                    {when: "after"},
		"after the log lost it, as the second one": {when: "after", more: true},
	} {
		history := func(t *testing.T) (w *fleetWorld, a, b *fleetNode, lost statelog.HeldRecord) {
			w, a, b, c := fleetOf(t, "d")
			d := w.nodes[3]
			w.goesAway(c)
			a.opensRoom(1)
			out := func(when string, by *fleetNode) {
				if tc.when == when {
					by.takes("b", false)
					by.sync()
				}
			}
			out("before", d)
			for _, n := range w.nodes {
				n.sync()
			}
			keep := len(w.log.recs)
			d.opensRoom(2)
			d.sync()
			b.sync()
			out("while", d)
			cp, _ := d.checkpoint(t.Context()) // the generation is opened over its rows
			lost = statelog.HeldRecord{Generation: cp.At.Generation, Seq: cp.At.Seq, StoredAt: cp.StoredAt, StreamCreatedAt: cp.KeyedTo}
			w.restored(keep)
			w.onlyRuns("a")
			if a.build(); tc.more {
				a.takes("c", false)
			}
			out("after", a) // d's rows are past the log's end, so it can write no gate
			w.onlyRuns("d")
			d.build()
			if said, _, done := d.goesOnAnyhow(); !done {
				w.fails("d doesn't open generation 1: %s", said)
			}
			w.onlyRuns("a")
			a.build()
			a.takes("d", false)
			a.sync()
			return w, a, b, lost
		}
		if !tc.asks {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				w, a, _, lost := history(t)
				in, err := a.inputs(t.Context())
				if w.must(err); len(in.Voids) != 1 || in.Voids[0].Records != 1 || in.Voids[0].AtLeast {
					w.fails("%v goes void, want %s alone", in.Voids, lost)
				}
				if plan := a.goesOnUnasked(); !holdsRecord(plan.Lost, lost) {
					w.fails("a goes on without %s, want %s among it", plan.Lost, lost)
				}
			})
			continue
		}
		asked := func(a *fleetNode, lost statelog.HeldRecord) {
			a.says(a.asksUnflagged(), voidSaid, lost.String(), `"b" is evicted, but nothing shows that this covers all it has read`,
				"retention readmit b -confirm b", "stop it and evict it again")
		}
		t.Run(name+", and is given up", func(t *testing.T) {
			t.Parallel()
			w, a, _, lost := history(t)
			asked(a, lost)
			a.takes("b", false)
			a.sync()
			if plan := a.goesOnUnasked(); !holdsRecord(plan.Lost, lost) {
				w.fails("b is evicted once more, and a goes on without %s, want %s among it", plan.Lost, lost)
			}
		})
		t.Run(name+", and is readmitted", func(t *testing.T) {
			t.Parallel()
			w, a, b, lost := history(t)
			asked(a, lost)
			w.onlyRuns("a", "b")
			if res, err := a.gatesForced("b", true, true, w.op()); err != nil || res.Outcome != statelog.OutcomeApplied && res.Outcome != statelog.OutcomePending {
				w.fails("b isn't readmitted (%+v): %v", res, err)
			}
			b.build()
			if said, _, done := b.goesOnAnyhow(); !done || !slices.Contains(b.rooms(), "room-2") {
				w.fails("b goes on %v with %v, where a sent the operator: %s", done, b.rooms(), said)
			}
		})
	}
}

// AFTER ONE LOSS IS BEFORE THE NEXT. d never read b's eviction, which came after the log had lost room-2. In the first case d took it over
// with generation 1 and wrote room-5, which b read and the log lost then. In the second a wrote room-3 after it, which b read and the log
// lost, before d opened a generation over room-2. Each time b read on after its eviction, and is asked about.
//
// Mutations: take one that the rows took over for one they never read; take one that they never read for later than any loss.
func TestAnEvictionBetweenTwoLossesIsNoConsentToTheSecond(t *testing.T) {
	t.Parallel()
	const uncovered = `"b" is evicted, but nothing shows that this covers all it has read`
	history := func(t *testing.T) (w *fleetWorld, a, b, c, d *fleetNode) {
		w, a, b, c = fleetOf(t, "d")
		d = w.nodes[3]
		a.opensRoom(1)
		for _, n := range w.nodes {
			n.sync()
		}
		keep := len(w.log.recs)
		d.opensRoom(2)
		d.sync()
		w.restored(keep)
		w.onlyRuns("a", "b")
		a.build()
		b.build()
		a.takes("b", false)
		return w, a, b, c, d
	}
	goesOn := func(w *fleetWorld, n *fleetNode) {
		w.onlyRuns(n.id)
		n.build()
		if said, _, done := n.goesOnAnyhow(); !done {
			w.fails("%s opens no generation: %s", n.id, said)
		}
	}
	t.Run("the opener took it over", func(t *testing.T) {
		t.Parallel()
		w, a, b, _, d := history(t)
		goesOn(w, d)
		a.adoptsFrom("d")
		keep := len(w.log.recs)
		d.opensRoom(5)
		d.sync()
		b.adoptsFrom("d")
		cp, _ := d.checkpoint(t.Context())
		lost := statelog.HeldRecord{Generation: cp.At.Generation, Seq: cp.At.Seq, StoredAt: cp.StoredAt, StreamCreatedAt: cp.KeyedTo}
		w.restored(keep)
		goesOn(w, d)
		w.onlyRuns("a")
		a.build()
		a.takes("d", false)
		a.sync()
		a.says(a.asksUnflagged(), voidSaid, lost.String(), uncovered)
	})
	t.Run("the opener never read it", func(t *testing.T) {
		t.Parallel()
		w, a, b, c, d := history(t)
		keep := len(w.log.recs)
		a.opensRoom(3)
		a.sync()
		b.sync()
		w.restored(keep)
		goesOn(w, d)
		w.onlyRuns("c")
		c.build()
		c.takes("a", false)
		c.takes("d", false)
		c.sync()
		c.says(c.asksUnflagged(), uncovered)
	})
}

// A NODE KNOWS WHAT ITS OWN ROWS HOLD, however far they read past it: where b opened the generation over less than a had read, a is
// neither told that it lacks that nor sent to b's rows, and gives nothing up by going on with its own. It is by the record and not by
// its place, which a restored log gives out again, and holds for rows that came with a snapshot too. Where these rows don't name the
// record, as one that a trim passed or a read's barrier, the answer says that nobody can tell. In no case is a named among the others that may hold it.
//
// Mutations: go by the newest record of its rows alone; leave the instant out; take what its rows can't tell for what they lack, or for what they hold.
func TestANodeIsNotToldThatItLacksWhatItsRowsHold(t *testing.T) {
	t.Parallel()
	const holds, lacks, part, untold = "holds it", "lacks it", "lacks it and has some of what goes with it", "nobody can tell"
	for name, tc := range map[string]struct {
		aReads, bReads           int // of the three rooms that the log loses
		adopts, forgets, another bool
		barrier                  bool // b's last one was a read's barrier, after its rooms
		want                     string
	}{
		"it read two records further":       {aReads: 3, bReads: 1, want: holds},
		"it read one further":               {aReads: 3, bReads: 2, want: holds},
		"it read just as far":               {aReads: 3, bReads: 3, want: holds},
		"it read one less":                  {aReads: 2, bReads: 3, want: part},
		"it read further, by a snapshot":    {adopts: true, bReads: 2, want: holds},
		"it read further, of another line":  {another: true, bReads: 1, want: lacks},
		"it read further, past a barrier":   {aReads: 3, bReads: 2, barrier: true, want: untold},
		"it read further, and has no names": {aReads: 3, bReads: 2, forgets: true, want: untold},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t, "d")
			d := w.nodes[3]
			a.opensRoom(1)
			for _, n := range w.nodes {
				n.sync()
			}
			keep := len(w.log.recs)
			for i := 1; i <= 3; i++ {
				c.opensRoom(1 + i)
				c.sync()
				if i <= tc.aReads {
					a.sync()
				}
				if i <= tc.bReads {
					b.sync()
				}
				if i == tc.bReads && tc.barrier {
					b.readsAtTheEnd()
				}
			}
			if tc.adopts {
				a.adopts(c)
				a.sync()
			}
			cp, _ := b.checkpoint(t.Context())
			lost := statelog.HeldRecord{Generation: cp.At.Generation, Seq: cp.At.Seq, StoredAt: cp.StoredAt, StreamCreatedAt: cp.KeyedTo}
			w.goesAway(c)
			w.restored(keep)
			if tc.another { // a goes on from there, in the places of what b had read
				a.build()
				a.opensRoom(5)
				a.opensRoom(6)
				a.sync()
				w.restored(keep)
			}
			if tc.forgets {
				a.build()
				a.forgets(uint64(keep + 3)) // its newest name stays
				_, err := a.runner.PurgeOps(t.Context(), time.Now().AddDate(1, 0, 0))
				w.must(err)
			}
			w.onlyRuns("b", "d")
			b.build()
			d.build()
			if said, _, done := b.goesOnAnyhow(); !done {
				w.fails("b doesn't open generation 1: %s", said)
			}
			d.adoptsFrom("b")
			w.onlyRuns("a")
			a.build()
			had := a.rooms()
			said, plan, done := a.goesOnAnyhow()
			if !done || !slices.Equal(a.rooms(), had) {
				w.fails("a goes on %v with %q, want it with the %q that it had: %s", done, a.rooms(), had, said)
			}
			_, named, _ := strings.Cut(said, lost.String()+", which ")
			if named, _, _ = strings.Cut(named, " may still hold"); strings.Contains(named, `"a"`) {
				w.fails("a is named among the others that may hold %s: %s", lost, said)
			}
			says := map[string]bool{
				lacks:  strings.Contains(said, voidSaid),
				part:   strings.Contains(said, "though these rows may have some of it"),
				untold: strings.Contains(said, "Nobody can tell any more whether this node's rows hold "),
			}
			if says[lacks] != (tc.want == lacks || tc.want == part) || says[untold] != (tc.want == untold) || tc.want == part && !says[part] ||
				strings.Contains(said, "opened over more than the log") != (tc.want != holds) {
				w.fails("a, of which %s, is told %s", tc.want, said)
			}
			if tc.want == holds {
				if len(plan.Lost) > 0 {
					w.fails("a goes on with rows that hold %s, and its answer gives up %s", lost, plan.Lost)
				}
				return
			}
			if len(plan.Lost) != 1 || !holdsRecord(plan.Lost, lost) || plan.Lost[0].Opened != 1 || !plan.Lost[0].Asked ||
				plan.Lost[0].Untold != (tc.want == untold) {
				w.fails("a, of which %s, goes on without %+v, want %s that generation 1 was opened over", tc.want, plan.Lost, lost)
			}
		})
	}
}

// WITH THE REGISTER UNREAD NOBODY CAN SAY WHO HOLDS IT, so it's asked about, and no answer says that only evicted nodes may: that one
// node is evicted says nothing of another. Where who opened the generation is evicted, a goes on over that one, and the force flag
// accepts what it was opened over: the refusal that asks for it names the record.
//
// Mutations: take nobody in the register for nobody who counts; say who may still hold it; ask for the force flag without the record;
// ask for the discard flag without the force flag.
func TestALostRecordIsAskedAboutWhereTheRegisterCannotBeRead(t *testing.T) {
	t.Parallel()
	for name, out := range map[string][]string{"nobody is evicted": nil, "who opened it is": {"b"}, "everybody who had it is": {"b", "d"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t, "d")
			d := w.nodes[3]
			w.goesAway(c)
			a.opensRoom(1)
			for _, n := range w.nodes {
				n.sync()
			}
			keep := len(w.log.recs)
			if len(out) == 0 {
				a.opensRoom(5) // a tail of its own, so that it may go past the others
				a.sync()
				w.restored(keep)
				b.build()
				d.build()
			}
			b.opensRoom(2)
			b.sync()
			cp, _ := b.checkpoint(t.Context())
			lost := statelog.HeldRecord{Generation: cp.At.Generation, Seq: cp.At.Seq, StoredAt: cp.StoredAt, StreamCreatedAt: cp.KeyedTo}
			w.restored(keep)
			w.onlyRuns("b", "d")
			if said, _, done := b.goesOnAnyhow(); !done {
				w.fails("b doesn't open generation 1: %s", said)
			}
			d.adoptsFrom("b")
			w.onlyRuns("a")
			a.build()
			for _, node := range out {
				a.takes(node, false)
			}
			w.unread = true
			if len(out) > 0 {
				_, err := a.reanchorsAs(false, false, false)
				if err == nil || !strings.Contains(err.Error(), "had read up to "+lost.String()+", which this log doesn't hold") ||
					!strings.Contains(err.Error(), "with the force flag") {
					w.fails("a is told %v, want it asked for the force flag by the name of %s", err, lost)
				}
				plan, err := a.reanchorsAs(true, false, false)
				if err != nil || plan.Case != statelog.ReanchorReplaced || len(plan.Lost) != 1 || !holdsRecord(plan.Lost, lost) || !plan.Lost[0].Asked {
					w.fails("a goes on as %s without %+v (%v), want %s, which it was asked about", plan.Case, plan.Lost, err, lost)
				}
				return
			}
			_, err := a.reanchorsAs(false, false, false)
			for _, says := range []string{"re-run with the discard flag", voidSaid + lost.String(), "give the force flag as well"} {
				if err == nil || !strings.Contains(err.Error(), says) {
					w.fails("the first answer doesn't say %q, so a second flag comes as news: %v", says, err)
				}
			}
			_, err = a.reanchorsAs(true, false, false)
			if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(err.Error(), voidSaid+lost.String()+". ") ||
				!strings.Contains(err.Error(), "so nobody can say which node may still hold that") {
				w.fails("a is told %v, want it asked about %s, and that nobody can say who holds it", err, lost)
			}
			plan, err := a.reanchorsAs(true, false, true)
			if err != nil || len(plan.Lost) != 1 || !holdsRecord(plan.Lost, lost) || !plan.Lost[0].Asked {
				w.fails("a goes on without %+v (%v), want %s, which it was asked about", plan.Lost, err, lost)
			}
		})
	}
}

// WHO OPENED A GENERATION HAD WHAT IT WAS OPENED OVER, as its record shows, also where a register restored from a copy has no row of it
// or one from before, and so had who opened a later one over those rows. Evicted, it's no question.
//
// Mutations: go by the register alone; go by a row whatever its node opened since; ask whoever it was; go by who opened that very
// generation.
func TestWhoOpenedAGenerationMayHoldWhatItWasOpenedOver(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ evicted, older bool }{
		"no row":                         {},
		"no row, and it's evicted":       {evicted: true},
		"an older row":                   {older: true},
		"an older row, and it's evicted": {evicted: true, older: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t, "d")
			d := w.nodes[3]
			w.goesAway(c)
			a.opensRoom(1)
			for _, n := range w.nodes {
				n.sync()
			}
			keep, before := len(w.log.recs), w.register["b"]
			w.goesAway(d)
			if !tc.evicted {
				a.opensRoom(5) // a tail of its own, so that it may go past b
				a.sync()
				w.restored(keep)
				b.build()
			}
			b.opensRoom(2)
			b.sync()
			cp, _ := b.checkpoint(t.Context())
			lost := statelog.HeldRecord{Generation: cp.At.Generation, Seq: cp.At.Seq, StoredAt: cp.StoredAt, StreamCreatedAt: cp.KeyedTo}
			w.restored(keep)
			w.onlyRuns("b")
			if said, _, done := b.goesOnAnyhow(); !done {
				w.fails("b doesn't open generation 1: %s", said)
			}
			w.onlyRuns("a")
			a.build()
			if delete(w.register, "b"); tc.older {
				w.register["b"] = before
			}
			if tc.evicted {
				a.takes("b", false)
			}
			said, plan, done := a.goesOnAnyhow()
			if !done || len(plan.Lost) != 1 || !holdsRecord(plan.Lost, lost) || plan.Lost[0].Asked == tc.evicted {
				w.fails("a goes on %v without %+v, want %s, asked about %v: %s", done, plan.Lost, lost, !tc.evicted, said)
			}
			if names := strings.Contains(said, lost.String()+`, which "b" may still hold`); names == tc.evicted {
				w.fails("a is told that b may still hold %s: %v, want %v: %s", lost, names, !tc.evicted, said)
			}
		})
	}
}

// AN EVICTED HOLDER THAT ONLY THE LOG SHOWS IS NAMED ITS WAY TOO. b went on in generation 1, which was opened over room-2, and generation 2
// brought its eviction along, which doesn't show whether it came before that loss. The register has no row of b. Its readmission lands
// while the log holds its beginning. Where a trim took that nobody knows whether b lacks what is gone: it has to start first, which
// writes its row, and is then named the way of any other evicted holder. ONE WHOSE ROW SAYS THAT ITS DATABASE IS DAMAGED isn't sent to
// start for that, since its row would say the same: nothing goes on from its rows, and it's told so.
//
// Mutations: ask about it and name no way; take a node without a row for one whose rows can't go on; take a damaged row for none.
func TestAnEvictedHolderWithoutARowIsNamedItsWay(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ trimmed, damaged bool }{
		"on a whole log":                         {},
		"on a trimmed one":                       {trimmed: true},
		"on a whole log, and its row is damaged": {damaged: true},
		"on a trimmed one, and it is too":        {trimmed: true, damaged: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			trimmed := tc.trimmed
			w, a, b, c := fleetOf(t, "d")
			d := w.nodes[3]
			w.goesAway(c)
			a.opensRoom(1)
			for _, n := range w.nodes {
				n.sync()
			}
			keep := len(w.log.recs)
			a.opensRoom(5) // a tail of its own
			a.sync()
			w.restored(keep)
			w.onlyRuns("b", "d")
			d.build()
			b.build()
			d.opensRoom(2)
			d.sync()
			opens := func() {
				w.onlyRuns("d")
				d.build()
				if said, _, done := d.goesOnAnyhow(); !done {
					w.fails("d opens no generation: %s", said)
				}
			}
			w.restored(keep)
			opens()
			w.onlyRuns("b", "d")
			b.build()
			b.adoptsFrom("d")
			b.opensRoom(3)
			b.sync()
			d.sync()
			d.takes("b", false)
			d.sync()
			w.restored(len(w.log.recs) - 1)
			opens()
			w.onlyRuns("a")
			a.build()
			const uncovered, readmitted = `"b" is evicted, but nothing shows that this covers all it has read`, "retention readmit b -confirm b"
			if tc.damaged {
				w.damages(b)
			} else {
				delete(w.register, "b")
			}
			if trimmed {
				w.trimmedTo(2)
			}
			said := a.asksUnflagged()
			a.says(said, voidSaid, uncovered)
			if tc.damaged {
				a.says(said, "It can't go on from its rows: ", "as its database is damaged there")
				if err := d.readmitsAsTold(b); err == nil || strings.Contains(said, readmitted) || strings.Contains(said, "ask here again once") {
					w.fails("b is readmitted over a damaged row (%v), or a is told to, or to ask again: %s", err, said)
				}
				return
			}
			if trimmed {
				a.says(said, "Whether it can go on from its rows isn't known", "Start it if it doesn't run, and ask here again")
				if err := d.readmitsAsTold(b); err == nil || strings.Contains(said, readmitted) {
					w.fails("b is readmitted without a row (%v), or a is told to: %s", err, said)
				}
				w.onlyRuns("a", "b")
				b.build()
				b.sync()
				said = a.asksUnflagged()
				a.says(said, uncovered)
			}
			a.says(said, readmitted)
			w.onlyRuns("b", "d")
			if err := d.readmitsAsTold(b); err != nil {
				w.fails("b isn't readmitted, where a sent the operator: %v", err)
			}
			b.build()
			b.beat(true, w.runs)
			if out, err := a.evictedOn(t.Context(), "b"); err != nil || out["b"] || !slices.Contains(b.rooms(), "room-2") {
				w.fails("b is evicted %v (%v) with %v, want it counted again with the room", out, err, b.rooms())
			}
		})
	}
}

// WHERE NOTHING IS RE-ANCHORED NOTHING GOES VOID: the log still holds all that a's rows are missing, so its reanchor is refused for that,
// whatever b's generation was opened over, and that answer asks about no record.
//
// Mutation: list what goes void whatever the verb answers.
func TestARefusedReanchorVoidsNothing(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	w.goesAway(c)
	a.opensRoom(1)
	a.sync()
	b.sync()
	keep := len(w.log.recs)
	b.opensRoom(2)
	b.sync()
	w.restored(keep)
	w.onlyRuns("b")
	b.build()
	if said, _, done := b.goesOnAnyhow(); !done {
		w.fails("b doesn't open generation 1: %s", said)
	}
	w.onlyRuns("a")
	a.build()
	in, err := a.inputs(t.Context())
	w.must(err)
	if _, _, refused := in.Case(); refused == nil || len(in.Kept) == 0 {
		w.fails("a's reanchor is refused by its case: %v, and %d records are only in rows, want both", refused, len(in.Kept))
	}
	if said := a.asksUnflagged(); len(in.Voids) > 0 || said == "" || strings.Contains(said, voidSaid) {
		w.fails("a's reanchor is refused, and %v goes void by it: %s", in.Voids, said)
	}
}

// NOR WHERE THE LOG IS SERVED: a's database was replaced by an empty one, and so is that of e, which runs and lost nothing. a's reanchor
// only answers what its rows had read, and no record becomes void by it, whatever b's generation was opened over.
//
// Mutation: list what goes void on a served log too.
func TestAReanchorOfAServedLogVoidsNothing(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	w.asksItself()
	up := map[string]bool{"a": true, "b": true, "c": true}
	beats := func(nodes ...*fleetNode) {
		for range 2 {
			for _, n := range nodes {
				n.beat(false, up)
			}
		}
	}
	w.runs = up
	a.opensRoom(1)
	beats(a, b, c)
	keep := len(w.log.recs)
	b.opensRoom(2)
	beats(a, b)
	w.restored(keep)
	w.onlyRuns("b")
	b.build()
	if said, _, done := b.goesOnAnyhow(); !done {
		w.fails("b doesn't open generation 1: %s", said)
	}
	c.build()
	c.takes("b", false)
	w.goesAway(c)
	w.onlyRuns("a", "e")
	w.join("e")
	delete(w.register, "c")
	a.build()
	a.replaced(nil)
	a.judgeRead()
	in, err := a.inputs(t.Context())
	w.must(err)
	if which, _, refused := in.Case(); refused != nil || which != statelog.ReanchorServed || len(in.Kept) == 0 {
		w.fails("a's reanchor is %s (%v), and %d records are only in rows, want a served log and one of those", which, refused, len(in.Kept))
	}
	if len(in.Voids) > 0 {
		w.fails("a's reanchor of a log that e serves lists %v as void", in.Voids)
	}
}

// The later one: b opened generation 1, d took its rows and opened generation 2, and the register has neither, or both from before.
func TestWhoOpenedALaterGenerationMayHoldItToo(t *testing.T) {
	t.Parallel()
	for name, older := range map[string]bool{"no rows": false, "older rows": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			openedALaterOne(t, older)
		})
	}
}

func openedALaterOne(t *testing.T, older bool) {
	t.Helper()
	w, a, b, c := fleetOf(t, "d")
	d := w.nodes[3]
	w.goesAway(c)
	a.opensRoom(1)
	for _, n := range w.nodes {
		n.sync()
	}
	keep, before := len(w.log.recs), maps.Clone(w.register)
	a.opensRoom(5) // a tail of its own, so that it may go past the others
	a.sync()
	w.restored(keep)
	b.build()
	d.build()
	b.opensRoom(2)
	b.sync()
	cp, _ := b.checkpoint(t.Context())
	lost := statelog.HeldRecord{Generation: cp.At.Generation, Seq: cp.At.Seq, StoredAt: cp.StoredAt, StreamCreatedAt: cp.KeyedTo}
	w.restored(keep)
	w.onlyRuns("b", "d")
	if said, _, done := b.goesOnAnyhow(); !done {
		w.fails("b doesn't open generation 1: %s", said)
	}
	d.adoptsFrom("b")
	d.opensRoom(6)
	d.sync()
	w.restored(keep + 1) // the record of generation 1 stays
	w.onlyRuns("d")
	d.build()
	if said, _, done := d.goesOnAnyhow(); !done {
		w.fails("d doesn't open generation 2: %s", said)
	}
	w.onlyRuns("a")
	a.build()
	for _, opener := range []string{"b", "d"} {
		if delete(w.register, opener); older {
			w.register[opener] = before[opener]
		}
	}
	said, plan, done := a.goesOnAnyhow()
	_, holders, _ := strings.Cut(said, lost.String()+", which ")
	holders, _, _ = strings.Cut(holders, " may still hold")
	if !done || !holdsRecord(plan.Lost, lost) || !strings.Contains(holders, `"b"`) || !strings.Contains(holders, `"d"`) {
		w.fails("a goes on %v without %+v, want it told that b and d may still hold %s: %s", done, plan.Lost, lost, said)
	}
}

// WHILE THE LEASE STANDS OF A NODE THAT DIED BEHIND THE RECORD IT OPENED A GENERATION WITH, no flag goes past it, though its row is from
// before that and it isn't asked about by the record yet: it counts as one that runs. Once the lease has ended it's asked about.
//
// Mutation: let the flags past a node that runs.
func TestNothingGoesVoidBesideAnOpenerWhoseLeaseStillStands(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	w.goesAway(c)
	a.opensRoom(1)
	a.sync()
	b.sync()
	keep, before := len(w.log.recs), w.register["b"]
	a.opensRoom(5) // a tail of its own, so that it may go past b
	a.sync()
	w.restored(keep)
	b.build()
	b.opensRoom(2)
	b.sync()
	cp, _ := b.checkpoint(t.Context())
	lost := statelog.HeldRecord{Generation: cp.At.Generation, Seq: cp.At.Seq, StoredAt: cp.StoredAt, StreamCreatedAt: cp.KeyedTo}
	w.restored(keep)
	w.onlyRuns("b")
	b.build()
	if err := b.reanchorsUntil(true, true); !errors.Is(err, errDied) {
		w.fails("b's re-anchor didn't stop behind its record: %v", err)
	}
	a.build()
	w.register["b"] = before
	w.onlyRuns("a", "b")
	for _, flags := range [][2]bool{{false, false}, {true, false}, {false, true}, {true, true}} {
		plan, err := a.reanchorsAs(flags[0], false, flags[1])
		if err == nil {
			w.fails("a goes past b, whose lease stands, with force %v and discard %v, and gives up %+v", flags[0], flags[1], plan.Lost)
		}
		w.say("beside b, whose lease stands, force %v, discard %v: %v", flags[0], flags[1], err)
	}
	w.onlyRuns("a")
	said, plan, done := a.goesOnAnyhow()
	if !done || !holdsRecord(plan.Lost, lost) || !strings.Contains(said, lost.String()+`, which "b" may still hold`) {
		w.fails("a goes on %v without %+v, want it asked about %s, which b may still hold: %s", done, plan.Lost, lost, said)
	}
}

// WHO ONLY WROTE THERE STOOD THERE TOO: d took the rows of b, which opened generation 1, and wrote in it, and the register has d from before
// or not at all. With b evicted d alone may still hold what that was opened over. It opened nothing, so nobody is refused for it where it
// runs: it's asked about there too, AND NOT SAID TO HOLD IT FOR SURE, since its database can be a new one.
//
// Mutations: go by who opened a generation alone; leave out one that runs; say for sure that it holds more.
func TestWhoWroteInAGenerationMayHoldWhatItWasOpenedOver(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ older, runs, empty bool }{
		"no row": {}, "an older row": {older: true}, "an older row, and it runs": {older: true, runs: true},
		"no row, and it runs with a new database": {runs: true, empty: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t, "d")
			d := w.nodes[3]
			w.goesAway(c)
			a.opensRoom(1)
			for _, n := range w.nodes {
				n.sync()
			}
			keep, before := len(w.log.recs), w.register["d"]
			b.opensRoom(2)
			b.sync()
			cp, _ := b.checkpoint(t.Context())
			lost := statelog.HeldRecord{Generation: cp.At.Generation, Seq: cp.At.Seq, StoredAt: cp.StoredAt, StreamCreatedAt: cp.KeyedTo}
			w.restored(keep)
			w.onlyRuns("b", "d")
			b.build()
			d.build()
			if said, _, done := b.goesOnAnyhow(); !done {
				w.fails("b doesn't open generation 1: %s", said)
			}
			d.adoptsFrom("b")
			d.opensRoom(6)
			d.sync()
			w.onlyRuns("a")
			a.build()
			if tc.empty {
				d.replaced(nil)
			}
			if delete(w.register, "d"); tc.older {
				w.register["d"] = before
			}
			a.takes("b", false)
			if tc.runs {
				w.onlyRuns("a", "d")
			}
			if tc.empty { // its heartbeats add nothing
				d.build()
				d.sync()
				if d.publish(); len(d.rooms()) > 0 {
					w.fails("d holds %q, want it to come up with nothing", d.rooms())
				}
			}
			said, plan, done := a.goesOnAnyhow()
			_, holders, _ := strings.Cut(said, lost.String()+", which ")
			holders, _, _ = strings.Cut(holders, " may still hold")
			if !done || !holdsRecord(plan.Lost, lost) || !plan.Lost[0].Asked || !strings.Contains(holders, `"d"`) {
				w.fails("a goes on %v without %+v, want it asked about %s, which d may still hold: %s", done, plan.Lost, lost, said)
			}
			if tc.runs {
				a.says(said, `"d" runs, and by the log it may hold more than its row`, "If the answer is still this one, its row won't say more")
			}
		})
	}
}

// WHERE IT GOES ON IN THE OPEN GENERATION its rows are asked the same of what that was opened over: an answer that they lack it is
// only for rows that show so. a took b's rows and wrote in b's generation, and then an older copy of its database is put back, from
// before the loss: it read past the barrier that b ended on, or ended before that.
//
// Mutations: say of each that they lack it; say of each that nobody can tell.
func TestTheOpenGenerationsReadingIsUntoldWhereTheRowsCannotTell(t *testing.T) {
	t.Parallel()
	for _, past := range []bool{true, false} {
		t.Run(fmt.Sprintf("past it %v", past), func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t)
			a.opensRoom(1)
			for _, n := range w.nodes {
				n.sync()
			}
			keep := len(w.log.recs)
			var kept *fleetNode
			if !past {
				kept = a.copied()
			}
			c.opensRoom(2)
			b.sync()
			b.readsAtTheEnd()
			c.opensRoom(3)
			if a.sync(); past {
				kept = a.copied()
			}
			w.goesAway(c)
			w.restored(keep)
			w.onlyRuns("b")
			b.build()
			if said, _, done := b.goesOnAnyhow(); !done {
				w.fails("b doesn't open generation 1: %s", said)
			}
			w.onlyRuns("a", "b")
			a.adoptsFrom("b")
			a.opensRoom(4)
			a.sync()
			w.onlyRuns("a")
			a.replaced(kept)
			if a.sync(); !past { // only rows that the log goes on from can evict b, which would come first otherwise
				a.takes("b", false)
			}
			said, plan, done := a.goesOnAnyhow()
			if !done || plan.Case != statelog.ReanchorReplaced || len(plan.Lost) != 1 || plan.Lost[0].Untold != past {
				w.fails("a goes on %v as %s without %+v, want one reading, untold %v: %s", done, plan.Case, plan.Lost, past, said)
			}
		})
	}
}

// HOW MANY GO IS NOT HOW MANY THESE ROWS LACK. The log lost its end twice, so what goes is counted back to where it parted from the
// rows that held it, and a had read some of that, also where the record itself is of a later generation than a ever stood in. The
// answer says so of each. Of rows that had read nothing the log lost it doesn't.
//
// Mutations: say it only where this node's rows may hold the record; say it of any rows.
func TestHowManyGoIsNotHowManyTheseRowsLack(t *testing.T) {
	t.Parallel()
	for reads, records := range map[int]int{0: 2, 2: 2, 3: 1} { // of the three rooms, and how many records a is told of
		t.Run(strconv.Itoa(reads), func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t, "d")
			d := w.nodes[3]
			a.opensRoom(1)
			for _, n := range w.nodes {
				n.sync()
			}
			keep := len(w.log.recs)
			for i := 1; i <= 3; i++ {
				c.opensRoom(1 + i)
				c.sync()
				b.sync()
				if i <= reads {
					a.sync()
				}
			}
			w.goesAway(c)
			w.onlyRuns("b", "d")
			for _, still := range []int{keep + 2, keep} {
				w.restored(still)
				b.build()
				d.build()
				if said, _, done := b.goesOnAnyhow(); !done {
					w.fails("b doesn't go on over %d records: %s", still, said)
				}
				if still > keep {
					b.opensRoom(5)
					b.sync()
				}
			}
			d.adoptsFrom("b")
			w.onlyRuns("a")
			a.build()
			if reads == 0 { // it goes past nobody who counts, but for one that may
				a.takes("b", false)
				w.damaged = []string{"d"}
			}
			said, plan, done := a.goesOnAnyhow()
			if !done || len(plan.Lost) != records {
				w.fails("a goes on %v without %+v, want it asked about %d: %s", done, plan.Lost, records, said)
			}
			_, lacks, _ := strings.Cut(said, voidSaid)
			lacks, _, _ = strings.Cut(lacks, ". Whoever takes")
			some := records
			if reads == 0 {
				some = 0
			}
			if many, hedged := strings.Count(lacks, "at least "), strings.Count(lacks, "these rows may have some of it"); many != records || hedged != some {
				w.fails("a, which read %d, is told of %d with more than one record, %d of them as some of what it may have, want %d and %d: %s",
					reads, many, hedged, records, some, lacks)
			}
		})
	}
}

// WHAT ITS ROWS CAME THROUGH COUNTS AS WELL. a re-anchored with two of the three rooms that the log lost, so its rows end on a record
// that the log holds. b goes past that with all three and loses what it wrote then, so generation 3 was opened over a record of
// generation 2, which a never stood in. What goes with that is counted from below all three, and a still has two of them.
//
// Mutation: go by the last record of these rows alone.
func TestRowsThatCameThroughALossMayHaveSomeOfWhatGoes(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t, "d")
	d := w.nodes[3]
	a.opensRoom(1)
	for _, n := range w.nodes {
		n.sync()
	}
	keep := len(w.log.recs)
	for i := 1; i <= 3; i++ {
		c.opensRoom(1 + i)
		c.sync()
		b.sync()
		if i <= 2 {
			a.sync()
		}
	}
	w.goesAway(c)
	w.restored(keep)
	goesOn := func(n *fleetNode) {
		w.onlyRuns(n.id)
		n.build()
		if said, _, done := n.goesOnAnyhow(); !done {
			w.fails("%s doesn't go on with what it read: %s", n.id, said)
		}
	}
	goesOn(a)
	opened := len(w.log.recs) // the record of a's generation stays
	goesOn(b)
	b.opensRoom(5)
	b.sync()
	w.restored(opened)
	goesOn(b)
	w.onlyRuns("b", "d")
	d.build()
	d.adoptsFrom("b")
	w.onlyRuns("a")
	a.build()
	a.takes("b", false)
	w.damaged = []string{"d"}
	said, plan, done := a.goesOnAnyhow()
	_, lacks, _ := strings.Cut(said, voidSaid)
	lacks, _, _ = strings.Cut(lacks, "; ")
	if !done || len(plan.Lost) != 2 || plan.Lost[0].Opened != 3 || !strings.Contains(lacks, " of generation 2") ||
		!strings.Contains(lacks, "though these rows may have some of it") {
		w.fails("a goes on %v without %+v, want what generation 3 was opened over, with which goes some that it has: %s", done, plan.Lost, said)
	}
}

// WHO HAS TO STOP IS NAMED WITH ALL THAT GOES BY GOING PAST THEM. a took b's generation and wrote in it, d opened the next one over room-7,
// which the log lost, and b took that. An older copy of a's database with a tail of its own is put back, so the force flag takes it on
// in b's generation: the answer that says so names room-7's record too, and the discard flag that it takes.
//
// Mutation: say there only who has to stop.
func TestWhoHasToStopIsNamedWithWhatGoesVoid(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t, "d")
	d := w.nodes[3]
	w.goesAway(c)
	a.opensRoom(1)
	for _, n := range w.nodes {
		n.sync()
	}
	keep := len(w.log.recs)
	a.opensRoom(5)
	a.sync()
	older := a.copied()
	goesOn := func(n *fleetNode, still int) {
		w.restored(still)
		w.onlyRuns(n.id)
		n.build()
		if said, _, done := n.goesOnAnyhow(); !done {
			w.fails("%s doesn't go on over %d records: %s", n.id, still, said)
		}
	}
	w.restored(keep)
	b.build()
	d.build()
	b.opensRoom(2)
	b.sync()
	goesOn(b, keep)
	w.onlyRuns("a", "b", "d")
	a.build()
	d.adoptsFrom("b")
	a.adoptsFrom("b")
	a.opensRoom(6)
	for _, n := range w.nodes {
		n.sync()
	}
	still := len(w.log.recs)
	d.opensRoom(7)
	d.sync()
	cp, _ := d.checkpoint(t.Context())
	lost := statelog.HeldRecord{Generation: cp.At.Generation, Seq: cp.At.Seq, StoredAt: cp.StoredAt, StreamCreatedAt: cp.KeyedTo}
	goesOn(d, still)
	w.onlyRuns("b", "d")
	b.build()
	b.adoptsFrom("d")
	d.opensRoom(8)
	d.sync()
	b.sync()
	b.opensRoom(3)
	b.sync()
	w.onlyRuns("a")
	a.replaced(older)
	a.build()
	a.sync()
	a.says(a.asksUnflagged(), `stop "b" and "d" and re-run with the force flag`, lost.String(), "Otherwise give the discard flag as well")
	said, plan, done := a.goesOnAnyhow()
	if !done || !holdsRecord(plan.Lost, lost) {
		w.fails("a goes on %v without %+v, want %s among it: %s", done, plan.Lost, lost, said)
	}
}

// NOR IS IT SOME OF WHAT GOES WHERE THESE ROWS HAD READ NONE OF THAT. a took b's rows of generation 1 and so came through the loss that
// this was opened over, all of generation 0. The next one was opened over two records that b wrote after that, and a read neither.
//
// Mutation: say it of each record once these rows came through any loss.
func TestAnEarlierLossIsNoneOfWhatGoesWithALaterRecord(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t, "d")
	a.opensRoom(1)
	for _, n := range w.nodes {
		n.sync()
	}
	keep := len(w.log.recs)
	for i := 2; i <= 4; i++ {
		c.opensRoom(i)
		c.sync()
	}
	b.sync()
	w.goesAway(c)
	goesOn := func(still int) {
		w.restored(still)
		w.onlyRuns("b")
		b.build()
		if said, _, done := b.goesOnAnyhow(); !done {
			w.fails("b doesn't go on over %d records: %s", still, said)
		}
	}
	goesOn(keep)
	opened := len(w.log.recs)
	w.onlyRuns("a", "b")
	a.build()
	a.adoptsFrom("b")
	a.sync()
	b.opensRoom(5)
	b.opensRoom(6)
	b.sync()
	goesOn(opened)
	w.onlyRuns("a")
	a.build()
	a.takes("b", false)
	w.damaged = []string{"d"}
	said, plan, done := a.goesOnAnyhow()
	_, lacks, _ := strings.Cut(said, voidSaid)
	lacks, _, _ = strings.Cut(lacks, ". Whoever takes")
	if !done || len(plan.Lost) != 1 || plan.Lost[0].Opened != 2 || !strings.Contains(lacks, "2 records up to ") ||
		strings.Contains(lacks, "these rows may have some of it") {
		w.fails("a goes on %v without %+v, want it told that it lacks both records of generation 1: %s", done, plan.Lost, said)
	}
}

// NOT WHAT THE NODE'S OWN GENERATION WAS OPENED OVER: d stands in generation 1 and goes past the second alone, so it's told what that
// one was opened over. Of the first it can't tell by itself any more: that was opened over a read's barrier, which leaves no trace in
// its rows, and a trim took the record that says so. It would be asked about something that its generation holds.
//
// Mutation: name what each generation was opened over, also one that the reanchor doesn't go past.
func TestWhatTheNodesOwnGenerationWasOpenedOverIsNotLost(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t, "d")
	d := w.nodes[3]
	a.opensRoom(1)
	for _, n := range w.nodes {
		n.sync()
	}
	w.goesAway(a)
	w.goesAway(c)
	w.onlyRuns("b", "d")
	opens := func(over func(), adopts bool) (lost statelog.HeldRecord) {
		keep := len(w.log.recs)
		over()
		cp, _ := b.checkpoint(t.Context())
		w.restored(keep)
		b.build()
		if said, _, done := b.goesOnAnyhow(); !done {
			w.fails("b doesn't open the next generation: %s", said)
		}
		if adopts {
			d.build()
			d.adoptsFrom("b")
		}
		return statelog.HeldRecord{Generation: cp.At.Generation, Seq: cp.At.Seq, StoredAt: cp.StoredAt, StreamCreatedAt: cp.KeyedTo}
	}
	first := opens(func() { b.opensRoom(2); b.readsAtTheEnd() }, true)
	d.sync()
	second := opens(func() { b.opensRoom(3); b.sync() }, false)
	w.trimmedTo(uint64(len(w.log.recs)))
	w.onlyRuns("d")
	d.build()
	d.takes("b", false)
	said, plan, done := d.goesOnAnyhow()
	if at := d.stands().gen; !done || at != 3 || strings.Contains(said, first.String()) {
		w.fails("d goes on %v to generation %d, want 3, with no word of %s: %s", done, at, first, said)
	}
	if len(plan.Lost) != 1 || !holdsRecord(plan.Lost, second) {
		w.fails("d goes on without %+v, want %s alone, and not %s", plan.Lost, second, first)
	}
}

// NOTHING IS LOST TWICE, NOR WHAT THE LOG STILL HAS. d goes past three generations: b opened the first over room-2, which the log lost,
// and the second over room-4, which it lost too. a left the second one and was told of that then, and opened the third over room-3,
// which the log still has. So room-2 alone is named to d.
//
// Mutations: name what the log has; go by the generation that was left.
func TestWhatTheLogHasOrWasGivenUpBeforeIsNotLostWithAGeneration(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t, "d")
	d := w.nodes[3]
	w.goesAway(c)
	a.opensRoom(1)
	for _, n := range w.nodes {
		n.sync()
	}
	opens := func(room int) (over statelog.HeldRecord) {
		keep := len(w.log.recs)
		b.opensRoom(room)
		b.sync()
		cp, _ := b.checkpoint(t.Context())
		w.restored(keep)
		b.goesOn(false)
		return statelog.HeldRecord{Generation: cp.At.Generation, Seq: cp.At.Seq, StoredAt: cp.StoredAt, StreamCreatedAt: cp.KeyedTo}
	}
	first := opens(2)
	a.adoptsFrom("b")
	b.opensRoom(3)
	b.sync()
	a.sync()
	second := opens(4)
	w.onlyRuns("a")
	a.takes("b", false)
	if plan := a.goesOnUnasked(); a.stands().gen != 3 || len(plan.Lost) != 1 || !holdsRecord(plan.Lost, second) {
		w.fails("a stands at %+v and goes on without %s, want generation 3 and %s", a.stands(), plan.Lost, second)
	}
	w.onlyRuns("d")
	d.takes("a", false)
	d.takes("b", false)
	if plan := d.goesOnUnasked(); len(plan.Lost) != 1 || !holdsRecord(plan.Lost, first) {
		w.fails("d goes on without %s, want %s alone", plan.Lost, first)
	}
}

// TWO NODES TAKEN BACK BY THE FLAG, ONE AFTER THE OTHER: the first is asked about what the log's generation was opened over, and the
// second about what the first one's rows were kept for. NOT ABOUT WHAT THE FIRST ONE GAVE UP: its generation left that one, so
// nobody's rows go on with it, whatever this node does.
//
// Mutation: ask about what a generation that was left already was opened over.
func TestTheSecondNodeTakenBackIsAskedAboutWhatTheFirstOneKept(t *testing.T) {
	t.Parallel()
	for name, before := range map[string]bool{"evicted before the reanchor": true, "evicted after it": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t, "d")
			d := w.nodes[3]
			a.opensRoom(1)
			for _, n := range w.nodes {
				n.sync()
			}
			keep, held := len(w.log.recs), map[*fleetNode]statelog.HeldRecord{}
			for i, n := range []*fleetNode{a, c, b} {
				n.build()
				n.opensRoom([]int{2, 6, 7}[i])
				n.sync()
				cp, _ := n.checkpoint(t.Context())
				held[n] = statelog.HeldRecord{Generation: cp.At.Generation, Seq: cp.At.Seq, StoredAt: cp.StoredAt, StreamCreatedAt: cp.KeyedTo}
				w.restored(keep)
			}
			for _, n := range w.nodes {
				n.build()
				n.sync()
			}
			evict := func(by *fleetNode) {
				by.takes("a", false)
				by.takes("c", false)
			}
			if before {
				w.onlyRuns("d")
				evict(d)
			}
			w.onlyRuns("b", "d")
			if said, _, done := b.goesOnAnyhow(); !done {
				w.fails("b doesn't go on: %s", said)
			}
			b.opensRoom(4)
			b.sync()
			if !before {
				evict(b)
			}
			d.adoptsFrom("b")
			b.takesAnyhow("a")
			w.onlyRuns("a")
			a.sync()
			said, plan, done := a.goesOnAnyhow()
			if !done || !strings.Contains(said, held[b].String()) || !holdsRecord(plan.Lost, held[b]) || holdsRecord(plan.Lost, held[a]) {
				w.fails("a goes on %v without %s, want %s among it and not %s: %s", done, plan.Lost, held[b], held[a], said)
			}
			w.onlyRuns("a", "b")
			b.adoptsFrom("a")
			w.holdsRooms(b, 1, 2)
			a.takesAnyhow("c")
			w.onlyRuns("c")
			c.sync()
			said, plan, done = c.goesOnAnyhow()
			if !done || !strings.Contains(said, held[a].String()) || !holdsRecord(plan.Lost, held[a]) {
				w.fails("c goes on %v without %s, want %s of a among it: %s", done, plan.Lost, held[a], said)
			}
			for n, was := range map[*fleetNode]string{b: "a gave it up before", c: "c holds it"} {
				if holdsRecord(plan.Lost, held[n]) {
					w.fails("c is said to go on without %s, and %s", held[n], was)
				}
			}
		})
	}
}

func holdsRecord(lost statelog.LostReadings, r statelog.HeldRecord) bool {
	return slices.ContainsFunc(lost, func(of statelog.LostReading) bool {
		return of.Seq == r.Seq && statelog.SameRecord(of.StoredAt, r.StoredAt)
	})
}
