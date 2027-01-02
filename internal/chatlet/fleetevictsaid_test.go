package chatlet_test

import (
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

// keptToItsWord fails where n went on without a room that one of the evicted held and no answer had named, before the eviction or, as asked
// holds, by a question after it, and where the answer said of a record that it's given up though a node that stays holds it.
func (w *fleetWorld) keptToItsWord(s evictionSaid, asked []statelog.LostRecord) {
	w.t.Helper()
	for _, l := range s.in.AfterEviction.Lost {
		if !strings.Contains(s.said, l.String()) {
			w.fails("%s is told to evict %q, and not that it costs %s: %s", s.n.id, s.nodes, l, s.said)
		}
		for _, m := range w.nodes {
			if l.May != "" || m == s.n || slices.Contains(s.nodes, m.id) || w.evictedFrom(s.n, m) || w.evictedBefore(m, w.log.created, uint64(len(w.log.recs))+1) {
				continue
			}
			holds, err := statelog.RowsHold(w.t.Context(), chatlet.Domain{}, chatlet.Domain{}.Stream(), m.estate.Reader(),
				statelog.GivenUp{Node: m.id, Generation: l.Held.Generation, Seq: l.Held.Seq, StoredAt: l.Held.StoredAt})
			if w.must(err); holds == statelog.HeldThere {
				w.fails("%s is told that evicting %q gives up %s, and %s holds that and stays", s.n.id, s.nodes, l, m.id)
			}
		}
	}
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
