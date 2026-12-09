package executor

import (
	"io"
	"runtime"
	"strings"
	"testing"
	"time"
	"weak"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// A READING LATE AT EVERY LOOK STILL GOES ON A LINE A READ AND HOLDS NONE: a
// box so slow that each read's share has passed before it reads a byte still
// moves the reading on by the line in hand, a line of a mebibyte among short
// ones included, and leaves no partial line held between reads, so a
// checkpoint is always at a line's start and never stalls.
//
// Mutation: stop a late read before any byte, and the reading never moves.
func TestAReadingLateAtEveryLookGoesOnALineARead(t *testing.T) {
	t.Parallel()
	entries := runEntries(30)
	entries[12] = strings.Repeat("y", 1<<20)
	runner, b, _ := claudeRun(t, entries)
	var at time.Time
	runner.now = func() time.Time {
		at = at.Add(time.Hour)
		return at
	}
	size := int64(len(strings.Join(entries, "\n")) + 1)
	f := runner.Follow(sandbox.RunHandle{}).(*follower)
	for reads := 1; f.events.pos < size; reads++ {
		if reads > len(entries)+1 {
			t.Fatalf("after %d late reads the reading stands at byte %d of %d", reads, f.events.pos, size)
		}
		if err := f.Advance(t.Context(), b); err != nil {
			t.Fatalf("Advance: %v", err)
		}
		if held := len(f.events.decoded.lines.held); held != 0 {
			t.Fatalf("read %d left %d bytes of a line held", reads, held)
		}
	}
}

// A READING HOLDS NO MORE OF ITS TEXT BETWEEN READS THAN ITS REDACTION HAS
// NOT SETTLED: a run nobody watches is advanced for its collection, and what
// each advance's redaction made final moves into the view's bounded end then,
// not at a viewer's next read, however much the run writes before one. The
// redaction here writes and settles each piece as it comes, so the reading
// holds nothing past its end.
//
// Mutation: settle the view only when a viewer reads, and an unwatched run's
// reading holds all its transcript's text.
func TestAReadingHoldsNoMoreThanItsRedactionHasNotSettled(t *testing.T) {
	t.Parallel()
	entries := runEntries(20000)
	runner, b, p := claudeRun(t, entries[:1])
	f := runner.Follow(sandbox.RunHandle{}).(*follower)
	if err := f.Advance(t.Context(), b); err != nil {
		t.Fatalf("Advance: %v", err)
	}
	tr := f.events.decoded.transcript()
	tr.stream = &settledStream{w: &tr.out, written: tr.out.written}
	b.AppendInPlace(p.Stream(), []byte(strings.Join(entries[1:], "\n")+"\n"))
	for range 4 {
		if err := f.Advance(t.Context(), b); err != nil {
			t.Fatalf("Advance: %v", err)
		}
	}
	v := tr.out.view
	if len(v.written) > lineChunkBytes || len(v.shown.buf) > sandbox.LiveHoldBytes {
		t.Errorf("an unwatched reading holds %d bytes not yet shown and %d shown, of %d bytes its redaction "+
			"wrote; want at most a chunk and the view's %d", len(v.written), len(v.shown.buf), tr.out.written,
			sandbox.LiveHoldBytes)
	}
}

// settledStream is a redaction that writes each piece as it comes and has
// settled all it wrote.
type settledStream struct {
	w       io.Writer
	written int64
}

func (s *settledStream) Write(p []byte) (int, error) {
	s.written += int64(len(p))
	return s.w.Write(p)
}

func (s *settledStream) Flush() (int64, int, error) { return s.written, 0, nil }

func (s *settledStream) Close() error { return nil }

// boxRead is one read of a box's file, as a test sees it go.
type boxRead struct{ io.Reader }

// A READING KEPT BETWEEN READS HOLDS NO READ OF THE BOX: once an advance
// ends, nothing of the reading reaches the read it made, which on a real box
// is an open stream and its buffers, and here a copy of the whole file.
//
// Mutation: leave the reading's line buffer on the read it ended, and the read
// outlives it.
func TestAReadingKeptBetweenReadsHoldsNoReadOfTheBox(t *testing.T) {
	t.Parallel()
	runner, b, _ := claudeRun(t, runEntries(200))
	var reads []weak.Pointer[boxRead]
	b.Streams = func(_ string, r io.Reader) io.Reader {
		read := &boxRead{r}
		reads = append(reads, weak.Make(read))
		return read
	}
	f := runner.Follow(sandbox.RunHandle{}).(*follower)
	if err := f.Advance(t.Context(), b); err != nil {
		t.Fatalf("Advance: %v", err)
	}
	if len(reads) == 0 {
		t.Fatal("the advance read nothing of the box")
	}
	runtime.GC()
	for i, read := range reads {
		if read.Value() != nil {
			t.Errorf("read %d of the box is still reachable after the advance ended", i)
		}
	}
	runtime.KeepAlive(f)
}
