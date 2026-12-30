package sandbox

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"
)

// meetsSpy records what each ending hands [CoordinatorOptions.MeetsLeft]: the
// meets its row named, and whether the row still existed.
type meetsSpy struct {
	mu      sync.Mutex
	pending PendingStore
	calls   []meetsCall
}

type meetsCall struct {
	meets    []uuid.UUID
	recorded bool
	// status is the row's as it was handed over.
	status string
}

func (s *meetsSpy) left(ctx context.Context, run PendingRun) {
	row, recorded, _ := s.pending.Get(ctx, run.TurnID)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, meetsCall{meets: slices.Clone(run.Meets), recorded: recorded, status: row.Status})
}

func (s *meetsSpy) seen() []meetsCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// A RUN'S ENDING TAKES IT OUT OF EVERY MEET ITS ROW NAMES, before the row goes,
// so the engine tells the rest of each meet how it ended; a run in no meet hands
// over nothing. A failed launch is the ending here: its row carries the meets
// its turn was started in ([TurnRef.Meets]).
//
// Mutation: drop the step, or make it after the delete, and this goes red.
func TestARunsEndingLeavesEveryMeetItsRowNames(t *testing.T) {
	t.Parallel()
	for name, meets := range map[string][]uuid.UUID{
		"in two meets": {uuid.New(), uuid.New()},
		"in none":      nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newWaiterRig(t)
			spy := &meetsSpy{pending: rig.pending}
			c, err := NewCoordinator(CoordinatorOptions{
				Fleet:   fleetOf(nil),
				Answers: rigAnswers(),
				Queue:   rig.queue, Pending: rig.pending, Manager: rig.manager,
				Resume: &resumeSpy{}, Audience: &audienceSpy{}, Pushes: &pushSpy{},
				Lease:     leased(rigLease),
				MeetsLeft: spy.left,
			})
			if err != nil {
				t.Fatalf("NewCoordinator: %v", err)
			}
			t.Cleanup(c.Stop)
			req := launchReq("t1")
			req.Turn.Meets = meets
			req.Fence = func() error { return errors.New("a person stopped the seat") }
			if _, err := c.Launch(t.Context(), rig.manager, req); err == nil {
				t.Fatal("a launch its fence refused went ahead")
			}
			calls := spy.seen()
			switch {
			case len(meets) == 0 && len(calls) != 0:
				t.Errorf("a run in no meet handed over %+v", calls)
			case len(meets) > 0 && (len(calls) != 1 || !calls[0].recorded || !slices.Equal(calls[0].meets, meets)):
				t.Errorf("the ending handed over %+v, want its meets %v once, before the delete", calls, meets)
			}
			if _, found, _ := rig.pending.Get(t.Context(), "t1"); found {
				t.Error("the failed launch's record was not deleted")
			}
		})
	}
}
