package executor_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// BenchmarkACheckpointHeldBetweenReads measures what one run's reading holds
// between its reads, live, for each runner: a stream of fifty thousand
// requests, its transcript well past what the record keeps, read to its end
// and held. The figure is the heap the reading alone keeps alive
// ([executor.HeldAlone]), beside what the reading says it holds (charged-B,
// [sandbox.LiveReading.Held]); ReadingTypicalBytes (pools.go) cites the
// heaviest runner's, Codex's.
func BenchmarkACheckpointHeldBetweenReads(b *testing.B) {
	for _, h := range executor.Registered() {
		stream, ok := requestStreams[h.Name()]
		if !ok {
			continue
		}
		for name, whole := range map[string]string{
			"requests": stream(50000),
			// An unended last line of mebibytes, which a reading lets go of
			// between its reads rather than hold.
			"requests and a long line": stream(50000) + "\n" + strings.Repeat("x", 4<<20),
		} {
			b.Run(h.Name()+"/"+name, func(b *testing.B) {
				var held uint64
				var charged int64
				for range b.N {
					runner, box := reportedRun(b, h, whole)
					sets := redact.NewStageBuffers(1)
					reading := runner.Follow(sandbox.RunHandle{}, sets)
					// Past the reads a stream this long takes to reach its end
					// under the reading's share: the rest find nothing new.
					for range 64 {
						if err := reading.Advance(b.Context(), box, false); err != nil {
							b.Fatalf("Advance: %v", err)
						}
					}
					charged = max(charged, reading.Held())
					held = max(held, executor.HeldAlone(&reading, sets, box))
				}
				b.ReportMetric(float64(held), "held-B")
				b.ReportMetric(float64(charged), "charged-B")
				b.ReportMetric(float64(len(whole)), "stream-B")
			})
		}
	}
}

// BenchmarkADemotedCountHeldBetweenReads measures what a run's reading
// demoted to its turn cap's count holds between its reads, for each runner
// counted off its stream: read for the count to the end of a stream of two
// thousand and of fifty thousand requests, demoted, and read on once. The
// figure is the heap the count alone keeps alive ([executor.KeptAlone]),
// beside what it says it holds (charged-B, [sandbox.KeptCount.Held]); the two
// lengths give a request's bytes and the base demotedCount's doc cites.
func BenchmarkADemotedCountHeldBetweenReads(b *testing.B) {
	for _, h := range executor.Registered() {
		stream, ok := requestStreams[h.Name()]
		if !ok || executor.RecordCounted(h) || executor.StoreCounted(h) {
			continue
		}
		for _, n := range []int{2000, 50000} {
			b.Run(fmt.Sprintf("%s/%d requests", h.Name(), n), func(b *testing.B) {
				whole := stream(n)
				var held uint64
				var charged int64
				for range b.N {
					runner, box := reportedRun(b, h, whole)
					reading := runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1))
					for reading.Count().Behind > 0 || !reading.Count().Counted {
						if err := reading.Advance(b.Context(), box, true); err != nil {
							b.Fatalf("Advance: %v", err)
						}
					}
					kept := reading.Demote()
					if _, err := kept.Read(b.Context(), box); err != nil {
						b.Fatalf("the demoted count's read: %v", err)
					}
					charged = max(charged, kept.Held())
					held = max(held, executor.KeptAlone(&kept, box))
				}
				b.ReportMetric(float64(held), "held-B")
				b.ReportMetric(float64(charged), "charged-B")
				b.ReportMetric(float64(len(whole)), "stream-B")
			})
		}
	}
}
