package runner

import (
	"context"
	"slices"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/toolname"
)

// meetTools is the names of the meet tools this launch's run is offered
// ([Config.Meets]): the six a run uses inside a meet on every launch, since a
// colleague's call joins it at its next step and the offer cannot grow after
// launch, and `call_meet` beside them where [Meets.MayCall] says the turn may
// call a colleague, or around holds another run of its own seat, which a
// call names in `runs` and starts nothing for. None without a desk.
func (r *Runner) meetTools(ctx context.Context, around []prompts.RunAround) []string {
	if r.cfg.Meets == nil {
		return nil
	}
	may := slices.ContainsFunc(around, func(run prompts.RunAround) bool { return run.OwnSeat }) ||
		r.cfg.Meets.MayCall(ctx, r.cfg.Turn.Context)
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
