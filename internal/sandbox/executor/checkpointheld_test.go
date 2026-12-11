package executor_test

import (
	"runtime"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// BenchmarkACheckpointHeldBetweenReads measures what one run's reading holds
// between its reads, live, for each runner: a stream of fifty thousand
// requests, its transcript well past what the record keeps, read to its end
// and held. The figure is the heap a forced collection leaves past the box
// and the runner, which the reading alone keeps alive, beside what the reading
// says it holds (charged-B, [sandbox.LiveReading.Held]); ReadingTypicalBytes
// (pools.go) cites Claude Code's.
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
					var before, after runtime.MemStats
					runtime.GC()
					runtime.ReadMemStats(&before)
					reading := runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1))
					// Past the reads a stream this long takes to reach its end
					// under the reading's share: the rest find nothing new.
					for range 64 {
						if err := reading.Advance(b.Context(), box); err != nil {
							b.Fatalf("Advance: %v", err)
						}
					}
					runtime.GC()
					runtime.ReadMemStats(&after)
					charged = max(charged, reading.Held())
					runtime.KeepAlive(box)
					if after.HeapAlloc > before.HeapAlloc {
						held = max(held, after.HeapAlloc-before.HeapAlloc)
					}
				}
				b.ReportMetric(float64(held), "held-B")
				b.ReportMetric(float64(charged), "charged-B")
				b.ReportMetric(float64(len(whole)), "stream-B")
			})
		}
	}
}
