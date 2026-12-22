package runner

import (
	"context"
	"slices"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/toolname"
)

// mayCallColleagues reports whether this launch's turn may call other seats into
// a meet ([Meets.MayCall]): false without a desk. Asked once, at launch, for the
// tools the run is offered and the brief that tells it of them alike.
func (r *Runner) mayCallColleagues(ctx context.Context) bool {
	return r.cfg.Meets != nil && r.cfg.Meets.MayCall(ctx, r.cfg.Turn.Context)
}

// meetTools is the names of the meet tools this launch's run is offered
// ([Config.Meets]): the six a run uses inside a meet on every launch, since a
// colleague's call joins it at its next step and the offer cannot grow after
// launch, and `call_meet` beside them where colleagues says the turn may call
// a colleague, or around holds another run of its own seat, which a call names
// in `runs` and starts nothing for. None without a desk.
func (r *Runner) meetTools(around []prompts.RunAround, colleagues bool) []string {
	if r.cfg.Meets == nil {
		return nil
	}
	may := colleagues || slices.ContainsFunc(around, func(run prompts.RunAround) bool { return run.OwnSeat })
	var names []string
	for _, entry := range r.cfg.Meets.Entries() {
		if entry.Name() == toolname.CallMeet && !may {
			continue
		}
		if !slices.Contains(names, entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	return names
}

// runsMeet is what the brief's runs around a launch may be met by: whether the
// meet tools it is offered (offered, [Runner.meetTools]) hold `call_meet`, and
// whether its turn may call colleagues with it.
func runsMeet(offered []string, colleagues bool) prompts.RunsMeet {
	return prompts.RunsMeet{Offered: slices.Contains(offered, toolname.CallMeet), Colleagues: colleagues}
}
