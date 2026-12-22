package engine

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A MEET'S CALL IS PUT TO A WORKING SEAT THAT DECIDES WHAT IT TAKES ON
// (intake.go, ADR-0169), on the node holding it: once nothing else keeps it
// out, and before its slot is claimed, so no slot is held for a seat that may
// stay out. The caller's run sits through the answer, so every seat is asked at
// once and for a bounded time, and nothing is kept: the seat joins, or is
// declined for the reason it chose, in the engine's words. One that decides
// nothing in time joins, as `fixed` does. The start, and a later message of the
// meet, go by the seat's room alone: it said it joins.

// meetDecideBudget is how long a call waits for the seats it calls to decide:
// THIRTY SECONDS, three times the slow end of a harness's cold start and a
// one-word answer (3-10 s, [ModelRetryProbeBudget]).
const meetDecideBudget = 30 * time.Second

// meetDecideFor is how long a call of seats waits for them to decide:
// [meetDecideBudget] where one of them decides what it takes on, as the company
// stands on this node, else nothing.
func (e *Engine) meetDecideFor(seats []string) time.Duration {
	company := e.Company()
	if slices.ContainsFunc(seats, func(seat string) bool { return decidesIntake(company, seat) }) {
		return meetDecideBudget
	}
	return 0
}

// callHolder is the engine as a holder answering q, the call caller's run
// makes: a seat with room is asked for its own word where it decides what it
// takes on and the caller waits for one.
func (e *Engine) callHolder(caller sandbox.PendingRun, q meetClaimAsk) meetHolder {
	h := e.meetHolder()
	h.room = func(ctx context.Context, handle string, call meet.Call) (meet.Reason, bool) {
		why, _ := e.seatRoom(ctx, handle, call)
		// PINNED, as [Engine.takesOn]'s company is.
		company, wait := e.Company(), time.Duration(q.DecideSeconds)*time.Second
		if why != "" || wait <= 0 || !decidesIntake(company, handle) {
			return why, false
		}
		ctx, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		return e.seatTakesCall(ctx, company, handle, caller, q)
	}
	return h
}

// seatTakesCall is what handle's seat, of company, does with q, the call
// caller's run makes: "" where it joins, a seat with no run working and one that
// decided nothing among them, else why it stays out; and whether a model was
// asked.
func (e *Engine) seatTakesCall(ctx context.Context, company *Company, handle string, caller sandbox.PendingRun,
	q meetClaimAsk) (why meet.Reason, asked bool) {

	what := slog.String("meet", q.Meet.String())
	runs, err := e.workingRuns(ctx, handle)
	working := turnsOf(runs)
	switch {
	case err != nil:
		e.noteIntake(ctx, handle, what, working, "", "", err)
		return "", false
	case len(working) == 0:
		return "", false
	case !e.intakes.asks(handle, working):
		return meet.ReasonFinishingWork, false
	}
	in := e.intakeOf(ctx, company, handle, runs, e.sandbox.Load().coordinator.SeatCount(handle).Cap)
	in.Meet = &prompts.IntakeMeet{Caller: caller.AgentHandle, Leads: e.leadsSeat(ctx, caller.AgentHandle, handle),
		Needed: slices.Contains(q.Needed, handle), For: cmp.Or(caller.Requester, caller.RequesterLogin),
		Item: itemOf(caller), Summary: q.Summary, Label: types.ColleagueLabel(caller.AgentHandle)}
	decision, reason, err := e.askIntake(ctx, handle, in)
	e.noteIntake(ctx, handle, what, working, decision, reason, err)
	if err != nil {
		return "", true
	}
	return decision.declines(), true
}

// declines is why a called seat that decided d stays out, "" where it joins.
func (d intakeDecision) declines() meet.Reason {
	switch d {
	case intakeFinishFirst:
		return meet.ReasonFinishingWork
	case intakeSaveUsage:
		return meet.ReasonSavingUsage
	}
	return ""
}
