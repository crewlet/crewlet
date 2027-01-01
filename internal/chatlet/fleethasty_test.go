package chatlet_test

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
)

// readmitsAtOnce is on's operator, who evicted gone, re-anchored on, and readmits gone BEFORE IT TOOK ANYBODY'S SNAPSHOT. That is
// refused, and from there they do what the refusal says and nothing else: its first way, or its second where they keep what gone
// holds. It answers all they were told.
func (w *fleetWorld) readmitsAtOnce(on, gone *fleetNode, keep bool) (told string, err error) {
	op := w.op()
	_, err = on.gates(gone.id, true, op)
	refused, is := errors.AsType[*statelog.ReadmissionRefusal](err)
	if !is {
		return "", fmt.Errorf("the readmission of %s before it took a snapshot: %w, want it refused", gone.id, err)
	}
	told = refused.Error() + "\n" + refused.Remedy().Detail
	first, second := "let it take the snapshot of a node that is at the log's current generation, and readmit it then",
		"force the readmission, which changes no node's rows, and re-anchor the log on "+gone.id
	if !strings.Contains(told, first) || !strings.Contains(told, second) || !strings.Contains(told, "gives up what only its own rows hold") {
		return told, fmt.Errorf("the refusal names not both ways, or not what the first gives up: %s", told)
	}
	if !keep {
		gone.beat(true, map[string]bool{on.id: true})
		_, err = on.gates(gone.id, true, w.op())
		return told, err
	}
	if _, err = on.gatesForced(gone.id, true, true, op); err != nil {
		return told, err
	}
	said, err := gone.followsItsAnswers()
	return told + "\n" + said, err
}

// followsItsAnswers re-anchors on n, and stops a node, evicts one that is stopped, or gives a flag only once an answer asks for it,
// each once. The nodes it stopped run again afterwards, and are readmitted once they took n's snapshot.
func (n *fleetNode) followsItsAnswers() (told string, err error) {
	w, force, discard := n.w, false, false
	var stopped, evicted, twice []string // twice: evicted already, and stays so
	defer func() {
		for _, id := range stopped {
			w.runs[id] = true
		}
		for _, m := range w.nodes {
			if err == nil && slices.Contains(evicted, m.id) {
				m.beat(true, w.runs)
				if _, err = n.gates(m.id, true, w.op()); err != nil {
					err = fmt.Errorf("%s took the snapshot of %s and isn't readmitted: %w", m.id, n.id, err)
				}
			}
		}
	}()
	for range 12 {
		w.log.forget()
		if n.sync(); n.up() {
			return told, nil
		}
		if _, err = n.reanchorsAs(force, false, discard); err == nil {
			continue
		}
		told += "\n" + err.Error()
		var stops bool
		for _, m := range w.nodes {
			for _, step := range stopsThem {
				if whom := step.FindStringSubmatch(err.Error()); m != n && w.runs[m.id] && whom != nil && strings.Contains(whom[1], `"`+m.id+`"`) {
					w.runs[m.id], stops = false, true
					stopped = append(stopped, m.id)
				}
			}
			if m != n && w.runs[m.id] && regexp.MustCompile(`"`+m.id+`" is (?:to go for good, stop it first and re-run`+
				`|evicted, but nothing shows that this covers .*To give them up, stop it and (?:re-run|evict it again here))`).MatchString(err.Error()) {
				w.runs[m.id], stops = false, true
				stopped = append(stopped, m.id)
			}
		}
		out := ""
		if gone := regexp.MustCompile("gone for good is evicted \\(`crewlet retention evict (\\w+) -confirm").FindStringSubmatch(err.Error()); gone != nil &&
			slices.Contains(stopped, gone[1]) && !slices.Contains(evicted, gone[1]) {
			out = gone[1]
		}
		again := regexp.MustCompile(`"(\w+)" is evicted, but nothing shows that this covers .*To give them up, stop it and evict it again here`).FindStringSubmatch(err.Error())
		switch {
		case stops:
		case again != nil && slices.Contains(stopped, again[1]) && !slices.Contains(twice, again[1]):
			if _, refused := n.gates(again[1], false, w.op()); refused != nil {
				return told, fmt.Errorf("%s is told to evict %s again, which is refused: %w", n.id, again[1], refused)
			}
			twice = append(twice, again[1])
		case out != "" && !strings.Contains(err.Error(), "it can evict nobody"):
			if _, refused := n.gates(out, false, w.op()); refused != nil {
				return told, fmt.Errorf("%s is told to evict %s, which is refused: %w", n.id, out, refused)
			}
			evicted = append(evicted, out)
		case !discard && strings.Contains(err.Error(), "discard flag"):
			discard = true
		case !force && strings.Contains(err.Error(), "force flag"):
			force = true
		default:
			return told, fmt.Errorf("%s is told no way on: %w", n.id, err)
		}
	}
	return told, fmt.Errorf("%s does as it is told and is told again: %s", n.id, told)
}

// WHO READMITS A NODE BEFORE IT TOOK THE SNAPSHOT, and from then on does only what the answers say, gets every node on, by either
// way that the refusal names. What a node held before is held afterwards, or an answer named it before it was given up: by the
// first way what only the readmitted node held, by the second what the others wrote since.
//
// Mutations: name one of the two ways alone; let the readmission through without the flag; go on from c's rows without asking; say of
// a's snapshot that it holds all of it.
func TestWhoReadmitsBeforeTheSnapshotLosesNothingUnnamed(t *testing.T) {
	t.Parallel()
	// c is evicted while the log is whole, reads on, and holds room-2 alone once b is away.
	behind := func(t *testing.T, loses func(w *fleetWorld, keep int)) (w *fleetWorld, a, c *fleetNode) {
		w, a, b, c := fleetOf(t)
		a.takes("c", false)
		for _, m := range w.nodes {
			m.sync()
		}
		keep := len(w.log.recs)
		b.opensRoom(1)
		a.sync()
		b.opensRoom(2)
		c.sync()
		w.goesAway(b)
		loses(w, keep)
		for _, m := range w.nodes {
			m.build()
			m.sync()
		}
		w.onlyRuns("a", "c")
		return w, a, c
	}
	restored := func(w *fleetWorld, keep int) { w.restored(keep) }
	for name, tc := range map[string]struct {
		loses func(w *fleetWorld, keep int)
		since func(a *fleetNode)
	}{
		"a restored log":                    {loses: restored},
		"a restored log, and a wrote since": {loses: restored, since: func(a *fleetNode) { a.opensRoom(3) }},
		"a restored log, and a re-anchored it twice": {loses: restored, since: func(a *fleetNode) {
			keep := len(a.w.log.recs)
			a.opensRoom(3)
			a.sync()
			a.w.restored(keep)
			a.build()
			if said, err := a.followsItsAnswers(); err != nil { // asked about c once more: no record says that it was given up
				a.w.fails("a doesn't go on again: %v (%s)", err, said)
			}
		}},
		"a deleted log": {loses: func(w *fleetWorld, _ int) { w.deleted() }},
		"a deleted log, and a wrote since": {loses: func(w *fleetWorld, _ int) { w.deleted() },
			since: func(a *fleetNode) { a.opensRoom(3) }},
	} {
		for way, keep := range map[string]bool{"by the snapshot": false, "keeping its rows": true} {
			t.Run(name+", "+way, func(t *testing.T) {
				t.Parallel()
				w, a, c := behind(t, tc.loses)
				if said, err := a.followsItsAnswers(); err != nil {
					w.fails("a doesn't go on: %v (%s)", err, said)
				}
				if tc.since != nil {
					tc.since(a)
					a.sync()
				}
				of := map[bool][]string{true: c.rooms(), false: a.rooms()}
				told, err := w.readmitsAtOnce(a, c, keep)
				if err != nil {
					w.fails("%v\n%s", err, told)
				}
				if strings.Contains(told, "which holds all of it") {
					w.fails("c alone holds room-2, and is told that a's snapshot holds all of it: %s", told)
				}
				for range 3 {
					for _, m := range w.nodes {
						m.beat(true, w.runs)
					}
				}
				for _, m := range w.nodes {
					if !m.up() {
						w.fails("%s doesn't follow the log at the end: %+v", m.id, m.stands())
					}
					for _, room := range of[keep] {
						if !slices.Contains(m.rooms(), room) {
							w.fails("%s lacks %s, which nobody was told is given up", m.id, room)
						}
					}
					for _, room := range of[!keep] {
						if !slices.Contains(m.rooms(), room) && keep && !strings.Contains(told, "discard flag") &&
							!strings.Contains(told, `"a" may still hold record`) {
							w.fails("%s lacks %s, and nobody was asked: %s", m.id, room, told)
						}
					}
				}
				a.reads()
				w.agrees()
			})
		}
	}
}
