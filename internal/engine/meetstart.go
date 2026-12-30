package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/chain"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tracing"
)

// A MEET'S START, ON THE SEAT'S HOLDER (meetcall.go publishes it). It comes on
// the seat's control topic, which no cap, pause or park holds, so it is taken
// at once: the record is read, the seat's claim bound to the turn the start
// runs, and the seat recorded joined, all before the delivery is acked. The
// turn then runs under the coordinator's lifetime, never on the control
// consumer, since its admission can wait for a node slot and its launch for a
// box. The record tells a copy of the start apart: a seat no longer called starts
// nothing, and one in the meet through its run is handed the first message again,
// the same wake, so a start is given back until that message is on its way. What was
// said meanwhile was sent to the joined alone, so that message says how far the meet
// had got ([types.MeetMessage.Since]) and what it waits for ([types.MeetMessage.Awaits]).

// takeMeetStart is the control topic's answer to start, a meet's start of
// handle's seat.
func (e *Engine) takeMeetStart(ctx context.Context, rt *sandboxRuntime, handle string, ev *events.Event,
	start types.MeetStart) queue.Result {

	if start.Seat != handle {
		log.WarnContext(ctx, "meet_start_misaddressed", "seat", handle, "names", start.Seat,
			"meet", start.MeetID.String(), "detail", "a start on one seat's control topic names another; "+
				"nothing is started")
		return queue.Ack()
	}
	m, err := e.meets.Get(ctx, start.MeetID)
	switch {
	case errors.Is(err, meet.ErrNoMeet):
		rt.coordinator.ReleaseMeetClaim(start.ClaimID)
		return queue.Ack()
	case err != nil:
		return nakFailure(ctx, err)
	}
	p, ok := m.Participant(handle)
	if !ok || !m.Open() || p.State != meet.StateCalled {
		rt.coordinator.ReleaseMeetClaim(start.ClaimID)
		if ok && m.Open() && p.State == meet.StateJoined && p.How == meet.HowRun {
			return e.startInRun(ctx, m, handle, ev, start)
		}
		return queue.Ack()
	}
	runID := newRunID()
	bound := e.bindMeetClaim(ctx, rt, m, handle, start.ClaimID, runID)
	var joined bool
	switch {
	case bound.why != "":
		if _, err = e.declineMeetSeat(ctx, meetWriter{Seat: handle}, m.ID, handle, bound.why); err != nil {
			return nakFailure(ctx, err)
		}
		return queue.Ack()
	case bound.run != nil:
		m, joined, err = e.joinMeetSeat(ctx, m.ID, handle, meet.HowRun, bound.run.LaunchID, bound.run.TurnID)
		if err != nil {
			return nakFailure(ctx, err)
		}
		if joined {
			return e.startInRun(ctx, m, handle, ev, start)
		}
		return queue.Ack()
	}
	release := bound.release
	m, joined, err = e.joinMeetSeat(ctx, m.ID, handle, meet.HowStarted, "", runID)
	switch {
	case err != nil:
		release()
		return nakFailure(ctx, err)
	case !joined:
		release()
		return queue.Ack()
	}
	// A COPY, since the delivery is the broker's, to hand over again as it came.
	p, _ = m.Participant(handle)
	start.Message.Since, start.Message.Awaits = p.Since, m.Awaits(handle)
	told := *ev
	told.Data = &start
	evs := []*events.Event{&told}
	conversation := cmp.Or(start.Message.Conversation, m.Conversation)
	if !rt.coordinator.Detach(func(life context.Context) {
		defer release()
		e.runMeetStart(life, handle, m.ID, conversation, runID, evs)
	}) {
		release()
		e.leaveMeetSeat(ctx, m.ID, handle, meet.ReasonUnavailable)
	}
	return queue.Ack()
}

// startInRun hands the meet's first message to the run handle's place in m names,
// which the start joined in place of a turn of its own: the run's row names the
// meet, and the message reaches it as any later one does, one hop past the caller,
// as the start was. A run in as many meets as it may be leaves it busy. A message
// the broker did not take GIVES THE START BACK, since the start holds its words and
// no call of its writer's is open to be told. At the start's last delivery the
// writer is told in the meet instead ([Engine.tellNotDelivered]).
func (e *Engine) startInRun(ctx context.Context, m meet.Meet, handle string, ev *events.Event,
	start types.MeetStart) queue.Result {

	p, _ := m.Participant(handle)
	turnID := p.TurnID
	start.Message.Since = p.Since
	_, err := e.runSteers.store.JoinMeet(ctx, turnID, m.ID)
	switch {
	case errors.Is(err, sandbox.ErrRunMeetsFull):
		e.leaveMeet(ctx, m.ID, handle, meet.ReasonBusyOnWork)
		return queue.Ack()
	case err != nil:
		log.WarnContext(ctx, "meet_run_unjoined", "meet", m.ID.String(), "seat", handle, "turn_id", turnID,
			"error", err.Error())
	}
	caller := meetWriter{Seat: m.Caller.Seat, TurnID: m.Caller.TurnID, Depth: max(ev.DelegationDepth-1, 0)}
	if n := len(ev.DelegationChain); n > 0 {
		caller.Chain = slices.Clone(ev.DelegationChain[:n-1])
	}
	_, err = e.deliverMeet(ctx, m, start.Message, caller, []string{handle})
	if err == nil {
		return queue.Ack()
	}
	err = fmt.Errorf("engine: hand meet %s's first message to %s's run %s: %w", m.ID, handle, turnID, err)
	if left, stated := queue.DeliveriesLeftFor(ctx, ev.ID); !stated || left > 0 {
		return nakFailure(ctx, err)
	}
	if untold := e.tellNotDelivered(ctx, &start.Message, handle, meetRunUnreached); untold != nil {
		return nakFailure(ctx, errors.Join(err, untold))
	}
	log.WarnContext(ctx, "meet_first_message_undelivered", "meet", m.ID.String(), "seat", handle,
		"error", err.Error(), "detail", "its start was at its last delivery, so its writer is told in the meet")
	return queue.Ack()
}

// meetBound is what a start's claim came to: bound to its turn (release, which
// the turn defers), the seat's run on the work to join instead, or why the
// seat declines.
type meetBound struct {
	release func()
	run     *meetSeatAnswer
	why     meet.Reason
}

// bindMeetClaim binds handle's claim to the turn runID. A claim gone (it
// lapsed while the start was on its way) is decided again, as the call decided
// it: a new claim bound, the seat's run now on the work joined, or the seat
// declined. A start reaching a holder that took the seat since finds it
// declined `lost` already ([Engine.sweepLostMeetStarts]), and never comes here.
func (e *Engine) bindMeetClaim(ctx context.Context, rt *sandboxRuntime, m meet.Meet, handle string,
	claim uuid.UUID, runID string) meetBound {

	if release, err := rt.coordinator.BindMeetClaim(claim, runID); err == nil {
		return meetBound{release: release}
	}
	caller, err := e.callerRun(ctx, m.Caller.TurnID)
	if err != nil {
		return meetBound{why: meet.ReasonUnavailable}
	}
	// WHERE THE RECORD SAYS THE SEAT IS MET, the conversation its start names.
	p, _ := m.Participant(handle)
	holder := e.meetHolder(m.ID, caller, map[string]string{handle: p.Session})
	holder.recorded = true
	switch answer := holder.decide(ctx, []string{handle}, nil)[0]; answer.State {
	case meet.StateCalled:
		release, err := rt.coordinator.BindMeetClaim(answer.Claim, runID)
		if err != nil {
			return meetBound{why: meet.ReasonUnavailable}
		}
		return meetBound{release: release}
	case meet.StateJoined:
		return meetBound{run: &answer}
	default:
		return meetBound{why: answer.Reason}
	}
}

// joinMeetSeat records handle joined in meet id, how, by its launch and turn (a
// turn its start runs, or its run on the work), and answers the meet as it then
// stands. False where the seat is no longer called (a copy of the start, or a decline
// that won).
func (e *Engine) joinMeetSeat(ctx context.Context, id uuid.UUID, handle string, how meet.How,
	launchID, turnID string) (meet.Meet, bool, error) {
	var row types.MeetJoined
	at := e.runSteers.now().UTC()
	m, err := e.changeMeet(ctx, id, func(m meet.Meet) (meet.Meet, error) {
		p, ok := m.Participant(handle)
		if !ok || !m.Open() || p.State != meet.StateCalled {
			return m, meet.ErrNoChange
		}
		var err error
		m, row, err = m.Join(handle, how, launchID, turnID, at)
		return m, err
	}, changedAt(handle, meet.StateJoined, at))
	switch {
	case errors.Is(err, meet.ErrNoChange):
		return m, false, nil
	case err != nil:
		return m, false, fmt.Errorf("engine: %s could not be recorded joined in meet %s: %w", handle, id, err)
	}
	e.publishMeetRow(ctx, meetWriter{Seat: handle}, &row)
	return m, true, nil
}

// leaveMeetSeat records handle gone from meet id for why: a started seat whose
// turn could not be admitted. A record that cannot be written is said here.
func (e *Engine) leaveMeetSeat(ctx context.Context, id uuid.UUID, handle string, why meet.Reason) {
	if !e.leaveMeet(ctx, id, handle, why) {
		log.WarnContext(ctx, "meet_leave_unrecorded", "meet", id.String(), "seat", handle, "reason", string(why))
	}
}

// runMeetStart admits and runs the started turn runID of handle in meet id, in the
// conversation its start names, one hop past its caller. Refused admission, or held since
// the call, the seat leaves the meet, and why.
//
// ITS CALL TOOK ITS RUN'S ROOM ALREADY, where every other turn asks for room once it has
// one of the node's slots. So it lets the room go before it waits for a slot and asks
// again once it has one, now or not at all: held meanwhile, that room could be what the
// launch holding the slot waits for, and neither would ever go on.
func (e *Engine) runMeetStart(ctx context.Context, handle string, id uuid.UUID, conversation, runID string,
	evs []*events.Event) {

	ctx = tracing.WithRemote(ctx, triggerTrace(evs))
	letGo := false
	admitted, done, err := e.admitHolding(ctx, handle, conversation, sandbox.ResumeAnswer, func() {
		if rt := e.sandbox.Load(); rt != nil {
			letGo = rt.coordinator.LetRoomGo(runID)
		}
	})
	if err != nil {
		// A REFUSAL HANDS BACK NO CONTEXT, and one refused as the node stops
		// has its lifetime ended: the leave is written regardless.
		e.leaveMeetSeat(context.WithoutCancel(ctx), id, handle, admissionReason(err))
		return
	}
	defer done()
	ctx = admitted
	// THE HOLDS ONCE MORE, as a delivery's are read last: a pause or the company's
	// hold may have come while the start was on its way or its turn waited for a
	// node slot, and a seat under one starts no turn.
	if v, held := meetHeld(e.conditionsFor(nil)(handle)); held {
		e.leaveMeetSeat(ctx, id, handle, cmp.Or(v.why, meet.ReasonUnavailable))
		return
	}
	if letGo {
		room, err := e.meetRunRoom(ctx, handle, runID)
		if err != nil {
			e.leaveMeetSeat(ctx, id, handle, claimRefusal(err))
			return
		}
		defer room.Release()
	}
	depth, chain := delegationOf(evs)
	req := Request{
		RunID: runID, Handle: handle, Events: evs, Trigger: evs,
		WorkKey:         inbox.WorkKeyFor(evs, inbox.Ledgered),
		WorkSince:       inbox.WorkSinceFor(evs, inbox.Ledgered),
		TimeoutSeconds:  wallClockOf(evs),
		ConversationKey: conversation,
		Depth:           depth,
		DelegationChain: chain,
	}
	if _, err := e.runTurn(llm.WithSeat(ctx, handle), req); err != nil {
		log.WarnContext(ctx, "meet_turn_failed", "seat", handle, "meet", id.String(), "run_id", runID,
			"error", err.Error())
		// ITS START IS SPENT, and a turn that had no run yet has no ending that has the seat leave
		// ([Engine.leaveRunMeets]): the others would wait for it until the idle close.
		e.leaveMeetOf(context.WithoutCancel(ctx), id, handle, runID, e.failedReason(handle, err))
	}
}

// failedReason is why handle, whose started turn failed for err, leaves the meet: ONE THAT WAS
// STOPPED BY THE HOLD ON ITS SEAT, where there is one, as a hold has any seat leave, else as one
// whose run somebody stopped. Its launch asks for more room than its admission did, so that can
// find the budget or the models' limit reached where [admissionReason] found neither.
func (e *Engine) failedReason(handle string, err error) meet.Reason {
	switch {
	case turn.Stopped(err):
		held, _ := meetHeld(e.conditionsFor(nil)(handle))
		return cmp.Or(held.why, meet.ReasonStopped)
	case errors.Is(err, errSessionApart):
		return meet.ReasonEnded
	case errors.Is(err, toolloop.ErrBudgetExhausted):
		return meet.ReasonOutOfBudget
	}
	if _, limited := chain.Limited(err); limited {
		return meet.ReasonModelsAtLimit
	}
	return meet.ReasonUnavailable
}

// admissionReason is why a started turn's admission refused it, as the meet
// records it: the budget or the models' limit where its conditions say so, the
// seat's cap where its turns fill it, else unavailable.
func admissionReason(err error) meet.Reason {
	var refused *sandbox.TurnRefused
	if !errors.As(err, &refused) {
		return meet.ReasonUnavailable
	}
	switch refused.Condition {
	case waitBudget:
		return meet.ReasonOutOfBudget
	case waitProvider:
		return meet.ReasonModelsAtLimit
	case waitSeatTurns:
		return meet.ReasonAtCapacity
	}
	return meet.ReasonUnavailable
}

// sweepLostMeetStarts declines `lost`, in every open meet, handle's seat still
// called under an epoch older than epoch, the one this node takes it under:
// its claim was in its last holder's memory and went with the seat, so the
// start on its way can never bind. Run as the seat is taken, before its
// control topic attaches, so a start that reaches this holder afterwards finds
// the seat declined and starts nothing. A store that cannot be read is said
// and the seat taken regardless: the seat stays called on the record, and the
// meet goes on without it.
func (e *Engine) sweepLostMeetStarts(ctx context.Context, handle string, epoch int64) {
	if e.meets == nil {
		return
	}
	meets, err := e.meets.OpenFor(ctx, handle)
	if err != nil {
		log.WarnContext(ctx, "meet_lost_starts_unswept", "seat", handle, "error", err.Error(),
			"detail", "a start its last holder claimed and never ran stays called until the meet ends")
		return
	}
	for _, m := range meets {
		p, ok := m.Participant(handle)
		if !ok || p.State != meet.StateCalled || p.ClaimedBy == nil || p.ClaimedBy.Epoch >= epoch {
			continue
		}
		if _, err := e.declineMeetSeat(ctx, meetWriter{}, m.ID, handle, meet.ReasonLost); err != nil {
			log.WarnContext(ctx, "meet_lost_start_unrecorded", "seat", handle, "meet", m.ID.String(),
				"error", err.Error())
		}
	}
}
