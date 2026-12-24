package chatlet_test

import (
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

// fleetSeeds are the histories every run lives: the first four once left two nodes counting
// each other out, or dropped a gate one of them had been told is applied. The rest reach a
// trim, a restore, a leader whose clock is behind and a lost answer.
//
// MORE BY THE VARIABLE, CREWLET_FLEET_SEEDS=0-500, for a change to these rules.
func fleetSeeds(t *testing.T) (seeds []int) {
	more := os.Getenv("CREWLET_FLEET_SEEDS")
	if more == "" {
		return []int{185, 217, 250, 431, 1, 2, 3, 4}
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
// and built again, restored and trimmed under them.
//
// Mutations: fold a gate its writer was evicted at; keep the gates of a generation the opener
// left out; let the rows answer once a generation record stands; carry nothing.
func TestAFleetAgreesWhoIsEvicted(t *testing.T) {
	t.Parallel()
	for _, seed := range fleetSeeds(t) {
		t.Run(strconv.Itoa(seed), func(t *testing.T) {
			t.Parallel()
			fleetLives(t, int64(seed))
		})
	}
}

// beat is what an up node does by itself: it follows the log and, left behind, takes the rows of a
// peer it counts that is up and stands later on the live log.
func (n *fleetNode) beat(adopt bool, up map[string]bool) {
	n.sync()
	at := n.stands()
	if !adopt || at.live && !at.stopped {
		return
	}
	for _, m := range n.w.nodes {
		if m == n || !up[m.id] {
			continue
		}
		theirs := m.stands()
		if !theirs.live || theirs.stopped || theirs.gen <= at.gen {
			continue
		}
		out, err := n.evictedOn(n.w.t.Context(), m.id)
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

// fleetLives is one history.
func fleetLives(t *testing.T, seed int64) {
	r := rand.New(rand.NewSource(seed))
	w := newFleetWorld(t, "a", "b", "c")
	w.log.idFirst = seed%2 == 1
	restores, skews, lost := seed%4 == 2, seed%7 == 3, seed%5 == 4
	trims := seed%4 == 1 && !skews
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
	var saved *fleetLog
	rebuilds, z := 0, 2
	for i := 0; i < 26; i++ {
		w.say("%d", i)
		some := ups()
		n := some[r.Intn(len(some))]
		switch k := r.Intn(100); {
		case k < 22:
			x := w.nodes[r.Intn(3)]
			if up[x.id] && len(some) > 1 {
				up[x.id] = false
				w.say("  %s goes down", x.id)
			} else if !up[x.id] {
				up[x.id] = true
				x.build()
				w.say("  %s comes back", x.id)
			}
		case k < 46:
			x := w.nodes[r.Intn(3)]
			if x == n || up[x.id] && r.Intn(5) > 0 {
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
			_, _ = n.gates(x.id, readmit, op)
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
			if n.stands().stopped {
				_ = n.reanchors(r.Intn(4) == 0)
			}
		case k < 90 && rebuilds < 2:
			rebuilds++
			w.log.rebuild()
			for _, m := range w.nodes {
				m.build()
			}
			saved = nil
			w.say("  THE LOG IS DELETED AND BUILT AGAIN")
		case k < 94 && restores && saved == nil:
			saved = &fleetLog{recs: slices.Clone(w.log.recs), ids: maps.Clone(w.log.ids), first: w.log.first}
			w.say("  a copy of the log at %d", len(saved.recs))
		case restores && saved != nil:
			w.log.recs, w.log.ids, w.log.first = saved.recs, saved.ids, saved.first
			w.say("  THE LOG IS RESTORED TO %d", len(saved.recs))
			saved = nil
			for _, m := range w.nodes {
				m.build()
			}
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
			if !seen[f] {
				seen[f] = true
				w.say("    !! %s", f)
			}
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
	final := w.judge()
	for _, f := range final {
		w.say("    ## %s", f)
	}
	if len(seen) > 0 || len(final) > 0 {
		t.Errorf("seed %d: the nodes disagree\n%s", seed, strings.Join(w.said, "\n"))
	}
	t.Logf("deleted %d times, restores %v, trims %v, skews %v", rebuilds, restores, trims, skews)
}
