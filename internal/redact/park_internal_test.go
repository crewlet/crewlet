package redact

import (
	"io"
	"math/rand/v2"
	"slices"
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
