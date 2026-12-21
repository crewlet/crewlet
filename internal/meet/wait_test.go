package meet_test

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/meet"
)

// waitCall is a wait call's bound, as the wait tool states it.
const waitCall = 4 * time.Minute

// A WAIT THAT WOULD LEAVE EVERY SEAT IN THE MEET WAITING IS REFUSED: a meet
// wait ends at any message, so the meet is stuck only once nobody is left to
// say one. A seat whose turn is still starting may speak; one that declined
// or left, or whose run cannot speak, may not; a parked run waits for good
// and a wait call only until its bound.
//
// Mutation: count the waiter itself, a declined seat or a seat whose run
// cannot speak, or take a passed wait call as live, and a verdict flips.
func TestAWaitThatWouldLeaveEverySeatInTheMeetWaitingIsRefused(t *testing.T) {
	t.Parallel()
	m := joined(t) // lead and eng joined, qa declined
	lead, err := m.Wait("lead", "job-1", opened.Add(waitCall), opened, nil)
	if err != nil {
		t.Fatalf("lead's wait with eng free = %v, want it waiting", err)
	}
	if p, _ := lead.Participant("lead"); p.Waiting == nil || p.Waiting.Job != "job-1" ||
		!p.Waiting.Until.Equal(opened.Add(waitCall)) {
		t.Fatalf("lead waits %+v, want job-1 until its bound", p.Waiting)
	}
	if _, err := lead.Wait("eng", "job-2", opened.Add(waitCall), opened, nil); !errors.Is(err, meet.ErrEveryoneWaits) {
		t.Errorf("eng's wait while lead waits = %v, want ErrEveryoneWaits", err)
	}
	if _, err := lead.Wait("eng", "job-2", time.Time{}, opened.Add(waitCall+time.Second), nil); err != nil {
		t.Errorf("eng's wait after lead's call passed its bound = %v, want it waiting", err)
	}
	parked, err := m.Wait("lead", "job-1", time.Time{}, opened, nil)
	if err != nil {
		t.Fatalf("lead parks = %v", err)
	}
	if _, err := parked.Wait("eng", "job-2", time.Time{}, opened.Add(time.Hour), nil); !errors.Is(err,
		meet.ErrEveryoneWaits) {
		t.Errorf("eng's wait an hour after lead parked = %v, want ErrEveryoneWaits", err)
	}

	mute := func(p meet.Participant) bool { return p.Seat != "eng" }
	if _, err := m.Wait("lead", "job-1", time.Time{}, opened, mute); !errors.Is(err, meet.ErrEveryoneWaits) {
		t.Errorf("lead's wait beside an eng whose run cannot speak = %v, want ErrEveryoneWaits", err)
	}
	starting, _ := called(t) // eng called, its turn starting
	if _, err := starting.Wait("lead", "job-1", time.Time{}, opened, mute); err != nil {
		t.Errorf("lead's wait while eng's turn starts = %v, want it waiting", err)
	}
}

// A WAIT IS A JOINED SEAT'S, IN AN OPEN MEET, FOR A JOB: a seat that declined
// or left has nothing to wait on, and a closed meet carries no more messages.
func TestAWaitIsAJoinedSeatsInAnOpenMeet(t *testing.T) {
	t.Parallel()
	m := joined(t)
	closed, _, err := m.Close("lead", meet.CloseOutcome, opened)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		m         meet.Meet
		seat, job string
		want      error
	}{
		"a declined seat":  {m, "qa", "job-3", meet.ErrNotParticipant},
		"a seat not in it": {m, "ops", "job-4", meet.ErrNotParticipant},
		"a closed meet":    {closed, "lead", "job-1", meet.ErrClosed},
	} {
		if _, err := c.m.Wait(c.seat, c.job, time.Time{}, opened, nil); !errors.Is(err, c.want) {
			t.Errorf("%s: Wait = %v, want %v", name, err, c.want)
		}
	}
	if _, err := m.Wait("lead", "", time.Time{}, opened, nil); err == nil {
		t.Error("a wait naming no job was taken")
	}
}

// OF TWO SEATS WAITING AT ONCE, AS THE LAST TWO FREE, EXACTLY ONE IS REFUSED:
// each wait is decided inside the record's compare-and-swap, so the second to
// land reads the first.
//
// Mutation: decide a wait off a read made before the write, and both wait.
func TestOfTheLastTwoSeatsToWaitAtOnceExactlyOneIsRefused(t *testing.T) {
	t.Parallel()
	s, m := stored(t)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, seat := range []string{"lead", "eng"} {
		wg.Go(func() {
			_, errs[i] = s.Update(t.Context(), m.ID, func(m meet.Meet) (meet.Meet, error) {
				return m.Wait(seat, "job-"+seat, time.Time{}, opened, nil)
			})
		})
	}
	wg.Wait()
	refused := 0
	for _, err := range errs {
		switch {
		case errors.Is(err, meet.ErrEveryoneWaits):
			refused++
		case err != nil:
			t.Fatalf("a wait failed: %v", err)
		}
	}
	if refused != 1 {
		t.Fatalf("%d of two waits refused (%v), want exactly one", refused, errs)
	}
}

// A WAIT IS CLEARED BY ITS OWN JOB ONLY: a wait the seat began since, or one a
// close or a leave cleared, is left as it stands.
//
// Mutation: clear whatever the seat waits for, and a later wait is undone by
// the earlier call's return.
func TestAWaitIsClearedByItsOwnJobOnly(t *testing.T) {
	t.Parallel()
	m, err := joined(t).Wait("lead", "job-1", opened.Add(waitCall), opened, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Unwait("lead", "job-9", opened); !errors.Is(err, meet.ErrNoChange) {
		t.Errorf("another job's clear = %v, want ErrNoChange", err)
	}
	cleared, err := m.Unwait("lead", "job-1", opened)
	if p, _ := cleared.Participant("lead"); err != nil || p.Waiting != nil {
		t.Errorf("its own job's clear = %v, lead waits %+v; want it cleared", err, p.Waiting)
	}
	if _, err := cleared.Unwait("lead", "job-1", opened); !errors.Is(err, meet.ErrNoChange) {
		t.Errorf("a second clear = %v, want ErrNoChange", err)
	}
}

// A WAIT THAT HEARD NOTHING NAMES WHO OWES AN ANSWER: every seat still in the
// meet asked after it last spoke, never the waiter, nor a seat that left.
//
// Mutation: drop the in-meet check, or compare with >=, and the list differs.
func TestAWaitNamesWhoWasAskedAndHasNotAnswered(t *testing.T) {
	t.Parallel()
	m := joined(t)
	if got := m.Owed("lead"); len(got) != 0 {
		t.Errorf("before anyone is asked, owed %v, want none", got)
	}
	m, _, _ = m.Send("lead", nil, true, false, opened) // asks eng (and qa, declined)
	if got := m.Owed("lead"); !slices.Equal(got, []string{"eng"}) {
		t.Errorf("after lead asks, owed %v, want [eng]", got)
	}
	if left, _, err := m.Leave("eng", meet.ReasonEnded, opened); err != nil || len(left.Owed("lead")) != 0 {
		t.Errorf("after eng leaves unanswered, owed %v (%v), want none", left.Owed("lead"), err)
	}
	m, _, _ = m.Send("eng", nil, false, false, opened)
	if got := m.Owed("lead"); len(got) != 0 {
		t.Errorf("after eng answers, owed %v, want none", got)
	}
	m, _, _ = m.Send("eng", []string{"lead"}, true, false, opened)
	if got := m.Owed("lead"); len(got) != 0 {
		t.Errorf("the waiter names itself: owed %v", got)
	}
}

// A MEET COUNTS ITS SEATS STILL IN IT: called or joined, never one that
// declined or left, so the last leave is the one that leaves fewer than two.
//
// Mutation: count a declined or left seat, or leave out a called one, and a
// count is off.
func TestAMeetCountsTheSeatsStillInIt(t *testing.T) {
	t.Parallel()
	m := joined(t) // lead and eng joined, qa declined
	if got := m.Seated(); got != 2 {
		t.Errorf("lead and eng joined beside a declined qa: %d seated, want 2", got)
	}
	left, _, err := m.Leave("eng", meet.ReasonEnded, opened)
	if err != nil {
		t.Fatalf("eng leaves: %v", err)
	}
	if got := left.Seated(); got != 1 {
		t.Errorf("after eng left: %d seated, want 1", got)
	}
	starting, _ := called(t) // eng called, its turn starting
	if got := starting.Seated(); got != 2 {
		t.Errorf("lead joined, eng called: %d seated, want 2", got)
	}
}
