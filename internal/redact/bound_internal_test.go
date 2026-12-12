package redact

import (
	"bytes"
	"fmt"
	"io"
	"runtime"
	"strings"
	"testing"
)

// A KEYS' STAGE HOLDS A FULL LEAD AND DECIDES IT AT ITS END: its claims lie in
// what it holds of the text and at most [MaxReach] before it ([claimsBound]).
// Its text never passes keysBytes and the hold: [feed.reserve] refuses a byte
// past its bound, as [ErrStageBound], and Close hands it only the carried
// piece, through the same feed, before [keyStage.close], which only steps. So
// the bound counts no stage's step more, which would hold, counting what no
// text reaches. Built so, a claim every five bytes, or with a seam every six,
// in each source, the stage holds every one within the index's term, and
// Close and a flush's decideHeld decide it all.
//
// Mutation: count the bound a hold, a stage's step or [MaxReach] short; let
// [feed.reserve] take a stage's step more.
func TestAKeysStageHoldsAFullLeadAndDecidesItAtTheEnd(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		span  int
		seams bool
		end   string
	}{{5, false, "Close"}, {6, true, "Close"}, {6, true, "decideHeld"}} {
		name := fmt.Sprintf("a claim every %d bytes, seams %v, then %s", c.span, c.seams, c.end)
		k, out, handed := fullLead(c.span, c.seams)
		if k.missed != nil || k.added != handed {
			t.Fatalf("%s: the stage took %d of %d claims and stopped with %v", name, k.added, handed, k.missed)
		}
		if held, term := indexBytes(k), claimsIndexBytes(claimsCap()); held > term {
			t.Errorf("%s: the index takes %d bytes, past its term of %d", name, held, term)
		}
		most := keysBytes + holdBytes()
		if !refusesAByte(&k.in) || k.in.held() > most {
			t.Errorf("%s: the input holds %d bytes and took one more, past keysBytes and the hold, %d",
				name, k.in.held(), most)
		}
		lead := k.arrived - k.floor
		if c.end == "Close" {
			k.close()
		} else {
			k.decideHeld()
		}
		if k.in.held() > most {
			t.Errorf("%s: the input held %d bytes after deciding, past %d", name, k.in.held(), most)
		}
		if k.missed != nil || out.n != int64(lead) {
			t.Errorf("%s: wrote %d of the lead's %d bytes and stopped with %v", name, out.n, lead, k.missed)
		}
	}
}

// fullLead is a keys' stage at the most its bound counts, a claim every span
// bytes, each with a seam where seams: a word whose value reaches past the
// floor keeps [MaxReach] of claims below it, and past the floor the stage's
// input is at its bound with claims over all of it, alternately in each
// source, open and ended. It answers how many claims it was handed.
func fullLead(span int, seams bool) (*keyStage, *endSink, int) {
	k := newPipeline(&endSink{}, true, holdBytes()).keys
	out := &endSink{w: io.Discard}
	k.to = out
	floor := MaxReach
	text := bytes.Repeat([]byte(":pwd=\n"), (floor+k.in.bound)/6+1)
	k.in.add(text[:floor])
	k.in.release(floor)
	k.in.add(text[floor : floor+k.in.bound])
	k.arrived = floor + k.in.bound
	handed := 0
	word := func(src *claimSource, at, end int, open bool) {
		var s [6]int
		if seams {
			s[0] = at + 1
		}
		handed++
		if open {
			src.valued([3]int{at, at + 4, -1}, end, s, [2]int{}, nil)
			src.endWord(-1, end)
			return
		}
		src.valued([3]int{at, at + 4, end}, end, s, [2]int{}, nil)
	}
	first := k.sources[0]
	first.valued([3]int{0, 4, floor + 1}, floor-1, [6]int{1}, [2]int{}, nil)
	handed++
	for at := span; at+span < floor; at += span {
		word(first, at, at+span-1, handed%2 == 1)
	}
	for _, s := range k.sources {
		s.release(floor)
	}
	k.floor, k.pos, k.read = floor, floor, floor
	for at := floor + 2; at+span <= k.arrived; at += span {
		word(k.sources[handed%len(k.sources)], at, at+span-1, handed%2 == 1)
	}
	return k, out, handed
}

// indexBytes is what k's sources' claims take, as [Stream.Retained] counts
// them.
func indexBytes(k *keyStage) int {
	n := 0
	for _, s := range k.sources {
		n += s.list.bytes() + s.runs.bytes()
	}
	return n
}

// refusesAByte reports whether f refuses a byte past what it holds as past
// its bound, the refusal a stream answers as [ErrStageBound].
func refusesAByte(f *feed) (refused bool) {
	defer func() { _, refused = recover().(*pastBound) }()
	f.reserve(1)
	return false
}

// A STREAM DECIDES ITS DENSEST CLAIMS WITHIN THEIR BOUND, through a flush and
// Close: a password's key with a seam every six bytes, a bare one every five,
// and AWS key ids of both kinds in turn, among the heads of armoured keys,
// which have the keys' stage wait on its claims, written to a live stream,
// flushed halfway and closed, are written whole, and the claims' index takes
// no more than its term at the bound ([claimsIndexBytes]). The seamed text is
// 1 MiB, past which its claims outgrow a bound a hold short; the others are
// a quarter of that, to hold the suite's time under the race detector.
//
// Mutation: count the bound a hold short.
func TestAStreamDecidesItsDensestClaimsWithinTheirBound(t *testing.T) {
	t.Parallel()
	for _, sh := range []struct {
		name string
		n    int
		line func(i int) string
	}{
		{"a seamed password's key", 1 << 20, func(int) string { return ":pwd=\n" }},
		{"a bare password's key", 256 << 10, func(int) string { return "pwd=\n" }},
		{"AWS key ids in turn", 256 << 10, func(i int) string { return fmt.Sprintf("%s%016d\n", [2]string{"AKIA", "ASIA"}[i%2], i) }},
	} {
		text := amongKeyHeads(sh.n, sh.line)
		s := NewLiveStream(io.Discard)
		var keys *keyStage
		most := 0
		s.observe = &keyObserver{
			changed: func(c *claimSource, _ int) { keys = c.keys },
			read: func(*claims[int32], int) {
				if keys != nil {
					most = max(most, indexBytes(keys))
				}
			},
		}
		var err error
		for at := 0; at < len(text) && err == nil; at += 32 << 10 {
			_, err = s.Write([]byte(text[at:min(len(text), at+32<<10)]))
			if err == nil && at == len(text)/2&^(32<<10-1) {
				_, _, err = s.Flush()
			}
		}
		if err == nil {
			err = s.Close()
		}
		if err != nil {
			t.Fatalf("%s: the stream answered %v", sh.name, err)
		}
		if term := claimsIndexBytes(claimsCap()); most > term {
			t.Errorf("%s: the claims' index took %d bytes, past its term of %d", sh.name, most, term)
		}
		t.Logf("%s: the claims' index took %d KiB at most, of a term of %d KiB", sh.name, most>>10,
			claimsIndexBytes(claimsCap())>>10)
	}
}

// amongKeyHeads is n bytes of line's lines, the head of an armoured key every
// 64 KiB.
func amongKeyHeads(n int, line func(i int) string) string {
	const head = "-----BEGIN RSA PRIVATE KEY-----\nthe key is kept in the vault, not here\n"
	var b strings.Builder
	for i, next := 0, 0; b.Len() < n; i++ {
		if b.Len() >= next {
			b.WriteString(head)
			next += 64 << 10
		}
		b.WriteString(line(i))
	}
	return b.String()
}

// A PARKED STREAM KEEPS NO MORE CLAIMS THAN THEIR TERM: written in parts,
// flushed and parked after each, over a third more claims than their term, a
// stream keeps its claims, as [Stream.Retained] counts them, within the
// index's term ([claimsIndexBytes]): each chunk goes with its claims. The
// bound is lowered to [claimsPerByte] of the keys' stage's own bytes, which a
// stream that never waits on its claims stays within.
//
// Mutation: let go of a queue's entries and keep their chunks
// ([chunkedQueue.dropTo]).
func TestAParkedStreamKeepsNoMoreClaimsThanTheirTerm(t *testing.T) {
	lowerClaimsCap(t, keysBytes*claimsPerByte)
	term := claimsIndexBytes(claimsCap())
	text := []byte(strings.Repeat(":pwd=\n", term/3/6))
	s := NewLiveStream(io.Discard)
	for at := 0; at < len(text); at += 64 << 10 {
		if _, err := s.Write(text[at:min(len(text), at+64<<10)]); err != nil {
			t.Fatalf("after %d bytes the stream answered %v", at, err)
		}
		if _, _, err := s.Flush(); err != nil {
			t.Fatalf("after %d bytes the flush answered %v", at, err)
		}
		s.Park()
		kept := 0
		if s.p != nil {
			for _, src := range s.p.sources {
				kept += src.list.bytes() + src.runs.bytes()
			}
		}
		if kept > term {
			t.Fatalf("parked after %d bytes, the stream keeps %d bytes of claims, past their term of %d",
				at+64<<10, kept, term)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// A CLAIMS INDEX TAKES ITS TWO SPARE CHUNKS A QUEUE, and its term counts no
// more: every queue of every source holding one entry in each of two chunks,
// the first let go of but for its last, takes within its term
// ([claimsIndexBytes]) at a cap of what they hold, and within less than one
// chunk a queue of it, so neither end's chunk is counted short or twice.
//
// Mutation: count one spare chunk a queue, or three.
func TestAClaimsIndexTakesItsTwoSpareChunksAQueue(t *testing.T) {
	k := &keyStage{}
	held, chunks := 0, 0
	for range claimSources() {
		src := &claimSource{keys: k}
		k.sources = append(k.sources, src)
		l := &src.list
		for _, q := range [][2]int{
			twoEnds(&l.tokens), twoEnds(&l.words), twoEnds(&l.tokenReach), twoEnds(&l.wordReach), twoEnds(&l.near),
			twoEnds(&l.far), twoEnds(&l.also), twoEnds(&l.alsoFar), twoEnds(&l.whole), twoEnds(&src.runs),
		} {
			held, chunks = held+q[0], chunks+q[1]
		}
	}
	got, term := indexBytes(k), claimsIndexBytes(held)
	if spare := chunks / 2; got > term || term-got >= spare {
		t.Errorf("%d sources' queues, each two chunks with an entry in each, take %d bytes, their term %d: more than one chunk a queue, %d, apart, or past it",
			len(k.sources), got, term, spare)
	}
}

// twoEnds fills q to an entry in each of two chunks, the first's last, and
// answers what the two entries take and what the chunks do.
func twoEnds[T, H any](q *chunkedQueue[T, H]) [2]int {
	var v T
	for range claimsChunk + 1 {
		q.add(v)
	}
	q.dropTo(claimsChunk - 1)
	return [2]int{2 * sizeOf[T](), len(q.chunks) * sizeOf[queueChunk[T, H]]()}
}

// A STREAM'S HEAP STAYS WITHIN ITS BOUND THROUGH CLOSE, its claims most of
// it: a password's seamed key every six bytes among armoured keys' heads, the
// densest claims a text makes, which have the keys' stage wait on them, leave
// no more heap past what was live before the stream than [StreamHeldBytes] at
// any write, any MiB of claims and after Close, read as a forced collection
// leaves it. 4 MiB, past which the claims no longer grow. Not parallel: the
// heap is the process's.
//
// Mutation: count the claims without what a word holds beside it
// ([claimList.bytes]).
func TestAStreamsHeapStaysWithinItsBoundThroughClose(t *testing.T) {
	text := amongKeyHeads(4<<20, func(int) string { return ":pwd=\n" })
	before := heapLeft()
	s := NewStream(io.Discard)
	var keys *keyStage
	peak, most, sampled := 0, 0, 0
	sample := func() { peak = max(peak, heapLeft()-before) }
	s.observe = &keyObserver{
		changed: func(c *claimSource, _ int) { keys = c.keys },
		read: func(*claims[int32], int) {
			if keys == nil {
				return
			}
			if most = max(most, indexBytes(keys)); most >= sampled+1<<20 {
				sampled = most
				sample()
			}
		},
	}
	for at := 0; at < len(text); at += 64 << 10 {
		if _, err := s.Write([]byte(text[at:min(len(text), at+64<<10)])); err != nil {
			t.Fatal(err)
		}
		sample()
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	sample()
	if peak > StreamHeldBytes() || 2*most < peak {
		t.Errorf("the stream left %d KiB of heap at most, its claims %d KiB of it; its bound is %d KiB", peak>>10, most>>10, StreamHeldBytes()>>10)
	}
	t.Logf("the stream left %d KiB of heap at most, its claims %d KiB of it; its bound is %d KiB", peak>>10, most>>10, StreamHeldBytes()>>10)
}

// heapLeft is the heap a forced collection leaves.
func heapLeft() int {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int(m.HeapAlloc)
}
