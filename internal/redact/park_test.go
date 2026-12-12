package redact_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/crewlet/crewlet/internal/redact"
)

// readParking is text written to a live stream holding h in pieces of 1 to
// most bytes drawn from r, flushed after each write where flush says, and,
// where sets is not nil, resumed with one of them before each write and
// parked after it, Close resumed too.
func readParking(text string, h int, r *rand.Rand, most int, flush func() bool, sets *redact.StageBuffers) liveRun {
	var run liveRun
	var out bytes.Buffer
	s := redact.NewStreamHolding(&out, h, true)
	redact.CountEarly(s, &run.early)
	resume := func() {
		if sets != nil {
			set, err := sets.Take(context.Background())
			if err != nil {
				panic(err)
			}
			s.Resume(set)
		}
	}
	for at := 0; at < len(text); {
		n := min(len(text)-at, 1+r.IntN(most))
		resume()
		_, _ = s.Write([]byte(text[at : at+n]))
		at += n
		if flush() {
			final, _, _ := s.Flush()
			run.flushes = append(run.flushes, [2]int64{int64(out.Len()), final})
		}
		if sets != nil {
			s.Park()
		}
	}
	resume()
	run.err = s.Close()
	final, _, _ := s.Flush()
	run.flushes = append(run.flushes, [2]int64{int64(out.Len()), final})
	run.out = out.String()
	return run
}

// A PARKED STREAM WRITES WHAT ONE NEVER PARKED DOES: over [parkedTexts] (keys
// and values cut across writes, claims waiting on their lag, long lines that
// trail, and a layout a stream refuses, [redact.ErrDecidedEarly]), cut at
// random into pieces of up to 96 KiB (and of up to 8 KiB, up to 512 KiB of
// text) and flushed at random, a live stream resumed with a set of stage
// buffers before each write and parked after it writes the same bytes,
// answers the same flushes, decides as many windows early and closes with the
// same answer as one that owns its buffers, cut and flushed alike.
//
// Mutation: park a stage's input a byte short ([feed.park]), or lend it a set
// without copying what it holds ([feed.lend]), and a text is written
// otherwise.
func TestAParkedStreamWritesWhatOneNeverParkedDoes(t *testing.T) {
	t.Parallel()
	texts, picked := parkedTexts(rand.New(rand.NewPCG(1569, 1))), 0
	for _, tx := range texts {
		if tx.flushedOnly || strings.HasPrefix(tx.name, "hold shape ") || strings.HasPrefix(tx.name, "the keys of ") {
			picked++
		}
	}
	if picked != 4 {
		t.Fatalf("the premise: two hold shapes, one key's wrappings and one layout picked, not %d texts", picked)
	}
	for i, tx := range texts {
		t.Run(tx.name, func(t *testing.T) {
			t.Parallel()
			for _, most := range []int{8 << 10, 96 << 10} {
				if most < 64<<10 && len(tx.text) > 512<<10 {
					continue
				}
				read := func(sets *redact.StageBuffers) liveRun {
					r, odds := rand.New(rand.NewPCG(1569, uint64(i))), rand.New(rand.NewPCG(1569, uint64(i)+1<<32))
					return readParking(tx.text, tx.hold, r, most, func() bool { return odds.IntN(2) == 0 }, sets)
				}
				owned, parked := read(nil), read(redact.NewStageBuffers(1))
				switch {
				case parked.out != owned.out:
					t.Fatalf("pieces of up to %d bytes: parked, the stream wrote otherwise: %s", most, parted(parked.out, owned.out))
				case !sameAnswer(parked.err, owned.err):
					t.Fatalf("pieces of up to %d bytes: parked, Close answered %v; never parked, %v", most, parked.err, owned.err)
				case parked.early != owned.early:
					t.Fatalf("pieces of up to %d bytes: parked, the keys' stage decided %d windows early; never parked, %d", most, parked.early, owned.early)
				case len(parked.flushes) != len(owned.flushes):
					t.Fatalf("pieces of up to %d bytes: parked, %d flushes; never parked, %d", most, len(parked.flushes), len(owned.flushes))
				}
				for k, f := range parked.flushes {
					if f != owned.flushes[k] {
						t.Fatalf("pieces of up to %d bytes: flush %d answered (written, final) %v parked, %v never parked", most, k, f, owned.flushes[k])
					}
				}
			}
		})
	}
}

// parkedTexts is one text of each kind [liveTexts] draws for a parked stream
// to write: every transcript, long line, early and staged text, a hold shape a
// stream refuses and one it never does, one key's wrappings and one refusing
// layout. The others of a kind hand a set of stage buffers nothing these do
// not, and writing all of them twice made this the package's slowest test.
func parkedTexts(r *rand.Rand) []liveText {
	var texts []liveText
	layout := false
	for _, tx := range liveTexts(r) {
		switch {
		case strings.HasPrefix(tx.name, "hold shape "):
			if tx.name != "hold shape a1" && tx.name != "hold shape a5" {
				continue
			}
		case strings.HasPrefix(tx.name, "the keys of "):
			if tx.name != "the keys of EC, SEC 1 in every wrapping" {
				continue
			}
		case tx.flushedOnly:
			if layout {
				continue
			}
			layout = true
		}
		texts = append(texts, tx)
	}
	return texts
}

// sameAnswer reports whether a and b are the same answer: both nil, or both
// saying the same.
func sameAnswer(a, b error) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Error() == b.Error() && errors.Is(a, redact.ErrDecidedEarly) == errors.Is(b, redact.ErrDecidedEarly)
}

// THE FREE LIST LENDS NO MORE THAN ITS n SETS: n takes are each a set of their
// own; a take past them, its context ended, answers the context's error rather
// than make a set; one under a live context waits until a stream parked with a
// set gives it back, and then takes that one; and however many advances take
// and give back, no set but the n is ever handed out.
//
// Mutation: make a set where none is free ([StageBuffers.Take]), or list one
// more than n ([NewStageBuffers]), and a take past n is answered with a set.
func TestTheFreeListLendsNoMoreThanItsSets(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const n = 2
		sets := redact.NewStageBuffers(n)
		seen := map[*redact.StageSet]bool{}
		var held []*redact.StageSet
		for range n {
			set, err := sets.Take(t.Context())
			if err != nil || seen[set] {
				t.Fatalf("a take within the %d sets answered %p, %v: want a set of its own", n, set, err)
			}
			seen[set] = true
			held = append(held, set)
		}
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		if set, err := sets.Take(ended); set != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("a take past the %d sets, its context ended, answered %p, %v: want no set and the context's error", n, set, err)
		}
		got := make(chan *redact.StageSet, 1)
		go func() {
			set, err := sets.Take(t.Context())
			if err != nil {
				t.Errorf("a waiting take answered %v", err)
			}
			got <- set
		}()
		synctest.Wait()
		select {
		case set := <-got:
			t.Fatalf("a take past the %d sets was answered %p while every set was taken", n, set)
		default:
		}
		s := redact.NewLiveStream(io.Discard)
		s.Resume(held[0])
		s.Park()
		synctest.Wait()
		if set := <-got; set != held[0] {
			t.Fatalf("a waiting take was answered %p, not the set the stream gave back, %p", set, held[0])
		}
		s.Resume(held[0])
		s.Park()
		s.Resume(held[1])
		s.Park()
		for range 8 * n {
			set, err := sets.Take(t.Context())
			if err != nil || !seen[set] {
				t.Fatalf("an advance took %p, %v: want one of the %d sets", set, err, n)
			}
			s.Resume(set)
			_, _ = s.Write([]byte("the build passed\n"))
			s.Park()
		}
	})
}

// TAKES ARE SERVED IN THE ORDER THEY CAME: with the one set of a list of one
// taken, three takes that wait in turn are each handed the set, as the one
// before gives it back, first come first, so no stream's advances starve
// behind another's.
//
// Mutation: hand a set given back to the latest waiting take
// ([StageBuffers.give]), and the third take is served second.
func TestTakesAreServedInTheOrderTheyCame(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		sets := redact.NewStageBuffers(1)
		set, err := sets.Take(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		served := make(chan int, 3)
		for i := range 3 {
			go func() {
				set, err := sets.Take(t.Context())
				if err != nil {
					t.Errorf("take %d answered %v", i, err)
					return
				}
				served <- i
				s := redact.NewLiveStream(io.Discard)
				s.Resume(set)
				s.Park()
			}()
			synctest.Wait()
		}
		s := redact.NewLiveStream(io.Discard)
		s.Resume(set)
		s.Park()
		for want := range 3 {
			if got := <-served; got != want {
				t.Fatalf("take %d was served where take %d came: want the order they came", got, want)
			}
		}
	})
}

// A TAKE OF THE FIRST LINE IS SERVED BEFORE EVERY ORDINARY TAKE WAITING, and
// the takes of each line in the order they came: with the one set taken, two
// ordinary takes and then two first takes wait, and the set given back goes to
// the first takes in turn, then the ordinary ones in turn.
//
// Mutations, each red: serve the two lines as one queue; serve the first line
// latest first.
func TestAFirstTakeIsServedBeforeEveryOrdinaryTakeWaiting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		sets := redact.NewStageBuffers(1)
		set, err := sets.Take(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		served := make(chan string, 4)
		for _, name := range []string{"ordinary 1", "ordinary 2", "first 1", "first 2"} {
			take := sets.Take
			if strings.HasPrefix(name, "first") {
				take = sets.TakeFirst
			}
			go func() {
				set, err := take(t.Context())
				if err != nil {
					t.Errorf("%s answered %v", name, err)
					return
				}
				served <- name
				s := redact.NewLiveStream(io.Discard)
				s.Resume(set)
				s.Park()
			}()
			synctest.Wait()
		}
		s := redact.NewLiveStream(io.Discard)
		s.Resume(set)
		s.Park()
		for _, want := range []string{"first 1", "first 2", "ordinary 1", "ordinary 2"} {
			if got := <-served; got != want {
				t.Fatalf("%s was served where %s was due: want the first line, then the ordinary one, each "+
					"in the order it came", got, want)
			}
		}
	})
}

// AN ADVANCE THROUGH A WARM SET ALLOCATES NO STAGE BUFFER: a live stream
// written 64 KiB at a time, each write resumed with the free list's one set,
// flushed and parked, allocates its stages' buffers in its first advances and
// none in the next sixteen, a transcript's every shape but a key's block in
// them; what each advance allocates is the parked copy of what the stream
// holds and its own work. Not parallel: the heap profile is the process's
// ([outsideRegexp]).
//
// Mutation: let go of a stage's buffer from the set as it parks
// ([feed.park]), or allocate one at every lend ([feed.lend]), and an advance
// allocates every stage's buffer again.
func TestAnAdvanceThroughAWarmSetAllocatesNoStageBuffer(t *testing.T) {
	rate := runtime.MemProfileRate
	runtime.MemProfileRate = 1
	defer func() { runtime.MemProfileRate = rate }()
	sets := redact.NewStageBuffers(1)
	s := redact.NewLiveStream(io.Discard)
	text := []byte(liveTranscript(rand.New(rand.NewPCG(1569, 3)), 24*64<<10))
	advance := func(at int) {
		set, err := sets.Take(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		s.Resume(set)
		_, _ = s.Write(text[at*64<<10 : (at+1)*64<<10])
		_, _, _ = s.Flush()
		s.Park()
	}
	for at := range 8 {
		advance(at)
	}
	_, by := outsideRegexp(func() {
		for at := 8; at < 24; at++ {
			advance(at)
		}
	})
	for _, fn := range []string{"(*feed).reserve", "(*feed).lend", "(*pipeline).lend"} {
		if n := by["github.com/crewlet/crewlet/internal/redact."+fn]; n > 0 {
			t.Errorf("sixteen advances through a warm set allocated %d KiB in %s", n>>10, fn)
		}
	}
	if n := by["github.com/crewlet/crewlet/internal/redact.clipped"]; n == 0 {
		t.Errorf("sixteen advances allocated nothing in clipped: the stream parked no copy of what it holds")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// liveTranscript is a Claude Code-like transcript of about size bytes drawn
// from r: its events as JSON lines, tool calls, their output and a file read,
// with a credential in about one line of fifty and no key's block.
func liveTranscript(r *rand.Rand, size int) string {
	plain := []string{
		`{"type":"assistant","message":{"content":[{"type":"text","text":"Running the store's tests before the change."}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"go test ./internal/store/ -run TestPlan -count=1"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","content":"ok  \tgithub.com/example/app/internal/store\t0.412s\n"}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","content":"     1\u2192package store\n     2\u2192\n     3\u2192import \"context\"\n     4\u2192\n     5\u2192// Open opens the store at path.\n"}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"The plan walks the index on (seat, at), so the query is bounded; next I will read the migration."}]}}`,
	}
	secret := []string{
		`{"type":"user","message":{"content":[{"type":"tool_result","content":"export GITHUB_TOKEN=ghp_` + strings.Repeat("aB3dE5", 6) + `\n"}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","content":"ANTHROPIC_API_KEY=sk-ant-api03-` + strings.Repeat("xY9_", 20) + `\n"}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"The config sets password: hunter2secretvalue9 for the test database."}]}}`,
	}
	var b strings.Builder
	for b.Len() < size {
		if r.IntN(50) == 0 {
			b.WriteString(secret[r.IntN(len(secret))])
		} else {
			b.WriteString(plain[r.IntN(len(plain))])
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// markersEndToEnd is about size bytes a stream holds the most entries for, as
// a text of markers end to end: JSON Web Tokens every 25 bytes, passwords'
// keys and values every six (`pwd:a` and a break, the densest claims) and
// keys' blocks, a third of the text each.
func markersEndToEnd(size int) string {
	block := "-----BEGIN PRIVATE KEY-----\n" + keyLine + "\n-----END PRIVATE KEY-----\n"
	third := size / 3
	return strings.Repeat("eyJaaaaaaaa.eyJaaaaaaaa.!", third/25) + strings.Repeat("pwd:a\n", third/6) +
		strings.Repeat(block, third/len(block))
}

// advanceParked writes text to s 64 KiB at a time, each write resumed with a
// set taken from sets, flushed and parked.
func advanceParked(t *testing.T, s *redact.Stream, sets *redact.StageBuffers, text []byte) {
	t.Helper()
	for at := 0; at < len(text); at += 64 << 10 {
		set, err := sets.Take(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		s.Resume(set)
		_, _ = s.Write(text[at:min(len(text), at+64<<10)])
		if _, _, err := s.Flush(); err != nil {
			t.Fatalf("after %d bytes the stream answered %v", at, err)
		}
		s.Park()
	}
}

// liveHeap is the heap a forced collection leaves.
func liveHeap() int64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

// A PARKED STREAM RETAINS WHAT IT REPORTS: the heap a forced collection leaves
// with a parked live stream alive, past the heap before it was made, is what
// [redact.Stream.Retained] reports, within 16 KiB and a 128th (the runtime's
// rounding of its small objects), over a transcript of 1 MiB, 512 KiB of
// markers end to end, and a key's BEGIN before 256 KiB of password's keys or of
// every keyed rule's shortest text ([redact.ClaimsHeavy]), whose claims the
// keys' stage waits on; its set, filled by a stream before it, is the free
// list's. Not parallel: the heap is the process's.
//
// Mutation: leave the stages' inputs, or the claims' words, out of
// [redact.Stream.Retained], or keep a stage's buffer as it parks
// ([feed.park]), and the heap and the report part.
func TestAParkedStreamRetainsWhatItReports(t *testing.T) {
	r := rand.New(rand.NewPCG(1569, 5))
	for _, c := range []struct {
		name string
		text []byte
	}{
		{"a transcript of 1 MiB", []byte(liveTranscript(r, 1<<20))},
		{"512 KiB of markers end to end", []byte(markersEndToEnd(512 << 10))},
		{"a key's BEGIN, then 256 KiB of password's keys",
			[]byte("-----BEGIN PRIVATE KEY-----\n" + strings.Repeat("pwd:a\n", 256<<10/6))},
		{"a key's armour, then 256 KiB of every keyed rule's shortest text",
			[]byte(redact.ClaimsHeavy(t, 256<<10))},
	} {
		sets := redact.NewStageBuffers(1)
		advanceParked(t, redact.NewLiveStream(io.Discard), sets, c.text)
		before := liveHeap()
		s := redact.NewLiveStream(io.Discard)
		advanceParked(t, s, sets, c.text)
		got := liveHeap() - before
		want := int64(s.Retained())
		if slack := 16<<10 + want/128; got > want+slack || got < want-slack {
			t.Errorf("%s: a parked stream left %d KiB of heap and reports %d KiB retained, more than %d KiB apart",
				c.name, got>>10, want>>10, slack>>10)
		}
		t.Logf("%s: parked, the heap held %d KiB, Retained %d KiB; a set is %d KiB at most", c.name, got>>10,
			want>>10, redact.StageSetBytes()>>10)
		runtime.KeepAlive(s)
		runtime.KeepAlive(sets)
	}
}

// fillsASet is a text that fills a set: a key's BEGIN and a token run past
// the claims' hold after it, which the keys' stage waits on with its hold,
// then 256 KiB of markers end to end ([markersEndToEnd]).
func fillsASet() string {
	return "-----BEGIN PRIVATE KEY-----\nghp_" + strings.Repeat("a", redact.HoldBytes()+(64<<10)) + "\n" +
		markersEndToEnd(256<<10)
}

// ADVANCES AT ONCE HOLD NO MORE THAN THEIR SETS: four live streams advancing
// at once over [fillsASet], 64 KiB a write, each resumed with one of four
// sets, hold, past the heap before them and past what each keeps once parked
// ([redact.Stream.Retained], what its reading is charged), no more than four
// sets at [redact.StageSetBytes], what a node's memory keeps for its live
// readings' reads. Measured at the last write of each, every stream holding
// its set, as the heap a forced collection leaves. Not parallel: the heap is
// the process's.
//
// Mutation: count a set without the keys' stage's hold ([StageSetBytes]),
// and the four advances hold more than it.
func TestAdvancesAtOnceHoldNoMoreThanTheirSets(t *testing.T) {
	const n = 4
	text := []byte(fillsASet())
	last := (len(text) - 1) / (64 << 10)
	before := liveHeap()
	sets := redact.NewStageBuffers(n)
	streams := make([]*redact.Stream, n)
	ready, release := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		streams[i] = redact.NewLiveStream(io.Discard)
		wg.Go(func() {
			s := streams[i]
			for at := 0; at <= last; at++ {
				set, err := sets.Take(context.Background())
				if err != nil {
					t.Error(err)
					return
				}
				s.Resume(set)
				_, _ = s.Write(text[at*64<<10 : min(len(text), (at+1)*64<<10)])
				if _, _, err := s.Flush(); err != nil {
					t.Errorf("stream %d after %d writes: %v", i, at, err)
				}
				if at == last {
					ready <- struct{}{}
					<-release
				}
				s.Park()
			}
		})
	}
	for range n {
		<-ready
	}
	during := liveHeap() - before
	close(release)
	wg.Wait()
	kept := int64(0)
	for _, s := range streams {
		kept += int64(s.Retained())
	}
	bound := int64(n * redact.StageSetBytes())
	if during-kept > bound {
		t.Errorf("%d advances at once held %d KiB past the %d KiB their streams keep parked, more than %d sets' %d KiB",
			n, (during-kept)>>10, kept>>10, n, bound>>10)
	}
	t.Logf("%d advances at once: the heap held %d KiB, %d KiB past what their streams keep parked (%d KiB); %d sets are %d KiB at most",
		n, during>>10, (during-kept)>>10, kept>>10, n, bound>>10)
	runtime.KeepAlive(sets)
}

// BenchmarkALiveStreamsWrite is a live stream's 64 KiB write and flush, its
// own buffers kept (owned) or resumed with a warm set and parked after
// (parked), over a Claude Code-like transcript and over markers end to end,
// read on cyclically. It reports what the stream keeps between writes, as it
// reports (retained-B) and as the heap a forced collection leaves with it
// alive past the heap before it (held-B).
func BenchmarkALiveStreamsWrite(b *testing.B) {
	r := rand.New(rand.NewPCG(1569, 6))
	for _, c := range []struct {
		name string
		text []byte
	}{
		{"transcript", []byte(liveTranscript(r, 4<<20))},
		{"markers", []byte(markersEndToEnd(2 << 20))},
	} {
		for _, parked := range []bool{false, true} {
			name := c.name + "/owned"
			if parked {
				name = c.name + "/parked"
			}
			b.Run(name, func(b *testing.B) {
				sets := redact.NewStageBuffers(1)
				pieces := (len(c.text) + 64<<10 - 1) / (64 << 10)
				write := func(s *redact.Stream, i int) {
					if parked {
						set, err := sets.Take(b.Context())
						if err != nil {
							b.Fatal(err)
						}
						s.Resume(set)
					}
					at := i % pieces * 64 << 10
					_, _ = s.Write(c.text[at:min(len(c.text), at+64<<10)])
					if _, _, err := s.Flush(); err != nil {
						b.Fatal(err)
					}
					if parked {
						s.Park()
					}
				}
				warm := redact.NewLiveStream(io.Discard)
				for i := range pieces {
					write(warm, i)
				}
				before := liveHeap()
				s := redact.NewLiveStream(io.Discard)
				i := 0
				for b.Loop() {
					write(s, i)
					i++
				}
				b.StopTimer()
				held := liveHeap() - before
				b.ReportMetric(float64(s.Retained()), "retained-B")
				b.ReportMetric(float64(held), "held-B")
				runtime.KeepAlive(s)
				runtime.KeepAlive(sets)
			})
		}
	}
}
