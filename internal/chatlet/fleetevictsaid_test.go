package chatlet_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/statelog"
)

// evictionSaid is what n's operator was told before evicting the peers past it, and what those had then that neither n nor the log did.
type evictionSaid struct {
	n     *fleetNode
	in    statelog.ReanchorInputs
	said  string
	nodes []string
	held  map[string][]string // by room, which of them held it
}

// beforeEvicting is that of in, n's facts.
func (w *fleetWorld) beforeEvicting(n *fleetNode, in statelog.ReanchorInputs) evictionSaid {
	s := evictionSaid{n: n, in: in, nodes: in.Evictees(), held: map[string][]string{}}
	if _, err := statelog.PermitReanchor(in, statelog.ReanchorGuard{Confirm: statelog.ConfirmationOf(in.StreamCreatedAt)}); err != nil {
		s.said = err.Error()
	}
	for _, m := range w.nodes {
		if slices.Contains(s.nodes, m.id) {
			for _, room := range w.lacks(n, m) {
				s.held[room] = append(s.held[room], m.id)
			}
		}
	}
	return s
}

// covers is whether r's run of records has the one at seq, as far as it says where that begins.
func covers(r statelog.LostRecord, seq uint64) bool {
	return seq <= r.Held.Seq && (r.Records == 0 || r.AtLeast || seq+r.Records > r.Held.Seq)
}

// gaveUp is whether m was evicted once the log had lost the record at, which gave that up with the rest. ONE EVICTED BEFORE THAT STILL
// HOLDS IT, and nobody has decided to do without it. An eviction that is pending counts where n wrote it, or once it's in force by the
// rows of a node that applied the whole log.
func (w *fleetWorld) gaveUp(n, m *fleetNode, at statelog.HeldRecord) bool {
	evicted := w.evictedFrom(n, m) || w.evictedBefore(m, w.log.created, uint64(len(w.log.recs))+1) ||
		slices.ContainsFunc(w.truths(), func(t *fleetNode) bool { return t.rows()[m.id] })
	lost := len(w.accepted) // later than every gate, where the log is never seen to lose it
	for _, l := range w.losses {
		if l.seq == at.Seq && statelog.SameRecord(l.at, at.StoredAt) {
			lost = l.gates
		}
	}
	return evicted && w.lastEvicted(m) >= lost
}

// sureOfWhatGoes fails where n says of a record that evicting nodes gives it up, for sure, though a node that stays holds it, or one that
// was evicted before the log lost it.
func (w *fleetWorld) sureOfWhatGoes(n *fleetNode, nodes []string, goes []statelog.GoesToo) {
	w.t.Helper()
	for _, l := range goes {
		for _, m := range w.nodes {
			if l.May != "" || slices.Contains(nodes, m.id) || w.gaveUp(n, m, l.Held) {
				continue
			}
			holds, err := statelog.RowsHold(w.t.Context(), chatlet.Domain{}, chatlet.Domain{}.Stream(), m.estate.Reader(),
				statelog.GivenUp{Node: m.id, Generation: l.Held.Generation, Seq: l.Held.Seq, StoredAt: l.Held.StoredAt})
			if w.must(err); holds == statelog.HeldThere {
				w.fails("%s is told for sure that evicting %q gives up %s, and %s holds that and didn't give it up", n.id, nodes, l, m.id)
			}
		}
	}
}

// keptToItsWord fails where n went on without a room that one of the evicted held and no answer had named, before the eviction or, as asked
// holds, by a question after it, and where the answer said of a record that it's given up though a node that stays holds it.
func (w *fleetWorld) keptToItsWord(s evictionSaid, asked []statelog.LostRecord) {
	w.t.Helper()
	for _, l := range s.in.AfterEviction.Lost {
		if !strings.Contains(s.said, l.String()) {
			w.fails("%s is told to evict %q, and not that it costs %s: %s", s.n.id, s.nodes, l, s.said)
		}
	}
	w.sureOfWhatGoes(s.n, s.nodes, s.in.AfterEviction.Lost)
	if !s.n.up() || s.in.AfterEviction.Uncounted {
		return
	}
	has, onLog := s.n.rooms(), w.onLog()
	for _, room := range w.rooms {
		if len(s.held[room.name]) == 0 || slices.Contains(has, room.name) || slices.Contains(onLog, room.name) {
			continue
		}
		if !slices.ContainsFunc(s.in.AfterEviction.Lost, func(l statelog.GoesToo) bool { return covers(l.LostRecord, room.seq) }) &&
			!slices.ContainsFunc(asked, func(r statelog.LostRecord) bool { return covers(r, room.seq) }) {
			w.fails("%s evicted %q as told and went on without %s at %d, which %q held: no answer named it. Before, it said: %s", s.n.id, s.nodes,
				room.name, room.seq, s.held[room.name], s.said)
		}
	}
}

// WHAT THE LOG LOST AND ONLY THE PEER'S ROWS HOLD IS NAMED BEFORE THAT PEER IS EVICTED, since nobody asks about it afterwards: for sure
// only where no node that stays can hold it, and not at all where one is shown to. By the facts, the eviction's own answer names the same.
//
// Mutations: read what goes off the log alone; take one that may hold it for one that does, and the other way round; leave out a log that
// was deleted; name what nobody holds any more.
func TestWhatAnEvictionGivesUpIsNamedBeforeIt(t *testing.T) {
	t.Parallel()
	const gone = "which the log lost and no node that stays holds"
	// first is b that writes rooms 1 to 3, which everybody reads, and 9 and 10, which those of reads do, of which it lost the last.
	first := func(w *fleetWorld, reads ...*fleetNode) (a, b *fleetNode) {
		a, b = w.nodes[0], w.nodes[1]
		for _, room := range []int{1, 2, 3} {
			b.opensRoom(room)
		}
		for _, n := range w.nodes {
			n.sync()
		}
		b.opensRoom(9)
		b.opensRoom(10)
		for _, n := range append(reads, b) {
			n.sync()
		}
		return a, b
	}
	restored := func(w *fleetWorld, last int) {
		w.restored(last)
		for _, n := range w.nodes {
			n.build()
			n.sync()
		}
	}
	// reanchors is b that goes on, writes one more room and is away.
	reanchors := func(w *fleetWorld, b *fleetNode) {
		b.goesOn(false)
		b.opensRoom(11)
		b.sync()
		w.goesAway(b)
	}
	for name, tc := range map[string]struct {
		nodes  []string
		runs   []string
		plays  func(w *fleetWorld)
		want   string
		unsaid []string
	}{
		"only the peer holds them": {[]string{"a", "b"}, nil, func(w *fleetWorld) {
			_, b := first(w)
			restored(w, 3)
			reanchors(w, b)
		}, "GIVES UP 2 records that the log holds, by \"b\" in later generations, up to record 5, and 2 records up to record 5 of generation 0",
			[]string{"MAY GIVE UP"}},
		"one that stays holds them": {[]string{"a", "b", "c"}, nil, func(w *fleetWorld) {
			_, b := first(w, w.nodes[2])
			restored(w, 3)
			reanchors(w, b)
			w.goesAway(w.nodes[1])
		}, "GIVES UP 2 records that the log holds", []string{"which the log lost", "MAY GIVE UP"}},
		"one that goes too took its rows": {[]string{"a", "b", "c"}, []string{"c"}, func(w *fleetWorld) {
			_, b := first(w)
			restored(w, 3)
			b.goesOn(false)
			w.nodes[2].adoptsFrom("b")
			w.goesAway(b)
		}, gone, []string{"MAY GIVE UP"}},
		"one that stays may hold them": {[]string{"a", "b", "c"}, nil, func(w *fleetWorld) {
			b, c := w.nodes[1], w.nodes[2]
			for _, room := range []int{1, 2, 3, 9} {
				b.opensRoom(room)
				if b.sync(); room != 9 {
					w.nodes[0].sync()
				}
				c.sync()
			}
			b.opensRoom(10)
			b.sync()
			restored(w, 3)
			reanchors(w, b)
			w.goesAway(c)
		}, "MAY GIVE UP 2 records up to record 5 of generation 0", []string{gone}},
		"the peer lost them itself": {[]string{"a", "b"}, nil, func(w *fleetWorld) {
			b := w.nodes[1]
			for _, room := range []int{1, 2, 3} {
				b.opensRoom(room)
			}
			w.nodes[0].sync()
			b.sync()
			old := b.copied()
			b.opensRoom(9)
			b.opensRoom(10)
			b.sync()
			restored(w, 3)
			b.goesOn(false)
			b.opensRoom(11)
			b.sync()
			b.replaced(old)
			w.goesAway(b)
		}, "GIVES UP 2 records that the log holds", []string{"which the log lost", "MAY GIVE UP"}},
		"this node's database is empty": {[]string{"a", "b"}, nil, func(w *fleetWorld) {
			a, b := first(w)
			restored(w, 3)
			b.goesOn(false)
			a.adoptsFrom("b")
			b.opensRoom(11)
			b.sync()
			a.sync()
			w.goesAway(b)
			a.replaced(nil)
		}, gone, nil},
		"the log was deleted": {[]string{"a", "b"}, nil, func(w *fleetWorld) {
			_, b := first(w)
			w.deleted()
			reanchors(w, b)
		}, "MAY GIVE UP what the log lost up to record 5 of generation 0, stored at ", []string{gone}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, tc.nodes...)
			a := w.nodes[0]
			tc.plays(w)
			w.onlyRuns(append([]string{"a"}, tc.runs...)...)
			said := a.asksUnflagged()
			if !strings.Contains(said, tc.want) {
				t.Errorf("before the eviction a is told %q, want %q in it", said, tc.want)
			}
			for _, other := range tc.unsaid {
				if strings.Contains(said, other) {
					t.Errorf("before the eviction a is told %q, and not %q", said, other)
				}
			}
			in, err := a.inputs(t.Context())
			if w.must(err); len(in.Evictees()) != 1 {
				return // the eviction of one alone isn't what the answer speaks of
			}
			if answer, before := statelog.SayGoesToo(in.GoesWith("b")), statelog.SayGoesToo(in.AfterEviction.Lost); answer != before {
				t.Errorf("the eviction's answer says that it %q, and the verb before it that it %q", answer, before)
			}
		})
	}
}

// WHO WAS EVICTED BEFORE THE LOG LOST A RECORD STILL HOLDS IT, AND NOBODY GAVE THAT UP: evicting another one that holds it is never said
// to give it up for sure. It's asked by a node that this other one went on past, and by one that opened the generation itself and lost its
// database since. The eviction's own answer is held to that ([fleetWorld.sureOfWhatGoes]), as it is over all the seeds.
//
// Mutations: take an eviction from before the loss for the consent in what the log's generation was opened over; likewise in what the
// node's own was.
func TestOneEvictedBeforeTheLossHasntGivenItUp(t *testing.T) {
	t.Parallel()
	for name, own := range map[string]bool{"the other went on past it": false, "it went on, and its database is gone": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t)
			w.onlyRuns("a", "b")
			a.takes("c", false)
			keep := len(w.log.recs)
			b.opensRoom(9)
			b.sync()
			c.sync()
			goes := b
			if own {
				a.sync()
				goes = a
			}
			w.restored(keep)
			for _, n := range w.nodes {
				n.build()
				n.sync()
			}
			goes.goesOn(false)
			goes.opensRoom(11)
			goes.sync()
			if own {
				a.replaced(nil)
			}
			w.onlyRuns("a")
			in, err := a.inputs(t.Context())
			w.must(err)
			a.takes("b", false)
			if !slices.ContainsFunc(in.GoesWith("b"), func(l statelog.GoesToo) bool { return strings.Contains(l.May, `"c"`) }) {
				w.fails("evicting b is said to cost %+v, want that c may still hold what the log lost", in.GoesWith("b"))
			}
		})
	}
}

// NOBODY SAYS FOR SURE WHAT GOES WHERE THE REGISTER LACKS A NODE THAT THE LOG SHOWS, the evicted one too: a copy it was restored from can
// lack others as well, one of which the log never showed. One that had no row as it was evicted before says nothing of the others.
//
// Mutations: go by those who stay alone; by the evicted one alone; count one that was evicted before.
func TestARegisterThatLacksANodeTheLogShowsGivesNothingUpForSure(t *testing.T) {
	t.Parallel()
	const unsure = ", which the log lost and with no row of %q in the positions register, nobody can say who still holds"
	for name, tc := range map[string]struct {
		plays func(w *fleetWorld, b, d *fleetNode)
		lacks []string
		of    string // whose row is missed, "" where it's said for sure
	}{
		"the evicted one, and one the log never showed holds it": {func(*fleetWorld, *fleetNode, *fleetNode) {}, []string{"b", "c"}, "b"},
		"one that stays and wrote there": {func(w *fleetWorld, _, d *fleetNode) {
			d.adoptsFrom("b")
			d.opensRoom(6)
			d.sync()
		}, []string{"c", "d"}, "d"},
		"one that was evicted before, without a row": {func(w *fleetWorld, b, d *fleetNode) {
			d.adoptsFrom("b")
			d.opensRoom(6)
			d.sync()
			w.onlyRuns("b")
			b.sync()
			delete(w.register, "d")
			delete(w.register, "c")
			b.takes("d", false)
			b.takes("c", false)
		}, []string{"c", "d"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t, "d")
			a.opensRoom(1)
			for _, n := range w.nodes {
				n.sync()
			}
			keep := len(w.log.recs)
			b.opensRoom(2)
			b.sync()
			c.sync()
			w.restored(keep)
			w.onlyRuns("b", "d")
			for _, n := range w.nodes[1:] {
				n.build()
			}
			if said, _, done := b.goesOnAnyhow(); !done {
				w.fails("b doesn't open generation 1: %s", said)
			}
			tc.plays(w, b, w.nodes[3])
			w.onlyRuns("a")
			a.build()
			for _, node := range tc.lacks {
				delete(w.register, node)
			}
			in, err := a.inputs(t.Context())
			w.must(err)
			said, want := statelog.SayGoesToo(in.GoesWith("b")), "which the log lost and no node that stays holds"
			if tc.of != "" {
				want = fmt.Sprintf(unsure, tc.of)
			}
			if !strings.Contains(said, want) || tc.of != "" && !strings.HasPrefix(said, "may give up") {
				w.fails("evicting b is said to cost %q, want %q in it", said, want)
			}
			a.takes("b", false)
		})
	}
}
