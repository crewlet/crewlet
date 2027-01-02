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
// MORE BY THE VARIABLE, CREWLET_FLEET_SEEDS=0-500, for a change to these rules. From 1000000 up, a node with an empty
// database joins, from 2000000 up a node's database is replaced, and from 3000000 up, where it is too, the broker
// stops answering while a node re-anchors, a heartbeat stays away and a trim publishes its floor. From 5000000 up a
// node writes on that was evicted by the one that re-anchored, and from 6000000 up a re-anchor is stopped after its
// record, a node gets a copy of a deleted log's rows, or one is left alone. From 7000000 up one node's copies are put
// back at will, from 8000000 up two nodes' ([fleetCopies]), who from 9000000 up part over a generation. From 10000000
// up a node loses its database once a trim took the record that opened its generation. From 11000000 up the log comes
// back from a longer copy too, from 12000000 up a trim then took the record of the reanchor in between, and from
// 13000000 up a second restore had cut off the first one's reanchor. From 14000000 up two logs of one stream take turns.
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
			// A stray gate stood where a restore had taken an eviction, which was dropped with nobody asked.
			5000478,
			// A trim had taken the record that opened a skipped generation, and nobody was told that what
			// its rows held goes too.
			7000428,
			// A backup brought back a room that the trim had taken, and later rows without it were told nothing.
			7030068,
			// The rules held, and the model took two generation records with one id for the same one.
			3000326,
			// No rule failed on these: the broker's answer lost on a trimmed log, a restored log
			// trimmed, a node with an empty database that joins and is the last one left, and one
			// that writes on after the node which re-anchored evicted it.
			9, 30, 1000044, 5000002,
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

// THE HISTORIES THAT ONCE ENDED WITH A NODE NOTHING BROUGHT ON, each by what it held: every run
// lives them again. The cases beside them build the same by hand.
func TestAFleetLivesWhatOnceStrandedANode(t *testing.T) {
	t.Parallel()
	for name, seed := range map[string]int64{
		"a restore took the record that opened a generation":                   603466,
		"two restores took it, and a node stopped at a record of it":           910080,
		"a node readmitted where it wrote nothing, then its database replaced": 2000073,
		"a trimmed log, on which replaced rows can evict nobody":               2000249,
		"an eviction nobody can place, by a node told of its readmission":      2000028,
		"rows of a generation that the log left, put aside for a readmission":  2000023,
		"the same, by the record that opened it and no row of the node's":      2000034,
		"the same after a second reanchor":                                     3000117,
		"the same where the reanchor was forced":                               3000065,
		"an older copy that holds more than the open generation":               4000239,
		"a node evicted again by going past the peer that readmitted it":       4000016,
		"a gate of a node evicted later, read again in the next generation":    3000015,
		"a room of a node evicted later, read again in the next generation":    3000246,
		"a node goes past the peer that had evicted it and readmitted it":      3000315,
		"an empty node goes past an evicted one on a trimmed log":              7209,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleetLives(t, seed)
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
		out, err := n.goneOn(n.w.t.Context(), false, m.id)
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
func fleetLives(t *testing.T, seed int64) *fleetWorld { return fleetLivesAs(t, seed, false) }

// fleetLivesAs is [fleetLives], in which every node asks what it had read ([fleetAsks]) where asks says so: only a seed
// from seven million up has copies to put back.
func fleetLivesAs(t *testing.T, seed int64, asks bool) *fleetWorld {
	if seed >= 7_000_000 {
		alone, parts := seed >= 10_000_000, seed >= 9_000_000 && seed < 10_000_000
		if seed >= 11_000_000 {
			alone, parts = seed%3 == 0 && seed < 12_000_000, seed%3 == 1 && seed < 12_000_000
		}
		return fleetCopiesLive(t, seed, seed >= 8_000_000 && (!alone || seed%2 == 0), alone, parts, asks)
	}
	r := rand.New(rand.NewSource(seed))
	w := newFleetWorld(t, "a", "b", "c")
	w.log.idFirst = seed%2 == 1
	skews, lost, races := seed%7 == 3, seed%5 == 4, seed%3 == 0
	// TWO IN SEVEN LOSE A NODE BETWEEN ITS RECORD AND ITS CHECKPOINT, so a generation stands
	// open that no rows are of.
	dies := seed%7 == 1 || seed%7 == 6
	// ONE IN SIX IS A LOG THAT IS RESTORED, over and over, and never built again: what an
	// operator meets most.
	// FROM FOUR MILLION UP ONE NODE IS LEFT ALONE FROM THE START but for a visit now and then, and
	// its log and its database are both replaced, again and again.
	lone := seed >= 4_000_000 && seed < 5_000_000
	// FROM FIVE MILLION UP ONE RE-ANCHORS AND EVICTS A NODE THAT WRITES ON before it has read of
	// either, and the third is left to go on: in that one's generation, or past it.
	voids := seed >= 5_000_000 && seed < 6_000_000
	// FROM SIX MILLION UP ONE'S RE-ANCHOR PUTS ITS RECORD ON THE LOG AND IS STOPPED, a room of another
	// below it, and it is gone then or its database is replaced ([fleetWorld.stopped]); or one goes on
	// with the rows it had of a log that was deleted since ([fleetWorld.ofADeletedLog]).
	late := seed >= 6_000_000
	restored := seed%6 == 0 || lone && seed%2 == 0
	restores, trims := restored || seed%4 == 2, seed%4 == 1 && !skews || seed%12 == 6
	// FROM A MILLION UP A NODE WITH AN EMPTY DATABASE JOINS a log built again: it writes there at
	// generation 0, before anybody re-anchored it.
	joins := seed >= 1_000_000 && seed < 2_000_000
	// FROM TWO MILLION UP A NODE'S DATABASE IS REPLACED, by a copy of its rows from earlier or an
	// empty one, now and then: mostly while it is the only one there.
	replaces, kept := seed >= 2_000_000 && !voids, map[string]*fleetNode{}
	faults := seed >= 3_000_000 && !voids
	// ONE IN ELEVEN IS RESTORED SOON AFTER IT WAS BUILT AGAIN, by a broker whose clock is behind:
	// what is written then lies below every name the rows still have of the deleted log.
	early := seed%11 == 5 && !restored
	trims = trims && !early
	up := map[string]bool{"a": true, "b": true, "c": true}
	w.runs = up
	seen := map[string]bool{}
	// ONE HISTORY TO BEGIN WITH, which all three applied. IN ONE OF THREE NOBODY WAS EVER EVICTED,
	// as in most fleets: what else they write are rooms, and no rows hold an eviction to go by.
	// One in eleven goes on from there with a node left alone, evicted on the log by a peer that is
	// gone and yet to read that.
	lonely := seed%11 == 6 && !voids && !late
	bare := seed/7%3 == 1 || lonely || late || replaces && seed%2 == 0 // [fleetWorld.asBefore] reads rooms
	writes := func(n *fleetNode, z int) {
		if bare {
			n.opensRoom(z)
			return
		}
		_, _ = n.gates("z"+strconv.Itoa(z), false, w.op())
	}
	writes(w.nodes[0], 0)
	writes(w.nodes[1], 1)
	// AND ONE OF THREE IS LONG: what it began with is trimmed, and the rows name none of it. On a
	// log built again or restored, lower sequences come back.
	long := seed/21%3 == 1 || early || lonely
	for z := range 4 {
		if long {
			w.nodes[2].opensRoom(100 + z)
		}
	}
	for _, n := range w.nodes {
		n.sync()
		if long {
			n.forgets(5)
		}
	}
	if long {
		w.trims(6)
		w.say("  the trim removes up to 5")
	}
	if lone {
		for _, m := range w.nodes[1:] {
			if seed%4 < 2 {
				_, _ = w.nodes[0].gates(m.id, false, w.op())
			}
			up[m.id] = false
			w.say("  %s goes down", m.id)
		}
		w.nodes[0].sync()
	}
	if lonely && !lone {
		order := r.Perm(3)
		left, gone, last := w.nodes[order[0]], w.nodes[order[1]], w.nodes[order[2]]
		at := len(w.log.recs)
		gone.opensRoom(200)
		gone.sync()
		w.restored(at)
		_ = gone.reanchors(false)
		gone.sync()
		_, _ = left.gates(gone.id, false, w.op())
		_ = left.reanchors(false)
		w.restored(len(w.log.recs) - 1)
		_, _ = last.gates(left.id, false, w.op())
		up[gone.id], up[last.id] = false, false
		w.say("  %s and %s go down", gone.id, last.id)
	}
	if voids {
		order := r.Perm(3)
		opens, out, last := w.nodes[order[0]], w.nodes[order[1]], w.nodes[order[2]]
		if at := len(w.log.recs); seed%2 == 0 {
			opens.opensRoom(200)
			opens.sync()
			if r.Intn(3) > 0 {
				last.sync() // it lacks nothing of what the reanchor is over
			}
			w.restored(at)
		} else {
			w.deleted()
		}
		for _, m := range w.nodes {
			m.sync()
		}
		_ = opens.reanchors(false)
		opens.sync()
		if seed%2 == 1 {
			out.beat(true, up) // rows of a deleted log write nothing on the new one
		}
		if r.Intn(4) > 0 {
			_, _ = opens.gates(out.id, false, w.op())
		}
		for range r.Intn(3) {
			if z := 300 + len(w.log.recs); r.Intn(3) == 0 {
				opens.opensRoom(z)
			} else {
				out.writesUnread(z)
			}
		}
		if r.Intn(4) == 0 {
			_, _ = opens.readmitsAnyhow(out.id)
		}
		last.sync()
		if r.Intn(6) == 0 {
			_, _ = last.gates(out.id, false, w.op())
		}
		_, _ = last.gates(opens.id, false, w.op())
		up[opens.id], up[out.id] = false, false
		w.say("  %s and %s go down", opens.id, out.id)
		_ = last.reanchors(false)
		last.sync()
	}
	steps := 26
	switch {
	case late && seed%8 == 7:
		w.evictedByOneEvicted(r, w.nodes[seed%int64(len(w.nodes))], up)
		if r.Intn(2) == 0 {
			steps = 0 // or a node that comes back lets left adopt before it is alone
		}
	case late && seed%2 == 0:
		w.stopped(r, seed%4 == 0, up, kept)
	case late:
		w.ofADeletedLog(r, up, kept)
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
				w.log.answers = 0 // the broker is back for whoever comes between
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
	w.floorStays = faults
	rebuilds, z := 0, 2
	for i := range steps {
		w.say("%d", i)
		some := ups()
		n := some[r.Intn(len(some))]
		if replaces && r.Intn(4) == 0 {
			if old, held := kept[n.id]; !held || r.Intn(3) == 0 {
				kept[n.id] = n.copied()
				w.say("  a copy of %s's database", n.id)
			} else if len(some) == 1 || r.Intn(3) == 0 {
				if r.Intn(3) == 0 {
					old = nil
				}
				n.replaced(old)
			}
		}
		switch k := r.Intn(100); {
		case k < 22:
			x := w.nodes[r.Intn(len(w.nodes))]
			if lone && !up[x.id] && r.Intn(5) > 0 {
				writes(n, z+1)
				z++
				break
			}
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
			writes(n, z)
		case k < 80:
			n.sync()
			for i := 0; restored && i < len(some) && !n.stuck(); i++ {
				n = some[i] // or a restored log would hardly ever go on
				n.sync()
			}
			if n.stands().stopped || restored && n.stuck() {
				force := r.Intn(4) == 0 || lone && r.Intn(3) > 0
				var stays error
				stops := dies && r.Intn(3) == 0
				if faults && r.Intn(3) == 0 {
					w.log.answers = 2 + r.Intn(60)
				}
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
			was := w.log.recs
			w.log.rebuild()
			w.loses(was)
			for _, m := range w.nodes {
				m.build()
			}
			saved = nil
			w.say("  THE LOG IS DELETED AND BUILT AGAIN")
			if n.sync(); early && len(some) > 1 && n.reanchors(false) == nil {
				early = false
				for _, m := range some {
					m.beat(true, up)
				}
				copied()
				for range 1 + r.Intn(3) {
					z++
					_, _ = n.gates("z"+strconv.Itoa(z), false, w.op())
				}
				w.log.skew = -3 * time.Minute
				w.say("  THE LOG IS RESTORED TO %d, its clock behind", len(saved.recs))
				w.shorten(saved.recs, saved.ids, saved.first)
				saved = nil
				by := some[(slices.Index(some, n)+1)%len(some)]
				_, _ = by.gates(w.nodes[r.Intn(3)].id, false, w.op())
			}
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
					w.trims(2)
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
				w.trims(first + 1 + uint64(r.Int63n(int64(low-first))))
				w.say("  the trim removes up to %d", w.log.first-1)
				for _, m := range ups() {
					if m.keyed(created) && m.stands().gen == n.stands().gen {
						m.forgets(w.log.first - 1)
					}
				}
			}
		case faults && k < 96:
			if w.quiet[n.id] = !w.quiet[n.id]; w.quiet[n.id] {
				w.say("  %s's heartbeat stays away", n.id)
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
	// EVERYBODY COMES BACK and does what a node does by itself, but where the history was built to
	// where they are gone already.
	clear(w.quiet)
	var final []string
	if steps > 0 {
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
		final = append(w.settles(up), w.judge()...)
	}
	for _, f := range final {
		w.say("    ## %s", f)
	}
	// THEN ALL BUT ONE ARE GONE FOR GOOD, in half the histories from the register too: the one
	// left has a way on, and the others take its rows if they do come back.
	left := w.nodes[seed%int64(len(w.nodes))]
	w.say("ONLY %s IS LEFT", left.id)
	if replaces {
		left.replaced(kept[left.id])
	}
	if seed%2 == 0 {
		for _, m := range w.nodes {
			if m != left {
				delete(w.register, m.id)
			}
		}
	}
	w.runs = nil // and stopped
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
	if w.outs > 0 {
		t.Logf("REACHED a node left alone that an evicted peer evicted: seed %d", seed)
	}
	return w
}

// stopped is a history up to where one node's re-anchor is refused after its record, or nobody hears
// what became of it, with a room of another below the record. Then that node is gone and evicted, and
// the third goes on, or its own database is replaced and it does.
func (w *fleetWorld) stopped(r *rand.Rand, restores bool, up map[string]bool, kept map[string]*fleetNode) {
	order := r.Perm(3)
	opens, out, last := w.nodes[order[0]], w.nodes[order[1]], w.nodes[order[2]]
	kept[opens.id] = opens.copied()
	at := len(w.log.recs)
	opens.opensRoom(200)
	opens.sync()
	if r.Intn(3) > 0 {
		last.sync()
	}
	if restores {
		w.restored(at)
	} else {
		w.deleted()
		out.replaced(nil) // rows of the deleted log write nothing on this one
	}
	for _, m := range w.nodes {
		m.sync()
	}
	w.log.before = func() {
		if r.Intn(4) > 0 {
			out.opensRoom(300)
			out.sync()
		}
		if r.Intn(2) == 0 {
			w.log.after = func() { w.log.answers = 1 }
		}
	}
	force, dies, discard := r.Intn(4) == 0, r.Intn(4) == 0, r.Intn(4) == 0
	_, _ = opens.reanchorsAs(force, dies, discard)
	w.log.before, w.log.after = nil, nil
	next := last
	if r.Intn(3) == 0 {
		next = opens
		if r.Intn(4) == 0 {
			kept[opens.id] = nil
		}
		opens.replaced(kept[opens.id])
	} else {
		up[opens.id] = false
		w.say("  %s goes down", opens.id)
		by := []*fleetNode{out, last}[r.Intn(2)]
		by.sync()
		_, _ = by.gates(opens.id, false, w.op())
	}
	next.sync()
	_ = next.reanchors(r.Intn(3) == 0)
	next.sync()
}

// evictedByOneEvicted is a history up to where left is alone, evicted by a node that the one which
// re-anchored had evicted before that, and which hadn't read so.
func (w *fleetWorld) evictedByOneEvicted(r *rand.Rand, left *fleetNode, up map[string]bool) {
	others := slices.DeleteFunc(slices.Clone(w.nodes), func(m *fleetNode) bool { return m == left })
	opens, out := others[0], others[1]
	if r.Intn(2) == 0 {
		opens, out = out, opens
	}
	at, deletes := len(w.log.recs), r.Intn(3) == 0
	opens.opensRoom(200)
	opens.sync()
	if r.Intn(3) == 0 {
		left.sync()
	}
	if deletes {
		w.deleted()
	} else {
		w.restored(at)
	}
	for _, m := range w.nodes {
		m.sync()
	}
	_ = opens.reanchors(false)
	opens.sync()
	evicts := func() { _, _ = opens.gates(out.id, false, w.op()) }
	if deletes {
		w.log.before = evicts // it would read that first
	} else {
		evicts()
	}
	_, _ = out.gates(left.id, false, w.op())
	w.log.before = nil
	if r.Intn(2) == 0 {
		opens.opensRoom(201)
		opens.sync()
		out.adopts(opens)
		out.sync()
	}
	for _, m := range others {
		up[m.id] = false
		w.say("  %s goes down", m.id)
	}
	if r.Intn(2) == 0 {
		left.replaced(nil) // rows of a deleted log evict there, whoever evicted them
	}
	left.sync()
}

// ofADeletedLog is a history up to where one node, the others evicted and down, goes on with a copy of
// the rows it had of a log deleted since, which it had re-anchored some times, as the live one.
func (w *fleetWorld) ofADeletedLog(r *rand.Rand, up map[string]bool, kept map[string]*fleetNode) {
	first := r.Intn(3)
	n := w.nodes[first]
	for _, m := range w.nodes {
		if m != n {
			_, _ = n.gates(m.id, false, w.op())
			up[m.id] = false
			w.say("  %s goes down", m.id)
		}
	}
	n.sync()
	loses := func(room int) {
		at := len(w.log.recs)
		n.opensRoom(room)
		n.sync()
		w.restored(at)
		n.sync()
		_ = n.reanchors(false)
		n.sync()
	}
	for i := range r.Intn(4) {
		loses(200 + i)
	}
	kept[n.id] = n.copied()
	w.deleted()
	n.replaced(nil)
	n.opensRoom(210)
	for i := range 1 + r.Intn(2) {
		loses(211 + i)
	}
	if r.Intn(2) == 0 {
		n.opensRoom(220)
		n.sync()
	}
	n.replaced(kept[n.id])
	_ = n.reanchors(r.Intn(2) == 0)
	n.sync()
}
