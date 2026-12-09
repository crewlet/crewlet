package executor

import (
	"runtime"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// BenchmarkACheckpointAtItsBounds measures what a Claude Code run's reading
// holds between its reads where the run's last message is near
// [sandbox.MaxFileBytes], a credential in it, and its result not yet written:
// the decoder's answer at its bound beside the transcript's redaction. The
// figure is the heap a forced collection leaves past the box, which the
// reading alone keeps alive; checkpointHeldBytes (pools.go) cites it.
//
//	go test -run '^$' -bench '^BenchmarkACheckpointAtItsBounds$' -benchtime 3x ./internal/sandbox/executor/
func BenchmarkACheckpointAtItsBounds(b *testing.B) {
	message := `{"type":"assistant","message":{"id":"msg_01","type":"message","role":"assistant",` +
		`"model":"claude-sonnet-4-5","content":[{"type":"text","text":` +
		benchQuoted(b, benchCollectText(benchCollectTextBytes, "\n")) + `}],"stop_reason":"end_turn",` +
		`"usage":{"input_tokens":12,"output_tokens":8}},"parent_tool_use_id":null,` +
		`"session_id":"9a8b7c6d-0000-4000-8000-000000000002"}`
	var held uint64
	for range b.N {
		runner, box, _ := claudeRun(b, append(runEntries(2000, 1000), message))
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		reading := runner.Follow(sandbox.RunHandle{})
		// Past the reads the stream takes to reach its end under the
		// reading's share: the rest find nothing new.
		for range 64 {
			if err := reading.Advance(b.Context(), box); err != nil {
				b.Fatalf("Advance: %v", err)
			}
		}
		runtime.GC()
		runtime.ReadMemStats(&after)
		runtime.KeepAlive(reading)
		runtime.KeepAlive(box)
		if after.HeapAlloc > before.HeapAlloc {
			held = max(held, after.HeapAlloc-before.HeapAlloc)
		}
	}
	b.ReportMetric(float64(held), "held-B")
}
