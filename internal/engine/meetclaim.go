package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/signedask"
)

// A MEET'S CALL IS DECIDED WHERE EACH SEAT IS HELD (ADR-0169's amendment "A
// meet's claim"). A seat's room is its holder's count, its parks are its
// holder's, and only the holder can take a slot in the step that finds it
// free. So the caller asks each holder once, over this signed channel, for
// every called seat it holds, and the holder answers each seat joined (its run
// on the work), called (a slot claimed for the start) or declined, and why
// ([meetHolder.decide]). The caller then writes the meet and starts the claimed
// seats, or gives every claim back (meetcall.go). The request names the
// holder's incarnation: a replay at a restarted holder claims nothing.

// meetClaimChannel is the claim channel's name, which its envelopes are bound
// to (internal/signedask).
const meetClaimChannel = "meet.claim"

// meetClaimWireVersion is the request and reply shape this build speaks.
// Evolution is ADDITIVE within a version: a key this build does not know is
// dropped on decode.
const meetClaimWireVersion = 1

// meetClaimAskBudget bounds the caller's wait for each holder's answer: FIVE
// SECONDS. An answer is one listing of each seat's runs from the coordination
// store and a check under the sandbox coordinator's lock, milliseconds on a
// healthy node; five seconds is that at a store's slowest plus a garbage
// collector's pause. A holder with a seat that decides for itself is given
// [meetDecideBudget] more. Every holder is asked at once, so the longer of the
// two is the call's whole wait, which [sandbox.MeetClaimLife] outlives.
const meetClaimAskBudget = 5 * time.Second

// meetClaimClockAllowance is how far the caller's and a holder's clocks may
// stand apart for a request's deadline: twice [objstore.AssumedClockSkew], as
// every signed channel here allows.
const meetClaimClockAllowance = 2 * objstore.AssumedClockSkew

// meetClaimAsk is the caller's question to one holder: either the call, for the
// seats it holds, or the claims to give back.
type meetClaimAsk struct {
	Version int `json:"v"`

	// ID and Deadline bind the request ([meetClaimAsk.Binding]).
	ID       string    `json:"id"`
	Deadline time.Time `json:"deadline"`

	// Owner is the incarnation the seats' leases name: only it answers, so
	// a holder that restarted since, its claims gone with its process, is
	// silent rather than answered for by its successor.
	Owner string    `json:"owner"`
	Meet  uuid.UUID `json:"meet"`

	// Release is the claims to give back. Set, it is the whole request.
	Release []uuid.UUID `json:"release,omitempty"`

	// CallerTurn is the calling run's turn: the holder reads its row from the
	// fleet's store for the work, the depth and the pins it judges by, so no
	// requester's data rides the wire.
	CallerTurn string `json:"caller_turn,omitempty"`
	// Summary is the meet's title, which a seat deciding whether it joins
	// weighs.
	Summary string   `json:"summary,omitempty" untrusted:"name"`
	Seats   []string `json:"seats,omitempty"`
	// Needed is the seats the caller meets nobody without, and DecideSeconds
	// how long it waits past the ask's own budget for a seat to decide whether
	// it joins; zero asks none, and each goes by its room.
	Needed        []string `json:"needed,omitempty"`
	DecideSeconds int      `json:"decide_seconds,omitempty"`
}

// budget is how long the caller waits for q's answer.
func (q meetClaimAsk) budget() time.Duration {
	return meetClaimAskBudget + time.Duration(q.DecideSeconds)*time.Second
}

// Binding is the request's id and deadline (internal/signedask).
func (q meetClaimAsk) Binding() (string, time.Time) { return q.ID, q.Deadline }

// meetClaimReply is one holder's answer: each seat it was asked for, or how
// many claims it gave back. It names its owner because a scatter's replies
// carry no sender.
type meetClaimReply struct {
	Version  int              `json:"v"`
	Request  string           `json:"request"`
	Owner    string           `json:"owner"`
	Seats    []meetSeatAnswer `json:"seats,omitempty"`
	Released int              `json:"released,omitempty"`
}

// Answers is the id of the request this answers (internal/signedask).
func (r meetClaimReply) Answers() string { return r.Request }

// meetSeatAnswer is one seat's answer: joined in its run on the work, called
// with a slot claimed for its start under the holder's epoch, or declined.
type meetSeatAnswer struct {
	Seat     string      `json:"seat"`
	State    meet.State  `json:"state"`
	How      meet.How    `json:"how,omitempty"`
	Reason   meet.Reason `json:"reason,omitempty"`
	Claim    uuid.UUID   `json:"claim"`
	Epoch    int64       `json:"epoch,omitempty"`
	LaunchID string      `json:"launch_id,omitempty"`
	TurnID   string      `json:"turn_id,omitempty"`
}

// declined is seat's answer that it cannot be in the meet, for why.
func declined(seat string, why meet.Reason) meetSeatAnswer {
	return meetSeatAnswer{Seat: seat, State: meet.StateDeclined, Reason: why}
}

// meetClaimWire is the claim channel's envelopes.
type meetClaimWire = signedask.Channel[meetClaimAsk, meetClaimReply]

// meetClaims is this node's half of the claim channel.
type meetClaims struct {
	wire *meetClaimWire
	// taken is the ids of the requests this node has answered.
	taken *signedask.Guard
	stop  queue.Unsubscribe
	// now is the clock requests are bound to and admitted by.
	now func() time.Time
	// owner is this process's incarnation, which a seat's lease names.
	owner string
	// decide answers a call for the seats it names ([Engine.decideMeetClaim]),
	// and release gives back the claims named, counting them
	// ([Engine.releaseMeetClaims]).
	decide  func(ctx context.Context, q meetClaimAsk) ([]meetSeatAnswer, error)
	release func(ids []uuid.UUID) int
}

// newMeetClaims builds this process's half of the claim channel over the fleet
// keyring, answering as owner by decide and release, its guard counting the
// ids it holds where held binds it.
func newMeetClaims(ring recordseal.Keyring, owner string,
	decide func(context.Context, meetClaimAsk) ([]meetSeatAnswer, error), release func([]uuid.UUID) int,
	held signedask.Meter) (*meetClaims, error) {

	wire, err := signedask.New[meetClaimAsk, meetClaimReply](meetClaimChannel, ring, meetClaimClockAllowance)
	if err != nil {
		return nil, fmt.Errorf("engine: the meet claim channel's envelopes: %w", err)
	}
	return &meetClaims{wire: wire, taken: wire.Guard(held), now: time.Now, owner: owner, decide: decide,
		release: release}, nil
}

// errMeetClaimNotAddressed is a request for another incarnation: answered with
// nothing, since its caller waits on the one it named.
var errMeetClaimNotAddressed = errors.New("engine: the meet claim is addressed to another incarnation")

// meetRoom is the one decision a holder takes on a called seat before its slot
// is claimed: "" where the seat takes the call, else why it does not, and
// whether a model was asked, which takes long enough for what was read before it
// to have changed. The claim holds the seat's cap under the coordinator's lock
// whatever it says.
type meetRoom func(ctx context.Context, handle string, call meet.Call) (why meet.Reason, asked bool)

// seatRoom is the engine's room decision: the seat's count against its cap. A
// call adds the seat's own word to it ([Engine.callHolder]).
func (e *Engine) seatRoom(_ context.Context, handle string, _ meet.Call) (meet.Reason, bool) {
	rt := e.sandbox.Load()
	if rt == nil {
		return meet.ReasonUnavailable, false
	}
	if rt.coordinator.SeatCount(handle).Full() {
		return meet.ReasonAtCapacity, false
	}
	return "", false
}

// meetHolder is this node deciding the called seats it holds.
type meetHolder struct {
	e    *Engine
	room meetRoom
}

// meetHolder is the engine as a holder, deciding room by [Engine.seatRoom].
func (e *Engine) meetHolder() meetHolder { return meetHolder{e: e, room: e.seatRoom} }

// decide answers each seat for the call caller's run makes: the seat's
// existing run on the work joins; else a seat that may start a turn has a slot
// claimed for it; else it is declined, and why. The pause, the company's hold
// and the posture come first, which end any turn of the seat, a joined run's
// included. Every seat at once, since one may take a while to decide.
func (h meetHolder) decide(ctx context.Context, id uuid.UUID, caller sandbox.PendingRun, summary string,
	seats []string) []meetSeatAnswer {

	rt := h.e.sandbox.Load()
	call := meetCallOf(caller, id, summary)
	var on sandbox.RunsOn
	if rt != nil {
		on = (&runsDesk{engine: h.e}).workOf(ctx, caller)
	}
	conditions := h.e.conditionsFor(nil)
	out := make([]meetSeatAnswer, len(seats))
	var wg sync.WaitGroup
	for i, seat := range seats {
		wg.Go(func() { out[i] = h.seat(ctx, rt, id, call, caller, on, conditions, seat) })
	}
	wg.Wait()
	return out
}

// seat is one seat's answer ([meetHolder.decide]).
func (h meetHolder) seat(ctx context.Context, rt *sandboxRuntime, id uuid.UUID, call meet.Call,
	caller sandbox.PendingRun, on sandbox.RunsOn, conditions func(string) inbox.Conditions,
	seat string) meetSeatAnswer {

	switch c := conditions(seat); {
	case rt == nil || !c.Owned || c.PauseUnknown || !c.AdmitsTriggers:
		return declined(seat, meet.ReasonUnavailable)
	case c.Paused:
		return declined(seat, meet.ReasonPaused)
	case c.Held:
		return declined(seat, meet.ReasonCompanyHeld)
	case !c.TurnEngineReady:
		return declined(seat, meet.ReasonNoTurnEngine)
	}
	if answer, found := h.joined(ctx, rt, caller, on, seat); found {
		return answer
	}
	why, asked := h.mayStart(ctx, call, seat)
	if why != "" {
		return declined(seat, why)
	}
	if asked {
		// ANSWERED AFRESH, by its room alone: the seat was asked and may have
		// taken [meetDecideBudget], and a pause, a hold on the company or a run of
		// it now on the work counts as it would have before.
		h.room = h.e.seatRoom
		return h.seat(ctx, rt, id, call, caller, on, conditions, seat)
	}
	epoch, owned := h.e.node.Host().MayStart(seat)
	if !owned {
		return declined(seat, meet.ReasonUnavailable)
	}
	claim, err := rt.coordinator.ClaimMeet(seat, call.Conversation, id)
	switch {
	case errors.Is(err, sandbox.ErrSeatFull):
		return declined(seat, meet.ReasonAtCapacity)
	case errors.Is(err, sandbox.ErrConversationBusy):
		return declined(seat, meet.ReasonBusyOnWork)
	case err != nil:
		return declined(seat, meet.ReasonUnavailable)
	}
	return meetSeatAnswer{Seat: seat, State: meet.StateCalled, Claim: claim, Epoch: epoch}
}

// mayStart is why a turn of seat may not start in the meet call opens now, ""
// where it may: a person holding the conversation it would continue, the seat's
// budget or models, or no room; asked is [meetHolder.room]'s. A meet's call
// decides each seat by it, and so does a later message no run of the seat was
// there to take.
func (h meetHolder) mayStart(ctx context.Context, call meet.Call, seat string) (why meet.Reason, asked bool) {
	if seatID, err := h.e.seatID(seat); err != nil {
		return meet.ReasonUnavailable, false
	} else if _, held := h.e.heldConversation(ctx, seatID, seat, call.Conversation); held {
		return meet.ReasonConversationHeld, false
	}
	if refusal, refused := h.e.seatCannotRun(ctx, seat, sandbox.ResumeAnswer); refused {
		switch refusal.Condition {
		case waitBudget:
			return meet.ReasonOutOfBudget, false
		case waitProvider:
			return meet.ReasonModelsAtLimit, false
		}
		return meet.ReasonUnavailable, false
	}
	return h.room(ctx, seat, call)
}

// joined is seat's answer where one of its runs is on the caller's work: joined
// in that run where it takes a message now, a run in the meet's conversation
// first; busy on the work where none does, since a second run of the seat on
// the same work would duplicate it. found is false where no run is on it.
func (h meetHolder) joined(ctx context.Context, rt *sandboxRuntime, caller sandbox.PendingRun,
	on sandbox.RunsOn, seat string) (meetSeatAnswer, bool) {

	runs, err := rt.pending.ListActiveForSeat(ctx, seat)
	if err != nil {
		return declined(seat, meet.ReasonUnavailable), true
	}
	desk := &runsDesk{engine: h.e}
	var onWork, takes []sandbox.PendingRun
	for _, run := range runs {
		if !on.Finds(run) {
			continue
		}
		onWork = append(onWork, run)
		// NO REQUESTER GATE: the meet is the consent, and its header names
		// whom each run works for. Two pins of one requester stay apart.
		if !sandbox.PinApart(caller, run) && desk.takesMessages(run) {
			takes = append(takes, run)
		}
	}
	if len(onWork) == 0 {
		return meetSeatAnswer{}, false
	}
	if len(takes) == 0 {
		return declined(seat, meet.ReasonBusyOnWork), true
	}
	i := max(0, slices.IndexFunc(takes, func(r sandbox.PendingRun) bool {
		return on.Conversation != "" && r.ConversationKey == on.Conversation
	}))
	run := takes[i]
	return meetSeatAnswer{Seat: seat, State: meet.StateJoined, How: meet.HowRun,
		LaunchID: run.LaunchID, TurnID: run.TurnID}, true
}

// answer is the serve handler: one request, answered only by the incarnation
// it names, and only where the fleet signed it.
func (c *meetClaims) answer(ctx context.Context, raw []byte) ([]byte, error) {
	admitted := c.wire.AdmitTo(raw, c.taken, c.now(),
		func(q meetClaimAsk) bool { return q.Owner != "" && q.Owner == c.owner })
	switch admitted.Disposition {
	case signedask.Admitted:
	case signedask.NotAddressed:
		return nil, errMeetClaimNotAddressed
	case signedask.Tampered:
		log.ErrorContext(ctx, "meet_claim_refused", "disposition", string(admitted.Disposition),
			"detail", admitted.Why+"; nothing was claimed")
		return nil, errors.New("engine: a meet claim the fleet did not sign")
	default:
		// A KEY THIS NODE DOES NOT HOLD, an unreadable or a stale request:
		// answered with nothing, which the caller reads as the seat
		// unavailable. The operator's remedy is in this line.
		log.WarnContext(ctx, "meet_claim_refused", "disposition", string(admitted.Disposition),
			"held_keys", c.wire.HeldKeys(), "detail", admitted.Why+"; nothing was claimed")
		return nil, fmt.Errorf("engine: a meet claim not taken: %s", admitted.Why)
	}
	q := admitted.Request
	reply := meetClaimReply{Version: meetClaimWireVersion, Request: q.ID, Owner: c.owner}
	if len(q.Release) > 0 {
		reply.Released = c.release(q.Release)
		return c.wire.SealReply(reply)
	}
	seats, err := c.decide(ctx, q)
	if err != nil {
		return nil, err
	}
	reply.Seats = seats
	return c.wire.SealReply(reply)
}

// decideMeetClaim is the holder's answer to a call: the caller's row read from
// the fleet's store, then each seat named decided ([meetHolder.decide]).
func (e *Engine) decideMeetClaim(ctx context.Context, q meetClaimAsk) ([]meetSeatAnswer, error) {
	caller, err := e.callerRun(ctx, q.CallerTurn)
	if err != nil {
		return nil, err
	}
	return e.callHolder(caller, q).decide(ctx, q.Meet, caller, q.Summary, q.Seats), nil
}

// callerRun is the calling run's row, read from the fleet's store.
func (e *Engine) callerRun(ctx context.Context, turn string) (sandbox.PendingRun, error) {
	rt := e.sandbox.Load()
	if rt == nil {
		return sandbox.PendingRun{}, errors.New("engine: this node runs no sandbox, so it reads no run")
	}
	run, found, err := rt.pending.Get(ctx, turn)
	switch {
	case err != nil:
		return sandbox.PendingRun{}, fmt.Errorf("engine: the calling run %s could not be read: %w", turn, err)
	case !found:
		return sandbox.PendingRun{}, fmt.Errorf("engine: the calling run %s has no row", turn)
	}
	return run, nil
}

// releaseMeetClaims gives back each of ids this node holds, and counts them.
func (e *Engine) releaseMeetClaims(ids []uuid.UUID) int {
	rt := e.sandbox.Load()
	if rt == nil {
		return 0
	}
	released := 0
	for _, id := range ids {
		if rt.coordinator.ReleaseMeetClaim(id) {
			released++
		}
	}
	return released
}

// armMeetClaims makes this node an answerer of the calls to the seats it holds.
// EVERY NODE SERVES, and only the addressed incarnation answers. An answer that
// waits for a seat to decide holds its slot up to [meetDecideBudget], on this
// registration of its own: it takes that many calls at once, to seats one node
// holds, before another waits. Armed after the node, whose incarnation a seat's
// lease names.
func (e *Engine) armMeetClaims(ctx context.Context) error {
	if e.meetClaims == nil || e.backends == nil || e.backends.Queue == nil || e.node == nil {
		return nil
	}
	stop, err := e.backends.Queue.Serve(ctx, topics.HeldMeet, queue.ConcurrentAnswers, e.meetClaims.answer)
	if err != nil {
		return fmt.Errorf("engine: answer a meet's call to the seats this node holds: %w", err)
	}
	e.meetClaims.stop = stop
	return nil
}

// stopMeetClaims withdraws this node as an answerer, before the broker closes.
func (e *Engine) stopMeetClaims(ctx context.Context) {
	if e.meetClaims == nil || e.meetClaims.stop == nil {
		return
	}
	if err := e.meetClaims.stop(context.WithoutCancel(ctx)); err != nil {
		log.WarnContext(ctx, "meet_claim_answerer_not_withdrawn", "error", err)
	}
	e.meetClaims.stop = nil
}
