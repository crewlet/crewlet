package executor

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// steppedReading is a live reading of the error stream of a fresh box, its
// clock moving a third of [liveReadShare] at every look, so a read takes two
// of the stream's pieces and stops on time at the third.
func steppedReading(t *testing.T) (*follower, *sandbox.FakeSandbox, Paths) {
	t.Helper()
	runner := NewClaudeCode()
	var now time.Time
	runner.now = func() time.Time {
		now = now.Add(liveReadShare / 3)
		return now
	}
	b := sandbox.NewFakeSandbox("box-catching-up")
	if err := runner.Install(t.Context(), b); err != nil {
		t.Fatalf("Install: %v", err)
	}
	return runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1)).(*follower), b, PathsFor(b)
}

// catchUpStream is an error stream many read pieces long, a credential in it.
func catchUpStream() string {
	var s strings.Builder
	for i := range 6000 {
		fmt.Fprintf(&s, "building package %04d of the module\n", i)
		if i == 3000 {
			s.WriteString("token: sk-ant-api03-" + strings.Repeat("x", 40) + "\n")
		}
	}
	return s.String()
}

// A CATCH-UP STOPS ON TIME AND RESUMES AT ITS OFFSET: a read whose share of
// its budget runs out stops without an error, says how far it has to go, and
// the next read goes on from there, so the box hands out each byte once
// however many reads the stream takes, and what was shown is the whole
// stream redacted.
//
// Mutation: read each time from the stream's start, or stop on time with an
// error, and the case goes red.
func TestACatchUpStopsOnTimeAndResumesAtItsOffset(t *testing.T) {
	t.Parallel()
	f, b, p := steppedReading(t)
	stream := catchUpStream()
	b.Put(p.Err(), stream)
	var shown strings.Builder
	behind, reads := int64(len(stream)), 0
	for behind > 0 {
		got, err := f.Read(t.Context(), b)
		if err != nil {
			t.Fatalf("read %d: %v", reads+1, err)
		}
		reads++
		if got.Behind >= behind {
			t.Fatalf("read %d is %d behind after %d; want it to go on from where the last stopped",
				reads, got.Behind, behind)
		}
		behind = got.Behind
		shown.WriteString(got.Text)
	}
	if reads < 3 {
		t.Fatalf("the stream took %d reads; the case needs one that several stop on time", reads)
	}
	b.Put(p.Done(), "0")
	got, err := f.Read(t.Context(), b)
	if err != nil {
		t.Fatalf("the done read: %v", err)
	}
	shown.WriteString(got.Text)
	// The stream once, and the done marker's one byte.
	if delivered := b.Delivered(); delivered != int64(len(stream)+len("0")) {
		t.Errorf("the box handed out %d bytes of a %d-byte stream; want each byte once", delivered, len(stream))
	}
	if want := redact.Secrets(stream); shown.String() != want {
		t.Errorf("shown %d bytes, want the whole stream redacted, %d", shown.Len(), len(want))
	}
}

// A READING BEHIND WHEN ITS JOB ENDS STILL FINISHES: a job done before its
// reading caught up is said to be done while the reading says how far it has
// to go, and the reads after catch it up and end it, showing the whole stream
// redacted, rather than waiting forever on a stream that will not grow.
//
// Mutation: hold Finished until the reading is caught up, or end the stream
// at the first read the job is done, and the case goes red.
func TestAReadingBehindWhenItsJobEndsStillFinishes(t *testing.T) {
	t.Parallel()
	f, b, p := steppedReading(t)
	stream := catchUpStream()
	b.Put(p.Err(), stream)
	b.Put(p.Done(), "0")
	var shown strings.Builder
	first, err := f.Read(t.Context(), b)
	if err != nil {
		t.Fatalf("the first read: %v", err)
	}
	if !first.Finished || first.Behind == 0 {
		t.Fatalf("the first read: finished %v, behind %d; want the job done and the reading behind",
			first.Finished, first.Behind)
	}
	shown.WriteString(first.Text)
	most := len(stream)/failureReadPiece + 2
	for reads := 1; ; reads++ {
		if reads > most {
			t.Fatalf("still behind after %d reads of a stream that no longer grows", reads)
		}
		got, err := f.Read(t.Context(), b)
		if err != nil {
			t.Fatalf("read %d: %v", reads+1, err)
		}
		shown.WriteString(got.Text)
		if !got.Finished {
			t.Fatalf("read %d of a done job says it is not finished", reads+1)
		}
		if got.Behind == 0 {
			break
		}
	}
	if want := redact.Secrets(stream); shown.String() != want {
		t.Errorf("shown %d bytes, want the whole stream redacted, %d", shown.Len(), len(want))
	}
	if after, err := f.Read(t.Context(), b); err != nil || after.Text != "" || after.Behind != 0 || !after.Finished {
		t.Errorf("a read once caught up: %+v, %v; want nothing more, finished", after, err)
	}
}

// A READING SHOWING THE ERROR STREAM IS BEHIND BY THE TRANSCRIPT IT HAS NOT
// READ: until the event stream is read to its end, an entry in it may still
// take the view over, so the reading is not caught up while either stream
// has bytes it has not read.
//
// Mutation: say only the error stream's bytes, and the first read is caught
// up while most of the transcript is unread.
func TestAReadingShowingTheErrorStreamIsBehindByTheUnreadTranscript(t *testing.T) {
	t.Parallel()
	f, b, p := steppedReading(t)
	// Past what one read's share takes in its few looks, a buffer of
	// [lineChunkBytes] each.
	events := strings.Repeat(`{"type":"crewlet.noise"}`+"\n", 60000)
	b.Put(f.runner.harness.Output(p).Stdout, events)
	b.Put(p.Err(), "starting the run\n")
	first, err := f.Read(t.Context(), b)
	if err != nil {
		t.Fatalf("the first read: %v", err)
	}
	if first.Source == sandbox.SourceTranscript || first.Behind <= int64(len("starting the run\n")) {
		t.Fatalf("the first read shows %q, %d bytes behind; want the error stream, behind by the "+
			"unread transcript too", first.Source, first.Behind)
	}
	most := len(events)/failureReadPiece + 2
	for reads := 1; first.Behind > 0; reads++ {
		if reads > most {
			t.Fatalf("still %d bytes behind after %d reads of streams that no longer grow", first.Behind, reads)
		}
		if first, err = f.Read(t.Context(), b); err != nil {
			t.Fatalf("read %d: %v", reads+1, err)
		}
	}
}

// A NEW FILE AT THE PATH IS A NEW STREAM, read from its first byte under an
// origin of its own and never joined to the one before: one written anew at
// the path, one cut in place and written again shorter, and one changed while
// a read read it, whose read shows nothing of a text that may join two versions.
//
// Mutation: resume at the reading's offset whatever file the path names, or
// show what a read that saw a change had read.
func TestANewFileAtThePathIsANewStream(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(b *sandbox.FakeSandbox, path string)
		want   string
	}{
		"written anew": {func(b *sandbox.FakeSandbox, path string) {
			b.Put(path, "the second version, longer than the first\n")
		}, "the second version, longer than the first\n"},
		"cut in place and written again, shorter": {func(b *sandbox.FakeSandbox, path string) {
			b.TruncateInPlace(path, 0)
			b.AppendInPlace(path, []byte("new\n"))
		}, "new\n"},
		"changed while it was read": {func(b *sandbox.FakeSandbox, path string) {
			b.AppendInPlace(path, []byte("line 02\nline 03\nline 04\n"))
			cut := false
			b.Streams = func(p string, r io.Reader) io.Reader {
				if p == path && !cut {
					cut = true
					b.TruncateInPlace(path, 16)
				}
				return r
			}
		}, "line 01\nline 02\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, b, p := steppedReading(t)
			b.Put(p.Err(), "line 01\n")
			before, err := f.Read(t.Context(), b)
			if err != nil || before.Text != "line 01\n" {
				t.Fatalf("the first version reads %q, %v", before.Text, err)
			}
			tc.change(b, p.Err())
			var shown strings.Builder
			origin := before.Origin
			for range 3 {
				got, err := f.Read(t.Context(), b)
				if err != nil {
					t.Fatalf("Read: %v", err)
				}
				if got.Text != "" && got.Origin == before.Origin {
					t.Fatalf("%q was shown under the first version's origin %q", got.Text, got.Origin)
				}
				if got.Origin != origin && shown.Len() > 0 {
					t.Fatalf("the new version moved origin again, to %q, having shown %q", got.Origin, shown.String())
				}
				origin = got.Origin
				shown.WriteString(got.Text)
			}
			if shown.String() != tc.want {
				t.Errorf("the new version shows %q; want it whole from its first byte, %q", shown.String(), tc.want)
			}
		})
	}
}

// refusingLiveRedaction is a live redaction that refuses its text at the first
// write holding refuse, having written that write but made none of it final.
type refusingLiveRedaction struct {
	w       io.Writer
	final   int64
	refused bool
	parksAsAStream
}

const refuse = "refused here"

func (r *refusingLiveRedaction) Write(p []byte) (int, error) {
	if r.refused {
		return 0, redact.ErrDecidedEarly
	}
	_, _ = r.w.Write(p)
	if bytes.Contains(p, []byte(refuse)) {
		r.refused = true
		return len(p), redact.ErrDecidedEarly
	}
	r.final += int64(len(p))
	return len(p), nil
}

func (r *refusingLiveRedaction) Flush() (int64, int, error) {
	if r.refused {
		return r.final, 0, redact.ErrDecidedEarly
	}
	return r.final, 0, nil
}

func (r *refusingLiveRedaction) Close() error {
	if r.refused {
		return redact.ErrDecidedEarly
	}
	return nil
}

// A TEXT ITS REDACTION REFUSES IS NOT SHOWN, AND SAYS SO: what the redaction
// made final before it refused is shown, then a note saying why the rest is
// not, and nothing it wrote past that or the stream holds after it.
//
// Mutation: show what the redaction wrote when it refused, or leave the note
// out, and the case goes red.
func TestATextItsRedactionRefusesIsNotShownAndSaysSo(t *testing.T) {
	t.Parallel()
	f, b, p := steppedReading(t)
	f.errs.newRed = func(w io.Writer) liveRedaction { return &refusingLiveRedaction{w: w} }
	b.Put(p.Err(), "shown before\n")
	var shown strings.Builder
	for _, more := range []string{"", "a line " + refuse + "\n", "a line after\n"} {
		if more != "" {
			b.AppendInPlace(p.Err(), []byte(more))
		}
		got, err := f.Read(t.Context(), b)
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		shown.WriteString(got.Text)
	}
	if !strings.HasPrefix(shown.String(), "shown before\n") || !strings.Contains(shown.String(), redactionRefused) {
		t.Errorf("shown %q; want what was final, then a note saying why the rest is not shown", shown.String())
	}
	if strings.Contains(shown.String(), refuse) || strings.Contains(shown.String(), "after") {
		t.Errorf("shown %q; want nothing the redaction refused or came after it", shown.String())
	}
}
