package meet_test

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/named"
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
	lead, err := m.Wait("lead", "job-1", opened.Add(waitCall), opened, 0, nil)
	if err != nil {
		t.Fatalf("lead's wait with eng free = %v, want it waiting", err)
	}
	if p, _ := lead.Participant("lead"); p.Waiting == nil || p.Waiting.Job != "job-1" ||
		!p.Waiting.Until.Equal(opened.Add(waitCall)) {
		t.Fatalf("lead waits %+v, want job-1 until its bound", p.Waiting)
	}
	if _, err := lead.Wait("eng", "job-2", opened.Add(waitCall), opened, 0, nil); !errors.Is(err, meet.ErrEveryoneWaits) {
		t.Errorf("eng's wait while lead waits = %v, want ErrEveryoneWaits", err)
	}
	if _, err := lead.Wait("eng", "job-2", time.Time{}, opened.Add(waitCall+time.Second), 0, nil); err != nil {
		t.Errorf("eng's wait after lead's call passed its bound = %v, want it waiting", err)
	}
	parked, err := m.Wait("lead", "job-1", time.Time{}, opened, 0, nil)
	if err != nil {
		t.Fatalf("lead parks = %v", err)
	}
	if _, err := parked.Wait("eng", "job-2", time.Time{}, opened.Add(time.Hour), 0, nil); !errors.Is(err,
		meet.ErrEveryoneWaits) {
		t.Errorf("eng's wait an hour after lead parked = %v, want ErrEveryoneWaits", err)
	}

	mute := func(p meet.Participant) bool { return p.Seat != "eng" }
	if _, err := m.Wait("lead", "job-1", time.Time{}, opened, 0, mute); !errors.Is(err, meet.ErrEveryoneWaits) {
		t.Errorf("lead's wait beside an eng whose run cannot speak = %v, want ErrEveryoneWaits", err)
	}
	starting, _ := called(t) // eng called, its turn starting
	if _, err := starting.Wait("lead", "job-1", time.Time{}, opened, 0, mute); err != nil {
		t.Errorf("lead's wait while eng's turn starts = %v, want it waiting", err)
	}
}

// said is m with a message from from to to's keys, to everyone else where to is
// empty; an empty from is Crewlet's own word.
func said(t *testing.T, m meet.Meet, from string, to ...string) meet.Meet {
	t.Helper()
	next, _, err := m.Send(from, to, false, "", opened)
	if err != nil {
		t.Fatalf("%q speaks: %v", from, err)
	}
	return next
}

// A WAIT IS OVER ONCE SOMETHING IS SAID TO WHOEVER WAITS, though its call has not
// returned and its mark stands: a seat that speaks and then waits is not told that
// everyone waits. A message to somebody else ends no wait, and a wait begun after
// the message was handed over is live again.
//
// Mutation: go by the mark alone, end a wait at any message in the meet, leave out
// Crewlet's own words, or keep as unread what a wait's run was handed, and a verdict
// flips.
func TestAWaitIsOverOnceSomethingIsSaidToWhoeverWaits(t *testing.T) {
	t.Parallel()
	waits := func(t *testing.T, m meet.Meet, key string, read int) meet.Meet {
		t.Helper()
		next, err := m.Wait(key, "job-"+key, opened.Add(waitCall), opened, read, nil)
		if err != nil {
			t.Fatalf("%s's wait, message %d read = %v, want it waiting", key, read, err)
		}
		return next
	}
	m := waits(t, joined(t), "eng", 0)
	spoke := said(t, m, "lead")
	if p, _ := spoke.Participant("eng"); p.Waiting == nil {
		t.Fatal("a message took eng's wait off the record; its call is still waiting")
	}
	waits(t, spoke, "lead", 0)
	waits(t, said(t, m, ""), "lead", 0)

	three, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "lead", TurnID: "turn-1",
		LaunchID: "launch-1"}, Summary: "settle it", Work: meet.Ref{Kind: named.WorkItem, ID: "t-1"}},
		[]meet.Participant{{Seat: "eng", State: meet.StateCalled}, {Seat: "ops", State: meet.StateCalled}}, opened)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	for _, seat := range []string{"eng", "ops"} {
		if three, _, err = three.Join(seat, meet.HowStarted, "launch-"+seat, "turn-"+seat, opened); err != nil {
			t.Fatalf("%s joins: %v", seat, err)
		}
	}
	both := said(t, waits(t, waits(t, three, "eng", 0), "ops", 0), "lead", "eng")
	if _, err := waits(t, both, "eng", both.Seq).Wait("lead", "job-lead", opened.Add(waitCall), opened, 0,
		nil); !errors.Is(err, meet.ErrEveryoneWaits) {
		t.Errorf("lead's wait beside ops, whom nothing was said to, and eng, who waits again = %v, "+
			"want ErrEveryoneWaits", err)
	}
}

// NOBODY IS REFUSED A WAIT THAT A MESSAGE ON ITS WAY WILL END, whoever else waits:
// refused, it would be told that nobody is left to speak while somebody has. A
// message it was handed is none, and neither is one said before it came back.
//
// Mutation: refuse beside waiting seats whatever was said to the waiter, take a
// handed message for one on its way, or keep an old one across a leave, and a
// verdict flips.
func TestNobodyIsRefusedAWaitThatAMessageOnItsWayWillEnd(t *testing.T) {
	t.Parallel()
	spoke := said(t, joined(t), "lead", "eng")
	m, err := spoke.Wait("lead", "job-1", time.Time{}, opened, 0, func(meet.Participant) bool { return true })
	if err != nil {
		t.Fatalf("lead parks: %v", err)
	}
	wait := func(m meet.Meet, read int) error {
		_, err := m.Wait("eng", "job-2", opened.Add(waitCall), opened, read, nil)
		return err
	}
	if err := wait(m, m.Seq-1); err != nil {
		t.Errorf("eng's wait with lead's message on its way = %v, want it waiting", err)
	}
	if err := wait(m, m.Seq); !errors.Is(err, meet.ErrEveryoneWaits) {
		t.Errorf("eng's wait with lead's message read = %v, want ErrEveryoneWaits", err)
	}

	back, _, err := m.Leave("eng", meet.ReasonLeft, opened)
	if err != nil {
		t.Fatalf("eng leaves: %v", err)
	}
	if back, _, err = back.Join("eng", meet.HowRun, "launch-3", "turn-3", opened); err != nil {
		t.Fatalf("eng comes back: %v", err)
	}
	if err := wait(back, 0); !errors.Is(err, meet.ErrEveryoneWaits) {
		t.Errorf("eng's wait after it came back = %v, want ErrEveryoneWaits: it was told how far the meet had got",
			err)
	}
}

// ENDING A MEET OVER A MESSAGE THE CALLER HAS NOT BEEN HANDED IS HELD, ONCE FOR EACH
// MESSAGE: its outcome, its word that it is done and its close were all decided without
// it. The call made again goes on, as does one by a seat handed everything said to it,
// whatever was said to the others.
//
// Mutation: hold every call, hold one again for the same message, or go by what was
// said to anybody, and a verdict flips.
func TestAnUnreadMessageHoldsUpACallThatWouldEndTheMeetOnce(t *testing.T) {
	t.Parallel()
	at := opened.Add(time.Minute)
	m := said(t, joined(t), "eng")
	held, err := m.HoldUnread("lead", 0, at)
	if err != nil {
		t.Fatalf("lead's call over eng's unread message = %v, want it held", err)
	}
	if p, _ := held.Participant("lead"); !held.Open() || p.Unread != 0 || !p.At.Equal(at) {
		t.Fatalf("the held call left %+v (open %v), want nothing unread and the meet open", p, held.Open())
	}
	for name, c := range map[string]struct {
		m    meet.Meet
		key  string
		read int
		want error
	}{
		"the call made again":             {held, "lead", 0, meet.ErrNoChange},
		"one handed the message":          {m, "lead", m.Seq, meet.ErrNoChange},
		"the message's own writer":        {m, "eng", 0, meet.ErrNoChange},
		"a seat not in the meet":          {m, "qa", 0, meet.ErrNotParticipant},
		"a second message since the hold": {said(t, held, "eng"), "lead", m.Seq, nil},
	} {
		if _, err := c.m.HoldUnread(c.key, c.read, at); !errors.Is(err, c.want) {
			t.Errorf("%s: HoldUnread = %v, want %v", name, err, c.want)
		}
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
		if _, err := c.m.Wait(c.seat, c.job, time.Time{}, opened, 0, nil); !errors.Is(err, c.want) {
			t.Errorf("%s: Wait = %v, want %v", name, err, c.want)
		}
	}
	if _, err := m.Wait("lead", "", time.Time{}, opened, 0, nil); err == nil {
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
				return m.Wait(seat, "job-"+seat, time.Time{}, opened, 0, nil)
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
	m, err := joined(t).Wait("lead", "job-1", opened.Add(waitCall), opened, 0, nil)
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

// owing is the key of everybody in m that owes an answer.
func owing(m meet.Meet) (keys []string) {
	for _, p := range m.Participants {
		if p.Owes() {
			keys = append(keys, p.Key())
		}
	}
	return keys
}

// WHOEVER WAS ASKED OWES AN ANSWER UNTIL IT GIVES ONE, by a message or by saying it is
// done, and one that left owes none: what a wait that heard nothing tells its waiter.
//
// Mutation: drop the in-meet check, compare with >=, or go by messages alone, and the
// list differs.
func TestWhoeverWasAskedOwesAnAnswerUntilItGivesOne(t *testing.T) {
	t.Parallel()
	m := joined(t)
	if got := owing(m); len(got) != 0 {
		t.Errorf("before anyone is asked, %v owe an answer, want none", got)
	}
	m, _, _ = m.Send("lead", nil, true, "", opened) // asks eng (and qa, declined)
	if got := owing(m); !slices.Equal(got, []string{"eng"}) {
		t.Errorf("after lead asks, %v owe an answer, want [eng]", got)
	}
	if left, _, err := m.Leave("eng", meet.ReasonEnded, opened); err != nil || len(owing(left)) != 0 {
		t.Errorf("after eng leaves unanswered, %v owe an answer (%v), want none", owing(left), err)
	}
	m, _, _ = m.Send("eng", nil, false, "", opened)
	if got := owing(m); len(got) != 0 {
		t.Errorf("after eng answers, %v owe an answer, want none", got)
	}
	m = outcome(t, m, "lead")
	if got := owing(m); !slices.Equal(got, []string{"eng"}) {
		t.Errorf("after lead puts an outcome, %v owe an answer, want [eng]", got)
	}
	m, _, _ = m.SayDone("eng", opened)
	if got := owing(m); len(got) != 0 {
		t.Errorf("after eng says it is done, %v owe an answer, want none", got)
	}
}

// WHILE AN OUTCOME STANDS NOBODY WAITS FOR ONE THAT IS DONE, which has nothing left to
// say: of the seats that are not, the last to wait is refused, and told that the meet
// waits for it, whoever else is at work. A seat that is done itself waits for them.
//
// Mutation: let a done seat count as one that may speak, or refuse with the word a meet
// of no outcome gives, and a verdict flips.
func TestWhileAnOutcomeStandsNobodyWaitsForOneThatIsDone(t *testing.T) {
	t.Parallel()
	wait := func(m meet.Meet, key string) (meet.Meet, error) {
		return m.Wait(key, "job-"+key, time.Time{}, opened, m.Seq, nil)
	}
	m := outcome(t, threeIn(t), "lead")
	eng, err := wait(m, "eng")
	if err != nil {
		t.Fatalf("eng's wait while ops may speak = %v, want it waiting", err)
	}
	if _, err := wait(eng, "ops"); !errors.Is(err, meet.ErrAwaited) {
		t.Errorf("ops's wait beside eng's, lead done and at work = %v, want ErrAwaited", err)
	}
	if _, err := wait(eng, "lead"); err != nil {
		t.Errorf("lead's wait, done with its outcome, while ops may speak = %v, want it waiting", err)
	}
	done, _, err := m.SayDone("ops", opened)
	if err != nil {
		t.Fatalf("ops says it is done: %v", err)
	}
	if _, err := wait(done, "eng"); !errors.Is(err, meet.ErrAwaited) {
		t.Errorf("eng's wait where everybody else is done = %v, want ErrAwaited", err)
	}
	mute := func(p meet.Participant) bool { return p.Seat != "eng" }
	if _, err := done.Wait("lead", "job-lead", time.Time{}, opened, done.Seq, mute); !errors.Is(err,
		meet.ErrEveryoneWaits) {
		t.Errorf("lead's wait for an eng whose run cannot speak = %v, want ErrEveryoneWaits", err)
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
