package engine

import (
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
// there one that gave the call to a run of its is in the meet by that run, as by one
// the engine finds on the caller's work ([meetHolder.joined]), and one that said it
// stays out is declined for the reason it chose, in the engine's words, while a run
// it was asked beside still works ([meetHolder.keptOut]). The start, and a later
// message of the meet, go by the seat's room alone: it said it joins.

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
func (e *Engine) neverAsked(now, asked []meetAsked) []meetSaid {
	var out []meetSaid
	for _, a := range e.decidingSeats(now) {
		if !slices.ContainsFunc(asked, func(b meetAsked) bool { return slices.Equal(a.seats, b.seats) }) {
			out = append(out, meetSaid{Seat: a.seats[0], Why: meet.ReasonUnavailable})
		}
	}
	return out
}

// meetSaid is what keeps a run from starting on one seat for a call, as it stood when
// the seats that decide were asked: Run is the turn of the run the seat gave the call
// to, and Why the reason it stays out for, or, with a Run, would where that run has
// left. Beside is the turns of the runs it decided beside, none where it was not
// asked.
type meetSaid struct {
	Seat   string      `json:"seat"`
	Why    meet.Reason `json:"why"`
	Run    string      `json:"run,omitempty"`
	Beside []string    `json:"beside,omitempty"`
}

// saidOfCall is what each seat of q, one as its caller asks, that decides what it
// takes on says of the call caller's run makes, where it says anything but that it
// joins in a run of its own. It is asked within q's time, which runs from q's
// arrival, as its caller's wait does. Nothing is claimed.
func (e *Engine) saidOfCall(ctx context.Context, caller sandbox.PendingRun, q meetClaimAsk) []meetSaid {
	ctx, cancel := context.WithDeadline(ctx, queue.Arrived(ctx).Add(q.decides()))
	defer cancel()
	// PINNED, as [Engine.takesOn]'s company is.
	company, holder := e.Company(), e.meetHolder(q.Meet, caller, q.Sessions)
	var out []meetSaid
	for _, seat := range q.Seats {
		if !decidesIntake(company, seat) {
			continue
		}
		if said := holder.says(ctx, company, seat, q); said.Why != "" {
			said.Seat = seat
			out = append(out, said)
		}
	}
	return out
}

// says is what handle's seat, of company, says of the call q is about, nothing where
// it joins in a run of its own, as one that decided nothing does where another run is
// within its number ([undecidedFits]). A SEAT WITH NO RUN, OR THAT SOMETHING ELSE
// ANSWERS FOR (its cap, a pause, its run on the work), IS NOT ASKED, so nobody can tell
// whether it joins where it works, and that no longer answers, as the call is claimed.
func (h meetHolder) says(ctx context.Context, company *Company, handle string, q meetClaimAsk) meetSaid {
	e, what := h.e, slog.String("meet", q.Meet.String())
	runs, err := e.workingRuns(ctx, handle)
	working := turnsOf(runs)
	if err != nil {
		e.noteIntake(ctx, handle, what, working, intakeVerdict{}, err)
		return meetSaid{}
	}
	settled, topic := len(working) == 0, meetTopic{}
	if !settled {
		topic, _, settled = h.standing(ctx, handle, "")
	}
	if settled {
		return meetSaid{Why: meet.ReasonUnavailable}
	}
	if !e.intakes.asks(handle, working) {
		return meetSaid{Why: meet.ReasonFinishingWork, Beside: working}
	}
	in := e.intakeOf(ctx, company, handle, runs)
	takers := make([]intakeTaker, len(runs))
	for i, run := range runs {
		takers[i].takes = run.Ending == nil && mayJoinFor(runsFor(h.caller), runsFor(run))
	}
	nameTakers(&in, takers)
	in.Meet = &prompts.IntakeMeet{Caller: h.caller.AgentHandle, Leads: e.leadsSeat(ctx, h.caller.AgentHandle, handle),
		Needed: slices.Contains(q.Needed, handle), For: requesterSaid(h.caller),
		Item: itemName(topic.item), Summary: q.Summary, Label: types.ColleagueLabel(h.caller.AgentHandle)}
	verdict, err := e.askIntake(ctx, handle, in, runs)
	e.noteIntake(ctx, handle, what, working, verdict, err)
	why := verdict.decision.declines()
	if err != nil && !undecidedFits(company, handle, len(working)) {
		why = meet.ReasonUnavailable
	}
	return meetSaid{Why: why, Run: verdict.run, Beside: working}
}

// saidBy is what said holds of seat, the zero value where it holds nothing, or where a
// revision has since left the seat no choice.
func (h meetHolder) saidBy(seat string, said []meetSaid) meetSaid {
	i := slices.IndexFunc(said, func(s meetSaid) bool { return s.Seat == seat })
	if i < 0 || !decidesIntake(h.e.Company(), seat) {
		return meetSaid{}
	}
	return said[i]
}

// keptOut is why the seat of said stays out of the call by it, "" where it says
// nothing. WHAT A SEAT DECIDED STANDS WHILE ONE OF THE RUNS IT DECIDED BESIDE STILL
// WORKS: with none left it has nothing to finish, and work it had put off would start
// now. One that was not asked stays out while it works at all, or it would take the
// meet on with no say in it, and so does one whose run it gave the call to has left:
// it never said a new one starts. So does each where its runs cannot be read.
func (h meetHolder) keptOut(ctx context.Context, said meetSaid) meet.Reason {
	if said.Why == "" {
		return ""
	}
	runs, err := h.e.workingRuns(ctx, said.Seat)
	if err == nil && !slices.ContainsFunc(runs, func(run sandbox.PendingRun) bool {
		return len(said.Beside) == 0 || slices.Contains(said.Beside, run.TurnID)
	}) {
		if len(said.Beside) > 0 {
			log.InfoContext(ctx, "meet_seat_free_since", "seat", said.Seat, "meet", h.id.String(),
				"reason", string(said.Why),
				"detail", "every run the seat stayed out for has stopped, so its room answers the call")
		}
		return ""
	}
	return said.Why
}

// declines is why no run starts for the call on a seat that decided d: "" where one
// does, or nothing was decided. One that gave the call to a run of its is
// `unavailable` once that run has left.
func (d intakeDecision) declines() meet.Reason {
	switch d {
	case intakeFinishFirst:
		return meet.ReasonFinishingWork
	case intakeSaveUsage:
		return meet.ReasonSavingUsage
	case intakeSameWork:
		return meet.ReasonUnavailable
	}
	return ""
}
