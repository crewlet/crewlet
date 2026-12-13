package executor

import (
	"io"
	"runtime"
	"strings"
	"testing"
	"time"
	"weak"

	"github.com/crewlet/crewlet/internal/redact"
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
	f := runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1)).(*follower)
	for reads := 1; f.events.pos < size; reads++ {
		if reads > len(entries)+1 {
			t.Fatalf("after %d late reads the reading stands at byte %d of %d", reads, f.events.pos, size)
		}
		if err := f.Advance(t.Context(), b, false); err != nil {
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
	f := runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1)).(*follower)
	if err := f.Advance(t.Context(), b, false); err != nil {
		t.Fatalf("Advance: %v", err)
	}
	tr := f.events.decoded.transcript()
	tr.stream = &settledStream{w: &tr.out, written: tr.out.written}
	b.AppendInPlace(p.Stream(), []byte(strings.Join(entries[1:], "\n")+"\n"))
	for range 4 {
		if err := f.Advance(t.Context(), b, false); err != nil {
			t.Fatalf("Advance: %v", err)
		}
	}
	v := tr.out.view
	if len(v.written.b) > lineChunkBytes || len(v.shown.buf) > sandbox.LiveHoldBytes {
		t.Errorf("an unwatched reading holds %d bytes not yet shown and %d shown, of %d bytes its redaction "+
			"wrote; want at most a chunk and the view's %d", len(v.written.b), len(v.shown.buf), tr.out.written,
			sandbox.LiveHoldBytes)
	}
}

// A READING HOLDS NO MORE THAN TWICE ITS VIEW'S KEEP OF WHAT ITS REDACTION HAS
// NOT MADE FINAL, AND ITS RECORD IS WHAT THE REDACTION WROTE: however much the
// redaction writes before it says what is final, the view lets go of all but
// its last bytes rather than hold it all until a flush says it is, while the
// record's halves take every byte as they do from a redaction that settles as
// it writes.
//
// Mutation: keep every byte the stream writes until it is final, and the
// reading holds all its transcript's redaction.
func TestAReadingHoldsNoMoreThanTwiceItsViewOfWhatIsNotFinal(t *testing.T) {
	t.Parallel()
	entries := runEntries(20000)
	read := func(stream func(*transcriptLines) liveRedaction) *transcriptLines {
		runner, b, p := claudeRun(t, entries[:1])
		f := runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1)).(*follower)
		if err := f.Advance(t.Context(), b, false); err != nil {
			t.Fatalf("Advance: %v", err)
		}
		tr := f.events.decoded.transcript()
		tr.stream = stream(tr)
		b.AppendInPlace(p.Stream(), []byte(strings.Join(entries[1:], "\n")+"\n"))
		for range 4 {
			if err := f.Advance(t.Context(), b, false); err != nil {
				t.Fatalf("Advance: %v", err)
			}
		}
		return tr
	}
	tr := read(func(tr *transcriptLines) liveRedaction { return &stuckStream{w: &tr.out} })
	if tr.out.written < 4*sandbox.LiveHoldBytes {
		t.Fatalf("the redaction wrote %d bytes, too few to pass the view's bound twice over", tr.out.written)
	}
	if w := tr.out.view.written.b; cap(w) > 2*sandbox.LiveHoldBytes {
		t.Errorf("the reading holds %d bytes (%d in use) of the %d its redaction wrote and made none final; "+
			"want at most %d", cap(w), len(w), tr.out.written, 2*sandbox.LiveHoldBytes)
	}
	settled := read(func(tr *transcriptLines) liveRedaction {
		return &settledStream{w: &tr.out, written: tr.out.written}
	})
	text, lines, bytes := tr.out.halves.Bounded()
	wantText, wantLines, wantBytes := settled.out.halves.Bounded()
	if text != wantText || lines != wantLines || bytes != wantBytes {
		t.Errorf("the record beside a view that let go of what was not final differs from one whose redaction "+
			"settled as it wrote: %d bytes (%d lines, %d bytes left out), want %d (%d, %d)", len(text), lines,
			bytes, len(wantText), wantLines, wantBytes)
	}
}

// A READING LETS GO OF ITS ERROR STREAM ONCE ITS TRANSCRIPT SPEAKS: the
// error stream is shown only until then, so a reading kept between reads
// holds the transcript's redaction alone, never the error stream's beside it,
// whether a viewer's read or a collection's advance hears the first entry.
//
// Mutation: keep the error stream once the transcript is the account shown,
// and the reading holds its redaction for the rest of the run.
func TestAReadingLetsGoOfItsErrorStreamOnceItsTranscriptSpeaks(t *testing.T) {
	t.Parallel()
	for _, heard := range []string{"read", "advance"} {
		runner, b, p := claudeRun(t, nil)
		b.Put(p.Stream(), "")
		b.Put(p.Err(), "starting the run\n")
		f := runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1)).(*follower)
		first, err := f.Read(t.Context(), b)
		if err != nil {
			t.Fatalf("%s: the first read: %v", heard, err)
		}
		if first.Source != sandbox.SourceStderr || f.errs.text.written == nil {
			t.Fatalf("%s: the first read shows %q; want the error stream, read and held", heard, first.Source)
		}
		b.AppendInPlace(p.Stream(), []byte(strings.Join(runEntries(3), "\n")+"\n"))
		if heard == "read" {
			_, err = f.Read(t.Context(), b)
		} else {
			err = f.Advance(t.Context(), b, false)
		}
		if err != nil {
			t.Fatalf("%s: %v", heard, err)
		}
		if !f.spoke || f.errs.began || f.errs.text.written != nil {
			t.Errorf("%s: after the transcript's first entries the reading holds its error stream "+
				"(began %v, text kept %v)", heard, f.errs.began, f.errs.text.written != nil)
		}
		if next, err := f.Read(t.Context(), b); err != nil || next.Source != sandbox.SourceTranscript {
			t.Errorf("%s: the next read shows %q (%v); want the transcript", heard, next.Source, err)
		}
	}
}

// settledStream is a redaction that writes each piece as it comes and has
// settled all it wrote.
type settledStream struct {
	w       io.Writer
	written int64
	parksAsAStream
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
	f := runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1)).(*follower)
	if err := f.Advance(t.Context(), b, false); err != nil {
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
