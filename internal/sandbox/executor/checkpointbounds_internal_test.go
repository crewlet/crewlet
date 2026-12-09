package executor

import (
	"runtime"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/redact/redacttest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// BenchmarkACheckpointAtItsBounds measures what a Claude Code run's reading
// holds between its reads at its bounds: a last message near
// [sandbox.MaxFileBytes] with its result not yet written, or an error stream
// as long, read by a viewer before the transcript said anything. The text is
// a report with one credential in it, or text the redaction turns into
// markers end to end (a password every seven bytes, or a key every 54), where
// internal/redact holds the most beside its windows. The figure is the heap a
// forced collection leaves past the box, which the reading alone keeps alive;
// checkpointHeldBytes (pools.go) cites it.
//
//	go test -run '^$' -bench '^BenchmarkACheckpointAtItsBounds$' -benchtime 2x ./internal/sandbox/executor/
func BenchmarkACheckpointAtItsBounds(b *testing.B) {
	texts := []struct {
		name string
		text func() string
	}{
		{"a report", func() string { return benchCollectText(benchCollectTextBytes, "\n") }},
		{"passwords end to end", func() string {
			return strings.Repeat("pwd=x\n", benchCollectTextBytes/len(`pwd=x\n`))
		}},
		{"keys end to end", func() string { return benchDenseKeys(benchCollectTextBytes) }},
	}
	for _, c := range texts {
		b.Run("a last message of "+c.name, func(b *testing.B) { benchMessageHeld(b, c.text()) })
	}
	for _, c := range texts {
		b.Run("an error stream of "+c.name, func(b *testing.B) { benchErrorStreamHeld(b, c.text()) })
	}
}

// benchDenseKeys is n bytes of a key the redaction knows, a space apart.
func benchDenseKeys(n int) string {
	var key string
	for _, s := range redacttest.Shapes() {
		if s.Name == "anthropic-key" {
			key = s.Sample
		}
	}
	return strings.Repeat(key+" ", n/(len(key)+1))
}

// benchMessageHeld reports what a reading advanced through a run whose last
// message's text is text holds.
func benchMessageHeld(b *testing.B, text string) {
	message := `{"type":"assistant","message":{"id":"msg_01","type":"message","role":"assistant",` +
		`"model":"claude-sonnet-4-5","content":[{"type":"text","text":` +
		benchQuoted(b, text) + `}],"stop_reason":"end_turn",` +
		`"usage":{"input_tokens":12,"output_tokens":8}},"parent_tool_use_id":null,` +
		`"session_id":"9a8b7c6d-0000-4000-8000-000000000002"}`
	if len(message) > sandbox.MaxFileBytes {
		b.Fatalf("the message runs %d bytes, past the %d a line may: it would be cut, not held", len(message), sandbox.MaxFileBytes)
	}
	benchReadingHeld(b, append(runEntries(2000, 1000), message), "", func(reading sandbox.LiveReading,
		box *sandbox.FakeSandbox) {
		// Past the reads the stream takes to reach its end under the
		// reading's share: the rest find nothing new.
		for range 64 {
			if err := reading.Advance(b.Context(), box); err != nil {
				b.Fatalf("Advance: %v", err)
			}
		}
	})
}

// benchErrorStreamHeld reports what a reading a viewer read to the end of an
// error stream of text holds, its transcript silent.
func benchErrorStreamHeld(b *testing.B, text string) {
	benchReadingHeld(b, nil, text, func(reading sandbox.LiveReading, box *sandbox.FakeSandbox) {
		for reads := 0; ; reads++ {
			read, err := reading.Read(b.Context(), box)
			switch {
			case err != nil:
				b.Fatalf("Read: %v", err)
			case read.Source != sandbox.SourceStderr:
				b.Fatalf("read %d shows %q, want the error stream", reads, read.Source)
			case read.Behind == 0:
				return
			case reads > 10000:
				b.Fatalf("still %d bytes behind after %d reads", read.Behind, reads)
			}
		}
	})
}

// benchReadingHeld reports the most a reading of a run of entries and an
// error stream of errText holds once reach has taken it through them.
func benchReadingHeld(b *testing.B, entries []string, errText string,
	reach func(sandbox.LiveReading, *sandbox.FakeSandbox)) {
	var held uint64
	for range b.N {
		runner, box, p := claudeRun(b, entries)
		if len(entries) == 0 {
			box.Put(p.Stream(), "")
		}
		box.Put(p.Err(), errText)
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		reading := runner.Follow(sandbox.RunHandle{})
		reach(reading, box)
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
