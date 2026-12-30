package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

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
// store, at most one read of its sessions ([meetSessionReads] for them all) and a
// check under the sandbox coordinator's lock, milliseconds on a healthy node; five
// seconds is that at a store's slowest plus a garbage collector's pause. Every
// holder is asked at once, so it is the whole wait for the claims, well inside
// [sandbox.MeetClaimLife], which a claim outlives it by.
// A seat asked what it says of the call is given [meetDecideBudget] in its place.
const meetClaimAskBudget = 5 * time.Second

// meetClaimClockAllowance is how far the caller's and a holder's clocks may
// stand apart for a request's deadline: twice [objstore.AssumedClockSkew], as
// every signed channel here allows.
const meetClaimClockAllowance = 2 * objstore.AssumedClockSkew

// meetClaimAsk is the caller's question to one holder: what a seat it holds says of
// the call, the call itself, or the claims to give back.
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
	CallerTurn string   `json:"caller_turn,omitempty"`
	Seats      []string `json:"seats,omitempty"`

	// Sessions is, by seat, the turn whose session of theirs the meet is about where
	// the call names one (meettopic.go).
	Sessions map[string]string `json:"sessions,omitempty"`

	// DecideSeconds, set, asks what Seats, one by itself, says of the call, deciding
	// within that many seconds, and claims nothing (meetintake.go). It weighs
	// Summary, the meet's title, and Needed, the seats the caller meets nobody
	// without.
	DecideSeconds int      `json:"decide_seconds,omitempty"`
	Summary       string   `json:"summary,omitempty" untrusted:"name"`
	Needed        []string `json:"needed,omitempty"`

	// Said is, on a claim, what stands of each seat that decides and starts no run for
	// the call: its holder judges it as it claims ([meetHolder.decide]).
	Said []meetSaid `json:"said,omitempty"`
}

// decides is how long each of q's seats has to decide what it says of the call, zero
// where q does not ask that.
func (q meetClaimAsk) decides() time.Duration { return time.Duration(q.DecideSeconds) * time.Second }

// budget is how long the caller waits for q's answer: no longer than a seat has to
// decide, since one that has said nothing by then joins.
func (q meetClaimAsk) budget() time.Duration { return cmp.Or(q.decides(), meetClaimAskBudget) }

// subject is where q's holder is asked it.
func (q meetClaimAsk) subject() string {
	if q.decides() > 0 {
		return topics.HeldIntake
	}
	return topics.HeldMeet
}

// Binding is the request's id and deadline (internal/signedask).
func (q meetClaimAsk) Binding() (string, time.Time) { return q.ID, q.Deadline }

// meetClaimReply is one holder's answer: what the seats asked say, each seat of
// the call, or how many claims it gave back. It names its owner because a
// scatter's replies carry no sender.
type meetClaimReply struct {
	Version  int              `json:"v"`
	Request  string           `json:"request"`
	Owner    string           `json:"owner"`
	Seats    []meetSeatAnswer `json:"seats,omitempty"`
	Said     []meetSaid       `json:"said,omitempty"`
	Released int              `json:"released,omitempty"`
}

// Answers is the id of the request this answers (internal/signedask).
func (r meetClaimReply) Answers() string { return r.Request }

// of is seat's answer in r: `unavailable` where its holder gave none, or a reason
// this build does not know, since the record takes no other.
func (r meetClaimReply) of(seat string) meetSeatAnswer {
	i := slices.IndexFunc(r.Seats, func(a meetSeatAnswer) bool { return a.Seat == seat })
	if i < 0 || r.Seats[i].State == meet.StateDeclined && !r.Seats[i].Reason.Valid() {
		return declined(seat, meet.ReasonUnavailable)
	}
	return r.Seats[i]
}

// meetSeatAnswer is one seat's answer: joined in its run on the work, called
// with a slot claimed for its start under the holder's epoch, or declined. Session
// is the turn whose session it is met in where that is in another conversation than
// the meet's, and On the item it is on where that is not the caller's
// ([meetHolder.metIn]).
type meetSeatAnswer struct {
	Seat     string      `json:"seat"`
	State    meet.State  `json:"state"`
	How      meet.How    `json:"how,omitempty"`
	Reason   meet.Reason `json:"reason,omitempty"`
	Claim    uuid.UUID   `json:"claim"`
	Epoch    int64       `json:"epoch,omitempty"`
	LaunchID string      `json:"launch_id,omitempty"`
	TurnID   string      `json:"turn_id,omitempty"`
	Session  string      `json:"session,omitempty"`
	On       string      `json:"on,omitempty"`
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
	// stops withdraws each registration it answers on.
	stops []queue.Unsubscribe
	// now is the clock requests are bound to and admitted by.
	now func() time.Time
	// owner is this process's incarnation, which a seat's lease names.
	owner string
	// decide answers a call for the seats it names ([Engine.decideMeetClaim]),
	// and release gives back the claims named, counting them
	// ([Engine.releaseMeetClaims]).
	decide  func(ctx context.Context, q meetClaimAsk) (meetClaimReply, error)
	release func(ids []uuid.UUID) int
}

// newMeetClaims builds this process's half of the claim channel over the fleet
// keyring, answering as owner by decide and release, its guard counting the
// ids it holds where held binds it.
func newMeetClaims(ring recordseal.Keyring, owner string,
	decide func(context.Context, meetClaimAsk) (meetClaimReply, error), release func([]uuid.UUID) int,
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

// meetHolder is this node answering, for the seats it holds, the call caller's
// run makes in meet id.
type meetHolder struct {
	e      *Engine
	rt     *sandboxRuntime
	id     uuid.UUID
	caller sandbox.PendingRun
	// conversation is the meet's own ([meetConversation]).
	conversation string
	// sessions is the turn of the session each seat is to be met in, where one is
	// named: by the call, or by the meet's record. recorded says that record stands, so
	// a seat it names none for is met in the meet's own conversation.
	sessions map[string]string
	recorded bool
	// readBy is when the reads of the seats' kept sessions stop ([meetSessionReads]).
	readBy time.Time
}

func (e *Engine) meetHolder(id uuid.UUID, caller sandbox.PendingRun, sessions map[string]string) meetHolder {
	return meetHolder{e: e, rt: e.sandbox.Load(), id: id, caller: caller,
		conversation: meetConversation(caller, id), sessions: sessions,
		readBy: time.Now().Add(meetSessionReads)}
}

// decide answers each seat for the call: the seat's existing run on the work, or the
// one it gave the call to, joins, a slot claimed for one that works no job now; else a
// seat that may start a turn has a slot claimed for it, unless what it said as it was
// asked keeps it out; else it is declined, and why.
func (h meetHolder) decide(ctx context.Context, seats []string, said []meetSaid) []meetSeatAnswer {
	out := make([]meetSeatAnswer, 0, len(seats))
	for _, seat := range seats {
		word := h.saidBy(seat, said)
		topic, answer, settled := h.standing(ctx, seat, word.Run)
		switch {
		case settled && topic.waits.TurnID != "":
			answer = h.lend(topic.waits, answer)
		case settled:
		default:
			if why := h.keptOut(ctx, word); why != "" {
				answer = declined(seat, why)
			} else {
				answer = h.claim(ctx, seat, topic)
			}
		}
		out = append(out, answer)
	}
	return out
}

// standing is seat's answer as it stands, with nothing claimed, given the turn of the
// run it gave the call to, "" for none; settled is false where a turn of it may start, on
// the work topic says. One joined in a run that goes on from a wait has that run in topic,
// its slot still to be claimed ([meetHolder.lend]). The pause, the company's hold and the
// posture come first, which end any turn of the seat, a joined run's included.
func (h meetHolder) standing(ctx context.Context, seat, given string) (topic meetTopic, answer meetSeatAnswer,
	settled bool) {

	no := func(why meet.Reason) (meetTopic, meetSeatAnswer, bool) { return topic, declined(seat, why), true }
	c := h.e.conditionsFor(nil)(seat)
	if h.rt == nil || !c.AdmitsTriggers {
		return no(meet.ReasonUnavailable)
	}
	if v, held := meetHeld(c); held {
		return no(cmp.Or(v.why, meet.ReasonUnavailable))
	}
	topic, err := h.topicOf(ctx, seat)
	if err != nil {
		log.WarnContext(ctx, "meet_session_unread", "seat", seat, "meet", h.id.String(), "error", err.Error(),
			"detail", "the session the call names could not be found, so the seat is not in the meet")
		return no(meet.ReasonUnavailable)
	}
	runs, err := h.rt.pending.ListActiveForSeat(ctx, seat)
	if err != nil {
		return no(meet.ReasonUnavailable)
	}
	if run, found := h.joined(ctx, topic, runs, given); found {
		topic, answer = h.joinedIn(ctx, seat, topic, run)
		return topic, answer, true
	}
	if why := h.keptApart(ctx, seat, topic); why != "" {
		return no(why)
	}
	topic = h.resumed(ctx, seat, topic, runs)
	if why := h.e.meetMayStart(ctx, topic.conversation, seat); why != "" {
		return no(why)
	}
	switch room, err := h.rt.coordinator.HasRoom(ctx, seat, "", h.e.turnNeeds(ctx, seat)); {
	case err != nil:
		sayRoomUnasked(ctx, seat, err)
		return no(claimRefusal(err))
	case !room:
		return no(meet.ReasonNoRoom)
	}
	return topic, meetSeatAnswer{}, false
}

// claim is seat's answer with a slot, and its run's room, claimed for its start on topic.
// The coordinator holds the seat's cap and the room under its lock, whatever was read before.
func (h meetHolder) claim(ctx context.Context, seat string, topic meetTopic) meetSeatAnswer {
	epoch, owned := h.e.node.Host().MayStart(seat)
	if !owned {
		return declined(seat, meet.ReasonUnavailable)
	}
	claim, err := h.rt.coordinator.ClaimMeet(ctx, sandbox.MeetAsk{Handle: seat, Conversation: topic.conversation,
		Meet: h.id, Needs: h.e.turnNeeds(ctx, seat)})
	if err != nil {
		return declined(seat, claimRefusal(err))
	}
	return h.metIn(meetSeatAnswer{Seat: seat, State: meet.StateCalled, Claim: claim, Epoch: epoch},
		topic.session, topic.conversation, topic.item)
}

// lend is answer, joined in run, which works no job now, with the slot its next one takes
// claimed for it: the meet's first message then finds it able to go on, whatever starts
// on the seat meanwhile ([sandbox.Coordinator.LendMeetClaim]).
func (h meetHolder) lend(run sandbox.PendingRun, answer meetSeatAnswer) meetSeatAnswer {
	claim, err := h.rt.coordinator.LendMeetClaim(run, h.id)
	if err != nil {
		return declined(answer.Seat, claimRefusal(err))
	}
	answer.Claim = claim
	return answer
}

// claimRefusal is why a seat whose claim was refused with err cannot join.
func claimRefusal(err error) meet.Reason {
	switch {
	case errors.Is(err, sandbox.ErrSeatFull):
		return meet.ReasonAtCapacity
	case errors.Is(err, sandbox.ErrNoRoom):
		return meet.ReasonNoRoom
	case errors.Is(err, sandbox.ErrConversationBusy):
		return meet.ReasonBusyOnWork
	}
	return meet.ReasonUnavailable
}

// meetMayStart is why a turn of seat may not start on conversation, a meet's,
// now, "" where it may, its run's room aside: what keeps any of its runs from working
// there ([Engine.meetMayWork]), or its runs at its cap. A meet's call decides each seat by
// it, and so does a later message no run of the seat was there to take.
func (e *Engine) meetMayStart(ctx context.Context, conversation, seat string) meet.Reason {
	if why := e.meetMayWork(ctx, conversation, seat); why != "" {
		return why
	}
	switch rt := e.sandbox.Load(); {
	case rt == nil:
		return meet.ReasonUnavailable
	case rt.coordinator.SeatCount(seat).Full():
		return meet.ReasonAtCapacity
	}
	return ""
}

// meetMayWork is why no run of seat works on in conversation now, "" where one may: a
// person holding the conversation, or the seat's budget or models.
func (e *Engine) meetMayWork(ctx context.Context, conversation, seat string) meet.Reason {
	if seatID, err := e.seatID(seat); err != nil {
		return meet.ReasonUnavailable
	} else if _, held := e.heldConversation(ctx, seatID, seat, conversation); held {
		return meet.ReasonConversationHeld
	}
	if refusal, refused := e.seatCannotRun(ctx, seat, sandbox.ResumeAnswer); refused {
		switch refusal.Condition {
		case waitBudget:
			return meet.ReasonOutOfBudget
		case waitProvider:
			return meet.ReasonModelsAtLimit
		}
		return meet.ReasonUnavailable
	}
	return ""
}

// meetMayCarryOn is why run, which works no job now, may not go on in a meet now, ""
// where it may ([goesOnInMeet]). IT TAKES WHAT A TURN OF ITS SEAT TAKES, a slot and room
// on the node among it, so a meet it cannot come to is told why rather than left to wait
// for it. A slot it holds, or a call claimed for it, is its own.
func (e *Engine) meetMayCarryOn(ctx context.Context, run sandbox.PendingRun) meet.Reason {
	if why := e.meetMayWork(ctx, run.ConversationKey, run.AgentHandle); why != "" {
		return why
	}
	rt := e.sandbox.Load()
	if rt == nil {
		return meet.ReasonUnavailable
	}
	if err := rt.coordinator.MayCarryOn(run); err != nil {
		return claimRefusal(err)
	}
	switch room, err := rt.coordinator.HasRoom(ctx, run.AgentHandle, run.TurnID, e.turnNeeds(ctx, run.AgentHandle)); {
	case err != nil:
		sayRoomUnasked(ctx, run.AgentHandle, err)
		return claimRefusal(err)
	case !room:
		return meet.ReasonNoRoom
	}
	return ""
}

// meetRunRoom takes the room the run of a meet's turn on seat needs, now or not at all
// ([sandbox.Coordinator.RoomNow]): the others in the meet wait for its answer. turn is
// the one a start runs, "" for one not named yet.
func (e *Engine) meetRunRoom(ctx context.Context, seat, turn string) (*sandbox.RoomClaim, error) {
	rt := e.sandbox.Load()
	if rt == nil {
		return nil, nil
	}
	room, err := rt.coordinator.RoomNow(ctx, seat, turn, e.turnNeeds(ctx, seat))
	if err != nil && !errors.Is(err, sandbox.ErrNoRoom) {
		sayRoomUnasked(ctx, seat, err)
	}
	return room, err
}

func sayRoomUnasked(ctx context.Context, seat string, err error) {
	log.WarnContext(ctx, "meet_room_unasked", "seat", seat, "error", err.Error(),
		"detail", "whether there is room for the seat's run could not be read, so it is not in the meet")
}

// joined is the run of runs, the called seat's own, that the meet on topic is met in, by
// what the engine finds ([meetHolder.near]) or by the seat's own word, given the turn it
// named: the nearest that takes a message of the caller's now ([mayMeet]), which starts
// nothing, else the nearest that goes on in the meet from a wait ([goesOnInMeet]). The
// zero run is a seat busy on the work, its run there able to do neither: a second run of
// the seat on the same work would duplicate it. found is false where no run is on it.
func (h meetHolder) joined(ctx context.Context, topic meetTopic, runs []sandbox.PendingRun,
	given string) (met sandbox.PendingRun, found bool) {

	desk := &runsDesk{engine: h.e}
	var waits sandbox.PendingRun
	taking, waiting := sandbox.NotOnIt, sandbox.NotOnIt
	for _, run := range runs {
		near := h.near(ctx, topic, run)
		// WHOMEVER IT WORKS FOR, AND UNDER WHICH PERMISSIONS, as a comment on
		// that work joins it (ADR-3065): the message's header says both, and
		// the run keeps its own. But an outsider's, or one their words came
		// to, is met only for the same, and keeps the seat busy for anybody
		// else only on what it works on ([heldApart]).
		mayJoin := mayMeet(runsFor(h.caller), runsFor(run))
		if near == sandbox.NotOnIt && run.TurnID != given || !mayJoin && near < sandbox.OnItsItem {
			continue
		}
		found = true
		switch {
		case !mayJoin:
		case desk.takesMessages(run) && (met.TurnID == "" || near > taking):
			met, taking = run, near
		case goesOnInMeet(run) && (waits.TurnID == "" || near > waiting):
			waits, waiting = run, near
		}
	}
	if met.TurnID == "" {
		met = waits
	}
	return met, found
}

// goesOnInMeet reports whether run, which works no job now, goes on in a meet that calls
// it: in the job sure to open next ([nextJobOpens]), or, waiting for a person, in one the
// meet's message opens beside its question ([sandbox.PendingRun.HearsBesideQuestion]).
func goesOnInMeet(run sandbox.PendingRun) bool { return nextJobOpens(run) || run.HearsBesideQuestion() }

// joinedIn is seat's answer that it is met on t in run, which [meetHolder.joined] found,
// and t naming it where it goes on from a wait: joined, unless that one may not go on now,
// and busy on the work for no run.
func (h meetHolder) joinedIn(ctx context.Context, seat string, t meetTopic, run sandbox.PendingRun) (meetTopic,
	meetSeatAnswer) {

	switch {
	case run.TurnID == "":
		return t, declined(seat, meet.ReasonBusyOnWork)
	case goesOnInMeet(run):
		if why := h.e.meetMayCarryOn(ctx, run); why != "" {
			return t, declined(seat, why)
		}
		t.waits = run
	}
	return t, h.metIn(meetSeatAnswer{Seat: seat, State: meet.StateJoined, How: meet.HowRun, LaunchID: run.LaunchID,
		TurnID: run.TurnID}, run.TurnID, run.ConversationKey, run.WorkItem)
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
	q, reply := admitted.Request, meetClaimReply{}
	if len(q.Release) > 0 {
		reply.Released = c.release(q.Release)
	} else {
		var err error
		if reply, err = c.decide(ctx, q); err != nil {
			// ANSWERED AT ONCE, WITH NOTHING: the caller reads that as it reads
			// silence, and would sit out its whole wait to hear that.
			log.WarnContext(ctx, "meet_call_undecided", "seats", strings.Join(q.Seats, ","), "error", err.Error(),
				"detail", "nothing is said of the seats, so the caller goes by that")
			reply = meetClaimReply{}
		}
	}
	reply.Version, reply.Request, reply.Owner = meetClaimWireVersion, q.ID, c.owner
	return c.wire.SealReply(reply)
}

// decideMeetClaim is the holder's answer to q, the caller's row read from the
// fleet's store ([Engine.answerMeetCall]).
func (e *Engine) decideMeetClaim(ctx context.Context, q meetClaimAsk) (meetClaimReply, error) {
	caller, err := e.callerRun(ctx, q.CallerTurn)
	if err != nil {
		return meetClaimReply{}, err
	}
	return e.answerMeetCall(ctx, caller, q), nil
}

// answerMeetCall is this node's answer to q of the call caller's run makes: what the
// seats say of it where q asks that, else each seat's answer, claimed.
func (e *Engine) answerMeetCall(ctx context.Context, caller sandbox.PendingRun, q meetClaimAsk) meetClaimReply {
	if q.decides() > 0 {
		return meetClaimReply{Said: e.saidOfCall(ctx, caller, q)}
	}
	return meetClaimReply{Seats: e.meetHolder(q.Meet, caller, q.Sessions).decide(ctx, q.Seats, q.Said)}
}

// callerRun is the calling run's row, read from the fleet's store. One that is
// ending calls nobody.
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
	case run.Ending != nil:
		return sandbox.PendingRun{}, fmt.Errorf("engine: the calling run %s is ending", turn)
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
// EVERY NODE SERVES, and only the addressed incarnation answers. Armed after
// the node, whose incarnation a seat's lease names.
//
// WHAT A SEAT SAYS OF A CALL IS A REGISTRATION OF ITS OWN: its answer waits up to
// [meetDecideBudget] for a model, and a claim, whose caller waits
// [meetClaimAskBudget], would wait behind it for a slot.
func (e *Engine) armMeetClaims(ctx context.Context) error {
	c := e.meetClaims
	if c == nil || e.backends == nil || e.backends.Queue == nil || e.node == nil {
		return nil
	}
	stop, err := e.backends.Queue.Serve(ctx, topics.HeldMeet, queue.ConcurrentAnswers, c.answer)
	if err != nil {
		return fmt.Errorf("engine: answer a meet's call to the seats this node holds: %w", err)
	}
	c.stops = append(c.stops, stop)
	stop, err = e.backends.Queue.Serve(ctx, topics.HeldIntake, queue.ConcurrentAnswers, c.answer)
	if err != nil {
		return fmt.Errorf("engine: answer what a seat this node holds says of a meet's call: %w", err)
	}
	c.stops = append(c.stops, stop)
	return nil
}

// stopMeetClaims withdraws this node as an answerer, before the broker closes.
func (e *Engine) stopMeetClaims(ctx context.Context) {
	if e.meetClaims == nil {
		return
	}
	for _, stop := range e.meetClaims.stops {
		if err := stop(context.WithoutCancel(ctx)); err != nil {
			log.WarnContext(ctx, "meet_claim_answerer_not_withdrawn", "error", err)
		}
	}
	e.meetClaims.stops = nil
}
