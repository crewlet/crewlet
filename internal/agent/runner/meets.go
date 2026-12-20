package runner

import (
	"context"
	"slices"

	"github.com/crewlet/crewlet/internal/toolname"
)

// meetTools is the names of the meet tools this launch's run is offered
// ([Config.Meets]): the six a run uses inside a meet on every launch, since a
// colleague's call joins it at its next step and the offer cannot grow after
// launch, and `call_meet` beside them where [Meets.MayCall] says the turn may
// call one. None without a desk.
func (r *Runner) meetTools(ctx context.Context) []string {
	if r.cfg.Meets == nil {
		return nil
	}
	may := r.cfg.Meets.MayCall(ctx, r.cfg.Turn.Context)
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
