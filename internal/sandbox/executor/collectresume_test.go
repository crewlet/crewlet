package executor_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// collectedFrom is what runner h collects of a job whose event stream is
// stream, handed reading, and how many bytes the box handed out for it.
func collectedFrom(t *testing.T, runner *executor.Runner, b *sandbox.FakeSandbox,
	reading sandbox.LiveReading) (sandbox.Result, int64) {
	t.Helper()
	before := b.Delivered()
	res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{Reading: reading}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	return res, b.Delivered() - before
}

// longestLine is the length of stream's longest line, its break included.
func longestLine(stream string) int64 {
	var most int
	for line := range strings.SplitSeq(stream, "\n") {
		most = max(most, len(line)+1)
	}
	return int64(most)
}

// A COLLECTION GOES ON FROM ITS RUN'S READING AS IF IT READ FROM THE FIRST
// BYTE, for every runner: whatever offset the reading stopped at (inside the
// first line, inside a line, at a line's end, inside the last line, the whole
// stream), the collection handed the reading collects exactly what one
// reading the stream from its first byte does, and the box hands out no more
// of the stream than the reading had not read and a line before it.
//
// Mutations, each red: decode the rest through a fresh decoder; open the
// stream from its first byte and decode what the reading decoded again; open
// it at the reading's place without its last line where it is marked.
func TestACollectionGoesOnFromItsReadingAsFromTheFirstByte(t *testing.T) {
	t.Parallel()
	for _, h := range executor.Registered() {
		stream, ok := requestStreams[h.Name()]
		if !ok {
			t.Errorf("%s has no request stream", h.Name())
			continue
		}
		t.Run(h.Name(), func(t *testing.T) {
			t.Parallel()
			whole := stream(40)
			// WITH WHAT ITS BRIEF TOLD OF A MEET, which opens either transcript once.
			ran := func() (*executor.Runner, *sandbox.FakeSandbox) {
				runner, b := reportedRun(t, h, whole)
				b.Put(paths(b).MeetTold(), toldOf("Which flag?"))
				return runner, b
			}
			runner, b := ran()
			want, fresh := collectedFrom(t, runner, b, nil)
			if strings.Count(want.Transcript, "[heard 1 lead] Which flag?") != 1 {
				t.Errorf("the transcript from the first byte opens %.200q", want.Transcript)
			}
			half := strings.IndexByte(whole[len(whole)/2:], '\n') + len(whole)/2 + 1
			for name, cut := range map[string]int{
				"inside its first line": 5,
				"a third in":            len(whole) / 3,
				"at a line's end":       half,
				"inside its last line":  len(whole) - 3,
				"the whole stream":      len(whole),
			} {
				runner, b := ran()
				out := h.Output(executor.PathsFor(b))
				b.TruncateInPlace(out.Stdout, cut)
				reading := runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1))
				if err := reading.Advance(t.Context(), b, false); err != nil {
					t.Fatalf("%s: Advance: %v", name, err)
				}
				if cut < len(whole) {
					// An append of nothing is still an edit, which the file's
					// change time tells: written over, read from the first byte.
					b.AppendInPlace(out.Stdout, []byte(whole[cut:]))
				}
				got, delivered := collectedFrom(t, runner, b, reading)
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s: the collection going on from the reading collected\n%+v\nwant, as from "+
						"the first byte,\n%+v", name, got, want)
				}
				if most := fresh - int64(cut) + 2*longestLine(whole); out.Events && delivered > most {
					t.Errorf("%s: the collection read %d bytes of the box; from the first byte it read %d, "+
						"so going on from byte %d it reads at most %d", name, delivered, fresh, cut, most)
				}
			}
		})
	}
}

// A STREAM REPLACED OR REWRITTEN SINCE ITS READING IS READ FROM ITS FIRST BYTE:
// a collection handed a reading of another file at the path, or of the same
// file written over in place shorter or at its size, collects what one reading
// the stream as it now stands from its first byte does, never the reading
// joined to it. (A file written over in place LONGER reads as appended to, to
// the reading and its collection alike: [sandbox.FileIdentity.Change].)
//
// Mutation: go on from the reading whatever file the open names, or whatever
// became of it, and the collection joins two streams.
func TestAStreamReplacedSinceItsReadingIsReadFromItsFirstByte(t *testing.T) {
	t.Parallel()
	for _, h := range executor.Registered() {
		stream, ok := requestStreams[h.Name()]
		if !ok {
			continue
		}
		t.Run(h.Name(), func(t *testing.T) {
			t.Parallel()
			before := stream(40)
			// Shorter, longer and the same size as the stream the reading
			// read, so neither its place past the new end, nor the file's
			// identity, nor its size alone tells.
			for name, c := range map[string]struct {
				after   string
				replace func(b *sandbox.FakeSandbox, path, after string)
			}{
				"another file, shorter": {stream(7), func(b *sandbox.FakeSandbox, path, after string) {
					b.Put(path, after)
				}},
				"another file, longer": {stream(80), func(b *sandbox.FakeSandbox, path, after string) {
					b.Put(path, after)
				}},
				"written over in place, shorter": {stream(7), func(b *sandbox.FakeSandbox, path, after string) {
					b.TruncateInPlace(path, 0)
					b.AppendInPlace(path, []byte(after))
				}},
				"written over in place, the same size": {strings.ReplaceAll(before, "1", "2"),
					func(b *sandbox.FakeSandbox, path, after string) { b.RewriteInPlace(path, []byte(after)) }},
			} {
				runner, b := reportedRun(t, h, c.after)
				want, _ := collectedFrom(t, runner, b, nil)
				runner, b = reportedRun(t, h, before)
				out := h.Output(executor.PathsFor(b))
				reading := runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1))
				if err := reading.Advance(t.Context(), b, false); err != nil {
					t.Fatalf("%s: Advance: %v", name, err)
				}
				c.replace(b, out.Stdout, c.after)
				if got, _ := collectedFrom(t, runner, b, reading); !reflect.DeepEqual(got, want) {
					t.Errorf("%s: collected\n%+v\nwant, from the new stream's first byte,\n%+v", name, got, want)
				}
			}
		})
	}
}
