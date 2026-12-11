package redact

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"unsafe"
)

// A PARKED STREAM HOLDS NO BUFFER OF ITS SET, AND A WRITE TAKES THEM BACK:
// over a text of every shape a stage carries across its window, written 64
// KiB at a time, each write resumed with the free list's one set, every
// stage reads from the set's buffer for it (the keys' stage from a larger
// one where it outgrew it, waiting on its claims) and the pipeline carries
// in the set's; parked, no stage's input and no carry shares a byte of any
// buffer of the set, and the set is back on the list.
//
// Mutation: park a stage's input as a view of the buffer it read from
// ([feed.park]), or keep the carry ([pipeline.park]), and a parked stream
// holds the set's memory; lend no buffer ([feed.lend]), and a write reads
// from its own.
func TestAParkedStreamHoldsNoBufferOfItsSet(t *testing.T) {
	t.Parallel()
	text := []byte(streamText(rand.New(rand.NewPCG(1569, 4)), 8*wholeBytes))
	sets := NewStageBuffers(1)
	s := NewLiveStream(io.Discard)
	for at := 0; at < len(text); at += 64 << 10 {
		set, err := sets.Take(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		s.Resume(set)
		_, _ = s.Write(text[at:min(len(text), at+64<<10)])
		if s.p != nil {
			for i, f := range s.p.feeds() {
				if !sameArray(f.buf, set.bufs[i]) && (f != &s.p.keys.in || cap(f.buf) <= cap(set.bufs[i])) {
					t.Fatalf("after %d bytes, stage input %d of %d reads from a buffer of %d KiB, not its set's of %d KiB",
						at, i, len(set.bufs), cap(f.buf)>>10, cap(set.bufs[i])>>10)
				}
			}
			if !sameArray(s.p.carry, set.carry) {
				t.Fatalf("after %d bytes, the stream carries in a buffer of its own", at)
			}
		}
		s.Park()
		if len(sets.free) != 1 || len(sets.waiting) != 0 {
			t.Fatalf("after %d bytes, parked, the stream did not give its set back", at)
		}
		if s.p == nil {
			continue
		}
		for i, f := range s.p.feeds() {
			for k, b := range append(slices.Clip(set.bufs), set.carry) {
				if sharesMemory(f.buf, b) {
					t.Fatalf("after %d bytes, parked, stage input %d holds %d bytes of the set's buffer %d", at, i, cap(f.buf), k)
				}
			}
		}
		for k, b := range set.bufs {
			if sharesMemory(s.p.carry, b) || sharesMemory(s.p.carry, set.carry) {
				t.Fatalf("after %d bytes, parked, the stream's carry holds the set's buffer %d", at, k)
			}
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// A SET KEEPS NO BUFFER PAST WHAT IT IS COUNTED AT ([stageSlots], a piece
// for the carry): a stage's input or the carried piece grown past its count,
// however it came to, is dropped as the stream parks, its slot left to be
// filled again, while one grown to its count is kept; so the set never holds
// more than [StageSetBytes]. Each in turn is handed a buffer a page past its
// count, then one at it, and the stream writes on through the set after.
//
// Mutations, each red: keep a stage's buffer, or the carry, past its count
// ([feed.park], [pipeline.park]).
func TestASetKeepsNoBufferPastWhatItIsCountedAt(t *testing.T) {
	t.Parallel()
	slots := stageSlots()
	// Past the length a text is redacted whole below, so its stages are built.
	past := []byte(strings.Repeat("a\n", wholeBytes/2+1))
	for i := range len(slots) + 1 {
		most := pieceBytes // the carry's, past the stages' inputs
		if i < len(slots) {
			most = slots[i]
		}
		for _, over := range []bool{true, false} {
			sets := NewStageBuffers(1)
			set, err := sets.Take(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			s := NewLiveStream(io.Discard)
			s.Resume(set)
			_, _ = s.Write(past)
			if s.p == nil || len(s.p.feeds()) != len(slots) {
				t.Fatalf("the premise: a live stream's stages are the %d its set is counted for", len(slots))
			}
			// THE SEAM: the stage's input, or the carry, moved to a larger
			// buffer, as one outgrowing its slot moves it.
			size := most
			if over {
				size += 8 << 10
			}
			if i < len(slots) {
				f := s.p.feeds()[i]
				grown, held := make([]byte, size), f.end-f.base+f.staged
				copy(grown, f.buf[f.off:f.off+held])
				f.buf, f.off = grown, 0
			} else {
				s.p.carry = append(make([]byte, 0, size), s.p.carry...)
			}
			s.Park()
			kept, got := pages(cap(set.carry)), cap(set.carry)
			for _, b := range set.bufs {
				kept += pages(cap(b))
			}
			if i < len(slots) {
				got = cap(set.bufs[i])
			}
			if got > most || !over && got != most || kept > StageSetBytes() {
				t.Errorf("buffer %d grown to %d bytes, its count %d: the set keeps %d for it and %d in all, "+
					"want none past its count, its count where it grew to it, and %d at most in all", i, size,
					most, got, kept, StageSetBytes())
			}
			set, err = sets.Take(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			s.Resume(set)
			_, _ = s.Write([]byte("b\n"))
			s.Park()
			if err := s.Close(); err != nil {
				t.Errorf("buffer %d grown to %d bytes: the stream wrote on to %v", i, size, err)
			}
		}
	}
}

// ClaimsHeavy is a text of size bytes or a line more that a key's armour
// opens and every keyed rule's shortest text ([ruleTexts]) fills, a line each
// in the table's order, over and over: claims for every claims stage to keep
// while the keys' stage waits on them, read off the table so a new rule is
// read too.
func ClaimsHeavy(t *testing.T, size int) string {
	t.Helper()
	var lines []string
	for _, r := range ruleTexts(t) {
		if r.keyed {
			lines = append(lines, r.text+"\n")
		}
	}
	var b strings.Builder
	b.WriteString(shortestOfRule(t, keyBegin()) + "\n")
	for b.Len() < size {
		for _, line := range lines {
			b.WriteString(line)
		}
	}
	return b.String()
}

// sameArray reports whether a and b begin at the same byte.
func sameArray(a, b []byte) bool {
	return cap(a) > 0 && cap(b) > 0 && unsafe.SliceData(a[:1]) == unsafe.SliceData(b[:1])
}

// sharesMemory reports whether a's and b's backing arrays, to their capacities,
// share a byte.
func sharesMemory(a, b []byte) bool {
	if cap(a) == 0 || cap(b) == 0 {
		return false
	}
	pa, pb := uintptr(unsafe.Pointer(unsafe.SliceData(a[:1]))), uintptr(unsafe.Pointer(unsafe.SliceData(b[:1])))
	return pa < pb+uintptr(cap(b)) && pb < pa+uintptr(cap(a))
}

// A PANIC THROUGH A RESUMED STREAM GOES ON AND ITS SET COMES BACK: a writer
// panicking as the stream writes or closes, with [Stream.Park] deferred
// around both as a live read defers it, lets its own panic go on, never one
// of reading the stages it interrupted; the set is back on the list, and the
// stream answers an error from then on rather than run those stages again,
// resumed with the set, written to and parked again as a later read would.
//
// Mutations, each red: keep the stages past another panic
// ([Stream.contained]); park them inside close, before Close contains it.
func TestAPanicThroughAResumedStreamGoesOnAndItsSetComesBack(t *testing.T) {
	t.Parallel()
	own := errors.New("the writer's own panic")
	text := bytes.Repeat([]byte("the quick brown fox jumps over the lazy dog\n"), 2*wholeBytes/44)
	sets := NewStageBuffers(1)
	set, err := sets.Take(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	s := NewStream(panickingWriter{with: own})
	s.Resume(set)
	got := func() (p any) {
		defer func() { p = recover() }()
		defer s.Park()
		_, _ = s.Write(text)
		_ = s.Close()
		return nil
	}()
	done, cancel := context.WithCancel(t.Context())
	cancel()
	again, back := sets.Take(done)
	_, _, after := s.Flush()
	if e, ok := got.(error); !ok || !errors.Is(e, own) || back != nil || after == nil {
		t.Fatalf("a writer panicking with %v: the stream let %v (%T) go on, its set taken again: %v, "+
			"a flush after it answered %v; want the writer's panic, the set back and an error", own, got,
			got, back, after)
	}
	s.Resume(again)
	_, wrote := s.Write(text)
	s.Park()
	if _, back := sets.Take(done); wrote == nil || back != nil {
		t.Errorf("resumed after the panic: a write answered %v and its set was taken again: %v; want an "+
			"error and the set back", wrote, back)
	}
}

// A STAGE'S INPUT IS NEVER LENT A BUFFER PAST feedMost, as reserve never
// makes one: a stream resumed with a stage whose bound a seam moved past it
// answers [ErrStageBound] from then on, and its set holds nothing for it.
//
// Mutation: make the lent buffer whatever its size ([feed.lend]).
func TestAStageIsNeverLentABufferPastFeedMost(t *testing.T) {
	t.Parallel()
	sets := NewStageBuffers(1)
	set, err := sets.Take(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	s := NewStream(io.Discard)
	if _, err := s.Write([]byte(strings.Repeat("a\n", wholeBytes/2+1))); err != nil || s.p == nil {
		t.Fatalf("the premise: a write past the length redacted whole builds the stages (%v)", err)
	}
	f := s.p.feeds()[0]
	f.bound, f.grow = feedMost+1, 0 // THE SEAM
	s.Resume(set)
	_, _, got := s.Flush()
	if !errors.Is(got, ErrStageBound) || len(set.bufs) > 0 && cap(set.bufs[0]) > feedMost {
		t.Errorf("a stage bound at %d bytes, resumed: the stream answered %v and its set holds %d bytes for "+
			"it; want %v and nothing past %d", feedMost+1, got, cap(set.bufs[0]), ErrStageBound, feedMost)
	}
	s.Park()
}
