package sandbox

import (
	"context"
	"fmt"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
)

// KeepOver keeps whose words from outside the company run had. See the contract on [PendingStore].
func (s *CoordStore) KeepOver(ctx context.Context, run PendingRun) error {
	of := wordsOver(run)
	if of == "" {
		return nil
	}
	if err := s.runs.AddRunOver(ctx, run.AgentHandle, coord.RunOver{WordsOf: of, Began: run.CreatedAt.UTC(),
		Ended: Stopped(run).UTC()}); err != nil {
		return fmt.Errorf("sandbox: keep whose words run %s had: %w", run.TurnID, err)
	}
	return nil
}

// wordsOver is whose words from outside the company came with run's work, as what is kept of it once it is
// over says it: their thread, or [types.WordsUntold], "" for none. A newer build may spell whose they are
// another way, and each record that takes them is bounded: the run's ending waits for no spelling.
func wordsOver(run PendingRun) string {
	of, came := CarrierOf(run).OutsidersWords()
	if _, read := types.EmailThread(of); came && !read {
		return types.WordsUntold
	}
	return of
}

// RunsOver are the runs of the seat handle that [CoordStore.KeepOver] kept. See the contract on [PendingStore].
func (s *CoordStore) RunsOver(ctx context.Context, handle string) (coord.RunsOver, error) {
	over, err := s.runs.RunsOver(ctx, handle)
	if err != nil {
		return coord.RunsOver{}, fmt.Errorf("sandbox: read whose words the runs of %s had that are over: %w", handle, err)
	}
	return over, nil
}
