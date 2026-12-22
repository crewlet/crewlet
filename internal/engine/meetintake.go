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

// A MEET'S CALL IS PUT TO A WORKING SEAT THAT DECIDES WHAT IT TAKES ON FIRST
// (intake.go, ADR-0169), on the node holding it and with nothing claimed of any
// seat: its answer takes a model's time, and a slot claimed meanwhile would be
// held for a call that may not go on, by a seat that may since have been paused.
// The caller's run sits through the answer, so every such seat is asked at once
// and for a bounded time. One that stays out is declined for the reason it
// chose, in the engine's words; one that joins, or decides nothing in time, is
// then called as any seat is. The start, and a later message of the meet, go by
// the seat's room alone: it said it joins.

// meetDecideBudget is how long a called seat has to decide: THIRTY SECONDS, three
// times the slow end of a harness's cold start and a one-word answer (3-10 s,
// [ModelRetryProbeBudget]).
const meetDecideBudget = 30 * time.Second

// decidingSeats is asked with the seats alone that decide what they take on, as
// the company stands on this node.
func (e *Engine) decidingSeats(asked []meetAsked) []meetAsked {
	company := e.Company()
	var out []meetAsked
	for _, a := range asked {
		seats := slices.DeleteFunc(slices.Clone(a.seats), func(seat string) bool { return !decidesIntake(company, seat) })
		if len(seats) > 0 {
			out = append(out, meetAsked{owner: a.owner, seats: seats})
		}
	}
	return out
}

// whoStaysOut is each seat of q, about the call caller's run makes, that stays out
// of it by its own choice, and why, all asked at once for q's time. Nothing is
// claimed, and a seat that something else settles is not asked: the call answers
// it.
func (e *Engine) whoStaysOut(ctx context.Context, caller sandbox.PendingRun, q meetClaimAsk) []meetSeatAnswer {
	ctx, cancel := context.WithTimeout(ctx, q.decides())
	defer cancel()
	// PINNED, as [Engine.takesOn]'s company is.
	company, holder := e.Company(), e.meetHolder(ctx, q.Meet, caller)
	var asked []string
	for _, seat := range q.Seats {
		if _, settled := holder.standing(ctx, seat); !settled && decidesIntake(company, seat) {
			asked = append(asked, seat)
		}
	}
	whys := make([]meet.Reason, len(asked))
	atOnce(ctx, len(asked), func(i int) { whys[i] = e.seatStaysOut(ctx, company, asked[i], caller, q) })
	var out []meetSeatAnswer
	for i, why := range whys {
		if why != "" {
			out = append(out, declined(asked[i], why))
		}
	}
	return out
}

// seatStaysOut is why handle's seat, of company, stays out of the call q is about,
// which caller's run makes: "" where it joins, a seat with no run working and one
// that decided nothing among them.
func (e *Engine) seatStaysOut(ctx context.Context, company *Company, handle string, caller sandbox.PendingRun,
	q meetClaimAsk) meet.Reason {

	what := slog.String("meet", q.Meet.String())
	runs, err := e.workingRuns(ctx, handle)
	working := turnsOf(runs)
	switch {
	case err != nil:
		e.noteIntake(ctx, handle, what, working, "", "", err)
		return ""
	case len(working) == 0:
		return ""
	case !e.intakes.asks(handle, working):
		return meet.ReasonFinishingWork
	}
	in := e.intakeOf(ctx, company, handle, runs, e.sandbox.Load().coordinator.SeatCount(handle).Cap)
	in.Meet = &prompts.IntakeMeet{Caller: caller.AgentHandle, Leads: e.leadsSeat(ctx, caller.AgentHandle, handle),
		Needed: slices.Contains(q.Needed, handle), For: cmp.Or(caller.Requester, caller.RequesterLogin),
		Item: itemOf(caller), Summary: q.Summary, Label: types.ColleagueLabel(caller.AgentHandle)}
	decision, reason, err := e.askIntake(ctx, handle, in)
	e.noteIntake(ctx, handle, what, working, decision, reason, err)
	return decision.declines()
}

// declines is why a called seat that decided d stays out: "" where it joins, as
// one that decided nothing does.
func (d intakeDecision) declines() meet.Reason {
	switch d {
	case intakeFinishFirst:
		return meet.ReasonFinishingWork
	case intakeSaveUsage:
		return meet.ReasonSavingUsage
	}
	return ""
}
