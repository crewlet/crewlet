package executor_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// A READING'S CHARGE COSTS THE SAME HOWEVER MANY REQUESTS ITS RUN MADE: the
// charge is taken after every read of every kept reading, so a measure that
// walked what a decoder keeps a request at a time would cost a long run's
// node milliseconds and an allocation a request on each read (at fifty
// thousand, 4 ms and fifty thousand allocations).
//
// Not parallel: AllocsPerRun counts the whole process's allocations.
//
// Mutations, each red: keep Claude Code's or OpenCode's message ids in a plain
// map, which the measure walks id by id; keep each of Hermes's records.
func TestAReadingsChargeCostsTheSameHoweverManyRequests(t *testing.T) {
	for _, h := range executor.Registered() {
		stream, ok := requestStreams[h.Name()]
		if !ok {
			continue
		}
		allocs := func(n int) float64 {
			runner, box := reportedRun(t, h, stream(n))
			reading := runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1))
			for range 64 {
				if err := reading.Advance(t.Context(), box, false); err != nil {
					t.Fatalf("%s: Advance: %v", h.Name(), err)
				}
			}
			return testing.AllocsPerRun(4, func() { _ = reading.Held() })
		}
		if few, many := allocs(500), allocs(4000); many > few+64 {
			t.Errorf("%s: charging a reading allocates %.0f times at 500 requests and %.0f at 4,000; want "+
				"no more for the longer run", h.Name(), few, many)
		}
	}
}
