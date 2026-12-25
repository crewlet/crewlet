package queue_test

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
)

// mailbox is one conversation's mail, redelivered as a backend redelivers it:
// every message returned is in the next drain, one delivery older, until its
// budget is spent. Nothing here models a wait.
type mailbox struct {
	budget  int
	tried   queue.TriedAlone
	mail    []*letter
	fails   func(turn []int) bool
	arrives func(turn int) []*letter // what lands as the nth turn runs

	turns      [][]int
	done, dead []int
}

type letter struct {
	n, nth int
	ev     *events.Event
}

var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func newLetter(n int) *letter {
	return &letter{n: n, nth: 1, ev: &events.Event{ID: uuid.New(), Timestamp: epoch.Add(time.Duration(n) * time.Second)}}
}

func letters(n int) []*letter {
	out := make([]*letter, n)
	for i := range out {
		out[i] = newLetter(i)
	}
	return out
}

func numbers(ls []*letter) []int {
	out := make([]int, len(ls))
	for i, l := range ls {
		out[i] = l.n
	}
	return out
}

// drain dispatches everything waiting once.
func (m *mailbox) drain() {
	left := queue.NewDispatch(m.mail, func(*events.Event) string { return "one" },
		func(l *letter) *events.Event { return l.ev },
		func(l *letter) queue.Attempt { return queue.Attempt{Nth: l.nth, Budget: m.budget} }, &m.tried)
	m.mail = nil
	for {
		part, ok := left.Next()
		if !ok {
			return
		}
		turn := numbers(part.Items)
		m.turns = append(m.turns, turn)
		if m.arrives != nil {
			m.mail = append(m.mail, m.arrives(len(m.turns))...)
		}
		if !m.fails(turn) {
			m.done = append(m.done, numbers(left.Ran(part, queue.OutcomeAck))...)
			continue
		}
		for _, l := range left.Ran(part, queue.OutcomeNak) {
			if l.nth >= m.budget {
				m.dead = append(m.dead, l.n)
				continue
			}
			l.nth++
			m.mail = append(m.mail, l)
		}
	}
}

// empty drains until nothing is left.
func (m *mailbox) empty(t *testing.T) {
	t.Helper()
	for range 10 * m.budget {
		if len(m.mail) == 0 {
			return
		}
		m.drain()
	}
	t.Fatalf("mail is still left after %d drains: %v", 10*m.budget, numbers(m.mail))
}

func anyOf(bad ...int) func([]int) bool {
	return func(turn []int) bool {
		return slices.ContainsFunc(turn, func(n int) bool { return slices.Contains(bad, n) })
	}
}

func sizes(turns [][]int) string {
	out := ""
	for _, turn := range turns {
		out += strconv.Itoa(len(turn)) + " "
	}
	return out
}

// A MESSAGE THAT FAILS EVERY TURN TAKES NO OTHER WITH IT, wherever in its batch
// it stands, and is found at the third failure.
//
// Mutation: never open a trial, or have [queue.Attempt]'s last delivery share a
// turn, and the others are dead-lettered or answered only at the end.
func TestAPoisonedMessageTakesNoOtherOfItsBatchWithIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		bad []int
		// by is the drain every other message is done in: the third, unless
		// the trial took the front three for a common cause.
		by int
	}{
		"at the front":          {bad: []int{0}, by: 3},
		"in the middle":         {bad: []int{6}, by: 3},
		"at the end":            {bad: []int{12}, by: 3},
		"two":                   {bad: []int{0, 1}, by: 3},
		"two apart":             {bad: []int{3, 9}, by: 3},
		"three past the front":  {bad: []int{4, 5, 6}, by: 3},
		"three at the front":    {bad: []int{0, 1, 2}, by: 25},
		"all but the last one":  {bad: []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}, by: 25},
		"none, a batch of good": {by: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := &mailbox{budget: 25, mail: letters(13), fails: anyOf(tc.bad...)}
			for range tc.by {
				m.drain()
			}
			if want := 13 - len(tc.bad); len(m.done) != want {
				t.Errorf("after %d drains %d messages were done (%v), want the %d that never fail",
					tc.by, len(m.done), m.done, want)
			}
			m.empty(t)
			slices.Sort(m.dead)
			if !slices.Equal(m.dead, tc.bad) {
				t.Errorf("dead-lettered %v, want only what fails, %v", m.dead, tc.bad)
			}
		})
	}
}

// AN OUTAGE COSTS A BATCH THREE TURNS MORE, never one per message, until its
// last delivery, which every message makes alone.
//
// Mutation: go on past the first three, and the third drain has thirteen more.
func TestABatchAllOfWhichFailsStaysOneTurn(t *testing.T) {
	t.Parallel()
	m := &mailbox{budget: 25, mail: letters(13), fails: func([]int) bool { return true }}
	for range 6 {
		m.drain()
	}
	if got, want := sizes(m.turns), "13 13 13 1 1 1 13 13 13 "; got != want {
		t.Fatalf("six drains took turns of %s, want %s", got, want)
	}
	m.empty(t)
	// 24 drains of one turn, the trial's three, the last delivery's thirteen.
	if got := len(m.turns); got != 24+3+13 {
		t.Errorf("a batch of 13 took %d turns to its dead letters, want 40", got)
	}
	if len(m.dead) != 13 {
		t.Errorf("%d messages were dead-lettered, want all 13", len(m.dead))
	}
}

// NEW MAIL IS NEVER FAILED BY AN OLD MESSAGE THAT FAILED ALONE: its first turn is
// without it, and once a turn of its key succeeded the old one shares none.
//
// Mutation: join mail on its first delivery to what was tried, or never mark a
// message as to blame, and the new message shares the failing turn.
func TestNewMailIsNotFailedByAnOldPoisonedMessage(t *testing.T) {
	t.Parallel()
	m := &mailbox{budget: 25, mail: letters(1), fails: anyOf(0)}
	for range 5 {
		m.drain()
	}
	m.mail = append(m.mail, newLetter(20))
	m.turns = nil
	m.drain()
	if got := sizes(m.turns); got != "1 1 " || !slices.Equal(m.done, []int{20}) {
		t.Fatalf("the old message and the new one took turns of %v, done %v: want one each, the "+
			"new one done", m.turns, m.done)
	}
	// REDELIVERED for a reason of its own, the next one still stays clear.
	again := newLetter(21)
	again.nth = 2
	m.mail = append(m.mail, again)
	m.turns = nil
	m.drain()
	if got := sizes(m.turns); got != "1 1 " || !slices.Contains(m.done, 21) {
		t.Fatalf("a message known to be to blame shared a turn: %v", m.turns)
	}
}

// NEW MAIL DURING AN OUTAGE JOINS THE BATCH once its own first turn failed, so
// arrivals do not multiply the turns.
//
// Mutation: keep what was not tried apart from what was, and every later drain
// has two turns.
func TestNewMailThatFailsJoinsTheFailingBatch(t *testing.T) {
	t.Parallel()
	m := &mailbox{budget: 25, mail: letters(5), fails: func([]int) bool { return true }}
	for range 4 {
		m.drain()
	}
	m.mail = append(m.mail, newLetter(30))
	m.turns = nil
	m.drain()
	m.drain()
	if got := sizes(m.turns); got != "5 1 6 " {
		t.Fatalf("the drain a message arrived in and the next took turns of %s, want 5 1 and then 6", got)
	}
}

// A HAND-BACK SPENDS A DELIVERY AND IS NO FAILURE: a batch handed on twice is
// still one turn where it succeeds.
//
// Mutation: open the trial on the delivery count alone.
func TestABatchHandedOnIsStillOneTurn(t *testing.T) {
	t.Parallel()
	mail := letters(6)
	for _, l := range mail {
		l.nth = 9
	}
	m := &mailbox{budget: 25, mail: mail, fails: anyOf()}
	m.drain()
	if got := sizes(m.turns); got != "6 " {
		t.Fatalf("a batch on its ninth delivery that succeeds took turns of %s, want one", got)
	}
}

// A SEAT THAT KEEPS MOVING still gets its messages tried alone: the failures are
// the broker's count, and each consumer has seen one.
//
// Mutation: count the failures in the consumer's memory.
func TestABatchThatMovesAtEveryFailureIsStillTriedAlone(t *testing.T) {
	t.Parallel()
	m := &mailbox{budget: 25, mail: letters(6), fails: anyOf(2)}
	for range 3 {
		m.tried = queue.TriedAlone{} // a new consumer
		m.drain()
	}
	if len(m.done) != 5 {
		t.Fatalf("after three drains on three consumers %v were done, want the five that never fail", m.done)
	}
}

// MAIL A TRIAL HAS NOT REACHED IS KEPT IN THE DRAIN, and lane mail landing
// meanwhile runs next, whole, without ending the trial.
//
// Mutation: forget which messages are being tried when lane mail joins, and they
// run as one again.
func TestLaneMailRunsBetweenTheTurnsOfATrial(t *testing.T) {
	t.Parallel()
	attempt := map[int]int{}
	left := queue.NewDispatch(letters(4), func(*events.Event) string { return "one" },
		func(l *letter) *events.Event { return l.ev },
		func(l *letter) queue.Attempt { return queue.Attempt{Nth: max(attempt[l.n], 1), Budget: 25} },
		&queue.TriedAlone{})
	for n := range 4 {
		attempt[n] = 3
	}
	whole, _ := left.Next()
	if settled := left.Ran(whole, queue.OutcomeNak); len(settled) != 0 {
		t.Fatalf("the failure that opens the trial settled %v, want nothing yet", numbers(settled))
	}
	first, _ := left.Next()
	left.Ran(first, queue.OutcomeAck)

	person := newLetter(50)
	queue.Prioritize(person.ev)
	left.Join([]*letter{person})
	var got [][]int
	for {
		part, ok := left.Next()
		if !ok {
			break
		}
		got = append(got, numbers(part.Items))
		left.Ran(part, queue.OutcomeAck)
	}
	want := [][]int{{50}, {1}, {2}, {3}}
	if !slices.EqualFunc(got, want, func(a, b []int) bool { return slices.Equal(a, b) }) {
		t.Fatalf("the rest ran as %v, want the person's message and then the trial, %v", got, want)
	}
}
