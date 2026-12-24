package chatlet_test

import (
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fleetSeeds are the histories every run lives: ones that failed once, each for what is said
// beside it, and some that are here for what they reach.
//
// MORE BY THE VARIABLE, CREWLET_FLEET_SEEDS=0-500, for a change to these rules. From 1000000 up,
// a node with an empty database joins.
func fleetSeeds(t *testing.T) (seeds []int) {
	more := os.Getenv("CREWLET_FLEET_SEEDS")
	if more == "" {
		return []int{
			// The rows answered on a log built again, so two nodes counted each other out, or a gate
			// answered as taken was dropped.
			2, 185, 250, 431,
			// A node that had just re-anchored judged by the log before its own record.
			3,
			// An eviction counted whose writer a trimmed log no longer places.
			357,
			// A reanchor of a restored log didn't say who is evicted, so what was written since the
			// restore, or lost by it, came out differently.
			150, 228, 576,
			// An old eviction let a node past a peer that had gone on, and what that one answered as
			// applied was dropped with nobody told.
			608586,
			// The last node's rows reach past a restored log's end, and nothing brought it on.
			601698,
			// An attempt that died left a generation above every open one, which its next opened below.
			608336,
			// No rule failed on these: the broker's answer lost on a trimmed log, a restored log
			// trimmed, and a node with an empty database that joins and is the last one left.
			9, 30, 1000044,
		}
	}
	var from, to int
	if _, err := fmt.Sscanf(more, "%d-%d", &from, &to); err != nil || from >= to {
		t.Fatalf("CREWLET_FLEET_SEEDS=%q is not FROM-TO: %v", more, err)
	}
	for seed := from; seed < to; seed++ {
		seeds = append(seeds, seed)
	}
	return seeds
}

// EVERY NODE READS THE SAME EVICTIONS OFF A LOG as the ones that applied it whole, a gate
// answered as taken applies on each of them, and no two nodes may each re-anchor past the
// other: over random histories of three nodes that go down and come back, on a log deleted
// and built again, restored and trimmed under them. Whichever one is left alone then goes on.
//
// Mutations: fold a gate its writer was evicted at; keep the gates of a generation the opener
// left out; let the rows answer once a generation record stands; carry nothing; look at a
// gone peer's record again after the append.
func TestAFleetAgreesWhoIsEvicted(t *testing.T) {
	t.Parallel()
	for _, seed := range fleetSeeds(t) {
		t.Run(strconv.Itoa(seed), func(t *testing.T) {
			t.Parallel()
			fleetLives(t, int64(seed))
		})
	}
}

// beat is what an up node does by itself: it follows the log and, where it can't, takes the rows of
// a peer it counts that is up and stands at a later generation, or, below the trim, further on.
func (n *fleetNode) beat(adopt bool, up map[string]bool) {
	n.sync()
	at := n.stands()
	if !adopt || n.up() {
		return
	}
	trimmed := at.live && !at.stopped && !n.pastEnd()
	for _, m := range n.w.nodes {
		if m == n || !up[m.id] {
			continue
		}
		theirs := m.stands()
		if !m.up() || theirs.gen <= at.gen && (!trimmed || theirs.gen < at.gen || theirs.seq <= at.seq) {
			continue
		}
		out, err := n.goneOn(n.w.t.Context(), false, 0, m.id)
		n.w.must(err)
		if out[m.id] {
			continue
		}
		n.adopts(m)
		n.w.say("  %s adopts %s's rows", n.id, m.id)
		n.sync()
		return
	}
}

// stuck is whether n's operator has a reason to re-anchor it.
func (n *fleetNode) stuck() bool { return n.stands().stopped || n.pastEnd() }

// fleetLives is one history.
func fleetLives(t *testing.T, seed int64) {
	r := rand.New(rand.NewSource(seed))
	w := newFleetWorld(t, "a", "b", "c")
	w.log.idFirst = seed%2 == 1
	skews, lost, races := seed%7 == 3, seed%5 == 4, seed%3 == 0
	// TWO IN SEVEN LOSE A NODE BETWEEN ITS RECORD AND ITS CHECKPOINT, so a generation stands
	// open that no rows are of.
	dies := seed%7 == 1 || seed%7 == 6
	// ONE IN SIX IS A LOG THAT IS RESTORED, over and over, and never built again: what an
	// operator meets most.
	restored := seed%6 == 0
	restores, trims := restored || seed%4 == 2, seed%4 == 1 && !skews || seed%12 == 6
	// FROM A MILLION UP A NODE WITH AN EMPTY DATABASE JOINS a log built again: it writes there at
	// generation 0, before anybody re-anchored it.
	joins := seed >= 1_000_000
	up := map[string]bool{"a": true, "b": true, "c": true}
	seen := map[string]bool{}
	// ONE HISTORY TO BEGIN WITH, which all three applied.
	_, _ = w.nodes[0].gates("z0", false, w.op())
	_, _ = w.nodes[1].gates("z1", false, w.op())
	for _, n := range w.nodes {
		n.sync()
	}
	ups := func() (out []*fleetNode) {
		for _, n := range w.nodes {
			if up[n.id] {
				out = append(out, n)
			}
		}
		return out
	}
	// overtaken has another node evict n, and go on past it, between what n's next write
	// checked and where it lands.
	overtaken := func(n, by *fleetNode, write func()) {
		some := slices.DeleteFunc(ups(), func(m *fleetNode) bool { return m == n })
		if races && len(some) > 0 && r.Intn(3) == 0 {
			m := some[r.Intn(len(some))]
			if by != nil && up[by.id] {
				m = by
			}
			w.log.before = func() {
				w.say("  meanwhile")
				_, _ = m.gates(n.id, false, w.op())
				m.sync()
				if m.stands().stopped {
					_ = m.reanchors(false)
				}
				w.say("  and then")
			}
		}
		write()
		w.log.before = nil
	}
	var saved *fleetLog
	copied := func() {
		saved = &fleetLog{recs: slices.Clone(w.log.recs), ids: maps.Clone(w.log.ids), first: w.log.first}
		w.say("  a copy of the log at %d", len(saved.recs))
	}
	if restored {
		copied()
	}
	rebuilds, z := 0, 2
	for i := 0; i < 26; i++ {
		w.say("%d", i)
		some := ups()
		n := some[r.Intn(len(some))]
		switch k := r.Intn(100); {
		case k < 22:
			x := w.nodes[r.Intn(len(w.nodes))]
			if up[x.id] && len(some) > 1 {
				up[x.id] = false
				w.say("  %s goes down", x.id)
			} else if !up[x.id] {
				up[x.id] = true
				x.build()
				w.say("  %s comes back", x.id)
			}
		case k < 46:
			x := w.nodes[r.Intn(len(w.nodes))]
			if x == n || up[x.id] && r.Intn(5) > 0 && (!races || r.Intn(2) != 0) {
				break
			}
			created, _ := w.log.CreatedAt(t.Context())
			readmit := n.rows()[x.id] && r.Intn(2) == 0
			if at := w.register[x.id]; readmit && (!sameLog(at.created, created) || at.gen < n.stands().gen) {
				break // the engine refuses it: x stands at a generation the log has left
			}
			if lost && r.Intn(3) == 0 {
				w.log.lose = 1 + r.Intn(2)
			}
			op := w.op()
			overtaken(n, x, func() { _, _ = n.gates(x.id, readmit, op) })
			w.log.lose = 0
			if r.Intn(4) == 0 {
				w.say("  again")
				_, _ = n.gates(x.id, readmit, op)
			}
		case k < 58:
			z++
			_, _ = n.gates("z"+strconv.Itoa(z), false, w.op())
		case k < 80:
			n.sync()
			for i := 0; restored && i < len(some) && !n.stuck(); i++ {
				n = some[i] // or a restored log would hardly ever go on
				n.sync()
			}
			if n.stands().stopped || restored && n.stuck() {
				force := r.Intn(4) == 0
				var stays error
				stops := dies && r.Intn(3) == 0
				overtaken(n, nil, func() { stays = n.reanchorsUntil(force, stops) })
				if errors.Is(stays, errDied) && len(some) > 1 {
					up[n.id] = false
					w.say("  %s goes down", n.id)
				}
				if !races {
					break
				}
				if m := w.nodes[r.Intn(len(w.nodes))]; stays == nil && m != n && r.Intn(2) == 0 {
					// ITS LAST ACT IS TO EVICT ONE IT LEFT BEHIND, which can only go on past it.
					n.sync()
					_, _ = n.gates(m.id, false, w.op())
					if len(some) > 1 {
						up[n.id] = false
						w.say("  %s goes down", n.id)
					}
				}
			}
		case k < 90 && rebuilds < 2 && !restored:
			rebuilds++
			w.log.rebuild()
			for _, m := range w.nodes {
				m.build()
			}
			saved = nil
			w.say("  THE LOG IS DELETED AND BUILT AGAIN")
			if joins {
				joins, up["d"] = false, true
				d := w.join("d")
				d.sync()
				w.say("  d joins with an empty database")
				if seed%3 == 2 {
					// IT EVICTS ONE LEFT BEHIND, AND THE TRIM TAKES WHAT CAME BEFORE: whether its
					// word counts is then on no record, and that one has to be asked.
					for _, x := range []string{"z-first", w.nodes[r.Intn(3)].id, "z-last"} {
						_, _ = d.gates(x, false, w.op())
					}
					d.sync()
					w.log.first = 2
					w.say("  the trim removes up to 1")
				}
			}
		case k < 94 && restores && saved == nil:
			copied()
		case restores && saved != nil:
			w.say("  THE LOG IS RESTORED TO %d", len(saved.recs))
			w.shorten(saved.recs, saved.ids, saved.first)
			saved = nil
		case trims:
			created, first, last, _ := w.log.Span(t.Context())
			low := last
			for _, m := range w.nodes {
				if m.keyed(created) && !n.rows()[m.id] {
					low = min(low, m.stands().seq)
				}
			}
			if low > first {
				w.log.first = first + 1 + uint64(r.Int63n(int64(low-first)))
				w.say("  the trim removes up to %d", w.log.first-1)
			}
		case skews && k < 98:
			w.log.skew = time.Duration(r.Intn(7)-3) * time.Minute
			w.say("  another leader, its clock %v off", w.log.skew)
		}
		for _, m := range ups() {
			if r.Intn(5) > 0 {
				m.beat(r.Intn(2) == 0, up)
			}
		}
		w.say("    %s up %v", w.line(), up)
		for _, f := range w.judge() {
			if seen[f] {
				continue
			}
			seen[f] = true
			w.say("    !! %s", f)
		}
		for _, f := range w.differ() {
			w.say("    ?? %s", f.says)
		}
	}
	// EVERYBODY COMES BACK and does what a node does by itself.
	for _, m := range w.nodes {
		if !up[m.id] {
			up[m.id] = true
			m.build()
		}
	}
	for range 3 {
		for _, m := range w.nodes {
			m.beat(true, up)
		}
	}
	w.say("end")
	w.say("    %s", w.line())
	final := append(w.settles(up), w.judge()...)
	for _, f := range final {
		w.say("    ## %s", f)
	}
	// THEN ALL BUT ONE ARE GONE FOR GOOD, in half the histories from the register too: the one
	// left has a way on, and the others take its rows if they do come back.
	left := w.nodes[seed%int64(len(w.nodes))]
	w.say("ONLY %s IS LEFT", left.id)
	if seed%2 == 0 {
		for _, m := range w.nodes {
			if m != left {
				delete(w.register, m.id)
			}
		}
	}
	ends := left.alone()
	for range 3 {
		for _, m := range w.nodes {
			m.beat(true, up)
		}
	}
	w.say("    %s", w.line())
	ends = append(append(ends, w.settles(up)...), w.judge()...)
	for _, f := range ends {
		w.say("    ## %s", f)
	}
	if len(seen) > 0 || len(final) > 0 || len(ends) > 0 {
		t.Errorf("seed %d: the nodes disagree\n%s", seed, strings.Join(w.said, "\n"))
	}
}
