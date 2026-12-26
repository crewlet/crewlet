package runner

import (
	"context"
	"errors"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/ledger"
	"github.com/crewlet/crewlet/internal/agent/structured"
	"github.com/crewlet/crewlet/internal/agent/turn"
)

// liveWork is the submission tool of a run at work, over the turn's record and
// surface: what a submission says ([readWork]), held to all a run that can still
// act is held to. That is the answers its turn owes ([typedPickup],
// [decodeWork]), what its record keeps whole ([keptWhole]), an act a no_action
// would leave unsaid ([makingWork]), the answers the messages that joined it are
// owed ([Runner.answeringJoined]) and, once everything else about the submission
// stands, a run that can take the work over ([Runner.handingOver]).
//
// WHAT IT TAKES STANDS: the collection reads the recorded submission by what it
// says alone ([replaySubmission]).
func (r *Runner) liveWork(called func() []ledger.Call, surface func() turn.Surface) *structured.Tool[workPayload] {
	return structured.NewContext(SubmitWorkTool, submitWorkDescription, workSchema,
		r.handingOver(r.answeringJoined(typedPickup(r.cfg.Reply, r.pickupAnswer,
			keptWhole(makingWork(r.cfg.Reply, called, surface))), called, surface))).Citing("deliveries")
}

// handingOver is decode with a handed_over held to a run that can take the work
// ([Config.HandOver]), refused in words that leave the run to carry on itself.
func (r *Runner) handingOver(decode func(context.Context, map[string]any) (workPayload, error),
) func(context.Context, map[string]any) (workPayload, error) {
	return func(ctx context.Context, args map[string]any) (workPayload, error) {
		w, err := decode(ctx, args)
		if err != nil || turn.Outcome(w.Outcome) != turn.OutcomeHandedOver {
			return w, err
		}
		if r.cfg.HandOver == nil {
			return workPayload{}, errors.New("handed_over is not available to this run: what it was " +
				"asked stays with it")
		}
		if err := r.cfg.HandOver(ctx, r.taker(w)); err != nil {
			return workPayload{}, err
		}
		return w, nil
	}
}

// taker is the turn id of the run w hands its work to: the id as `list_runs`
// gives it, or the one a run of this seat goes by in a meet, "<seat>/<turn id>"
// (internal/meet's ParseKey). Another seat's run stays as it was spelled, which
// is no turn id. Read from the submission alone, so its replay names the run
// the live check was asked about.
func (r *Runner) taker(w workPayload) string {
	if seat, run, isRun := strings.Cut(w.HandedTo, "/"); isRun && seat == r.cfg.Seat.Role.Handle() {
		return run
	}
	return w.HandedTo
}
