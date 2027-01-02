package observe

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// THE LOOP RECONCILES EVERY INTERVAL AND STOPS WHEN TOLD, which is what makes
// a lost completion a half-minute's ghost rather than a permanent one.
func TestTheReconcileRunsEveryIntervalUntilStopped(t *testing.T) {
	t.Parallel()
	sink := &countingSink{}
	r := NewSandboxReconciler(emptyRuns{}, func(sandbox.PendingRun) (sandbox.Audience, error) { return sandbox.Audience{}, nil },
		func(context.Context) (map[string]bool, error) { return nil, nil }, sink)
	r.loop.interval = 5 * time.Millisecond
	r.Start(t.Context())
	deadline := time.Now().Add(5 * time.Second)
	for sink.n.Load() < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("reconciled %d times in five seconds at a 5ms interval", sink.n.Load())
		}
		time.Sleep(time.Millisecond)
	}
	r.Stop()
	after := sink.n.Load()
	time.Sleep(30 * time.Millisecond)
	if sink.n.Load() != after {
		t.Error("the loop reconciled after it was stopped")
	}
	r.Stop() // a second stop is a no-op, not a hang

	// A reconciler started again after a stop runs again, and stops again
	// — the shape a test harness that builds two surfaces in one process
	// takes, and the one under which the loop's own channel must not be
	// read off a field the stop has cleared.
	r.Start(t.Context())
	r.Stop()
}

// A PUBLISHED CHART IS FOLLOWED AT ONCE: whom a waiting question is for is worked
// out at every read, and [SandboxReconciler.Soon] has the next one begin now, so
// the former lead's panel lets go of it without waiting out the interval.
//
// Mutations, each red: have Soon ask for nothing; keep the first read's audience.
func TestTheNextReadComesSoonWhereAskedFor(t *testing.T) {
	t.Parallel()
	var lead atomic.Pointer[string]
	led := func(by string) { lead.Store(&by) }
	led("dana")
	landed := make(chan []string, 1)
	r := NewSandboxReconciler(oneAsking{}, func(sandbox.PendingRun) (sandbox.Audience, error) {
		return sandbox.Audience{Handles: []string{*lead.Load()}}, nil
	}, func(context.Context) (map[string]bool, error) { return nil, nil }, handlesSink(landed))
	r.loop.interval = time.Hour
	if err := r.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := <-landed; !slices.Equal(got, []string{"dana"}) {
		t.Fatalf("the question is for %v, want dana", got)
	}
	r.Start(t.Context())
	defer r.Stop()
	led("ana")
	r.Soon()
	select {
	case got := <-landed:
		if !slices.Equal(got, []string{"ana"}) {
			t.Errorf("after the chart named ana, the question is for %v", got)
		}
	case <-time.After(time.Minute): //fixedwait:liveness
		t.Fatal("the read asked for never came")
	}
}

// oneAsking lists one run whose question waits for a person.
type oneAsking struct{}

func (oneAsking) ListActive(context.Context) ([]sandbox.PendingRun, error) {
	return []sandbox.PendingRun{{TurnID: "t1", AgentHandle: "swe", LaunchID: "l-1", Status: sandbox.StatusAwaiting,
		Question: "which branch?", Audience: sandbox.AskToManager}}, nil
}

// handlesSink hands on whom the one run's question is for.
type handlesSink chan []string

func (s handlesSink) ReconcileExecutors(records []livestate.ExecutorRecord, _ time.Time) {
	s <- records[0].Entry.AudienceHandles
}

type emptyRuns struct{}

func (emptyRuns) ListActive(context.Context) ([]sandbox.PendingRun, error) { return nil, nil }

type countingSink struct{ n atomic.Int64 }

func (s *countingSink) ReconcileExecutors([]livestate.ExecutorRecord, time.Time) { s.n.Add(1) }
