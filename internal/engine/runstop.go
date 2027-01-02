package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/execstate"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A PERSON'S STOP, CARRIED OUT ON THE SEAT'S RUNNING WORK. A pause with
// `stop_running` ends the seat's work in flight. Its running turn hears it at
// the next round (seatpause.go); the executor the turn launched has no rounds
// the engine sees, so the seat's holder ends it through the idempotent
// [sandbox.Coordinator.StopSeat] wherever a stop reaches the seat:
// [Engine.applySeatPause], [Engine.adoptSeatPauses], [Engine.prepareSeatSandbox].
// The turn waiting on the run closes as stopped, as one stopped at a round
// does, from whichever frame holds it: [Engine.persistSuspension] where the
// stop beat the park, [Engine.closeStoppedTurn] where the turn had parked.
//
// The stop is not the seat fence: a seat moved by an ordinary rebalance must
// not kill a run (seat.Host.Fence); a stop is a person's decision.

// stopSeatRuns ends the launching and running runs of a seat whose pause asked
// for its running work to stop, where this node holds the seat. A seat held
// elsewhere is its holder's to stop; one nobody holds, its next acquirer's,
// before its mailbox opens.
//
// Synchronous and waiting on no job: the frame decides each stop (a few writes
// under the seat's lease) and closes the run's tool-bridge session; the
// coordinator's own retry finishes a job started in a box — its end (at most
// [sandbox.JobEndBudget]), spend and session read, reclaim, announcement — on
// any host ([sandbox.Coordinator.StopSeat]). Only a launch stopped before its
// command was recorded finishes here, within the teardown grace. A pause is
// rare and its watch waits only a moment; a goroutine per stop would be unowned.
func (e *Engine) stopSeatRuns(ctx context.Context, seat uuid.UUID, p coord.SeatPause) {
	if !p.StopRunning {
		return
	}
	rt := e.sandbox.Load()
	if rt == nil {
		return
	}
	handle, ok := e.seatHandle(seat.String())
	if !ok {
		return
	}
	if _, held := e.launchFence(handle); !held {
		return
	}
	if err := rt.coordinator.StopSeat(ctx, handle, runStopOf(p)); err != nil {
		log.WarnContext(ctx, "seat_runs_not_stopped", "seat", handle, "by", p.By, "error", err,
			"detail", "the seat's executor could not be stopped yet; the pause "+
				"stops it when this node next reads the pauses, or when the seat is acquired")
	}
}

// runStopOf is who a pause names, as a stop records it on the run.
func runStopOf(p coord.SeatPause) sandbox.RunStop {
	return sandbox.RunStop{By: p.By, ByKind: string(p.ByKind), OperatorID: p.OperatorID, Reason: p.Reason}
}

// pauseOfStop is the pause a run's recorded stop came from, as the turn's
// stop records name it ([stopError]).
func pauseOfStop(s sandbox.RunStop) coord.SeatPause {
	return coord.SeatPause{By: s.By, ByKind: iam.ActorKind(s.ByKind), OperatorID: s.OperatorID,
		Reason: s.Reason, StopRunning: true}
}

// closeStoppedAtPark closes a turn whose park a person's stop refused, from the
// refused park itself ([Engine.persistSuspension]), after the parking segment
// has ended and charged ([Engine.endSegment]).
//
// Charged from what the park left unpaid: the close's telemetry is fresh
// ([turnTelemetry.closingAfter]) — no job, auxiliary call or span — carrying
// only what the parking segment handed on uncharged, its carry and its
// measurement of the turn. The parking segment's own telemetry would charge
// its job, auxiliary calls and wall time twice, and lose its
// spend outright where the park charged it to nothing.
func (e *Engine) closeStoppedAtPark(ctx context.Context, tel turnTelemetry, parked segmentCharge,
	stop error,
) {
	at := time.Now().UTC()
	e.closeParked(ctx, tel.closingAfter(parked, at), stop, at)
}

// closeMovedAtPark closes a turn whose park was refused because its seat is
// another node's, as failed on moved, its messages gone back where goesBack
// says so. THIS NODE'S TO SAY: the next holder can have ended the run before
// this park was recorded, and its loss, the older of the two, would leave the
// turn parked for good.
//
// ONLY A PARK KNOWN NEVER TO HAVE LANDED, which a lease refused at the park's
// first write says and an unanswered write does not: a park that did land is the
// next holder's to resume, and the turn then ends there. So for the two frames
// alone, never for a park's later try ([sandbox.Park.Late]).
func (e *Engine) closeMovedAtPark(ctx context.Context, tel turnTelemetry, parked segmentCharge,
	moved error, goesBack bool,
) {
	if !errors.Is(moved, sandbox.ErrSeatNotHeld) {
		return
	}
	at := time.Now().UTC()
	tel.goesBack = goesBack
	e.closeParked(ctx, tel.closingAfter(parked, at), moved, at)
}

// closeParked publishes the completion that ends a turn whose last segment
// parked: a segment of its own after the `suspended` one, which ran no phase
// and ends the turn as why says, `stopped` for a person's stop and `failed`
// otherwise ([Engine.publishTurnCompleted]). It is charged to the turn's work
// item with what tel says it pays ([turnTelemetry.chargeFor]): nothing of its
// own, what earlier segments handed on and, for a close the run's ending made,
// the run's collected spend. tel is the close's own, never a charged segment's
// ([Engine.closeStoppedAtPark]).
func (e *Engine) closeParked(ctx context.Context, tel turnTelemetry, why error, at time.Time) {
	tel.closes = true
	var spend runner.Spend
	var res turn.Result
	charge := tel.chargeFor(spend, res, why, at)
	e.endSegment(ctx, tel, spend, res, why, charge)
}

// closeStoppedTurn ends the turn of a run a person stopped
// ([sandbox.CoordinatorOptions.CloseStopped]) and answers, for the executor
// log, who stopped it and why, and whether its reply reached anybody
// ([sandbox.RunCalls]).
//
// A turn parked on the run is closed on the record here ([Engine.closeParkedTurn]);
// one stopped before its park is closed by its launching frame when the park
// is refused. Its end is this step's either way: only the run's ending records
// it. It reads the row alone, since any node
// may finish the ending long after the turn's frames are gone. A parked state
// this build cannot read closes nothing on the record, but the turn still ends:
// refusing the ending would keep a person's stopped run in the store for good.
func (e *Engine) closeStoppedTurn(ctx context.Context, run sandbox.PendingRun,
	bridged sandbox.RunCalls) (executorkeep.Ending, error) {

	if run.Ending == nil || run.Stop == nil {
		return executorkeep.Ending{}, fmt.Errorf("engine: run %s's ending is no stop", run.TurnID)
	}
	company := e.Company()
	stop := &stopError{pause: pauseOfStop(*run.Stop), handle: run.AgentHandle}
	if len(run.ExecuteState) > 0 {
		if err := e.closeParkedTurn(ctx, company, run, bridged, stop); err != nil {
			return executorkeep.Ending{}, err
		}
	}
	return e.runEnding(ctx, company, run, bridged), nil
}

// closeParkedTurn closes ON THE RECORD the turn that was parked on a run a
// person stopped: its `stopped` completion and its AgentTurnStopped, charged
// what the run had spent, and judged by what its calls had written, off the log
// its ending read. An unread log is one that may have written any item.
//
// Its telemetry is assembled as a resume's ([Engine.describeResume]), so the
// close is charged and stated as a resumed segment stopped at its first round,
// under the ending's identity ([turnTelemetry.closing]): a repeated close
// publishes the same records, and the item's charge, keyed on the segment,
// collapses in the tracker's ledger.
func (e *Engine) closeParkedTurn(ctx context.Context, company *Company, run sandbox.PendingRun,
	bridged sandbox.RunCalls, stop *stopError) error {

	state, ok, err := execstate.Decode(run.ExecuteState)
	if err != nil || !ok {
		log.WarnContext(ctx, "stopped_turn_not_closed", "turn_id", run.TurnID, "seat", run.AgentHandle,
			"error", errors.Join(err, errNoParkedState(ok)),
			"detail", "the run is ended and its stop announced, and its turn's end is recorded, but its "+
				"parked turn could not be read to close it on the record")
		return nil
	}
	if company == nil || company.Org == nil {
		return fmt.Errorf("engine: closing turn %s, which a person stopped, on a node with no "+
			"applied company", run.TurnID)
	}
	seat := company.Org.AgentSeatByHandle(run.AgentHandle)
	state.WrittenMany = state.WrittenMany || bridged.Unread != nil
	in := resumeInput{
		Company: company, Run: run, State: state, Bridged: bridged.Log,
		Turn:        resumedTurn(run, seat, company.Org, e.rowHolds(run)),
		InputTokens: run.Stop.InputTokens, OutputTokens: run.Stop.OutputTokens,
		CacheRead: run.Stop.CacheReadTokens, CacheWrite: run.Stop.CacheWriteTokens,
		SpendGap: run.Stop.SpendGap,
	}
	tel, err := e.describeResume(ctx, company, in)
	if err != nil {
		return fmt.Errorf("engine: closing turn %s, which a person stopped: %w", run.TurnID, err)
	}
	at := run.Ending.At.UTC()
	// The parked segment's trace, and the ending's own instant as this segment's
	// whole span: nothing of it ran.
	tel.trace = events.TraceContext{TraceID: run.TraceID, ParentSpanID: run.SpanID}
	tel.startedAt = at
	// THE PARK IT CLOSES, a wait on a person still open counted to the stop,
	// stated only by the run's owner, which counted it as it ran: a close
	// another node finishes would count it again (ADR-0207).
	tel.park = nil
	if fence, held := e.launchFence(run.AgentHandle); held && fence.Owner == run.Owner {
		if park, ok := run.CountedPark(at); ok {
			tel.park = &park
		}
	}
	tel.closing = &closingIdentity{turnID: run.TurnID, ending: run.Ending.ID, at: run.Ending.Dated.UTC()}
	e.closeParked(ctx, tel, stop, at)
	e.observe(ctx, tel.stamp(turnStoppedEvent(run.AgentHandle, tel.role, tel.agentID,
		run.TurnID, run.WorkKey, run.EmailsHeld(), stop.pause, tel.trace)))
	return nil
}

// errNoParkedState is the reason a row with no parked state cannot be closed,
// nil where it has one.
func errNoParkedState(ok bool) error {
	if ok {
		return nil
	}
	return errors.New("the row carries no parked turn state")
}

// RunsStopped is what [Engine.StopHeldRuns] did: the seats whose launching and
// running runs it ended, and the seats it could not stop yet.
type RunsStopped struct {
	Seats  []string
	Failed []string
}

// StopHeldRuns ends the launching and running runs of every seat this node
// holds, recorded as stop: the operate surface's stop of every box. It pauses
// no seat, so a seat's next turn may launch again; a seat held elsewhere is
// its holder's to stop. A seat taken from this node meanwhile is not counted.
func (e *Engine) StopHeldRuns(ctx context.Context, stop sandbox.RunStop) RunsStopped {
	out := RunsStopped{Seats: []string{}, Failed: []string{}}
	rt := e.sandbox.Load()
	if rt == nil {
		return out
	}
	for _, handle := range e.heldSeats() {
		switch err := rt.coordinator.StopSeat(ctx, handle, stop); {
		case err == nil:
			out.Seats = append(out.Seats, handle)
		case errors.Is(err, sandbox.ErrSeatNotHeld):
		default:
			out.Failed = append(out.Failed, handle)
			log.WarnContext(ctx, "seat_runs_not_stopped", "seat", handle, "by", stop.By,
				"error", err, "detail", "the seat's executor could not be stopped yet; "+
					"ask again, or it ends with the run's own deadline")
		}
	}
	return out
}

// heldSeats is the handles of the seats this node holds: its seat host's, or,
// on a node with no seat host, every agent seat of the company, all of which it
// holds ([Engine.launchFence]).
func (e *Engine) heldSeats() []string {
	if e.node != nil {
		return e.node.Host().Held()
	}
	c := e.Company()
	if c == nil || c.Org == nil {
		return nil
	}
	var handles []string
	for role := range c.Org.AllRoles() {
		if c.Org.AgentSeatByHandle(role.Handle()) != nil {
			handles = append(handles, role.Handle())
		}
	}
	return handles
}
