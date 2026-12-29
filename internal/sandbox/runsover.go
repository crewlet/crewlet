package sandbox

import (
	"context"
	"fmt"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
)

// KeepOver keeps whose words from outside the company run had. See the contract on [PendingStore].
func (s *CoordStore) KeepOver(ctx context.Context, run PendingRun) error {
	of, came := CarrierOf(run).OutsidersWords()
	if !came {
		return nil
	}
	if _, read := types.EmailThread(of); !read {
		// A newer build may spell whose words they are another way, and the record that takes them
		// is bounded: the run's ending waits for no spelling.
		of = types.WordsUntold
	}
	if err := s.runs.AddRunOver(ctx, run.AgentHandle, coord.RunOver{WordsOf: of, Began: run.CreatedAt.UTC(),
		Ended: Stopped(run).UTC()}); err != nil {
		return fmt.Errorf("sandbox: keep whose words run %s had: %w", run.TurnID, err)
	}
	return nil
}

// RunsOver are the runs of the seat handle that [CoordStore.KeepOver] kept. See the contract on [PendingStore].
func (s *CoordStore) RunsOver(ctx context.Context, handle string) (coord.RunsOver, error) {
	over, err := s.runs.RunsOver(ctx, handle)
	if err != nil {
		return coord.RunsOver{}, fmt.Errorf("sandbox: read whose words the runs of %s had that are over: %w", handle, err)
	}
	return over, nil
}
