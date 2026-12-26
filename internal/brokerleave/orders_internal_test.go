package brokerleave

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// WHOEVER LEAVES, A MAJORITY THAT WRITES THE LIST STAYS, in every order of events between members
// that ask at once: when each begins, which question and which answer comes through and when, or
// not at all, when each decides, and whether it asks again after it stayed. And as many can go as
// can be spared. The package doc has the proof.
//
// Mutations, each of which turns it red: a member that asks counted as staying, always or where it
// comes later in the order; an answer that says "here" while asking; a bare half taken for a majority.
func TestInEveryOrderOfEventsAMajorityStays(t *testing.T) {
	broken, ordered := true, false
	for _, c := range []struct {
		name string
		// asks are the members that want to leave, by peer id in order; quiet is the healthy others.
		asks  []bool
		quiet int
		// again is how often each may ask, and most how many go at once.
		again, most int
	}{
		{"three voters, two broken", []bool{broken, broken}, 1, 2, 0},
		{"three voters, a broken one with the lower id and an ordered one", []bool{broken, ordered}, 1, 2, 1},
		{"three voters, a broken one with the higher id and an ordered one", []bool{ordered, broken}, 1, 2, 1},
		{"three voters, two ordered", []bool{ordered, ordered}, 1, 2, 1},
		{"four voters, two ordered", []bool{ordered, ordered}, 2, 1, 1},
		{"five voters, two broken", []bool{broken, broken}, 3, 1, 2},
		{"five voters, three ordered", []bool{ordered, ordered, ordered}, 2, 1, 2},
		{"five voters, two ordered and a broken one", []bool{ordered, ordered, broken}, 2, 1, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWalk(c.asks, c.quiet, c.again)
			w.from(newWorld(c.asks, c.quiet))
			if w.lost != "" {
				t.Fatal(w.lost)
			}
			if gone := slices.Sorted(maps.Keys(w.left)); len(gone) != c.most+1 || gone[len(gone)-1] != c.most {
				t.Errorf("gone at once: %v, want from none to %d", gone, c.most)
			}
		})
	}
}

// AN ANSWER COUNTS ONLY IN THE ASKING IT WAS GIVEN TO: with late ones counted in the next asking the
// very same walk finds the fleet without a majority. That a member doesn't is
// TestALateAnswerCountsForNothing's.
func TestCountingALateAnswerWouldLoseTheMajority(t *testing.T) {
	asks := []bool{false, false}
	w := newWalk(asks, 1, 2)
	w.late = true
	w.from(newWorld(asks, 1))
	if w.lost == "" {
		t.Error("the walk lost no majority, so it doesn't show what a late answer does")
	}
}

// letter is a question or an answer on its way, for the asking of that number.
type letter struct {
	from, to, round int
	answer          *answer
}

// world is the members and what is on its way between them.
type world struct {
	members []*Member
	broken  []bool
	rounds  []int
	letters []letter
	need    []Need
}

func peerOf(i int) string { return fmt.Sprintf("p%d", i) }

func newWorld(asks []bool, quiet int) world {
	var w world
	voters := map[string]string{}
	for i := range len(asks) + quiet {
		voters[peerOf(i)] = "node-" + peerOf(i)
	}
	for i, broken := range asks {
		w.members = append(w.members, newMember(voters[peerOf(i)], peerOf(i), nil))
		w.broken, w.rounds = append(w.broken, broken), append(w.rounds, 0)
		others := maps.Clone(voters)
		delete(others, peerOf(i))
		w.need = append(w.need, Need{Broken: broken, Voters: others})
	}
	return w
}

func (w world) clone() world {
	out := w
	out.members, out.rounds, out.letters = nil, slices.Clone(w.rounds), slices.Clone(w.letters)
	for _, m := range w.members {
		c := newMember(m.me.Name, m.me.Peer, nil)
		c.leaves = m.leaves
		if m.round != nil {
			c.round = &round{me: m.round.me, said: maps.Clone(m.round.said)}
		}
		out.members = append(out.members, c)
	}
	return out
}

// key is what tells one state from another: the quiet ones' answers are the same in each.
func (w world) key() string {
	var b strings.Builder
	for i, m := range w.members {
		b.WriteString(string(m.stands().State) + strconv.Itoa(w.rounds[i]))
		if m.round != nil {
			for j := range w.members {
				b.WriteString("," + string(m.round.said[peerOf(j)].State))
			}
		}
		b.WriteByte(' ')
	}
	on := make([]string, 0, len(w.letters))
	for _, l := range w.letters {
		said := "?"
		if l.answer != nil {
			said = string(l.answer.State)
		}
		on = append(on, strconv.Itoa(l.from)+strconv.Itoa(l.to)+strconv.Itoa(l.round)+said)
	}
	slices.Sort(on)
	return b.String() + strings.Join(on, ";")
}

// walk goes through every state that can follow.
type walk struct {
	voters, again int
	// late is whether an answer counts whichever asking it was given to.
	late bool
	seen map[string]bool
	left map[int]bool
	// lost is the first state found without a majority.
	lost string
}

func newWalk(asks []bool, quiet, again int) *walk {
	return &walk{voters: len(asks) + quiet, again: again, seen: map[string]bool{}, left: map[int]bool{}}
}

func (w *walk) from(at world) {
	// What belongs to an asking that has ended changes nothing any more.
	at.letters = slices.DeleteFunc(slices.Clone(at.letters), func(l letter) bool {
		asker := l.from
		if l.answer != nil {
			asker = l.to
		}
		return !w.late && (at.members[asker].stands().State != Asking || at.rounds[asker] != l.round)
	})
	key := at.key()
	if w.seen[key] || w.lost != "" {
		return
	}
	w.seen[key] = true
	gone, writes := 0, w.voters
	for i, m := range at.members {
		if m.stands().State == Leaving {
			gone++
		}
		if m.stands().State == Leaving || at.broken[i] {
			writes--
		}
	}
	w.left[gone] = true
	if gone > 0 && writes*2 <= w.voters {
		w.lost = fmt.Sprintf("%d gone and %d of %d left that write the list: %s", gone, writes, w.voters, key)
		return
	}
	for i, m := range at.members {
		switch {
		case m.stands().State == Here && at.rounds[i] < w.again:
			w.begins(at, i)
		case m.stands().State == Asking:
			w.decides(at, i)
		}
	}
	for i := range at.letters {
		w.arrives(at, i)
	}
}

func (w *walk) begins(at world, i int) {
	next := at.clone()
	next.rounds[i]++
	r, _ := next.members[i].begin(at.broken[i])
	for j := range w.voters {
		if j < len(at.members) && j != i {
			next.letters = append(next.letters, letter{from: i, to: j, round: next.rounds[i]})
		} else if j != i {
			// The quiet ones' answers are always the same, so they are in at once.
			next.members[i].take(r, answer{rank: rank{Peer: peerOf(j)}, State: Here, Own: Own{Voters: w.voters, List: ListLevel}})
		}
	}
	w.from(next)
}

// decides has member i go where it may, and else give up, or ask again whom it would.
func (w *walk) decides(at world, i int) {
	next := at.clone()
	r := next.members[i].round
	no, again := next.members[i].decide(r, at.need[i])
	if no == nil {
		w.from(next)
		return
	}
	for _, peer := range again {
		more := at.clone()
		l := letter{from: i, round: at.rounds[i]}
		for more.members[l.to].me.Peer != peer {
			l.to++
		}
		// ONE AT A TIME ON ITS WAY BETWEEN TWO, or the walk has no end.
		if !slices.ContainsFunc(more.letters, func(o letter) bool {
			return o.round == l.round && (o.answer == nil && o.from == i && o.to == l.to || o.answer != nil && o.from == l.to && o.to == i)
		}) {
			more.letters = append(more.letters, l)
			w.from(more)
		}
	}
	next.members[i].stay()
	w.from(next)
}

// arrives has letter i come through. That it is lost is every way on from here without it.
func (w *walk) arrives(at world, i int) {
	next := at.clone()
	l := next.letters[i]
	next.letters = slices.Delete(next.letters, i, i+1)
	to := next.members[l.to]
	if l.answer != nil {
		if to.round != nil {
			to.take(to.round, *l.answer)
		}
	} else {
		a := to.stands()
		a.Own = Own{Voters: w.voters, List: ListLevel}
		if at.broken[l.to] {
			a.List = ListStopped
		}
		next.letters = append(next.letters, letter{from: l.to, to: l.from, round: l.round, answer: &a})
	}
	w.from(next)
}
