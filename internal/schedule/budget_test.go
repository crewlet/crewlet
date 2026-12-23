package schedule

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/org"
)

// hungMailboxes is a node on which some seats' mailbox checks never answer.
type hungMailboxes struct {
	seats map[uuid.UUID]string
	asked []string
}

func hangMailboxes(handles ...string) *hungMailboxes {
	m := &hungMailboxes{seats: map[uuid.UUID]string{}}
	for _, h := range handles {
		m.seats[uuid.MustParse(seatScopeID(h))] = h
	}
	return m
}

func (m *hungMailboxes) ConfirmMailbox(ctx context.Context, seat uuid.UUID) error {
	handle, hung := m.seats[seat]
	if !hung {
		return nil
	}
	m.asked = append(m.asked, handle)
	<-ctx.Done()
	return ctx.Err()
}

// seatsOrg is n seats s0 on, each running schedules of its own.
func seatsOrg(n int, schedules ...org.Schedule) *org.Organization {
	o := &org.Organization{Name: "Acme"}
	for i := range n {
		h := fmt.Sprintf("s%d", i)
		o.Roles = append(o.Roles, &org.Role{Name: h, DeclaredHandle: h, Schedules: schedules})
	}
	return o
}

// A SEAT WHOSE MAILBOX CHECK HANGS HOLDS UP NOBODY ELSE for more than the tick it
// first does so on: asked once a tick and behind the others from then on, two of
// them in turn, and its own fires are recorded as missed all the same. Mutation:
// ask in the order the fires came due, and the first hung seat is the last thing
// any tick reaches; ask the mailbox before the ceiling, and its fires wait for
// ever.
func TestAHungMailboxHoldsUpNobodyElse(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		boxes := hangMailboxes("s0", "s1")
		book := &followUpBook{}
		h := build(t, seatsOrg(4, manySchedules(2)...), withBook(book), func(o *Options) { o.Mailboxes = boxes })
		h.seed(tickAt(8, 59, 30))
		book.put(followUpOf("s2", tickAt(9, 0, 0), ""))
		var sent []int
		for i := range 5 {
			start := time.Now()
			sent = append(sent, h.tick(tickAt(9, 0, 10+10*i)))
			if took := time.Since(start); took != claimBudget {
				t.Fatalf("tick %d took %v, want %v", i, took, claimBudget)
			}
		}
		// s2's follow-up on the first tick, though s0 took all the schedules'
		// time; the healthy seats' four fires once both hung seats are known.
		if want := []int{1, 0, 4, 0, 0}; !slices.Equal(sent, want) {
			t.Fatalf("the ticks sent %v, want %v", sent, want)
		}
		if want := []string{"s0", "s1", "s0", "s1", "s0"}; !slices.Equal(boxes.asked, want) {
			t.Fatalf("the hung mailboxes were asked in the order %v, want each once a tick, in turn", boxes.asked)
		}
		h.tick(tickAt(11, 1, 0))
		missed := 0
		for _, row := range h.ledger.rows(t) {
			if row.Outcome == OutcomeSkippedCatchup {
				missed++
			}
		}
		if missed != 4 || h.waiting() != 0 {
			t.Fatalf("%d fires recorded as missed and %d waiting, want both hung seats' two", missed, h.waiting())
		}
	})
}

// EACH SEAT'S MAILBOX IS ASKED ONCE A TICK, for its schedules and its follow-ups
// together, and what waited for it goes out once it answers. Mutation: ask for
// each fire, and a hung check takes the follow-ups' time as well.
func TestAMailboxIsAskedOnceATick(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		boxes := hangMailboxes("s0")
		book := &followUpBook{}
		book.put(followUpOf("s0", tickAt(9, 0, 0), ""))
		h := build(t, seatsOrg(1, manySchedules(3)...), withBook(book), func(o *Options) { o.Mailboxes = boxes })
		h.seed(tickAt(8, 59, 30))
		start := time.Now()
		h.tick(tickAt(9, 0, 10))
		if took := time.Since(start); took != claimBudget || len(boxes.asked) != 1 || h.waiting() != 3 {
			t.Fatalf("the tick took %v over %d checks with %d waiting, want %v, one and all three", took,
				len(boxes.asked), h.waiting(), claimBudget)
		}
		clear(boxes.seats)
		if got := h.tick(tickAt(9, 0, 20)); got != 4 {
			t.Fatalf("Tick = %d once the mailbox answered, want the three fires and the follow-up", got)
		}
	})
}

// NOR DO A HUNG SEAT'S FOLLOW-UPS hold up another seat's, though theirs came due
// first: its mailbox check hangs, or its claim does. Mutation: send them as they
// came due, or put behind only a mailbox, and the other's never goes out.
func TestAHungSeatsFollowUpsHoldUpNobodyElse(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		for _, hangs := range []string{"mailbox", "claim"} {
			first := followUpOf("s0", tickAt(9, 0, 0), "")
			book := &followUpBook{}
			book.put(first)
			book.put(followUpOf("s1", tickAt(9, 0, 5), ""))
			fleet := &silentFleet{Fleet: memory.NewFleet(), stall: deaf}
			boxes := hangMailboxes()
			if hangs == "mailbox" {
				boxes = hangMailboxes("s0")
			} else {
				fleet.unreadable = first.ID.String()
			}
			h, _ := onFleet(t, fleet, seatsOrg(2), withBook(book), func(o *Options) { o.Mailboxes = boxes })
			one, two := h.tick(tickAt(9, 0, 10)), h.tick(tickAt(9, 0, 20))
			if one != 0 || two != 1 {
				t.Fatalf("its %s hangs: the ticks sent %d and %d, want the healthy seat's on the second", hangs, one, two)
			}
		}
	})
}

// TWO HUNG SEATS' FOLLOW-UPS TAKE TURNS, as their schedules' fires do. Mutation:
// take the ones behind as they came due, and the second is asked once and never
// again.
func TestHungSeatsFollowUpsTakeTurns(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		boxes := hangMailboxes("s0", "s1")
		book := &followUpBook{}
		book.put(followUpOf("s0", tickAt(9, 0, 0), ""))
		book.put(followUpOf("s1", tickAt(9, 0, 5), ""))
		h := build(t, seatsOrg(2), withBook(book), func(o *Options) { o.Mailboxes = boxes })
		for i := range 5 {
			h.tick(tickAt(9, 0, 10+10*i))
		}
		if want := []string{"s0", "s1", "s0", "s1", "s0"}; !slices.Equal(boxes.asked, want) {
			t.Fatalf("the hung mailboxes were asked in the order %v, want %v", boxes.asked, want)
		}
	})
}

// A SEAT IS BEHIND UNTIL A TICK SENDS ITS FIRES AND HOLDS UP NONE: one whose first
// schedule's claim hangs and whose second is sent on the same tick still goes last
// on the next, and in its own place once nothing of it waits. Mutation: take any
// fire sent for the end of it, and its hung claim comes before the other seat's
// fires every time; never take it for one, and it goes last for good.
func TestASeatIsBehindUntilNothingOfItWaits(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet := &silentFleet{Fleet: memory.NewFleet(), unreadable: seatScopeID("s0") + "|a",
			stall: func(context.Context) { time.Sleep(6 * time.Second) }}
		h, _ := onFleet(t, fleet, seatsOrg(2, org.Schedule{Name: "a", Cron: "* * * * *", Task: "x"},
			org.Schedule{Name: "b", Cron: "* * * * *", Task: "x"}))
		h.seed(tickAt(8, 59, 30))
		if got := h.tick(tickAt(9, 0, 10)); got != 3 {
			t.Fatalf("Tick = %d, want every fire but the hung one", got)
		}
		h.tick(tickAt(9, 1, 10))
		s0, s1 := seatInbox("s0"), seatInbox("s1")
		if got := h.q.inboxTopics()[3:]; !slices.Equal(got, []string{s1, s1}) {
			t.Fatalf("the second tick sent to %v, want the other seat's two fires", got)
		}
		fleet.unreadable = ""
		if got := h.tick(tickAt(9, 1, 20)); got != 3 {
			t.Fatalf("Tick = %d once the claim answered, want the three that waited", got)
		}
		h.tick(tickAt(9, 2, 10))
		if got := h.q.inboxTopics()[8:]; !slices.Equal(got, []string{s0, s0, s1, s1}) {
			t.Fatalf("the seat nothing waits for was sent to in the order %v", got)
		}
	})
}

// NOR IS IT BEHIND FOR LONGER THAN A FIRE MAY WAIT: one whose fires were recorded
// as missed is sent none that would end it. Mutation: keep it there, and it goes
// last on every tick until its next fire is sent.
func TestASeatIsNotBehindPastTheCeiling(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		boxes := hangMailboxes("s0")
		h := build(t, seatsOrg(2, org.Schedule{Name: "a", Cron: "0 9,14 * * *", Task: "x"}),
			func(o *Options) { o.Mailboxes = boxes })
		h.seed(tickAt(8, 59, 30))
		h.tick(tickAt(9, 0, 10))
		h.tick(tickAt(9, 0, 20))
		h.tick(tickAt(11, 1, 0))
		clear(boxes.seats)
		h.tick(tickAt(14, 0, 10))
		s0, s1 := seatInbox("s0"), seatInbox("s1")
		if got := h.q.inboxTopics(); !slices.Equal(got, []string{s1, s0, s1}) {
			t.Fatalf("the seats were sent to in the order %v, want s1 at 09:00 and both in their own order at 14:00", got)
		}
	})
}

// THE FOLLOW-UPS HAVE A BUDGET OF THEIR OWN, on their claims too: a store that
// answers nothing costs the tick that much for them, and none is lost. Mutation:
// send them without one, and the tick takes as long as there are follow-ups.
func TestASilentStoreEndsTheFollowUps(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		for name, c := range map[string]struct {
			stall func(context.Context)
			asked int
		}{
			"each claim fails after a while": {func(context.Context) { time.Sleep(4 * time.Second) }, 3},
			"a claim never answers":          {deaf, 1},
		} {
			fleet := &silentFleet{Fleet: memory.NewFleet(), silent: true, stall: c.stall}
			book := &followUpBook{page: 5}
			for range 20 {
				book.put(followUpOf("qa", tickAt(9, 0, 0), ""))
			}
			h, _ := onFleet(t, fleet, seatOnlyOrg(), withBook(book))
			start := time.Now()
			h.tick(tickAt(9, 0, 10))
			if took := time.Since(start); took >= claimBudget+4*time.Second || fleet.asked != c.asked {
				t.Fatalf("%s: the tick took %v over %d claims, want %d in %v", name, took, fleet.asked, c.asked, claimBudget)
			}
			fleet.silent = false
			if got := h.tick(tickAt(9, 0, 20)); got != 20 {
				t.Fatalf("%s: sent %d follow-ups once the store answered, want all 20", name, got)
			}
		}
	})
}
