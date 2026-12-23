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
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A MEET'S CALL IS PUT TO A WORKING SEAT THAT DECIDES WHAT IT TAKES ON FIRST
// (intake.go, ADR-0169), on the node holding it and with nothing claimed of any
// seat: its answer takes a model's time, and a slot claimed meanwhile would be
// held for a call that may not go on, by a seat that may since have been paused.
// The caller's run sits through the answer, so every such seat is asked at once,
// each alone, and for a bounded time. The call is then claimed of every seat, and
// there one that said it stays out is declined for the reason it chose, in the
// engine's words, while a run it was asked beside still works
// ([meetHolder.keptOut]). The start, and a later message of the meet, go by the
// seat's room alone: it said it joins.

// meetDecideBudget is how long a called seat has to decide: THIRTY SECONDS, three
// times the slow end of a harness's cold start and a one-word answer (3-10 s,
// [ModelRetryProbeBudget]).
const meetDecideBudget = 30 * time.Second

// decidingSeats is each seat of asked that decides what it takes on, as the company
// stands on this node, to be asked ALONE AND OVER THE CHANNEL, this process's own
// too. A decision cut off returns once its harness has stopped and let its home go,
// which no deadline cuts: asked so, it costs no other seat its word and the caller
// no more than its time, and its holder's registration waits it out.
func (e *Engine) decidingSeats(asked []meetAsked) []meetAsked {
	company := e.Company()
	var out []meetAsked
	for _, a := range asked {
		if a.owner == "" && e.meetClaims != nil {
			a.owner = e.meetClaims.owner
		}
		for _, seat := range a.seats {
			if decidesIntake(company, seat) {
				out = append(out, meetAsked{owner: a.owner, seats: []string{seat}})
			}
		}
	}
	return out
}

// neverAsked is what stands for each seat of now that decides and was not among
// asked: its holder was found, or it was set to decide, only since.
func (e *Engine) neverAsked(now, asked []meetAsked) []meetStaysOut {
	var out []meetStaysOut
	for _, a := range e.decidingSeats(now) {
		if !slices.ContainsFunc(asked, func(b meetAsked) bool { return slices.Equal(a.seats, b.seats) }) {
			out = append(out, meetStaysOut{Seat: a.seats[0], Why: meet.ReasonUnavailable})
		}
	}
	return out
}

// meetStaysOut is why one seat stays out of a call, as it stood when the seats that
// decide were asked: Beside is the turns of the runs it decided beside, none where
// it was not asked.
type meetStaysOut struct {
	Seat   string      `json:"seat"`
	Why    meet.Reason `json:"why"`
	Beside []string    `json:"beside,omitempty"`
}

// whoStaysOut is each seat of q, one as its caller asks, that decides what it takes
// on and stays out of the call caller's run makes, asked within q's time, which runs
// from q's arrival, as its caller's wait does. Nothing is claimed.
func (e *Engine) whoStaysOut(ctx context.Context, caller sandbox.PendingRun, q meetClaimAsk) []meetStaysOut {
	ctx, cancel := context.WithDeadline(ctx, queue.Arrived(ctx).Add(q.decides()))
	defer cancel()
	// PINNED, as [Engine.takesOn]'s company is.
	company, holder := e.Company(), e.meetHolder(ctx, q.Meet, caller)
	var out []meetStaysOut
	for _, seat := range q.Seats {
		if !decidesIntake(company, seat) {
			continue
		}
		if why, beside := holder.staysOut(ctx, company, seat, q); why != "" {
			out = append(out, meetStaysOut{Seat: seat, Why: why, Beside: beside})
		}
	}
	return out
}

// staysOut is why handle's seat, of company, stays out of the call q is about, and
// the turns it decided beside: "" where it joins, as one that decided nothing does
// where another run is within its number ([undecidedFits]). A SEAT WITH NO RUN, OR THAT
// SOMETHING ELSE ANSWERS FOR (its cap, a pause, its run on the work), IS NOT ASKED, so
// nobody can tell whether it joins where it works, and that no longer answers, as the
// call is claimed.
func (h meetHolder) staysOut(ctx context.Context, company *Company, handle string,
	q meetClaimAsk) (why meet.Reason, beside []string) {

	e, what := h.e, slog.String("meet", q.Meet.String())
	runs, err := e.workingRuns(ctx, handle)
	working := turnsOf(runs)
	if err != nil {
		e.noteIntake(ctx, handle, what, working, "", "", err)
		return "", nil
	}
	settled := len(working) == 0
	if !settled {
		_, settled = h.standing(ctx, handle)
	}
	if settled {
		return meet.ReasonUnavailable, nil
	}
	if !e.intakes.asks(handle, working) {
		return meet.ReasonFinishingWork, working
	}
	in := e.intakeOf(ctx, company, handle, runs)
	in.Meet = &prompts.IntakeMeet{Caller: h.caller.AgentHandle, Leads: e.leadsSeat(ctx, h.caller.AgentHandle, handle),
		Needed: slices.Contains(q.Needed, handle), For: cmp.Or(h.caller.Requester, h.caller.RequesterLogin),
		Item: itemOf(h.caller), Summary: q.Summary, Label: types.ColleagueLabel(h.caller.AgentHandle)}
	decision, reason, err := e.askIntake(ctx, handle, in)
	e.noteIntake(ctx, handle, what, working, decision, reason, err)
	if err != nil && !undecidedFits(company, handle, len(working)) {
		return meet.ReasonUnavailable, working
	}
	return decision.declines(), working
}

// keptOut is why seat stays out of the call by what is said of it, "" where nothing
// is, or where a revision has since left the seat no choice. WHAT IT DECIDED STANDS
// WHILE ONE OF THE RUNS IT DECIDED BESIDE STILL WORKS: with none left it has nothing
// to finish, and work it had put off would start now. One that was not asked stays
// out while it works at all, or it would take the meet on with no say in it. So does
// either where its runs cannot be read.
func (h meetHolder) keptOut(ctx context.Context, seat string, said []meetStaysOut) meet.Reason {
	i := slices.IndexFunc(said, func(s meetStaysOut) bool { return s.Seat == seat })
	if i < 0 || !decidesIntake(h.e.Company(), seat) {
		return ""
	}
	runs, err := h.e.workingRuns(ctx, seat)
	if err == nil && !slices.ContainsFunc(runs, func(run sandbox.PendingRun) bool {
		return len(said[i].Beside) == 0 || slices.Contains(said[i].Beside, run.TurnID)
	}) {
		if len(said[i].Beside) > 0 {
			log.InfoContext(ctx, "meet_seat_free_since", "seat", seat, "meet", h.id.String(),
				"reason", string(said[i].Why),
				"detail", "every run the seat stayed out for has stopped, so its room answers the call")
		}
		return ""
	}
	return said[i].Why
}

// declines is why a called seat that decided d stays out: "" where it joins, or
// decided nothing.
func (d intakeDecision) declines() meet.Reason {
	switch d {
	case intakeFinishFirst:
		return meet.ReasonFinishingWork
	case intakeSaveUsage:
		return meet.ReasonSavingUsage
	}
	return ""
}
