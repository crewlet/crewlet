package queue_test

import (
	"fmt"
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
	// stops is what stops the drain once a turn has run.
	stops func(turn []int, worked bool) stop

	drains, nth int // the drains so far, and the highest delivery in the one running
	turns       [][]int
	done, dead  []int
	// alone is the deliveries each message failed a turn of its own on.
	alone map[int][]int
}

// stop is what ends a drain ahead of its mail: a hold, over which the rest waits
// unspent, or the seat moving, which hands it to another consumer, one delivery
// spent.
type stop int

const (
	goesOn stop = iota
	held
	moved
)

type letter struct {
	n, nth int
	ev     *events.Event
	bytes  int
	failed string // the failed turn it comes back from
}

func (l *letter) size() int { return l.bytes }

// bag is how a plan reads letters of a budget of 25, each on the delivery nth says.
func bag(nth func(*letter) int) queue.Mail[*letter] {
	return queue.Mail[*letter]{
		EventOf:    func(l *letter) *events.Event { return l.ev },
		Attempt:    func(l *letter) queue.Attempt { return queue.Attempt{Nth: nth(l), Budget: 25} },
		Size:       (*letter).size,
		FailedWith: func(l *letter) string { return l.failed },
	}
}

func itsOwn(l *letter) int { return l.nth }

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
	mail := bag(itsOwn)
	mail.Attempt = func(l *letter) queue.Attempt { return queue.Attempt{Nth: l.nth, Budget: m.budget} }
	left := queue.NewDispatch(m.mail, func(*events.Event) string { return "one" }, mail, nil, &m.tried)
	m.nth = 0
	for _, l := range m.mail {
		m.nth = max(m.nth, l.nth)
	}
	m.mail = nil
	m.drains++
	if m.alone == nil {
		m.alone = map[int][]int{}
	}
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
		worked := !m.fails(turn)
		if worked {
			m.done = append(m.done, numbers(left.Ran(part, queue.OutcomeAck))...)
		} else {
			if len(turn) == 1 {
				m.alone[turn[0]] = append(m.alone[turn[0]], part.Items[0].nth)
			}
			m.spend(left.Ran(part, queue.OutcomeNak))
		}
		if m.stops == nil {
			continue
		}
		switch m.stops(turn, worked) {
		case held:
			m.mail = append(m.mail, left.Rest()...)
			return
		case moved:
			m.spend(left.Rest())
			m.tried = queue.TriedAlone{}
			return
		case goesOn:
		}
	}
}

// spend puts ls back one delivery older, or with the dead letters.
func (m *mailbox) spend(ls []*letter) {
	for _, l := range ls {
		if l.nth >= m.budget {
			m.dead = append(m.dead, l.n)
			continue
		}
		l.nth++
		m.mail = append(m.mail, l)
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
// it stands, and is found at the third failure, or one later for each that is to
// blame at the front past the second.
//
// Mutation: never open a trial, and the others are done only at the end; start
// each trial with the oldest, and three at the front end every one.
func TestAPoisonedMessageTakesNoOtherOfItsBatchWithIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		bad []int
		// by is the drain every other message is done in.
		by int
	}{
		"at the front":          {bad: []int{0}, by: 3},
		"in the middle":         {bad: []int{6}, by: 3},
		"at the end":            {bad: []int{12}, by: 3},
		"two":                   {bad: []int{0, 1}, by: 3},
		"two apart":             {bad: []int{3, 9}, by: 3},
		"three past the front":  {bad: []int{4, 5, 6}, by: 3},
		"three at the front":    {bad: []int{0, 1, 2}, by: 4},
		"all but the last one":  {bad: []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}, by: 13},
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

// AN OUTAGE COSTS A BATCH ONE TURN MORE A ROUND, never one per message, until the
// last fifth of its budget, where every message has a turn alone, and has one
// again at its last delivery.
//
// Mutation: go on past the first three, and the third drain has thirteen more;
// past the first one after it, and the fourth has three.
func TestABatchAllOfWhichFailsStaysOneTurn(t *testing.T) {
	t.Parallel()
	m := &mailbox{budget: 25, mail: letters(13), fails: func([]int) bool { return true }}
	for range 6 {
		m.drain()
	}
	if got, want := sizes(m.turns), "13 13 13 1 1 1 13 1 13 1 13 1 "; got != want {
		t.Fatalf("six drains took turns of %s, want %s", got, want)
	}
	m.empty(t)
	// Drains 1 to 19 and 21 to 24 run it whole; the first trial takes three turns
	// and those of drains 4 to 19 and 21 to 24 one; drains 20 and 25 are thirteen.
	if got, want := len(m.turns), 23+3+20+2*13; got != want {
		t.Errorf("a batch of 13 took %d turns to its dead letters, want %d", got, want)
	}
	if len(m.dead) != 13 {
		t.Errorf("%d messages were dead-lettered, want all 13", len(m.dead))
	}
}

// ONCE AN OUTAGE ENDS, HEALTHY MAIL IS DONE BY THE NEXT TRIAL, beside messages
// that always fail: in the next round, or one later for each of those whose turn
// alone is due first. At no point in the budget does it wait for its end.
//
// Mutation: try the batch alone only as its delivery count doubles, or remember
// what a trial left untried as tried, and it waits past the next rounds; share the
// last delivery's turn, and an outage ending just before it takes all with it.
func TestHealthyMailIsDoneAsSoonAsAnOutageEnds(t *testing.T) {
	t.Parallel()
	// One in every place: which message's turn alone is due as the outage ends
	// goes round, and it is that one that must not end the others' trial for good.
	toBlame := [][]int{{0, 1, 2, 3}}
	for n := range 13 {
		toBlame = append(toBlame, []int{n})
	}
	for _, bad := range toBlame {
		for over := 1; over < 25; over++ {
			t.Run(fmt.Sprintf("%v always fail, over after round %d", bad, over), func(t *testing.T) {
				t.Parallel()
				m := &mailbox{budget: 25, mail: letters(13)}
				m.fails = func(turn []int) bool { return m.drains <= over || anyOf(bad...)(turn) }
				for range min(max(over, 2)+1+len(bad), 25) {
					m.drain()
				}
				if want := 13 - len(bad); len(m.done) != want {
					t.Errorf("after round %d messages %v were done, want the %d healthy ones", m.drains, m.done, want)
				}
				m.empty(t)
				slices.Sort(m.dead)
				if !slices.Equal(m.dead, bad) {
					t.Errorf("dead-lettered %v, want only what always fails, %v", m.dead, bad)
				}
			})
		}
	}
}

// AN OLDER MESSAGE WAITS FOR NO NEWER ONE'S TURNS: one that always fails joins it
// late in an outage, on a lower delivery, and costs it one round at most.
//
// Mutation: order a trial by the delivery each last failed alone on, and the newer
// one is tried first for up to eight rounds.
func TestANewerPoisonedMessageIsNotTriedAheadOfAnOlderOneForEver(t *testing.T) {
	t.Parallel()
	const old, poison = 0, 1
	for lands := 1; lands <= 14; lands++ {
		for lasts := 1; lasts <= 6; lasts++ {
			down := true
			m := &mailbox{budget: 25, mail: letters(1),
				fails: func(turn []int) bool { return down || slices.Contains(turn, poison) }}
			for range lands {
				m.drain()
			}
			m.mail = append(m.mail, newLetter(poison))
			for range lasts {
				m.drain()
			}
			down = false
			rounds := 0
			for ; !slices.Contains(m.done, old) && rounds <= m.budget; rounds++ {
				m.drain()
			}
			if rounds > 2 {
				t.Errorf("the poisoned message landing after %d failures, %d before the outage ended: "+
					"the older one was done %d rounds after it, want 2 at most", lands, lasts, rounds)
			}
		}
	}
}

// NO MESSAGE IS DEAD-LETTERED FOR A STOP: a hold spends nothing however often the
// seat is held, and five moves from the first late turn on still leave each a
// turn. What is dead-lettered has failed a late turn of its own.
//
// Mutation: have the first turn alone late in the budget at the last delivery, and
// one move takes the twelve that waited behind it.
func TestAStopDeadLettersNothingThatHasNotFailedAlone(t *testing.T) {
	t.Parallel()
	const late = 20
	for name, tc := range map[string]struct {
		bad   []int
		stop  stop
		stops int // how many times at most
	}{
		"held after every turn that works":                     {stop: held, stops: 99},
		"held after every turn that works, one always failing": {bad: []int{0}, stop: held, stops: 99},
		"moved five times":                                     {stop: moved, stops: 5},
		"moved five times, one always failing":                 {bad: []int{6}, stop: moved, stops: 5},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := &mailbox{budget: 25, mail: letters(13)}
			m.fails = func(turn []int) bool {
				return anyOf(tc.bad...)(turn) || m.nth < late
			}
			left := tc.stops
			m.stops = func(_ []int, worked bool) stop {
				if !worked || left == 0 {
					return goesOn
				}
				left--
				return tc.stop
			}
			m.empty(t)
			slices.Sort(m.dead)
			if !slices.Equal(m.dead, tc.bad) || len(m.done) != 13-len(tc.bad) {
				t.Errorf("done %v, dead-lettered %v, want only what always fails dead-lettered, %v",
					m.done, m.dead, tc.bad)
			}
			for _, n := range m.dead {
				if !slices.ContainsFunc(m.alone[n], func(nth int) bool { return nth >= late }) {
					t.Errorf("message %d was dead-lettered having failed alone at deliveries %v, want one from "+
						"the %dth on", n, m.alone[n], late)
				}
			}
		})
	}
}

// A TRIAL A HOLD INTERRUPTS GOES ON AS IT LIFTS: its messages are not one failing
// turn again, which would repeat, unspent, at every hold.
//
// Mutation: keep which messages are being tried in the drain, not the consumer.
func TestATrialGoesOnAfterAHold(t *testing.T) {
	t.Parallel()
	m := &mailbox{budget: 25, mail: letters(5), fails: anyOf(4)}
	m.stops = func(_ []int, worked bool) stop {
		if worked {
			return held
		}
		return goesOn
	}
	for range 7 {
		m.drain()
	}
	if got, want := sizes(m.turns), "5 5 5 1 1 1 1 1 "; got != want {
		t.Fatalf("a trial held after every turn that worked took turns of %s, want %s", got, want)
	}
}

// ONLY WHAT FAILED ALONE IS TO BLAME once a turn of the key succeeds: what a trial
// left untried shares no turn with it.
//
// Mutation: mark every message remembered of the key, and the healthy two wait
// behind the one that fails.
func TestOnlyWhatFailedAloneIsToBlame(t *testing.T) {
	t.Parallel()
	m := &mailbox{budget: 25, mail: letters(5)}
	m.fails = func(turn []int) bool { return m.drains <= 3 || anyOf(0)(turn) }
	for range 3 {
		m.drain() // 0, 1 and 2 fail alone in the outage; 3 and 4 are left untried
	}
	batch := m.mail
	m.mail = []*letter{newLetter(9)}
	m.drain() // the outage over, a new message of the key succeeds
	m.mail, m.turns = batch, nil
	m.drain()
	if !slices.ContainsFunc(m.turns, func(turn []int) bool { return slices.Equal(turn, []int{3, 4}) }) {
		t.Fatalf("the round took turns %v, want one of the two left untried, 3 and 4", m.turns)
	}
	m.drain()
	if slices.Sort(m.done); !slices.Equal(m.done, []int{1, 2, 3, 4, 9}) {
		t.Errorf("done a round later: %v, want all but the one that always fails", m.done)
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
	// Each round's last turn but the new message's own is the trial's one.
	if got := sizes(m.turns); got != "5 1 1 6 1 " {
		t.Fatalf("the drain a message arrived in and the next took turns of %s, want 5 1 1 and then 6 1", got)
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
		bag(func(l *letter) int { return max(attempt[l.n], 1) }), nil, &queue.TriedAlone{})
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

// WAITING IS NO FAILURE. A turn whose messages are set aside, for its conversation's box say,
// has none of them tried alone however often they came back before, and they are one turn again
// once handed back. One set aside in the middle of a trial ends it for no other: the rest have
// their own turns, and its own is still to come.
//
// Mutation: take [queue.OutcomeAside] as a failure in Ran, or forget there what is being tried.
func TestATurnSetAsideCountsAsNoFailure(t *testing.T) {
	t.Parallel()
	var tried queue.TriedAlone
	drain := func(ls []*letter) *queue.Dispatch[*letter] {
		return queue.NewDispatch(ls, func(*events.Event) string { return "one" }, bag(itsOwn), nil, &tried)
	}
	next := func(d *queue.Dispatch[*letter], want ...int) queue.Partition[*letter] {
		t.Helper()
		part, _ := d.Next()
		if got := numbers(part.Items); !slices.Equal(got, want) {
			t.Fatalf("the next turn holds %v, want %v", got, want)
		}
		return part
	}
	mail := letters(4)
	for _, l := range mail {
		l.nth = 3 // the delivery whose failure has them tried alone
	}

	for range 5 {
		left := drain(mail)
		if back := left.Ran(next(left, 0, 1, 2, 3), queue.OutcomeAside); len(back) != len(mail) {
			t.Fatalf("a turn set aside settled %v, want all it held", numbers(back))
		}
		if rest := left.Rest(); len(rest) != 0 {
			t.Fatalf("a turn set aside left %v to run", numbers(rest))
		}
	}

	left := drain(mail)
	left.Ran(next(left, 0, 1, 2, 3), queue.OutcomeNak)
	waits := next(left, 0)
	if back := left.Ran(waits, queue.OutcomeAside); !slices.Equal(numbers(back), []int{0}) {
		t.Fatalf("a message set aside in a trial settled %v, want itself alone", numbers(back))
	}
	for n := 1; n < len(mail); n++ {
		left.Ran(next(left, n), queue.OutcomeAck)
	}
	next(drain(append(waits.Items, newLetter(len(mail)))), 0)
}
