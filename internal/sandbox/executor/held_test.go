package executor_test

import (
	"fmt"
	"testing"

	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// A READING'S CHARGE COSTS THE SAME HOWEVER MANY REQUESTS AND CALLS ITS RUN
// MADE: the charge is taken after every read of every kept reading, so a
// measure that walked what a decoder keeps a request or a call at a time would
// cost a long run's node milliseconds and an allocation of each on every read
// (at fifty thousand requests, 4 ms and fifty thousand allocations).
//
// Counted in a child of its own: AllocsPerRun counts the whole process's
// allocations (executor.MeasuredApart).
//
// Mutations, each red: keep Claude Code's or OpenCode's message ids in a plain
// map, which the measure walks id by id; keep each of Hermes's records; keep
// the calls a tally counts by a pointer each (internal/runstep's Tally).
func TestAReadingsChargeCostsTheSameHoweverManyRequests(t *testing.T) {
	if !executor.MeasuredApart(t) {
		return
	}
	for _, h := range executor.Registered() {
		requests, ok := requestStreams[h.Name()]
		if !ok {
			continue
		}
		calls := func(n int) string {
			events := make([]string, n)
			for id := range events {
				events[id] = shellStreams[h.Name()].events(shellCall{id: id + 1, command: fmt.Sprintf("echo %d", id)})
			}
			return withCalls(h, events...)
		}
		allocs := func(stream string) float64 {
			runner, box := reportedRun(t, h, stream)
			reading := runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1))
			for range 64 {
				if err := reading.Advance(t.Context(), box, false); err != nil {
					t.Fatalf("%s: Advance: %v", h.Name(), err)
				}
			}
			executor.RequireApart(t)
			return testing.AllocsPerRun(4, func() { _ = reading.Held() })
		}
		for of, stream := range map[string]func(n int) string{"requests": requests, "calls": calls} {
			if few, many := allocs(stream(500)), allocs(stream(4000)); many > few+64 {
				t.Errorf("%s: charging a reading allocates %.0f times at 500 %s and %.0f at 4,000; want "+
					"no more for the longer run", h.Name(), few, of, many)
			}
		}
	}
}
