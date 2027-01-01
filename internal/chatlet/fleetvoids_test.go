package chatlet_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// voidSaid is how the verb says what a generation that goes void was opened over.
const voidSaid = "were opened over more than the log still holds. This node's rows lack "

// WHAT A GENERATION WAS OPENED OVER GOES WITH IT, and only the rows of whoever took it still have it once the log lost it. So who goes
// past that generation is asked about it by record where a node that isn't evicted may still hold it, stopped or with a row that can't
// be read, also where that is all it's asked about. NOT ABOUT WHAT ISN'T LOST, a record that its own rows hold, nor about what evicted
// nodes alone have: the answer lists that, whether it was lost before their eviction or after it. No node here was evicted itself.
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
		"one was before the log lost it":         {out: []string{"b", "d"}, before: true},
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
