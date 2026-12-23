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
