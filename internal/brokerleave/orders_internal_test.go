package brokerleave

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// WHOEVER LEAVES, A MAJORITY THAT WRITES THE LIST STAYS, in every order of events between members that ask at
// once: when each begins, which question and which answer comes through and when, or not at all, when each decides,
// and whether it asks again after it stayed. And as many can go as can be spared. The package doc has the proof.
// OF THOSE THAT GO ALONE never two are gone, and one always can go, though another is down. ONE THAT WENT MAY ASK
// ONCE MORE, on the same terms or the other ones, and take the first leave back at any time.
//
// Mutations, each of which turns it red: a member that asks counted as staying, always or where it comes later in
// the order; an answer that says "here" while asking, or as a first leave is taken back meanwhile; a bare half taken
// for a majority; a leave that answers the next question; one that goes alone held by none that asks, or by none
// that comes later in the order; held by one that is silent; or one that doesn't wait for the answers.
func TestInEveryOrderOfEventsAMajorityStays(t *testing.T) {
	broken, ordered := asker{broken: true}, asker{}
	mends, brokenMends := asker{alone: true}, asker{broken: true, alone: true}
	on, brokenOn := asker{alone: true, on: true}, asker{broken: true, alone: true, on: true}
	goes := asker{alone: true, on: true, let: true}
	again, thenAlone := asker{broken: true, on: true}, asker{broken: true, on: true, then: true}
	for _, c := range []struct {
		name string
		// asks are the members that want to leave, by peer id in order; quiet is the healthy others,
		// and down one more that is silent for good.
		asks  []asker
		quiet int
		down  bool
		// again is how often each may ask, one that asks on once more, and most how many go at once.
		again, most int
	}{
		{"three voters, two broken", []asker{broken, broken}, 1, false, 2, 0},
		{"three voters, a broken one with the lower id and an ordered one", []asker{broken, ordered}, 1, false, 2, 1},
		{"three voters, a broken one with the higher id and an ordered one", []asker{ordered, broken}, 1, false, 2, 1},
		{"three voters, two ordered", []asker{ordered, ordered}, 1, false, 2, 1},
		{"four voters, two ordered", []asker{ordered, ordered}, 2, false, 1, 1},
		{"five voters, two broken", []asker{broken, broken}, 3, false, 1, 2},
		{"five voters, three ordered", []asker{ordered, ordered, ordered}, 2, false, 1, 2},
		{"five voters, two ordered and a broken one", []asker{ordered, ordered, broken}, 2, false, 1, 2},
		{"three voters, two that go alone", []asker{mends, mends}, 1, false, 2, 1},
		{"three voters, two broken ones that go alone", []asker{brokenMends, brokenMends}, 1, false, 2, 1},
		{"three voters, two that go alone beside one that is down", []asker{mends, brokenMends}, 0, true, 2, 1},
		{"three voters, one that goes alone and an ordered one", []asker{mends, ordered}, 1, false, 2, 1},
		{"three voters, an ordered one and one that goes alone", []asker{ordered, mends}, 1, false, 2, 1},
		{"three voters, three that go alone", []asker{mends, brokenMends, mends}, 0, false, 1, 1},
		{"five voters, two that go alone and an ordered one", []asker{mends, ordered, mends}, 2, false, 1, 2},
		{"three voters, a broken one that asks on and an ordered one", []asker{brokenOn, ordered}, 1, false, 2, 1},
		{"three voters, an ordered one and a broken one that asks on", []asker{ordered, brokenOn}, 1, false, 2, 1},
		{"three voters, one that asks on and an ordered one", []asker{on, ordered}, 1, false, 2, 1},
		{"three voters, a broken one that asks on and one that goes alone", []asker{brokenOn, mends}, 1, false, 2, 1},
		{"three voters, two broken ones that ask on", []asker{brokenOn, brokenOn}, 1, false, 2, 1},
		{"three voters, a broken one that asks twice and an ordered one", []asker{again, ordered}, 1, false, 2, 1},
		{"three voters, a broken one that then goes alone and an ordered one", []asker{thenAlone, ordered}, 1, false, 2, 1},
		{"three voters, a broken one that then goes alone and one that goes alone", []asker{thenAlone, mends}, 1, false, 2, 1},
		{"three voters, a broken one that then goes alone and one that asks on", []asker{thenAlone, on}, 1, false, 2, 1},
		{"five voters, one that was let go and asks on, and two ordered", []asker{goes, ordered, ordered}, 2, false, 1, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWalk(c.asks, c.quiet, c.again, c.down)
			w.from(newWorld(c.asks, w.voters))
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
	asks := []asker{{}, {}}
	w := newWalk(asks, 1, 2, false)
	w.late = true
	w.from(newWorld(asks, w.voters))
	if w.lost == "" {
		t.Error("the walk lost no majority, so it doesn't show what a late answer does")
	}
}

// asker is a member that wants to leave: broken where its own list stopped, and alone where it goes on
// nobody else going. One that asks on asks once more when it was let go, for a majority or, with then, on
// nobody else going, and its first leave may be taken back. One that is let was let go before the walk begins.
type asker struct{ broken, alone, on, then, let bool }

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
	on      []bool
	// then is whose second question is whether nobody else goes, let who was let go once, and first whose
	// leave on that stands.
	then, let, first []bool
}

// asks is what member i needs in the asking it is in, or puts next.
func (w world) asks(i int) Need {
	need := w.need[i]
	if w.let[i] {
		need.Alone = w.then[i]
	}
	return need
}

// second is whether member i leaves on its second question.
func (w world) second(i int) bool {
	return w.members[i].leaves > 1 || w.members[i].leaves == 1 && !w.first[i]
}

// spared is whether member i leaves on the others going on without it.
func (w world) spared(i int) bool {
	return w.first[i] && !w.need[i].Alone || w.second(i) && !w.then[i]
}

func peerOf(i int) string { return fmt.Sprintf("p%d", i) }

func newWorld(asks []asker, count int) world {
	var w world
	voters := map[string]string{}
	for i := range count {
		voters[peerOf(i)] = "node-" + peerOf(i)
	}
	for i, a := range asks {
		w.members = append(w.members, newMember(voters[peerOf(i)], peerOf(i), nil))
		w.broken, w.rounds = append(w.broken, a.broken), append(w.rounds, 0)
		others := maps.Clone(voters)
		delete(others, peerOf(i))
		w.need = append(w.need, Need{Broken: a.broken, Alone: a.alone, Voters: others})
		w.on, w.then = append(w.on, a.on), append(w.then, a.then)
		w.let, w.first = append(w.let, a.let), append(w.first, a.let)
		if a.let {
			w.members[i].leaves, w.rounds[i] = 1, 1
		}
	}
	return w
}

func (w world) clone() world {
	out := w
	out.members, out.rounds, out.letters = nil, slices.Clone(w.rounds), slices.Clone(w.letters)
	out.let, out.first = slices.Clone(w.let), slices.Clone(w.first)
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
		if w.on[i] {
			b.WriteString(strconv.Itoa(m.leaves) + strconv.FormatBool(w.let[i])[:1] + strconv.FormatBool(w.first[i])[:1])
		}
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
	// down is whether the last of the voters is silent for good.
	down bool
	// late is whether an answer counts whichever asking it was given to.
	late bool
	seen map[string]bool
	left map[int]bool
	// lost is the first state found without a majority.
	lost string
}

func newWalk(asks []asker, quiet, again int, down bool) *walk {
	w := &walk{voters: len(asks) + quiet, again: again, down: down, seen: map[string]bool{}, left: map[int]bool{}}
	if down {
		w.voters++
	}
	return w
}

func (w *walk) from(at world) {
	// What belongs to an asking that has ended changes nothing any more.
	at.letters = slices.DeleteFunc(slices.Clone(at.letters), func(l letter) bool {
		asker := l.from
		if l.answer != nil {
			asker = l.to
		}
		return !w.late && (at.members[asker].round == nil || at.rounds[asker] != l.round)
	})
	key := at.key()
	if w.seen[key] || w.lost != "" {
		return
	}
	w.seen[key] = true
	gone, alone, writes := 0, 0, w.voters
	for i, m := range at.members {
		if m.stands().State == Leaving {
			gone++
			if !at.spared(i) {
				alone++
			}
		}
		if m.stands().State == Leaving || at.broken[i] {
			writes--
		}
	}
	w.left[gone] = true
	if alone > 1 {
		w.lost = fmt.Sprintf("%d gone that each went alone: %s", alone, key)
		return
	}
	// One that went alone was let go in spite of what the others lack.
	if gone > alone && writes*2 <= w.voters {
		w.lost = fmt.Sprintf("%d gone and %d of %d left that write the list: %s", gone, writes, w.voters, key)
		return
	}
	for i, m := range at.members {
		switch {
		case m.round != nil:
			w.decides(at, i)
		case at.rounds[i] < w.again && m.leaves == 0, at.on[i] && at.let[i] && !at.second(i) && at.rounds[i] <= w.again:
			w.begins(at, i)
		}
		if at.on[i] && at.first[i] {
			next := at.clone()
			next.members[i].back()
			next.first[i] = false
			w.from(next)
		}
	}
	for i := range at.letters {
		w.arrives(at, i)
	}
}

func (w *walk) begins(at world, i int) {
	next := at.clone()
	next.rounds[i]++
	r := next.members[i].begin(at.broken[i])
	for j := range w.voters {
		if j < len(at.members) && j != i {
			next.letters = append(next.letters, letter{from: i, to: j, round: next.rounds[i]})
		} else if j != i && (!w.down || j != w.voters-1) {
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
	// THE TIME IS OVER ONLY ONCE ALL HAVE ANSWERED BUT WHO IS DOWN: one that goes alone doesn't see a member
	// whose answer is lost.
	r.over = w.down && len(r.said) == w.voters-2
	no, again := next.members[i].decide(r, at.asks(i))
	if no == nil {
		if !at.let[i] {
			next.let[i], next.first[i] = true, true
		}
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
