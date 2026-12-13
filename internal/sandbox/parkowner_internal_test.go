package sandbox

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord/memory"
)

// EVERY WRITE THAT MOVES A RUN TO A NEW OWNER DATES THE TAKEOVER, so the next
// owner counts the run's park from there and never recounts what the owner
// before it counted (ADR-0207): a claim to resume, a revived answer, a claimed
// or revived wait the engine answers, a relaunch, a fence; and a write by the
// owner already holding the run dates nothing. Mutation: move the owner in
// any one path without [CoordStore.own], and its case fails.
func TestEveryWriteThatMovesARunToANewOwnerDatesTheTakeover(t *testing.T) {
	t.Parallel()
	takeover := time.Date(2026, 9, 23, 11, 0, 0, 0, time.UTC)
	first := Fence{Owner: "node-a:1", Epoch: 3}
	next := Fence{Owner: "node-b:1", Epoch: 4}
	for name, c := range map[string]struct {
		seed  func(*PendingRun, string)
		write func(*CoordStore, string) error
	}{
		"a claim to resume": {
			seed: func(r *PendingRun, _ string) { r.Status = StatusRunning },
			write: func(s *CoordStore, launch string) error {
				_, _, err := s.ClaimForResume(t.Context(), "t1", CompletionTail(launch), next)
				return err
			},
		},
		"a revived answer": {
			seed: func(r *PendingRun, _ string) {
				r.Status = StatusResumed
				r.Answer = &RecordedAnswer{EventIDs: []string{"e1"}, From: StatusAwaiting, Via: "chat"}
			},
			write: func(s *CoordStore, launch string) error {
				_, _, err := s.ReviveAnswer(t.Context(), "t1", Revival{Launch: launch, Answer: []string{"e1"},
					Fence: next})
				return err
			},
		},
		"a claimed wait": {
			seed: func(r *PendingRun, _ string) { r.Status, r.WaitsFor = StatusAwaiting, &RunWait{} },
			write: func(s *CoordStore, launch string) error {
				_, _, err := s.ClaimWaitOver(t.Context(), "t1", launch, next)
				return err
			},
		},
		"a revived wait": {
			seed: func(r *PendingRun, launch string) {
				r.Status, r.WaitOver = StatusResumed, &WaitOver{From: StatusAwaiting, Job: launch}
			},
			write: func(s *CoordStore, launch string) error {
				_, _, err := s.ReviveWaitOver(t.Context(), "t1", Revival{Launch: launch, Fence: next})
				return err
			},
		},
		"a fence": {
			seed: func(r *PendingRun, _ string) { r.Status = StatusRunning },
			write: func(s *CoordStore, _ string) error {
				_, err := s.ClaimOwnership(t.Context(), "t1", next.Owner, next.Epoch)
				return err
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clock := func() time.Time { return takeover }
			s := NewCoordStore(memory.NewFleet(), fleetOf(clock)).WithClock(clock)
			run, err := s.BeginLaunch(t.Context(), PendingRun{TurnID: "t1", AgentHandle: "swe"}, first)
			if err != nil {
				t.Fatal(err)
			}
			if run.ClaimedAt != (time.Time{}) {
				t.Fatalf("a first launch dated a takeover at %s", run.ClaimedAt)
			}
			if _, _, err := s.mutateAny(t.Context(), "t1", func(r *PendingRun) bool {
				c.seed(r, run.LaunchID)
				return true
			}); err != nil {
				t.Fatal(err)
			}
			if err := c.write(s, run.LaunchID); err != nil {
				t.Fatal(err)
			}
			got, _, _ := s.Get(t.Context(), "t1")
			if got.Owner != next.Owner || !got.ClaimedAt.Equal(takeover) {
				t.Errorf("after %s the run is owned by %q, taken over at %s; want %q at %s", name, got.Owner,
					got.ClaimedAt, next.Owner, takeover)
			}
		})
	}
}
