package executor

import (
	"io"
	"runtime"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/redact/redacttest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A LIVE TEXT HOLDS NO MORE THAN TWICE ITS KEEP OF WHAT ITS REDACTION HAS NOT
// MADE FINAL, however much the redaction writes before it says what is: a
// line's redaction may be several times the line where passwords are dense,
// so the text lets go of all but its last bytes rather than hold it all until
// a flush says it is final; once one does, the last [sandbox.LiveHoldBytes]
// are shown and the rest counted as not shown.
//
// Mutation: keep every byte the stream writes until it is final, and the text
// holds all the stream wrote.
func TestALiveTextHoldsNoMoreThanTwiceItsKeepOfWhatIsNotFinal(t *testing.T) {
	t.Parallel()
	text := newLiveText(func(w io.Writer) liveRedaction { return &stuckStream{w: w} })
	var all strings.Builder
	for i := 0; all.Len() < 4*sandbox.LiveHoldBytes; i++ {
		piece := []byte(strings.Repeat(string(rune('a'+i%26)), 64<<10-1) + "\n")
		all.Write(piece)
		text.write(piece)
		if c := cap(text.written.b); c > 2*sandbox.LiveHoldBytes {
			t.Fatalf("after %d bytes nothing made final, the text holds a buffer of %d, past %d", all.Len(), c,
				2*sandbox.LiveHoldBytes)
		}
	}
	text.close()
	shown, skipped := text.take()
	whole := all.String()
	if want := whole[len(whole)-sandbox.LiveHoldBytes:]; shown != want ||
		skipped != int64(len(whole)-sandbox.LiveHoldBytes) {
		t.Errorf("once final, the text shows %d bytes after %d not shown; want its last %d after %d",
			len(shown), skipped, len(want), len(whole)-len(want))
	}
}

// WHAT A VIEW LET GO IS SHOWN AS SKIPPED, AND THE REST AS TEXT: a final point
// within what the view still holds shows the text up to it, unbroken from the
// last show; one in or after what it let go counts everything up to the first
// byte it holds as skipped, what was shown before included, so what it shows
// is always one stretch of the text and the count of the bytes before it.
//
// Mutation: count no gap, or keep what the ring held across one, and the text
// shown claims to follow bytes it does not.
func TestWhatAViewLetGoIsShownAsSkipped(t *testing.T) {
	t.Parallel()
	const text = "0123456789abcdefghijklmnopqrstuv"
	w, ring := &writtenText{keep: 8}, endRing{keep: 64}
	shows := func(final int64, want string, skipped int64) {
		t.Helper()
		w.show(final, &ring)
		if got, dropped := ring.String(), ring.dropped(); got != want || dropped != skipped {
			t.Errorf("showing to %d gave %q after %d skipped, want %q after %d", final, got, dropped, want, skipped)
		}
	}
	_, _ = w.Write([]byte(text[:5]))
	shows(3, "012", 0)
	for i := 5; i < len(text); i++ {
		_, _ = w.Write([]byte{text[i]})
		if cap(w.b) > 2*w.keep {
			t.Fatalf("after %d bytes the view holds a buffer of %d, past twice its keep of %d", i+1, cap(w.b), w.keep)
		}
	}
	base := w.base
	if base <= 20 || base >= int64(len(text)) {
		t.Fatalf("the view let go of all before byte %d; the case wants that past 20 and short of the end", base)
	}
	shows(20, "", 20)
	shows(int64(len(text)), text[base:], base)

	w, ring = &writtenText{keep: 8}, endRing{keep: 64}
	_, _ = w.Write([]byte(text))
	shows(int64(len(text)), text[len(text)-8:], int64(len(text)-8))
}

// stuckStream is a redaction that writes each piece as it comes and makes
// none of it final: a live stream that trails through a long line.
type stuckStream struct {
	w io.Writer
	parksAsAStream
}

// parksAsAStream is a fake redaction's Resume and Park: those of a live stream
// never written, which takes the set and gives it back as a stream does.
type parksAsAStream struct{ s *redact.Stream }

func (p *parksAsAStream) Resume(set *redact.StageSet) {
	if p.s == nil {
		p.s = redact.NewLiveStream(io.Discard)
	}
	p.s.Resume(set)
}

func (p *parksAsAStream) Park() {
	if p.s != nil {
		p.s.Park()
	}
}

func (s *stuckStream) Write(p []byte) (int, error) { return s.w.Write(p) }

func (s *stuckStream) Flush() (int64, int, error) { return 0, 0, nil }

func (s *stuckStream) Close() error { return nil }

// BenchmarkALiveTextHeldBetweenWrites measures what a stream shown as written
// holds once a line near [sandbox.MaxFileBytes] has been written to it in one
// piece, as a read's entries are: a JSON string of each of [benchBoundTexts].
// What it holds is its live redaction stream and the buffer that stream's
// output passed through. The figure is the heap a forced collection leaves.
//
//	go test -run '^$' -bench '^BenchmarkALiveTextHeldBetweenWrites$' -benchtime 2x ./internal/sandbox/executor/
func BenchmarkALiveTextHeldBetweenWrites(b *testing.B) {
	for _, c := range benchBoundTexts() {
		b.Run(c.name, func(b *testing.B) {
			line := []byte(benchQuoted(b, c.text()) + "\n")
			var held uint64
			for range b.N {
				var before, after runtime.MemStats
				runtime.GC()
				runtime.ReadMemStats(&before)
				text := newLiveText(nil)
				text.write(line)
				runtime.GC()
				runtime.ReadMemStats(&after)
				runtime.KeepAlive(&text)
				if after.HeapAlloc > before.HeapAlloc {
					held = max(held, after.HeapAlloc-before.HeapAlloc)
				}
			}
			b.ReportMetric(float64(held), "held-B")
		})
	}
}

// benchBoundTexts are the texts a stream is measured at its bound with, each
// near [benchCollectTextBytes]: a report with one credential in it, and text
// the redaction turns into markers end to end (a password every seven bytes,
// or a key every 54), where internal/redact holds the most beside its windows.
func benchBoundTexts() []struct {
	name string
	text func() string
} {
	return []struct {
		name string
		text func() string
	}{
		{"a report", func() string { return benchCollectText(benchCollectTextBytes, "\n") }},
		{"passwords end to end", func() string {
			return strings.Repeat("pwd=x\n", benchCollectTextBytes/len(`pwd=x\n`))
		}},
		{"keys end to end", func() string { return benchDenseKeys(benchCollectTextBytes) }},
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
