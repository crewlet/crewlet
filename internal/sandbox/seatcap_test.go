package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
)

// withCap gives the rig's coordinator a cap of n runs on every seat.
func (r *coordRig) withCap(n int) {
	r.coordinator.seatCap = func(string) int { return n }
}

// land takes the answer to w as landed, as the store's would be taken.
func land(c *Coordinator, w *countWrite) {
	c.mu.Lock()
	moved := c.wroteCountLocked(w, true)
	c.mu.Unlock()
	moved()
}

// enter moves turn's run of conversation into [Holding] on swe's seat through
// the reservation, or reports why it was refused.
func enter(c *Coordinator, turn, conversation string) error {
	w, err := c.reservingCount(PendingRun{TurnID: turn, AgentHandle: "swe", ConversationKey: conversation},
		"", StatusLaunching)
	if err != nil {
		return err
	}
	land(c, w)
	return nil
}

// leave moves turn's running run of conversation out of [Holding], as its
// ending's delete would.
func leave(c *Coordinator, turn, conversation string) {
	land(c, c.writingCount(PendingRun{TurnID: turn, AgentHandle: "swe", ConversationKey: conversation},
		StatusRunning, ""))
}

// A SEAT ADMITS EXACTLY ITS CAP OF RUNS AT ONCE, whichever road each takes into
// [Holding] and however they race (ADR-0169). Launches and answers' claims race
// for the slots under -race; exactly the cap are let through, the rest refused
// naming [SeatFull]; a write that does not land gives its slot back, and a run
// leaving frees one. At the default cap of one a second run is refused, as the
// seat's one run always refused it.
//
// Mutation: check the cap outside the lock and more than the cap pass the race;
// leave the reserved slots out of the check and a launch and a claim both pass
// at cap−1; never give a refused write's slot back and the seat stays full.
func TestASeatAdmitsExactlyItsCapOfRunsAtOnce(t *testing.T) {
	t.Parallel()
	const limit = 3
	rig := newCoordRig(t)
	rig.withCap(limit)
	c := rig.coordinator

	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		writes  []*countWrite
		refused int
	)
	for i := range limit + 2 {
		from, to := "", StatusLaunching
		if i%2 == 1 {
			from, to = StatusAnswered, StatusResumed
		}
		wg.Go(func() {
			w, err := c.reservingCount(PendingRun{TurnID: fmt.Sprintf("t%d", i), AgentHandle: "swe",
				ConversationKey: fmt.Sprintf("c%d", i)}, from, to)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				writes = append(writes, w)
			case errors.Is(err, ErrSeatFull):
				refused++
			default:
				t.Errorf("a reservation was refused for %v, want only ErrSeatFull", err)
			}
		})
	}
	wg.Wait()
	if len(writes) != limit || refused != 2 {
		t.Fatalf("%d of %d racing starts were let through and %d refused, want exactly the cap of %d",
			len(writes), limit+2, refused, limit)
	}
	if got := c.SeatCount("swe"); got.Reserved != limit || !got.Full() || got.AtCap() {
		t.Fatalf("count = %+v, want every slot reserved and none yet held", got)
	}

	// ONE WRITE DOES NOT LAND: its slot frees, and another start takes it.
	c.settleWrite(writes[0])
	for _, w := range writes[1:] {
		land(c, w)
	}
	if got := c.SeatCount("swe"); got.Holding != limit-1 || got.Reserved != 0 || got.Full() {
		t.Fatalf("count = %+v after one write failed, want %d held and a slot free", got, limit-1)
	}
	if err := enter(c, "t9", "c9"); err != nil {
		t.Fatalf("a start into the slot a failed write gave back = %v, want admitted", err)
	}
	if err := enter(c, "t10", "c10"); !errors.Is(err, ErrSeatFull) {
		t.Fatalf("a start on a seat at its cap = %v, want ErrSeatFull", err)
	}
	leave(c, "t9", "c9")
	if err := enter(c, "t10", "c10"); err != nil {
		t.Fatalf("a start once a run left = %v, want admitted", err)
	}

	// THE DEFAULT CAP IS ONE.
	one := newCoordRig(t)
	if err := enter(one.coordinator, "a", "x"); err != nil {
		t.Fatalf("the first run on a seat naming no cap = %v, want admitted", err)
	}
	if err := enter(one.coordinator, "b", "y"); !errors.Is(err, ErrSeatFull) {
		t.Fatalf("a second run on a seat naming no cap = %v, want ErrSeatFull", err)
	}
}

// A CONVERSATION A RUN WORKS STARTS NO SECOND RUN, WHATEVER THE CAP: its own
// conversation, one whose start is still reserved, and one a wake its steps
// read came from ([CoordinatorOptions.Served]), which the screening also asks
// of a delivery ([Coordinator.ConversationBusy]). Another conversation starts.
//
// Mutation: drop the conversation check from the reservation and the second
// run of "a" starts; leave reserved starts out of the busy set and "r" starts
// twice; drop the served conversations and "c" starts beside the run that
// read its wake.
func TestAConversationARunWorksStartsNoSecondRun(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.withCap(8)
	c := rig.coordinator

	if err := enter(c, "t1", "a"); err != nil {
		t.Fatalf("the first run of a = %v", err)
	}
	if err := enter(c, "t2", "a"); !errors.Is(err, ErrConversationBusy) {
		t.Fatalf("a second run of a conversation a run works = %v, want ErrConversationBusy", err)
	}
	if err := enter(c, "t3", "b"); err != nil {
		t.Fatalf("a run of another conversation = %v, want admitted", err)
	}
	w, err := c.reservingCount(PendingRun{TurnID: "t4", AgentHandle: "swe", ConversationKey: "r"},
		StatusAnswered, StatusResumed)
	if err != nil {
		t.Fatalf("a claim of r = %v", err)
	}
	if err := enter(c, "t5", "r"); !errors.Is(err, ErrConversationBusy) {
		t.Fatalf("a run of a conversation whose claim is still out = %v, want ErrConversationBusy", err)
	}
	land(c, w)

	// A SERVED CONVERSATION, learned from the seat's rows.
	c.served = func(_ context.Context, run PendingRun) []string {
		if run.TurnID == "t6" {
			return []string{"c"}
		}
		return nil
	}
	rig.launchWith("t6", func(run *PendingRun) { run.ConversationKey = "z" })
	if err := c.OnStarted(t.Context(), types.ExecutorLaunched{AgentHandle: "swe", TurnID: "t6"}); err != nil {
		t.Fatalf("OnStarted: %v", err)
	}
	busy, err := c.ConversationBusy(t.Context(), "swe", "c")
	if err != nil || !busy {
		t.Fatalf("ConversationBusy(c) = %v, %v; want busy: a run read a wake of c", busy, err)
	}
	if err := enter(c, "t7", "c"); !errors.Is(err, ErrConversationBusy) {
		t.Fatalf("a run of a conversation another run served = %v, want ErrConversationBusy", err)
	}
	if busy, err := c.ConversationBusy(t.Context(), "swe", "d"); err != nil || busy {
		t.Fatalf("ConversationBusy(d) = %v, %v; want free", busy, err)
	}
}

// THE INBOX IS HELD AT THE CAP AND RELEASED BELOW IT. At a cap of two one run
// leaves the inbox open and two hold it; one leaving opens it again. At the
// default cap of one, one run holds it.
//
// Mutation: hold at the first run and one run holds it.
func TestTheInboxIsHeldAtTheCapAndReleasedBelowIt(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.withCap(2)
	holds := rig.withHold()
	c := rig.coordinator

	if err := enter(c, "t1", "a"); err != nil {
		t.Fatal(err)
	}
	if holds.holding("swe") {
		t.Fatal("one run of a seat capped at two held its inbox")
	}
	if err := enter(c, "t2", "b"); err != nil {
		t.Fatal(err)
	}
	if !holds.holding("swe") {
		t.Fatal("a seat whose runs hold both slots of its cap left its inbox open")
	}
	leave(c, "t2", "b")
	if holds.holding("swe") {
		t.Fatal("the inbox stayed held after a run left a seat at its cap")
	}

	one := newCoordRig(t)
	oneHolds := one.withHold()
	if err := enter(one.coordinator, "x", "a"); err != nil {
		t.Fatal(err)
	}
	if !oneHolds.holding("swe") {
		t.Fatal("at the default cap of one a run left its seat's inbox open")
	}
}

// A RUN LEAVING READMITS WHAT WAITED ON IT, AT THE TRANSITION THAT FREES IT, AND
// NEVER A CONVERSATION ANOTHER OF THE SEAT'S RUNS STILL HOLDS. A run's own key
// and each conversation it works are freed as it leaves, here by the recount a
// takeover's recovery makes, reading the store's word that the run no longer
// holds; a conversation another run served stays aside until that run leaves.
//
// Mutation: readmit every freed key whatever still holds it, and "a" is
// readmitted while t3 serves it; free no key on a recount, and t1 parking
// readmits nothing.
func TestARunLeavingReadmitsWhatWaitedOnItAndNeverWhatAnotherHolds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newCoordRig(t)
	rig.withCap(3)
	holds := rig.withHold()
	c := rig.coordinator
	c.served = func(_ context.Context, run PendingRun) []string {
		if run.TurnID == "t3" {
			return []string{"a"}
		}
		return nil
	}
	rig.launchWith("t1", func(run *PendingRun) { run.ConversationKey = "a" })
	rig.launchWith("t3", func(run *PendingRun) { run.ConversationKey = "c" })
	for _, turn := range []string{"t1", "t3"} {
		if err := c.OnStarted(ctx, types.ExecutorLaunched{AgentHandle: "swe", TurnID: turn}); err != nil {
			t.Fatalf("OnStarted(%s): %v", turn, err)
		}
	}
	if got := holds.readmitted(); len(got) != 0 {
		t.Fatalf("runs entering the seat readmitted %v", got)
	}

	if err := rig.pending.SetStatus(ctx, "t1", StatusAwaiting, rigLease); err != nil {
		t.Fatalf("SetStatus(t1): %v", err)
	}
	c.syncSeat(ctx, "swe")
	left := []string{"swe/" + RunKey("t1"), "swe/" + MeetWordKey("t1"), "swe/" + AnyRunKey}
	if got := holds.readmitted(); !slices.Equal(got, left) {
		t.Fatalf("t1 leaving readmitted %v, want its own keys and the seat's: t3 still serves a", got)
	}

	if err := rig.pending.SetStatus(ctx, "t3", StatusAwaiting, rigLease); err != nil {
		t.Fatalf("SetStatus(t3): %v", err)
	}
	c.syncSeat(ctx, "swe")
	got := holds.readmitted()
	slices.Sort(got)
	want := []string{"swe/a", "swe/c", "swe/" + MeetWordKey("t3"), "swe/" + AnyRunKey, "swe/" + RunKey("t3")}
	if !slices.Equal(got, want) {
		t.Fatalf("t3 leaving readmitted %v, want %v", got, want)
	}
}

// A RUN THAT STOPS WORKING HANDS BACK WHAT THE SEAT PUT OFF, WHATEVER ITS OTHER
// RUNS DO (ADR-0169): each time one leaves [Holding], parked on a question,
// waiting on another run, ended, or found gone by a recount. A run entering, a
// recount that moves none, and a run ending where it stood parked hand nothing
// back: the seat chose beside the runs that still work.
//
// Mutation: hand it back only once no run holds the seat, and the first run
// parking hands back nothing; record it on every recount, and a recount that
// moves none hands it back.
func TestARunThatStopsWorkingHandsBackWhatTheSeatPutOffWhateverItsOthersDo(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newCoordRig(t)
	rig.withCap(4)
	holds := rig.withHold()
	c := rig.coordinator
	handed := func() int {
		n := 0
		for _, key := range holds.readmitted() {
			if key == "swe/"+AnyRunKey {
				n++
			}
		}
		return n
	}
	for i, turn := range []string{"t1", "t2", "t3"} {
		rig.launchWith(turn, func(run *PendingRun) { run.ConversationKey = string(rune('a' + i)) })
	}
	c.syncSeat(ctx, "swe")
	if n := handed(); n != 0 {
		t.Fatalf("three runs entering handed it back %d times", n)
	}
	c.syncSeat(ctx, "swe")
	if n := handed(); n != 0 {
		t.Fatalf("a recount that moved no run handed it back %d times", n)
	}

	if err := rig.pending.SetStatus(ctx, "t1", StatusAwaiting, rigLease); err != nil {
		t.Fatalf("SetStatus(t1): %v", err)
	}
	c.syncSeat(ctx, "swe")
	if n := handed(); n != 1 {
		t.Fatalf("a run found parked by a recount handed it back %d times, want once, two runs still working", n)
	}
	waiter := PendingRun{TurnID: "t2", AgentHandle: "swe", ConversationKey: "b",
		WaitsFor: &RunWait{Turn: "t3", Seat: "swe", Reason: "its branch first"}}
	land(c, c.writingCount(waiter, StatusRunning, StatusAwaiting))
	if n := handed(); n != 1 {
		t.Fatalf("a run parking on another handed it back %d times, want once", n)
	}
	land(c, c.writingCount(waiter, StatusAwaiting, ""))
	if n := handed(); n != 0 {
		t.Fatalf("a run ending where it stood parked handed it back %d times", n)
	}
	leave(c, "t3", "c")
	if n := handed(); n != 1 {
		t.Fatalf("the last run ending handed it back %d times, want once", n)
	}
}

// A RUN WAITING ON ANOTHER KEEPS ITS KEYS AND NO SLOT UNTIL IT RESUMES OR ENDS
// (ADR-0176). Parked by `wait_for_run`, answered or not, a run is a turn still
// in flight on its conversation: it frees no key, as a run parked on a question
// does, so a second run of that conversation is refused and its mail waits
// aside, while it holds no slot of the seat. Its own resume is never refused by
// its wait, and hands back what waited aside behind it to be screened against
// it running; its ending while parked frees and readmits what it kept. A
// recount from the store rebuilds the waiting set as the writes left it.
//
// Mutation: free a waiting run's keys at its park, as a question's are, and
// they are readmitted at once; readmit nothing at its resume, and the mail
// waits for its end.
func TestARunWaitingOnAnotherKeepsItsKeysUntilItResumesOrEnds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newCoordRig(t)
	rig.withCap(3)
	holds := rig.withHold()
	c := rig.coordinator
	waiter := PendingRun{TurnID: "t1", AgentHandle: "swe", ConversationKey: "a",
		WaitsFor: &RunWait{Turn: "t2", Seat: "swe", Reason: "its branch first"}}
	keys := []string{"swe/a", "swe/" + MeetWordKey("t1"), "swe/" + RunKey("t1")}
	seat := []string{"swe/" + AnyRunKey}
	readmitted := func() []string {
		got := holds.readmitted()
		slices.Sort(got)
		return got
	}
	if err := enter(c, "t1", "a"); err != nil {
		t.Fatal(err)
	}
	land(c, c.writingCount(waiter, StatusRunning, StatusAwaiting))
	land(c, c.writingCount(waiter, StatusAwaiting, StatusAnswered))
	if got := readmitted(); !slices.Equal(got, seat) {
		t.Fatalf("a run parking on another, and answered, readmitted %v, want the seat's own key alone", got)
	}
	for _, key := range []string{"a", RunKey("t1"), MeetWordKey("t1")} {
		if busy, err := c.KeyBusy(ctx, "swe", key); err != nil || !busy {
			t.Errorf("the waiting run's key %s is busy %v (%v), want held", key, busy, err)
		}
	}
	if count := c.SeatCount("swe"); count.Holding != 0 || count.Reserved != 0 || count.Waiting != 1 {
		t.Errorf("the seat counts %+v, want one run waiting and no slot held", count)
	}
	if err := enter(c, "t9", "a"); !errors.Is(err, ErrConversationBusy) {
		t.Errorf("a second run of the waiting run's conversation entered: %v", err)
	}
	resumed, err := c.reservingCount(waiter, StatusAnswered, StatusResumed)
	if err != nil {
		t.Fatalf("the waiting run's own resume was refused: %v", err)
	}
	land(c, resumed)
	if got := readmitted(); !slices.Equal(got, keys) {
		t.Fatalf("the waiting run resuming readmitted %v, want %v to be screened against it running", got, keys)
	}
	land(c, c.writingCount(waiter, StatusRunning, StatusAwaiting))
	if got := readmitted(); !slices.Equal(got, seat) {
		t.Fatalf("parking on a run again readmitted %v, want the seat's own key alone", got)
	}
	land(c, c.writingCount(waiter, StatusAwaiting, ""))
	if got := readmitted(); !slices.Equal(got, keys) {
		t.Fatalf("the waiting run ending readmitted %v, want %v", got, keys)
	}

	job := rig.launchWith("t3", func(run *PendingRun) { run.ConversationKey = "c" }).LaunchID
	ask := Ask{Question: RunWaitQuestion("its branch first"), Wait: &RunWait{Turn: "t1", Seat: "swe",
		Reason: "its branch first"}}
	if got, err := rig.pending.RecordAsk(ctx, "t3", job, ask); err != nil || got != AskRecorded {
		t.Fatalf("RecordAsk of t3's wait = %v, %v", got, err)
	}
	if err := rig.pending.SetStatus(ctx, "t3", StatusAwaiting, rigLease); err != nil {
		t.Fatalf("SetStatus(t3): %v", err)
	}
	c.syncSeat(ctx, "swe")
	if busy, err := c.KeyBusy(ctx, "swe", "c"); err != nil || !busy {
		t.Errorf("after a recount the waiting run's conversation is busy %v (%v), want held", busy, err)
	}
}

// A FINISHING RUN KEEPS ITS KEYS AND NO SLOT UNTIL IT ENDS, ACROSS ITS MOVE
// (ADR-2865): the move is judged on where it goes, since its row as read still says
// resumed. A second run of its conversation is refused meanwhile, its delete readmits
// its keys, and a recount rebuilds it waiting. THE MAIL IS HANDED BACK ONCE AS IT
// STARTS TO WAIT, by the move or the recount that finds it, with what waits on any of
// the seat's runs ([AnyRunKey]), and the run is named for each conversation it keeps busy.
//
// Mutations: judge keepsKeys on the run's own status alone, and the move frees the
// keys at once; hand nothing back at the move, or at the recount; hand back what waits
// on any run at the passes' end too; name the run for its own conversation alone.
func TestAFinishingRunKeepsItsKeysAcrossItsMoveUntilItEnds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newCoordRig(t)
	rig.withCap(3)
	holds := rig.withHold()
	c := rig.coordinator
	run := PendingRun{TurnID: "t1", AgentHandle: "swe", ConversationKey: "a", Status: StatusResumed}
	keys := []string{"swe/a", "swe/b", "swe/" + MeetWordKey("t1"), "swe/" + RunKey("t1")}
	readmitted := func() []string {
		got := holds.readmitted()
		slices.Sort(got)
		return got
	}
	if err := enter(c, "t1", "a"); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.heldRuns["t1"] = heldRun{handle: "swe", conversations: []string{"a", "b"}}
	c.mu.Unlock()
	land(c, c.writingCount(run, StatusResumed, StatusFinishing))
	moved := []string{"swe/a", "swe/b", "swe/" + MeetWordKey("t1"), "swe/" + AnyRunKey, "swe/" + RunKey("t1")}
	if got := readmitted(); !slices.Equal(got, moved) {
		t.Fatalf("a run moving to finishing handed back %v, want %v to be judged again", got, moved)
	}
	finishing := run
	finishing.Status = StatusFinishing
	for _, conversation := range []string{"a", "b", "c"} {
		got, found := c.FinishingOn("swe", conversation, []PendingRun{finishing})
		if want := conversation != "c"; found != want || found && got.TurnID != "t1" {
			t.Errorf("the run finishing on %s = %q, %v, want found %v", conversation, got.TurnID, found, want)
		}
	}
	for _, key := range []string{"a", RunKey("t1"), MeetWordKey("t1")} {
		if busy, err := c.KeyBusy(ctx, "swe", key); err != nil || !busy {
			t.Errorf("the finishing run's key %s is busy %v (%v), want held", key, busy, err)
		}
	}
	if count := c.SeatCount("swe"); count.Holding != 0 || count.Reserved != 0 || count.Waiting != 1 {
		t.Errorf("the seat counts %+v, want one run finishing and no slot held", count)
	}
	if err := enter(c, "t9", "a"); !errors.Is(err, ErrConversationBusy) {
		t.Errorf("a second run of the finishing run's conversation entered: %v", err)
	}
	run.Status = StatusFinishing
	land(c, c.writingCount(run, StatusFinishing, ""))
	if got := readmitted(); !slices.Equal(got, keys) {
		t.Fatalf("the finishing run ending readmitted %v, want %v", got, keys)
	}

	rig.launchWith("t3", func(run *PendingRun) { run.ConversationKey = "c" })
	c.syncSeat(ctx, "swe")
	readmitted()
	if err := rig.pending.SetStatus(ctx, "t3", StatusFinishing, rigLease); err != nil {
		t.Fatalf("SetStatus(t3): %v", err)
	}
	c.syncSeat(ctx, "swe")
	want := []string{"swe/c", "swe/" + MeetWordKey("t3"), "swe/" + AnyRunKey, "swe/" + RunKey("t3")}
	if got := readmitted(); !slices.Equal(got, want) {
		t.Errorf("a recount finding the run finishing handed back %v, want %v", got, want)
	}
	c.syncSeat(ctx, "swe")
	if got := readmitted(); len(got) != 0 {
		t.Errorf("a second recount handed back %v, want nothing twice", got)
	}
	if busy, err := c.KeyBusy(ctx, "swe", "c"); err != nil || !busy {
		t.Errorf("after a recount the finishing run's conversation is busy %v (%v), want held", busy, err)
	}
	if count := c.SeatCount("swe"); count.Holding != 0 || count.Waiting != 1 {
		t.Errorf("after a recount the seat counts %+v, want the finishing run waiting, no slot held", count)
	}
}

// A RUN'S NEXT JOB HANDS BACK WHAT WAITED ON THE LAST: what waited aside behind a
// run while it was collected and took nothing is read again as its turn's next
// job opens, which takes it, and never only at the run's end. The first job,
// behind which nothing waits, hands back nothing.
//
// Mutation: hand it back only as a run leaves or comes back from a wait, and the
// next job hands back nothing.
func TestARunsNextJobHandsBackWhatWaitedOnTheLast(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.withCap(2)
	holds := rig.withHold()
	c := rig.coordinator
	run := PendingRun{TurnID: "t1", AgentHandle: "swe", ConversationKey: "a"}
	if err := enter(c, "t1", "a"); err != nil {
		t.Fatal(err)
	}
	land(c, c.writingCount(run, StatusRunning, StatusResumed))
	if got := holds.readmitted(); len(got) != 0 {
		t.Fatalf("a run starting, or being collected, readmitted %v, want nothing", got)
	}
	next, err := c.reservingCount(run, StatusResumed, StatusLaunching)
	if err != nil {
		t.Fatalf("the turn's next job was refused: %v", err)
	}
	land(c, next)
	got := holds.readmitted()
	slices.Sort(got)
	if want := []string{"swe/a", "swe/" + MeetWordKey("t1"), "swe/" + RunKey("t1")}; !slices.Equal(got, want) {
		t.Fatalf("the turn's next job readmitted %v, want %v", got, want)
	}
	land(c, c.writingCount(run, StatusLaunching, StatusRunning))
	if got := holds.readmitted(); len(got) != 0 {
		t.Errorf("the job starting readmitted %v again", got)
	}
}

// A RUN THAT WAITS KEEPS ITS KEYS WITH ITS SEAT'S NEXT HOLDER, which never held it: mail of its
// conversation or about its work waits for it there as well, and a turn beside it is refused. One
// parked on a person holds none, the next message being the answer, and one gone by the time the
// holder reads it holds none any more. One whose turn is over while its passes run is taken over as
// that: what is about its work alone waits for it no more.
//
// Mutations, each red: hold a run taken over only where this node held it before; take one that is
// finishing for one that waits, as it is listed or at the takeover's answer.
func TestARunThatWaitsKeepsItsKeysWithItsSeatsNextHolder(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ask                      Ask // none of one that is finishing
		keeps, inMeet, finishing bool
	}{
		"finishing": {keeps: true, finishing: true},
		"in a meet": {ask: Ask{Question: MeetWaitQuestion, Meet: &MeetWait{Meet: uuid.New()}}, keeps: true, inMeet: true},
		"on another run": {ask: Ask{Question: "waits for another run", Wait: &RunWait{Turn: "t3", Seat: "swe",
			Reason: "its branch first"}}, keeps: true},
		"on a person": {ask: Ask{Question: "which region?", To: AskToRequester, Decision: choosing("which region?")}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newCoordRig(t)
			rig.withCap(2)
			mine := func(run *PendingRun) { run.ConversationKey = "a" }
			if tc.finishing {
				answeredAndFinishing(t, rig, Result{Text: "done"}, mine)
			} else {
				job := rig.launchWith("t1", mine).LaunchID
				if got, err := rig.pending.RecordAsk(ctx, "t1", job, tc.ask); err != nil || got != AskRecorded {
					t.Fatalf("RecordAsk = %v, %v", got, err)
				}
				if err := rig.pending.MarkAwaiting(ctx, "t1", Clarification{AskedAt: time.Now().UTC()}); err != nil {
					t.Fatalf("MarkAwaiting: %v", err)
				}
			}
			next := rig.withResumer(t, &resumeSpy{})
			takenOver := func(c *Coordinator, when string) {
				t.Helper()
				c.mu.Lock()
				run, keeps := c.waitingRuns["t1"]
				c.mu.Unlock()
				if keeps != tc.keeps || run.inMeet != tc.inMeet || run.finishing != tc.finishing {
					t.Errorf("%s the run keeps its keys %v, in a meet %v, finishing %v; want %v, %v, %v", when,
						keeps, run.inMeet, run.finishing, tc.keeps, tc.inMeet, tc.finishing)
				}
			}
			listing, err := rig.pending.ListActiveForSeat(ctx, "swe")
			if err != nil || len(listing) != 1 {
				t.Fatalf("the seat lists %d runs, %v; want the one", len(listing), err)
			}
			unanswered := rig.withResumer(t, &resumeSpy{})
			unanswered.takingOver(ctx, "swe", listing)
			takenOver(unanswered, "as listed,")
			if err := next.RecoverSeat(ctx, "swe", "node-b:1", 2, rigInbox, nil); err != nil {
				t.Fatalf("RecoverSeat: %v", err)
			}
			takenOver(next, "taken over,")
			for _, key := range []string{RunKey("t1"), "a"} {
				if busy, err := next.KeyBusy(ctx, "swe", key); err != nil || busy != tc.keeps {
					t.Errorf("KeyBusy(%s) = %v, %v; want %v", key, busy, err, tc.keeps)
				}
			}
			if got := next.SeatCount("swe"); (got.Waiting == 1) != tc.keeps || got.Holding != 0 {
				t.Errorf("the seat counts %+v, want the run waiting %v and holding no slot", got, tc.keeps)
			}
			if got := next.WaitsInMeet("swe"); got != tc.inMeet {
				t.Errorf("WaitsInMeet = %v, want %v", got, tc.inMeet)
			}
			leave(next, "t1", "a")
			if got := next.SeatCount("swe"); got.Waiting != 0 || next.WaitsInMeet("swe") {
				t.Errorf("the run over, the seat counts %+v", got)
			}
		})
	}
}

// NO KEY OUTLIVES A RUN THAT CHANGED AS ITS SEAT WAS TAKEN OVER, after the new holder listed it
// waiting and before it took the run over: ended, its mail waits behind nothing, and asking a
// person by then, its next message is the answer. Nor where the store did not answer that
// holder, which takes the run over as listed: the seat's runs are counted again until it does.
//
// Mutations, each red: keep a run taken over as it was listed; take over one the fence did not
// land on without reading it; or owe no recount where the fence, or a read after it, failed.
func TestNoKeyOutlivesARunThatChangedAsItsSeatWasTakenOver(t *testing.T) {
	t.Parallel()
	ends := func(t *testing.T, rig *coordRig) {
		run, decided, err := rig.pending.DecideEnding(t.Context(), "t1", Decision{
			License: License{WhileIn: Active, Launch: EveryLaunch}})
		if err != nil || !decided {
			t.Fatalf("DecideEnding = %v, %v", decided, err)
		}
		if _, finished, err := rig.pending.Finish(t.Context(), "t1", run.Ending.ID); err != nil || !finished {
			t.Fatalf("Finish = %v, %v", finished, err)
		}
	}
	for name, tc := range map[string]struct {
		changes   func(t *testing.T, rig *coordRig)
		unfenced  bool // the fence is not answered
		unread    bool // it lands, or finds no row, and the read after it is not answered
		asksFirst bool // the run is found asking a person
	}{
		"it ended": {changes: ends},
		"it went on, and asks a person": {asksFirst: true, changes: func(t *testing.T, rig *coordRig) {
			ctx := t.Context()
			run, _, err := rig.pending.Get(ctx, "t1")
			if err != nil {
				t.Fatal(err)
			}
			if got, err := rig.pending.HearInMeet(ctx, "t1", Hearing{Launch: run.LaunchID, Meet: run.MeetWait.Meet}); err != nil {
				t.Fatalf("HearInMeet = %v, %v", got, err)
			}
			if _, ok, err := rig.pending.ClaimWaitOver(ctx, "t1", run.LaunchID, rigLease); err != nil || !ok {
				t.Fatalf("ClaimWaitOver = %v, %v", ok, err)
			}
			run.LaunchID = ""
			next, err := rig.pending.BeginLaunch(ctx, run, rigLease)
			if err != nil {
				t.Fatal(err)
			}
			if err := rig.pending.SetStatus(ctx, "t1", StatusRunning, rigLease); err != nil {
				t.Fatal(err)
			}
			if got, err := rig.pending.RecordAsk(ctx, "t1", next.LaunchID, Ask{Question: "which region?",
				To: AskToRequester, Decision: choosing("which region?")}); err != nil || got != AskRecorded {
				t.Fatalf("RecordAsk = %v, %v", got, err)
			}
			if err := rig.pending.MarkAwaiting(ctx, "t1", Clarification{AskedAt: time.Now().UTC()}); err != nil {
				t.Fatal(err)
			}
		}},
		"it ended, the fence unanswered":   {changes: ends, unfenced: true},
		"it ended, the read after unheard": {changes: ends, unread: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newCoordRig(t)
			job := rig.launchWith("t1", func(run *PendingRun) { run.ConversationKey = "a" }).LaunchID
			if got, err := rig.pending.RecordAsk(ctx, "t1", job, Ask{Question: MeetWaitQuestion,
				Meet: &MeetWait{Meet: uuid.New()}}); err != nil || got != AskRecorded {
				t.Fatalf("RecordAsk = %v, %v", got, err)
			}
			if err := rig.pending.MarkAwaiting(ctx, "t1", Clarification{AskedAt: time.Now().UTC()}); err != nil {
				t.Fatal(err)
			}
			store := &listsThen{PendingStore: rig.pending}
			silent := &silentFence{PendingStore: store}
			store.arm(func() {
				tc.changes(t, rig)
				silent.fence.Store(tc.unfenced)
				silent.read.Store(tc.unread)
			})
			next := reaper(ctx, t, rig, silent, 2, nil)
			c := next.coordinator
			if tc.unfenced || tc.unread {
				// AS LISTED while the store says nothing, and no longer.
				if got := c.SeatCount("swe"); got.Waiting != 1 {
					t.Errorf("taken over as listed, the seat counts %+v, want the run waiting", got)
				}
				silent.fence.Store(false)
				silent.read.Store(false)
				next.fireRetries()
			}
			if got := c.SeatCount("swe"); got.Waiting != 0 || got.Holding != 0 || (got.Awaiting == 1) != tc.asksFirst {
				t.Errorf("the seat counts %+v, want no run waiting with its keys, one asking a person: %v", got, tc.asksFirst)
			}
			for _, key := range []string{RunKey("t1"), "a"} {
				if busy, err := c.KeyBusy(ctx, "swe", key); err != nil || busy {
					t.Errorf("KeyBusy(%s) = %v, %v; want it free", key, busy, err)
				}
			}
			if c.WaitsInMeet("swe") {
				t.Error("the seat has a run waiting in a meet")
			}
		})
	}
}

// silentFence is a store that does not answer a run's fence, or a read of a run, while told to.
type silentFence struct {
	PendingStore
	fence, read atomic.Bool
}

func (s *silentFence) ClaimOwnership(ctx context.Context, turn, owner string, epoch int64) (bool, error) {
	if s.fence.Load() {
		return false, errors.New("the store did not answer")
	}
	return s.PendingStore.ClaimOwnership(ctx, turn, owner, epoch)
}

func (s *silentFence) Get(ctx context.Context, turn string) (PendingRun, bool, error) {
	if s.read.Load() {
		return PendingRun{}, false, errors.New("the store did not answer")
	}
	return s.PendingStore.Get(ctx, turn)
}

// A RUN THAT PARKS IN A MEET HANDS BACK WHAT WAITS UNDER ITS KEYS, which it keeps: mail for
// the run carries it on, and what does not waits aside again. Once the park is on the row, and
// once: what waits on any of the seat's runs goes with it, and a recount that finds it parked
// does the same where no write of this node's said so. Parked on another run, or on its own
// calls, it hands back no more than what waits on any run: no mail ends those waits.
//
// Mutations, each red: hand nothing back; hand it back before the write lands; or for every
// wait the engine ends.
func TestARunParkingInAMeetHandsBackWhatWaitsOnIt(t *testing.T) {
	t.Parallel()
	every := []string{"swe/a", "swe/" + AnyRunKey, "swe/" + MeetWordKey("t1"), "swe/" + RunKey("t1")}
	for name, tc := range map[string]struct {
		ask    Ask
		want   []string
		inMeet bool
	}{
		"in a meet": {ask: Ask{Question: MeetWaitQuestion, Meet: &MeetWait{Meet: uuid.New()}}, want: every,
			inMeet: true},
		"on another run": {ask: Ask{Question: "waits for another run", Wait: &RunWait{Turn: "t3", Seat: "swe",
			Reason: "its branch first"}}, want: []string{"swe/" + AnyRunKey}},
		"on its own calls": {ask: Ask{Call: &CallWait{Tool: "run_tests", Seq: 1}},
			want: []string{"swe/" + AnyRunKey}},
	} {
		handed := func(t *testing.T, holds *holdSpy) {
			t.Helper()
			got := holds.readmitted()
			slices.Sort(got)
			if !slices.Equal(got, slices.Sorted(slices.Values(tc.want))) { // a copy: the rows share it
				t.Errorf("the run parking readmitted %v, want %v", got, tc.want)
			}
		}
		t.Run(name+", as this node writes it", func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			rig.withCap(2)
			holds := rig.withHold()
			c := rig.coordinator
			if err := enter(c, "t1", "a"); err != nil {
				t.Fatal(err)
			}
			run := PendingRun{TurnID: "t1", AgentHandle: "swe", ConversationKey: "a", MeetWait: tc.ask.Meet,
				WaitsFor: tc.ask.Wait}
			if tc.ask.Call != nil {
				run.ParkedCalls = []CallWait{{Tool: "run_tests", Seq: 1, Ask: true}}
			}
			w := c.writingCount(run, StatusRunning, StatusAwaiting)
			if got := holds.readmitted(); len(got) != 0 || c.WaitsInMeet("swe") {
				t.Fatalf("before the park is on the row, %v was readmitted", got)
			}
			land(c, w)
			handed(t, holds)
			if got := c.WaitsInMeet("swe"); got != tc.inMeet {
				t.Errorf("WaitsInMeet = %v, want %v", got, tc.inMeet)
			}
			leave(c, "t1", "a")
			if c.WaitsInMeet("swe") {
				t.Error("a run that is over waits in a meet")
			}
		})
		t.Run(name+", as a recount finds it", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newCoordRig(t)
			rig.withCap(2)
			holds := rig.withHold()
			c := rig.coordinator
			job := rig.launchWith("t1", func(run *PendingRun) { run.ConversationKey = "a" }).LaunchID
			c.syncSeat(ctx, "swe")
			holds.readmitted()
			if got, err := rig.pending.RecordAsk(ctx, "t1", job, tc.ask); err != nil || got != AskRecorded {
				t.Fatalf("RecordAsk = %v, %v", got, err)
			}
			if err := rig.pending.MarkAwaiting(ctx, "t1", Clarification{AskedAt: time.Now().UTC()}); err != nil {
				t.Fatalf("MarkAwaiting: %v", err)
			}
			c.syncSeat(ctx, "swe")
			handed(t, holds)
			c.syncSeat(ctx, "swe")
			if got := holds.readmitted(); len(got) != 0 {
				t.Errorf("a recount that moved no run readmitted %v", got)
			}
		})
	}
}

// WHAT WAITS ON A RUN IS HANDED BACK THOUGH THE RUN WORKS ON, ON THE SEAT'S HOLDER
// ALONE ([Coordinator.HandBackFrom]): what waits under the run's own key, and under a
// conversation its record says it serves no longer, once a recount has read so. What
// waits on the seat's other runs, or on a conversation the run still works, stays, and so
// does a message the run's record still holds.
//
// Mutation: hand back what the record holds too; hand back only the run's own key, and a second message of a conversation the
// run gave back waits until it leaves; hand every key back, and "c" and t2's move too;
// or do it where the seat's inbox is another node's.
func TestWhatWaitsOnARunIsHandedBackThoughItWorksOn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newCoordRig(t)
	rig.withCap(3)
	holds := rig.withHold()
	c := rig.coordinator
	served := []string{"gift"}
	c.served = func(_ context.Context, run PendingRun) []string {
		if run.TurnID == "t1" {
			return served
		}
		return nil
	}
	kept := uuid.New()
	run := rig.launchWith("t1", func(run *PendingRun) { run.ConversationKey = "c" })
	if _, err := rig.pending.FileWake(ctx, "t1", WakeFiling{Launch: run.LaunchID,
		Wake: SealedWake{ID: kept.String(), Sealed: []byte("words"), Units: 64}}); err != nil {
		t.Fatalf("FileWake: %v", err)
	}
	rig.launchWith("t2", func(run *PendingRun) { run.ConversationKey = "d" })
	for _, turn := range []string{"t1", "t2"} {
		if err := c.OnStarted(ctx, types.ExecutorLaunched{AgentHandle: "swe", TurnID: turn}); err != nil {
			t.Fatalf("OnStarted(%s): %v", turn, err)
		}
	}
	holds.setAside("swe", RunKey("t1"), 2)
	holds.setAside("swe", RunKey("t2"), 1)
	holds.readmitted()

	served = nil
	if n, err := c.HandBackFrom(ctx, "swe", "t1"); n != 2 || err != nil {
		t.Fatalf("HandBackFrom = %d, %v; want the two that waited on t1", n, err)
	}
	if got, want := holds.readmitted(), []string{"swe/gift", "swe/" + RunKey("t1")}; !slices.Equal(got, want) {
		t.Fatalf("handing back from t1 readmitted %v, want %v: the run still works c, and t2 its own", got, want)
	}
	if !slices.Equal(holds.except, []uuid.UUID{kept}) {
		t.Errorf("it left %v waiting on t1, want %s, which t1's record holds", holds.except, kept)
	}

	c.lease = func(handle string) (Fence, bool) { return Fence{}, handle == "swe" }
	holds.setAside("another", RunKey("t1"), 1)
	if n, err := c.HandBackFrom(ctx, "another", "t1"); n != 0 || err != nil || len(holds.readmitted()) != 0 {
		t.Fatalf("HandBackFrom on a seat this node does not hold = %d, %v; want nothing touched", n, err)
	}
}
