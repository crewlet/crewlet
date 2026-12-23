package sandbox

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// releaseSpy is a [HarnessReleases] that keeps what it was told.
type releaseSpy struct {
	mu   sync.Mutex
	runs []HarnessRan
}

func (s *releaseSpy) Ran(_ context.Context, run HarnessRan) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runs = append(s.runs, run)
}

// THE RELEASE A COLLECTED LAUNCH'S HARNESS RAN AT IS TOLD ONCE, with where its box was
// and when it began, however often its collection is retried; and one the box named in
// no shape of a release is not told at all.
//
// Mutations: tell it outside the published guard; tell what the box said unread; tell
// the node that collected instead of the box's, or when it was collected as when it
// began.
func TestTheReleaseALaunchsHarnessRanAtIsToldOnce(t *testing.T) {
	t.Parallel()
	for release, told := range map[string]int{"2.1.310": 1, "": 0, "latest; rm -rf /": 0} {
		spy := &releaseSpy{}
		rig := newCoordRigWith(t, func(o *CoordinatorOptions) { o.Releases, o.Node = spy, "node-a" })
		run := rig.launchWith("t1", func(r *PendingRun) { r.LaunchNode, r.Placement = "node-a", string(Direct) })
		rig.now = rig.now.Add(time.Hour) // It ends an hour after it began.
		rig.coordinator.countRun("swe", StatusRunning)
		rig.runner.Finish(Result{Success: true, Text: "done", HarnessVersion: release})
		rig.resumer.failWith(errors.New("the node lost the seat mid-resume"))
		payload, ev := rig.completion("t1")
		if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err == nil {
			t.Fatal("a failed resume was acked")
		}
		rig.resumer.failWith(nil)
		if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
			t.Fatalf("the retry: %v", err)
		}
		if len(spy.runs) != told {
			t.Errorf("a harness at %q is told %d times, want %d", release, len(spy.runs), told)
			continue
		}
		if told == 0 {
			continue
		}
		want := HarnessRan{Harness: "claude-code", Release: release, RunIn: string(Direct), Node: "node-a",
			Began: run.Launch.StartedAt}
		if got := spy.runs[0]; got != want || got.Began.Equal(time.Time{}) {
			t.Errorf("it is told %+v, want %+v", got, want)
		}
	}
}
