package memory

import (
	"context"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the seats' runs that are over -------------------------------------- //

// RunsOver are those of the seat handle that came with an outsider's words. Nothing changes what is handed out:
// an added run makes a list of its own ([coord.RunsOver.With]).
func (f *Fleet) RunsOver(_ context.Context, handle string) (coord.RunsOver, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runsOver[handle], nil
}

// AddRunOver adds run to handle's.
func (f *Fleet) AddRunOver(_ context.Context, handle string, run coord.RunOver) error {
	if err := coord.CheckRunOver(handle, run); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runsOver[handle] = f.runsOver[handle].With(run)
	return nil
}
