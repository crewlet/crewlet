package sandbox

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
)

// meetAsk is a meet asking a turn of swe in conversation that needs no room.
func meetAsk(conversation string) MeetAsk {
	return MeetAsk{Handle: "swe", Conversation: conversation, Meet: uuid.New()}
}

// claim claims one of swe's slots for a meet in conversation, failing the case
// where the seat is refused.
func claim(t *testing.T, c *Coordinator, conversation string) uuid.UUID {
	t.Helper()
	id, err := c.ClaimMeet(t.Context(), meetAsk(conversation))
	if err != nil {
		t.Fatalf("ClaimMeet(%s) = %v, want claimed", conversation, err)
	}
	return id
}

// A MEET'S CLAIM IS A RESERVATION ONLY ITS OWN LAUNCH PASSES (ADR-0169's
// amendment "A meet's claim"). The holder claims a called seat's slot in the
// step that finds it free: from then no other launch takes that room, nor
// starts in the claimed conversation, and a second claim is refused at the
// cap; the claim holds no inbox. The launch of the turn the start bound it to
// is admitted into it and takes it over, counted once, and the binder's
// release after that gives nothing back twice.
//
// Mutation: leave the claim out of the reserved count and "b" starts in the
// promised room; skip the bound turn in the reservation's check and the meet's
// own launch is refused; reserve again as the launch takes it over and the
// seat counts one run twice.
func TestAMeetClaimIsAReservationOnlyItsOwnLaunchPasses(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.withCap(2)
	c := rig.coordinator
	if err := enter(c, "t1", "a"); err != nil {
		t.Fatalf("the first run = %v", err)
	}

	id := claim(t, c, "meet-work")
	if got := c.SeatCount("swe"); got.Holding != 1 || got.Reserved != 1 || !got.Full() || got.AtCap() {
		t.Fatalf("count = %+v with a run and a claim, want the seat full and its inbox not held", got)
	}
	if err := enter(c, "t2", "b"); !errors.Is(err, ErrSeatFull) {
		t.Fatalf("a launch into the room a meet claimed = %v, want ErrSeatFull", err)
	}
	if err := enter(c, "t3", "meet-work"); !errors.Is(err, ErrConversationBusy) {
		t.Fatalf("a launch in the claimed conversation = %v, want ErrConversationBusy", err)
	}
	if _, err := c.ClaimMeet(t.Context(), meetAsk("other")); !errors.Is(err, ErrSeatFull) {
		t.Fatalf("a second claim at the cap = %v, want ErrSeatFull", err)
	}

	release, err := c.BindMeetClaim(id, "tm")
	if err != nil {
		t.Fatalf("BindMeetClaim = %v", err)
	}
	if err := enter(c, "tm", "meet-work"); err != nil {
		t.Fatalf("the launch of the turn the claim is bound to = %v, want admitted", err)
	}
	if got := c.SeatCount("swe"); got.Holding != 2 || got.Reserved != 0 {
		t.Fatalf("count = %+v once the meet's run launched, want two held and nothing reserved", got)
	}
	release()
	if got := c.SeatCount("swe"); got.Holding != 2 || got.Reserved != 0 {
		t.Fatalf("count = %+v after a release of a claim its launch took, want it unchanged", got)
	}
}

// A CLAIM NO START BOUND FREES ITS SLOT AT ITS LAPSE, AND ONE BOUND IS ITS
// BINDER'S TO GIVE BACK. A call whose caller never commits holds the room for
// [MeetClaimLife] and no longer: the slot comes back, mail set aside on the
// claimed conversation is readmitted, and the claim can no longer be bound,
// so a start arriving late checks the seat again. The caller's release frees
// at once; a bound claim no lapse frees, and its release does; a seat let go
// takes its claims with it.
//
// Mutation: never schedule the lapse and the seat stays full; leave the lapse
// running past the bind and the start's slot is freed under it; free no key
// at the end and the conversation's aside mail waits on nothing.
func TestAnUntakenClaimFreesItsSlotAtItsLapse(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.withCap(1)
	c := rig.coordinator
	hold := rig.withHold()

	lapsed := claim(t, c, "m1")
	if got := rig.retries.delays(); !slices.Contains(got, MeetClaimLife) {
		t.Fatalf("scheduled = %v, want the claim's lapse at %v", got, MeetClaimLife)
	}
	if fired := rig.fireRetries(); fired != 1 {
		t.Fatalf("%d calls fired, want the claim's lapse", fired)
	}
	if got := c.SeatCount("swe"); got.Reserved != 0 || got.Full() {
		t.Fatalf("count = %+v after the lapse, want the slot back", got)
	}
	if got := hold.readmitted(); !slices.Contains(got, "swe/m1") {
		t.Fatalf("readmitted = %v, want the claimed conversation's aside mail handed back", got)
	}
	if _, err := c.BindMeetClaim(lapsed, "late"); !errors.Is(err, ErrMeetClaimGone) {
		t.Fatalf("binding a lapsed claim = %v, want ErrMeetClaimGone", err)
	}

	released := claim(t, c, "m2")
	if !c.ReleaseMeetClaim(released) || c.SeatCount("swe").Reserved != 0 {
		t.Fatalf("the caller's release left %+v, want the slot back", c.SeatCount("swe"))
	}
	if c.ReleaseMeetClaim(released) {
		t.Fatal("a second release reported a claim held")
	}

	bound := claim(t, c, "m3")
	release, err := c.BindMeetClaim(bound, "tb")
	if err != nil {
		t.Fatalf("BindMeetClaim = %v", err)
	}
	rig.fireRetries()
	if c.ReleaseMeetClaim(bound) || c.SeatCount("swe").Reserved != 1 {
		t.Fatalf("a bound claim was freed by its lapse or the caller's release: %+v", c.SeatCount("swe"))
	}
	release()
	if got := c.SeatCount("swe"); got.Reserved != 0 {
		t.Fatalf("count = %+v after the binder's release, want the slot back", got)
	}

	gone := claim(t, c, "m4")
	c.ReleaseSeat("swe")
	if _, err := c.BindMeetClaim(gone, "tg"); !errors.Is(err, ErrMeetClaimGone) {
		t.Fatalf("binding a claim of a seat let go = %v, want ErrMeetClaimGone", err)
	}
}

// parkedRun is swe's run of turn on conversation, waiting for a person.
func parkedRun(turn, conversation string) PendingRun {
	return PendingRun{TurnID: turn, AgentHandle: "swe", ConversationKey: conversation, Status: StatusAwaiting}
}

// carryOn moves run, parked, into [Holding], as the claim that carries it on does.
func carryOn(c *Coordinator, run PendingRun) error {
	w, err := c.reservingCount(run, run.Status, StatusResumed)
	if err != nil {
		return err
	}
	land(c, w)
	return nil
}

// A CLAIM LENT TO A PARKED RUN KEEPS ITS SLOT FOR ITS RESUME ALONE. The holder judges a
// run that waits for a person as it answers a meet's call, and from then nothing takes
// the slot, nor starts in the run's conversation, while the run itself is told it may go
// on. What carries it on, the meet's message or its person's answer, takes the claim over,
// counted once, its lapse stopped.
//
// Mutations: judge the run by the seat's count alone, and its own claim refuses it; leave
// the claim as the resume takes the slot, and one run counts twice; leave its lapse running.
func TestAClaimLentToAParkedRunIsItsResumesAlone(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.withCap(2)
	c, parked := rig.coordinator, parkedRun("tp", "own-work")
	if err := enter(c, "t1", "a"); err != nil {
		t.Fatalf("the first run = %v", err)
	}
	if id, err := c.LendMeetClaim(parked, uuid.New()); err != nil || id == uuid.Nil {
		t.Fatalf("LendMeetClaim = %v, %v; want a slot claimed for the run", id, err)
	}
	if got := c.SeatCount("swe"); got.Reserved != 1 || !got.Full() || got.AtCap() {
		t.Fatalf("count = %+v with a run and a lent claim, want the seat full and its inbox not held", got)
	}
	if err := enter(c, "t2", "b"); !errors.Is(err, ErrSeatFull) {
		t.Fatalf("a launch into the slot lent to a run = %v, want ErrSeatFull", err)
	}
	if err := enter(c, "t3", "own-work"); !errors.Is(err, ErrConversationBusy) {
		t.Fatalf("a launch in the run's conversation = %v, want ErrConversationBusy", err)
	}
	if err := c.MayCarryOn(parkedRun("other", "c")); !errors.Is(err, ErrSeatFull) {
		t.Fatalf("another parked run may go on = %v, want ErrSeatFull", err)
	}
	if err := c.MayCarryOn(parked); err != nil {
		t.Fatalf("the run it was lent to may go on = %v, want yes", err)
	}
	if id, err := c.LendMeetClaim(parked, uuid.New()); err != nil || id != uuid.Nil {
		t.Fatalf("a second meet's claim for the same run = %v, %v; want none taken beside the first", id, err)
	}
	if err := carryOn(c, parked); err != nil {
		t.Fatalf("the run's resume = %v, want admitted", err)
	}
	if fired := rig.fireRetries(); fired != 0 {
		t.Fatalf("%d calls were left to fire once the run goes on, want the claim's lapse stopped", fired)
	}
	if got := c.SeatCount("swe"); got.Holding != 2 || got.Reserved != 0 {
		t.Fatalf("count = %+v once the run goes on, want two held and nothing reserved", got)
	}
}

// A CLAIM LENT TO A RUN IS THE CALL'S TO GIVE BACK, AND LAPSES WHERE NOTHING CARRIES THE
// RUN ON: no start binds it. Its slot comes back, and the mail set aside on the run's
// conversation, and the run is then judged as any other. None is lent where the seat has no
// slot, where another run works the conversation, or on a seat another node holds.
//
// Mutations: let a start bind it, and the run's slot goes to a new turn; schedule no lapse,
// and a message that never came keeps a slot for good; lend past the cap.
func TestAClaimLentToAParkedRunIsGivenBack(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.withCap(1)
	c, parked := rig.coordinator, parkedRun("tp", "own-work")
	hold := rig.withHold()
	lend := func() uuid.UUID {
		t.Helper()
		id, err := c.LendMeetClaim(parked, uuid.New())
		if err != nil || id == uuid.Nil {
			t.Fatalf("LendMeetClaim = %v, %v; want a slot claimed for the run", id, err)
		}
		return id
	}

	given := lend()
	if _, err := c.BindMeetClaim(given, "tn"); !errors.Is(err, ErrMeetClaimGone) {
		t.Fatalf("a start bound a run's claim = %v, want ErrMeetClaimGone", err)
	}
	if !c.ReleaseMeetClaim(given) || c.SeatCount("swe").Reserved != 0 {
		t.Fatalf("the caller's release left %+v, want the slot back", c.SeatCount("swe"))
	}
	lend()
	if fired := rig.fireRetries(); fired == 0 || c.SeatCount("swe").Reserved != 0 {
		t.Fatalf("%d calls fired and left %+v, want the claim lapsed and its slot back", fired, c.SeatCount("swe"))
	}
	if got := hold.readmitted(); !slices.Contains(got, "swe/own-work") {
		t.Fatalf("readmitted = %v, want the mail set aside on the run's conversation handed back", got)
	}

	if err := enter(c, "t1", "a"); err != nil {
		t.Fatalf("another run = %v", err)
	}
	if _, err := c.LendMeetClaim(parked, uuid.New()); !errors.Is(err, ErrSeatFull) {
		t.Fatalf("a claim at the seat's cap = %v, want ErrSeatFull", err)
	}
	rig.withCap(2)
	if _, err := c.LendMeetClaim(parkedRun("tq", "a"), uuid.New()); !errors.Is(err, ErrConversationBusy) {
		t.Fatalf("a claim in a conversation another run works = %v, want ErrConversationBusy", err)
	}
	away := newCoordRigWith(t, func(o *CoordinatorOptions) { o.Lease = notLeased }).coordinator
	if _, err := away.LendMeetClaim(parked, uuid.New()); !errors.Is(err, ErrSeatNotHeld) {
		t.Fatalf("a claim on a seat another node holds = %v, want ErrSeatNotHeld", err)
	}
}

// A CLAIM IS TAKEN ONLY ON A SEAT THIS NODE HOLDS: another node's count is
// not this one's to promise.
//
// Mutation: drop the lease check and a node that lost the seat claims it.
func TestAMeetClaimIsRefusedOnASeatThisNodeDoesNotHold(t *testing.T) {
	t.Parallel()
	rig := newCoordRigWith(t, func(o *CoordinatorOptions) { o.Lease = notLeased })
	if _, err := rig.coordinator.ClaimMeet(t.Context(), meetAsk("m")); !errors.Is(err, ErrSeatNotHeld) {
		t.Fatalf("a claim on a seat not held = %v, want ErrSeatNotHeld", err)
	}
	if got := rig.coordinator.SeatCount("swe"); got.Reserved != 0 {
		t.Fatalf("count = %+v, want nothing reserved", got)
	}
}

// A MEET'S STARTED TURN ENDS WITH THE COORDINATOR, WHICH WAITS FOR IT: the
// turn runs off the control topic that started it, under the coordinator's own
// lifetime, so a stop ends it and returns only once it has; a coordinator
// stopping takes no start.
//
// Mutation: run it without counting it in flight, and the stop returns first;
// on a context the stop does not end, and the stop never returns.
func TestAMeetsStartedTurnEndsWithTheCoordinatorWhichWaitsForIt(t *testing.T) {
	t.Parallel()
	c := newCoordRig(t).coordinator
	started, ended := make(chan struct{}), make(chan struct{})
	if !c.Detach(func(ctx context.Context) {
		close(started)
		<-ctx.Done()
		close(ended)
	}) {
		t.Fatal("a running coordinator refused the start")
	}
	<-started
	c.Stop()
	select {
	case <-ended:
	default:
		t.Fatal("the stop returned before the started turn ended")
	}
	if c.Detach(func(context.Context) { t.Error("a start ran on a stopped coordinator") }) {
		t.Error("a stopped coordinator took a start")
	}
}
