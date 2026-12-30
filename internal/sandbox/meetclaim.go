package sandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/google/uuid"
)

// A meet's claim is a fourth road into a seat's reservation (ADR-0169's
// amendment "A meet's claim"): the node holding the seat decides a called seat
// has room and reserves its slot in the same step, under c.mu, before anything
// of the meet is written. The claim counts in [Coordinator.reserved] and makes
// its conversation busy, so no other turn takes the room the caller was
// promised, and never holds the inbox ([SeatCount.AtCap]). The start binds it to
// the turn it runs ([Coordinator.BindMeetClaim]), and that turn's launch takes
// it over as its write's slot ([Coordinator.writingCountLocked]); a claim no
// start binds lapses at [MeetClaimLife], and one bound and never launched is
// given back by its binder. IT TAKES THE RUN'S ROOM TOO, now or not at all: a caller waits
// for the answer, so a seat with no room says so and stands in no line (roomline.go). One LENT
// to a parked run is bound to it at once, for its resume to take ([Coordinator.LendMeetClaim]).

// MeetClaimLife is how long a claim keeps its slot for a start that has not
// bound it: THIRTY SECONDS. Between the claim and the start lie the claim Ask's
// 5 s deadline, the meet record's compare-and-swap and the start's publish and
// delivery on the seat's control topic, each milliseconds on a live fleet, so
// thirty covers them several times over, and a call that never commits (its
// caller's node stopped) holds a slot other work waits on for no longer.
const MeetClaimLife = 30 * time.Second

// ErrMeetClaimGone is a claim that is no longer held: it lapsed, was released,
// was taken by its launch, or its seat was let go. The start checks the seat
// again rather than trusting the claim's word.
var ErrMeetClaimGone = errors.New("sandbox: the meet's claim is no longer held")

// meetClaim is one held claim: the seat and conversation it reserves, the meet
// it is for, the turn a start bound it to ("" until then) or the parked run's it is
// lent to, the lapse a start stops by binding it, and the room it took for the run,
// nil where that needs none.
type meetClaim struct {
	handle, conversation string
	meet                 uuid.UUID
	turn                 string
	lent                 bool
	lapse                func() bool
	room                 *RoomClaim
}

// binder is the turn of the start that bound the claim, "" where none did: no start
// binds one lent to a run.
func (m *meetClaim) binder() string {
	if m.lent {
		return ""
	}
	return m.turn
}

// MeetAsk is the turn a meet asks of a seat: in conversation, and needs the room its run
// needs, nothing for one that waits for none.
type MeetAsk struct {
	Handle, Conversation string
	Meet                 uuid.UUID
	Needs                RunRoom
}

// ClaimMeet reserves one of the seat's slots, and its run's room, for ask's turn, the
// check and the claim in one step under the lock, and returns the claim's
// id. It is refused with the [*TurnRefused] [Coordinator.seatRefusalLocked]
// names ([ErrSeatFull], [ErrConversationBusy]) where the seat has no slot, with
// [ErrNoRoom] where there is no room for its run, and with [ErrSeatNotHeld] for a seat
// this node does not hold.
func (c *Coordinator) ClaimMeet(ctx context.Context, ask MeetAsk) (uuid.UUID, error) {
	handle, conversation := ask.Handle, ask.Conversation
	if handle == "" || conversation == "" || ask.Meet == uuid.Nil {
		return uuid.Nil, errors.New("sandbox: a meet's claim names its seat, its conversation and its meet")
	}
	if _, held := c.leaseOf(handle); !held {
		return uuid.Nil, fmt.Errorf("%w: %s", ErrSeatNotHeld, handle)
	}
	needs := ask.Needs
	if !needs.Pod && !c.boxBudget.keeps() {
		needs = RunRoom{}
	}
	j, err := c.judgeRoom(ctx, needs.Pod)
	if err != nil {
		return uuid.Nil, err
	}
	id := uuid.New()
	c.mu.Lock()
	defer c.mu.Unlock()
	if refused := c.seatRefusalLocked("", handle, conversation); refused != nil {
		return uuid.Nil, refused
	}
	room, err := j.claim(roomTurn{handle: handle, needs: needs, since: j.now})
	if err != nil {
		return uuid.Nil, fmt.Errorf("%w: %s", err, handle)
	}
	if room != nil {
		room.meets = true
	}
	c.reserved[handle]++
	claim := &meetClaim{handle: handle, conversation: conversation, meet: ask.Meet, room: room}
	c.claims[id] = claim
	claim.lapse = c.after(MeetClaimLife, func() { c.endMeetClaim(id, "") })
	return id, nil
}

// LendMeetClaim reserves a slot of its seat for run, parked on a question to a person,
// which the first message of meet carries on (meetbeside.go): the seat's room is judged
// as the call is answered, so nothing takes it before the message lands. Refused as
// [Coordinator.ClaimMeet] is. NO START BINDS IT: it is the call's to give back
// ([Coordinator.ReleaseMeetClaim]) and lapses at [MeetClaimLife], after which the run is
// judged again as the message lands. It takes no room of the node's, which a run carried
// on stands in line for as it is relaunched. [uuid.Nil] and no error is a run that needs
// none, holding a slot already or one another meet's call lent it.
func (c *Coordinator) LendMeetClaim(run PendingRun, meet uuid.UUID) (uuid.UUID, error) {
	handle := run.AgentHandle
	if handle == "" || run.TurnID == "" || meet == uuid.Nil {
		return uuid.Nil, errors.New("sandbox: a claim lent to a run names its seat, its turn and the meet")
	}
	if _, held := c.leaseOf(handle); !held {
		return uuid.Nil, fmt.Errorf("%w: %s", ErrSeatNotHeld, handle)
	}
	id := uuid.New()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.slotOfLocked(run.TurnID) || c.meetClaimOfLocked(handle, run.TurnID) {
		return uuid.Nil, nil
	}
	if refused := c.seatRefusalLocked(run.TurnID, handle, run.ConversationKey); refused != nil {
		return uuid.Nil, refused
	}
	c.reserved[handle]++
	claim := &meetClaim{handle: handle, conversation: run.ConversationKey, meet: meet, turn: run.TurnID, lent: true}
	c.claims[id] = claim
	claim.lapse = c.after(MeetClaimLife, func() { c.endMeetClaim(id, "") })
	return id, nil
}

// ReleaseMeetClaim gives back a claim no start has bound, a run's lent one included:
// the caller's release when a needed seat of its call could not join. It reports
// whether it held one. A bound claim is its start's to give back.
func (c *Coordinator) ReleaseMeetClaim(id uuid.UUID) bool {
	return c.endMeetClaim(id, "")
}

// BindMeetClaim binds the claim to turn, the turn its start runs, whose launch
// takes it over, and stops its lapse. The returned release gives it back unless
// that launch took it: its caller defers it on every way out of the start.
// [ErrMeetClaimGone] where the claim is no longer held or is bound already.
func (c *Coordinator) BindMeetClaim(id uuid.UUID, turn string) (release func(), err error) {
	if turn == "" {
		return nil, errors.New("sandbox: a meet's claim is bound to the turn its start runs, and none was named")
	}
	c.mu.Lock()
	claim, held := c.claims[id]
	if !held || claim.turn != "" {
		c.mu.Unlock()
		return nil, fmt.Errorf("%w: %s", ErrMeetClaimGone, id)
	}
	claim.turn = turn
	if claim.room != nil {
		claim.room.turn = turn
	}
	lapse, room := claim.lapse, claim.room
	c.mu.Unlock()
	lapse()
	return func() {
		c.endMeetClaim(id, turn)
		// ITS ROOM TOO, which a launch that ended between its row and its admission
		// left: the launch took the claim with the row alone.
		room.Release()
	}, nil
}

// endMeetClaim gives back claim id where it is held and a start bound it to turn, or,
// turn "", none did, freeing its slot and its conversation, and reports whether it did.
func (c *Coordinator) endMeetClaim(id uuid.UUID, turn string) bool {
	c.mu.Lock()
	claim, held := c.claims[id]
	if !held || claim.binder() != turn {
		c.mu.Unlock()
		return false
	}
	delete(c.claims, id)
	c.unreserveLocked(claim.handle)
	claim.room.releaseLocked()
	if claim.conversation != "" {
		c.freed[claim.handle] = append(c.freed[claim.handle], freedKey{key: claim.conversation})
	}
	c.mu.Unlock()
	c.readmitFreed(c.life, claim.handle)
	c.Readmit(SeatFull, claim.handle)
	c.Readmit(ConversationBusy, claim.handle)
	return true
}

// takeMeetClaimLocked takes over the claim bound or lent to turn of handle's seat, if
// one is, for the write that moves turn's run into [Holding]: its reservation
// becomes the write's slot, counted once. Under mu.
func (c *Coordinator) takeMeetClaimLocked(handle, turn string) bool {
	for id, claim := range c.claims {
		if claim.turn == turn && claim.handle == handle {
			claim.lapse()
			delete(c.claims, id)
			return true
		}
	}
	return false
}

// meetClaimOfLocked reports whether a claim of handle's seat is bound or lent to
// turn: its launch, or its resume, is the one that claim reserved for, never refused
// for the room it holds. Under mu.
func (c *Coordinator) meetClaimOfLocked(handle, turn string) bool {
	if turn == "" {
		return false
	}
	for _, claim := range c.claims {
		if claim.turn == turn && claim.handle == handle {
			return true
		}
	}
	return false
}

// claimBusyLocked reports whether a claim of handle's seat other than one bound
// to turn reserves conversation. Under mu.
func (c *Coordinator) claimBusyLocked(handle, conversation, turn string) bool {
	for _, claim := range c.claims {
		if claim.handle == handle && claim.conversation == conversation && (turn == "" || claim.turn != turn) {
			return true
		}
	}
	return false
}

// claimsBesideLocked counts handle's claims not bound to turn: runs about to
// start beside it. Under mu.
func (c *Coordinator) claimsBesideLocked(handle, turn string) int {
	n := 0
	for _, claim := range c.claims {
		if claim.handle == handle && (turn == "" || claim.turn != turn) {
			n++
		}
	}
	return n
}

// dropMeetClaimsLocked forgets handle's claims as its seat is let go, their
// lapses stopped: the slots go with [Coordinator.reserved]'s, and a start
// reaching the next holder checks the seat there. Under mu.
func (c *Coordinator) dropMeetClaimsLocked(handle string) {
	maps.DeleteFunc(c.claims, func(_ uuid.UUID, claim *meetClaim) bool {
		if claim.handle != handle {
			return false
		}
		if claim.lapse != nil {
			claim.lapse()
		}
		claim.room.releaseLocked()
		return true
	})
}

// Detach runs run under the coordinator's own lifetime, which [Coordinator.Stop]
// ends and then waits for, as it waits for every scheduled resume: a meet's
// started turn, which runs off the control topic that started it. False, and
// run not run, once the coordinator is stopping.
func (c *Coordinator) Detach(run func(ctx context.Context)) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	c.inflight.Go(func() { run(c.life) })
	return true
}
