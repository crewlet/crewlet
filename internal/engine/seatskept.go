package engine

import (
	"context"
	"iter"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// seatsKept is [node.Config.Keeps].
func (e *Engine) seatsKept(ctx context.Context) iter.Seq[map[string]int] {
	return e.keepSeats(ctx, e.hosted())
}

// keepSeats is the seats this node goes on holding while it takes no work, for as long as there
// are any: each whose run works in a box on its host (jobs), and that no other node would start.
// WHOEVER HOLDS A SEAT SERVES ITS RUNS THEIR TOOLS, so with no holder they would work on without
// any.
//
// For a node that was told to drain or to stop. One that restarts holds its seats again within the
// time a run's call waits for a holder, and one that is stopped by what runs it has no time left.
func (e *Engine) keepSeats(ctx context.Context, jobs hostedJobs) iter.Seq[map[string]int] {
	return func(yield func(map[string]int) bool) {
		keeping, done := until(ctx, errNotToWait, e.orders.stopped.done, e.Fatal())
		defer done()
		kept := map[string]int{}
		for _, agent := range e.node.Host().Held() {
			kept[agent] = 0 // Whose runs couldn't be told apart yet stays as it is.
		}
		for jobs != nil && keeping.Err() == nil {
			goes := e.orders.goes.Load()
			if goes == nil || goes.reason == coord.AwayRestart {
				return
			}
			if keeps, err := e.keepsOf(keeping, jobs, kept); err == nil {
				kept = keeps
			} else {
				log.WarnContext(keeping, "drain_keeps_seats", "node", e.id, "seats", len(kept), "error", err.Error(),
					"detail", "whether an agent of them still works in a box here couldn't be told, so none "+
						"is given back yet")
			}
			if len(kept) == 0 || !yield(kept) {
				return
			}
			select {
			case <-keeping.Done():
			case <-goes.replaced:
			case <-time.After(e.orders.pause()):
			}
		}
	}
}

// keepsOf is which of the seats still held are kept, each for how many jobs at work.
func (e *Engine) keepsOf(ctx context.Context, jobs hostedJobs, held map[string]int) (map[string]int, error) {
	hosted, err := jobs.Hosted(ctx)
	if err != nil {
		return nil, err
	}
	elsewhere, err := e.seatsElsewhere(ctx)
	if err != nil {
		return nil, err
	}
	kept := map[string]int{}
	for _, job := range hosted {
		agent := job.Run.AgentHandle
		if _, holds := held[agent]; holds && job.AtWork && !job.Ending && !elsewhere[agent] {
			kept[agent]++
		}
	}
	return kept, nil
}
