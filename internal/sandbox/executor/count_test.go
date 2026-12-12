package executor_test

import (
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// countLineBound is the line bound the live count's cases read at: past a
// fixture's ordinary lines and short of the long one each case builds.
const countLineBound = 4 << 10

// countedStream is h's stream of made requests ([requestStreams]) as a running
// harness writes it, each line ended, with its second line grown past
// [countLineBound] in its middle, so its ends are all a reading keeps of it.
func countedStream(t *testing.T, h executor.Harness, made int) string {
	t.Helper()
	lines := strings.Split(requestStreams[h.Name()](made), "\n")
	if len(lines) < 3 {
		t.Fatalf("%s's stream of %d requests has %d lines; a case needs three", h.Name(), made, len(lines))
	}
	long := lines[1]
	lines[1] = long[:len(long)/2] + strings.Repeat("x", 3*countLineBound) + long[len(long)/2:]
	return strings.Join(lines, "\n") + "\n"
}

// countedOff advances reading for a turn cap's count until it stands at the
// stream's end, and is what it counted.
func countedOff(t *testing.T, reading sandbox.LiveReading, b sandbox.Sandbox) (sandbox.RequestCount, int) {
	t.Helper()
	for reads := 1; ; reads++ {
		if err := reading.Advance(t.Context(), b, true); err != nil {
			t.Fatalf("Advance: %v", err)
		}
		if c := reading.Count(); c.Behind == 0 {
			return c.RequestCount, reads
		}
		if reads > 1<<12 {
			t.Fatalf("the count still stands %d bytes behind after %d reads", reading.Count().Behind, reads)
		}
	}
}

// keptOn reads kept on until it stands at the stream's end, and is what it
// counted.
func keptOn(t *testing.T, kept sandbox.KeptCount, b sandbox.Sandbox) sandbox.RequestCount {
	t.Helper()
	for reads := 1; ; reads++ {
		c, err := kept.Read(t.Context(), b)
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		if c.Behind == 0 {
			return c.RequestCount
		}
		if reads > 1<<12 {
			t.Fatalf("the count still stands %d bytes behind after %d reads", c.Behind, reads)
		}
	}
}

// A LIVE COUNT IS ITS COLLECTION'S COUNT, HOWEVER THE STREAM ARRIVES, OFF THE
// RUN'S READING: for every runner counted off its stream, its reading read for
// the count as the stream grows (split mid-line, and inside a line past the
// bound), stopping on its time, demoted to its count halfway and read on, or
// after a cut and a rewrite, ends on exactly what [executor.Runner.Collect]
// counts of the whole; a demoted count's read takes only what the stream grew.
//
// Mutation: demote a reading to a fresh decoder read from the stream's start,
// read a demoted count from the stream's start each time, keep no partial
// line between a demoted count's reads, read a line past the bound otherwise
// than Collect, or go on across a cut, and a runner's row fails.
func TestALiveCountIsItsCollectionsCountHoweverTheStreamArrives(t *testing.T) {
	t.Parallel()
	const made = 6
	for _, h := range executor.Registered() {
		if executor.RecordCounted(h) || executor.StoreCounted(h) {
			continue // TestALiveRecordCountIsItsCollectionsCountHoweverTheRecordArrives holds it
		}
		t.Run(h.Name(), func(t *testing.T) {
			t.Parallel()
			runner := executor.Bounded(executor.New(h), sandbox.MaxFailureBytes, countLineBound)
			stream := countedStream(t, h, made)
			want, err := executor.CollectedCount(runner, []byte(stream))
			if err != nil {
				t.Fatalf("the collection's count: %v", err)
			}
			if want.Requests < made-1 {
				t.Fatalf("the premise: the collection counts %+v of a stream of %d requests", want, made)
			}
			if streamed, boxed := runner.Count(sandbox.RunHandle{}).Sources(); !streamed {
				t.Fatalf("the runner's live count reads the stream %v and the box %v; want the stream", streamed,
					boxed)
			}
			noise := strings.Repeat(`{"type":"crewlet.noise"}`+"\n", (1<<20)/16)
			follow := func(r *executor.Runner) sandbox.LiveReading {
				return r.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1))
			}

			t.Run("as it grows", func(t *testing.T) {
				b := box(t, runner)
				out := h.Output(paths(b))
				reading := follow(runner)
				for end := 97; end < len(stream); end += 97 {
					grow(t, b, out.Stdout, stream[:end])
					countedOff(t, reading, b)
				}
				grow(t, b, out.Stdout, stream)
				if got, _ := countedOff(t, reading, b); got != want {
					t.Fatalf("read as it grew: %+v; the collection counts %+v", got, want)
				}
			})
			t.Run("on its time", func(t *testing.T) {
				// A MEBIBYTE OF NOISE AFTER THE REQUESTS, read a few batches a
				// read as a backlog is.
				var now time.Time
				stepped := executor.Clocked(executor.Bounded(executor.New(h), sandbox.MaxFailureBytes,
					countLineBound), func() time.Time {
					now = now.Add(time.Second / 4)
					return now
				})
				b := box(t, stepped)
				b.Put(h.Output(paths(b)).Stdout, stream+noise)
				got, reads := countedOff(t, follow(stepped), b)
				if reads < 3 {
					t.Fatalf("the stream took %d reads; the case needs several that stop on time", reads)
				}
				if got != want {
					t.Fatalf("read on its time: %+v; the collection counts %+v", got, want)
				}
			})
			t.Run("demoted halfway", func(t *testing.T) {
				// ON A CLOCK THAT NEVER STOPS A READ: a read stopped on its time
				// opens again where its lines stand and takes its reader's
				// read-ahead twice, which the bytes read here must not count.
				frozen := executor.Clocked(executor.Bounded(executor.New(h), sandbox.MaxFailureBytes,
					countLineBound), func() time.Time { return time.Time{} })
				b := box(t, frozen)
				out := h.Output(paths(b))
				reading := follow(frozen)
				grow(t, b, out.Stdout, stream[:len(stream)/2])
				countedOff(t, reading, b)
				kept := reading.Demote()
				if kept == nil {
					t.Fatal("a reading that began its stream was demoted to no count")
				}
				b.AppendInPlace(out.Stdout, []byte(stream[len(stream)/2:]+noise))
				demoted := b.Delivered()
				if got := keptOn(t, kept, b); got != want {
					t.Fatalf("read on once demoted: %+v; the collection counts %+v", got, want)
				}
				if took := b.Delivered() - demoted; took >= int64(len(stream+noise)) {
					t.Fatalf("the demoted count read %d bytes of the %d-byte stream: it began again from the "+
						"first byte rather than where its reading stood", took, len(stream+noise))
				}
				grew := `{"type":"crewlet.noise","grew":true}` + "\n"
				before := b.Delivered()
				b.AppendInPlace(out.Stdout, []byte(grew))
				keptOn(t, kept, b)
				if took := b.Delivered() - before; took != int64(len(grew)) {
					t.Fatalf("a demoted count's read after the stream grew %d bytes took %d of its %d", len(grew),
						took, len(stream+noise+grew))
				}
			})
			t.Run("cut and written again", func(t *testing.T) {
				b := box(t, runner)
				out := h.Output(paths(b))
				reading := follow(runner)
				grow(t, b, out.Stdout, stream)
				countedOff(t, reading, b)
				kept := follow(runner)
				countedOff(t, kept, b)
				demoted := kept.Demote()
				b.TruncateInPlace(out.Stdout, len(stream)/4)
				countedOff(t, reading, b)
				keptOn(t, demoted, b)
				b.AppendInPlace(out.Stdout, []byte(stream[len(stream)/4:]))
				if got, _ := countedOff(t, reading, b); got != want {
					t.Fatalf("the reading after a cut: %+v; the collection counts %+v", got, want)
				}
				if got := keptOn(t, demoted, b); got != want {
					t.Fatalf("the demoted count after a cut: %+v; the collection counts %+v", got, want)
				}
			})
		})
	}
}
