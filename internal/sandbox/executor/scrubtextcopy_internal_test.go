package executor

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"math"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"testing"
	"weak"
)

// alnumRun is n letters and digits from seed: a run of either base64
// alphabet that a token's rule reads whole.
func alnumRun(seed uint64, n int) string {
	const alnum = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	r := rand.New(rand.NewPCG(seed, 1))
	b := make([]byte, n)
	for i := range b {
		b[i] = alnum[r.IntN(len(alnum))]
	}
	return string(b)
}

// repeatTo is unit(i) for i = 0, 1, … until n bytes, cut at n.
func repeatTo(n int, unit func(i int) string) string {
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		b.WriteString(unit(i))
	}
	return b.String()[:n]
}

var _ = holdsScrubTerm("payloads", "TestARunsCopyIsHeldWithinWhatTheStreamItselfHolds")

// A RUN'S COPY IS HELD WITHIN WHAT THE STREAM ITSELF HOLDS: a unit kept as
// text whose run a stage reads as one match still being read is cut where the
// shape pass had handed it once the copy would pass [textCopyMaxBytes]: what
// was written stays, listed, the rest one [undecidedMarker]. A copy handed back
// pins no chunk. Copies stay within their room at every write, and a class is
// held in the room the JSON way held a string's in: one term, "payloads". The
// tests after it read more runs, one each, which CI deals to shards apart.
//
// Mutation: keep no bound on the copy, cut a run past what the shape pass had
// handed, list no part written, hold a class in a room of its own, or leave a
// chunk handed back in its copy's array.
func TestARunsCopyIsHeldWithinWhatTheStreamItselfHolds(t *testing.T) {
	t.Parallel()
	n := pastTheCopy()
	cutWritten, drained := false, false
	for _, tc := range []copiedRun{
		{"an sk-ant- key", func() string { return "s" + "k-ant-" + alnumRun(7, n-len("sk-ant-")) }, true},
		{"words handed back, then a token to the run's end", func() string {
			return alnumRun(8, 6<<20) + "-" + "gh" + "p_" + alnumRun(9, n+4<<20-6<<20-len("-ghp_"))
		}, true},
		{"random base64url", func() string {
			raw := make([]byte, n/4*3+3)
			rand.NewChaCha8([32]byte{110}).Read(raw)
			return base64.RawURLEncoding.EncodeToString(raw)[:n]
		}, true},
	} {
		written, dropped := tc.heldInItsRoom(t)
		cutWritten, drained = cutWritten || written > 0, drained || dropped > 0
	}
	if !cutWritten || !drained {
		t.Error("no run was cut with part of it written, or no copy handed back a chunk while its run went " +
			"on, so what lists that part, or lets go of that chunk, goes untested")
	}
}

// TOKENS END TO END ARE ONE RUN'S COPY, HELD AS ONE
// ([TestARunsCopyIsHeldWithinWhatTheStreamItselfHolds]). Each shape is a test
// of its own, here and below: together they are minutes of work on one core,
// and CI deals tests, not cases, to shards.
func TestACopyOfTokensEndToEndIsHeldWithinWhatTheStreamItselfHolds(t *testing.T) {
	t.Parallel()
	tokensEndToEnd("GitHub tokens", "gh"+"p_").heldInItsRoom(t)
}

func TestACopyOfSlackTokensEndToEndIsHeldWithinWhatTheStreamItselfHolds(t *testing.T) {
	t.Parallel()
	tokensEndToEnd("Slack tokens", "xo"+"xb-").heldInItsRoom(t)
}

func TestACopyOfDigitalOceanTokensEndToEndIsHeldWithinWhatTheStreamItselfHolds(t *testing.T) {
	t.Parallel()
	copiedRun{"DigitalOcean tokens", func() string {
		return repeatTo(pastTheCopy(), func(int) string { return "do" + "p_v1_" + strings.Repeat("ab12", 1<<18) + "_" })
	}, true}.heldInItsRoom(t)
}

func TestACopyOfSKKeysEndToEndIsHeldWithinWhatTheStreamItselfHolds(t *testing.T) {
	t.Parallel()
	tokensEndToEnd("sk- keys", "s"+"k-").heldInItsRoom(t)
}

// tokensEndToEnd is a run of tokens of a mebibyte each, all begun by head.
func tokensEndToEnd(name, head string) copiedRun {
	return copiedRun{name, func() string {
		return repeatTo(pastTheCopy(), func(i int) string { return head + alnumRun(uint64(i), 1<<20) + "_" })
	}, true}
}

// A RUN NO STAGE STALLS ON IS KEPT WHOLE, HOWEVER LONG
// ([TestARunsCopyIsHeldWithinWhatTheStreamItselfHolds]).
func TestARunNoStageStallsOnIsCopiedWhole(t *testing.T) {
	t.Parallel()
	copiedRun{"standard base64", func() string { return mediaPayload(111, pastTheCopy()) }, false}.heldInItsRoom(t)
}

func TestARunOfAWSKeyIDsIsCopiedWhole(t *testing.T) {
	t.Parallel()
	copiedRun{"AWS key ids every 20 bytes", func() string {
		return repeatTo(pastTheCopy(), func(i int) string { return "AK" + "IA" + strings.ToUpper(alnumRun(uint64(i), 16)) })
	}, false}.heldInItsRoom(t)
}

// pastTheCopy is a run's length 4 MiB past the most a copy holds, in the groups of four that
// base64 comes in: one letter more, and no run is a payload to list.
func pastTheCopy() int { return (int(textCopyMaxBytes()) + 4<<20) &^ 3 }

// copiedRun is a run of a unit kept as text, and whether a stage stalls on it.
type copiedRun struct {
	name  string
	run   func() string
	stall bool
}

// heldInItsRoom scrubs a unit holding the run and holds its copy to its room
// ([TestARunsCopyIsHeldWithinWhatTheStreamItselfHolds]): how many bytes of a
// run cut were written, and how many chunks its copy handed back.
func (tc copiedRun) heldInItsRoom(t *testing.T) (written, dropped int) {
	t.Helper()
	const head = `{"type":"user","cost":NaN,"data":"`
	room, figure := textCopyMaxBytes(), termFigure(t, "payloads", 0, 0)
	run := tc.run()
	if !tc.stall && strings.Contains(run, "-") {
		t.Fatalf("%s: the premise: a run no stage stalls on spells no `-`", tc.name)
	}
	line := []byte(head + run + "\"}\n")
	plan := &mediaPlan{on: true, allowance: math.MaxInt64}
	s := newScrubber(nil).finding(plan)
	var str jsonStringWriter
	var span payloadSpan
	if err := str.begin(&rewriteOut{}, 0); err != nil {
		t.Fatal(err)
	}
	str.finding(&span)
	p := s.payloadText(&str, &span, &plan.room)
	uri := []byte("data:image/png;base64," + mediaPayload(112, 2*mediaMinBytes))
	for at := 0; at < len(uri); at += textWholeBytes {
		if _, err := p.Write(uri[at:min(at+textWholeBytes, len(uri))]); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.Close(); err != nil || cap(plan.room) < textTokenHeldBytes {
		t.Fatalf("the premise: the JSON way held a payload's class in the plan's room (%v, %d)", err,
			cap(plan.room))
	}
	shared := &plan.room[:1][0]
	var out bytes.Buffer
	m := s.mediaText(&out)
	most := int64(0)
	var pins chunkPins
	for at := 0; at < len(line); at += 32 << 10 {
		if _, err := m.Write(line[at:min(at+32<<10, len(line))]); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if pins.see(m.w.tokens); at%(1<<20) < 32<<10 {
			pinned, collections := pins.handedBack(m.w.tokens)
			if pinned > 0 {
				t.Fatalf("%s: %d chunks of a copy handed back are still held after %d collections",
					tc.name, pinned, collections)
			}
			if collections > 1 {
				t.Logf("%s: a chunk handed back outlived %d collections before it went", tc.name,
					collections-1)
			}
		}
		copies := m.w.chunks * copyChunkBytes
		most = max(most, copies)
		if copies > room || int64(max(cap(plan.room), cap(m.held)))+copies > figure {
			t.Fatalf("%s: the copies hold %d bytes beside %d of room, past their %d or the term's %d",
				tc.name, copies, max(cap(plan.room), cap(m.held)), room, figure)
		}
		if len(m.held) > 0 && &m.held[:1][0] != shared {
			t.Fatalf("%s: a token's class is held in room of its own, not the one both ways share", tc.name)
		}
	}
	if err := m.Close(); err != nil {
		t.Fatalf("%s: %v", tc.name, err)
	}
	got := out.String()
	if !tc.stall {
		if got != string(line) || len(plan.found) != 1 || plan.found[0].n != int64(len(run)) {
			t.Errorf("%s: a run no stage stalls on is not kept whole, listed once (%d listed)", tc.name,
				len(plan.found))
		}
		return 0, pins.dropped
	}
	prefix, rest, cut := strings.Cut(strings.TrimPrefix(got, head), undecidedMarker)
	switch {
	case !cut || rest != "\"}\n" || strings.Contains(prefix, "[REDACTED:"):
		t.Errorf("%s: the run is not what was written of it and one marker: %.120q", tc.name, got)
	case prefix != run[:len(prefix)]:
		t.Errorf("%s: what was written of the run is not the run as it came", tc.name)
	case len(prefix) > len(run)-int(room)+3*copyChunkBytes:
		t.Errorf("%s: %d bytes of the run were written, past the %d the shape pass can have handed: the "+
			"marker stands for less than the copy's room", tc.name, len(prefix), len(run)-int(room)+3*copyChunkBytes)
	case most < room-3*copyChunkBytes:
		t.Errorf("%s: the copy held at most %d bytes, so it was cut short of its %d", tc.name, most, room)
	case len(prefix) > 0 && (len(plan.found) != 1 || plan.texts[0].sum != sha256.Sum256([]byte(prefix))):
		t.Errorf("%s: what was written of the run is not listed as its payload", tc.name)
	case len(prefix) == 0 && len(plan.found) != 0:
		t.Errorf("%s: a run of which nothing was written is listed", tc.name)
	}
	t.Logf("%s: %d bytes written of %d, copies at most %d KiB", tc.name, len(prefix), len(run), most>>10)
	return len(prefix), pins.dropped
}

// chunkPins follows, weakly, every chunk a run's copy has held, so a test can
// tell which of them anything still holds.
type chunkPins struct {
	seen    map[weak.Pointer[byte]]struct{}
	dropped int
}

// see notes every chunk tokens' copies hold.
func (p *chunkPins) see(tokens []*mediaToken) {
	if p.seen == nil {
		p.seen = map[weak.Pointer[byte]]struct{}{}
	}
	for _, tok := range tokens {
		for _, c := range tok.copy.chunks {
			p.seen[weak.Make(&c[:1][0])] = struct{}{}
		}
	}
}

// pinCollections is how many collections a chunk handed back must outlive to
// count as held. Go promises no collection clears a weak pointer
// (weak.Pointer): the innermost frame of a goroutine preempted where it stood
// is scanned conservatively (the runtime's scanConservative), so a stale word
// there keeps any object one cycle more, likelier on a loaded parallel run
// (#2479). A chunk anything still references outlives every collection, so
// the further ones end only a false hold. Ten, since a false hold must recur
// at every one, each time a preempted frame holding a stale word into the
// same chunk, and they run only once a check finds a chunk dropped.
const pinCollections = 10

// handedBack is how many chunks seen, held by no copy of tokens, are left after
// pinCollections collections, and how many it took to clear them; dropped
// counts those it found held by none.
func (p *chunkPins) handedBack(tokens []*mediaToken) (pinned, collections int) {
	live := map[weak.Pointer[byte]]struct{}{}
	for _, tok := range tokens {
		for _, c := range tok.copy.chunks {
			live[weak.Make(&c[:1][0])] = struct{}{}
		}
	}
	var held []weak.Pointer[byte]
	for w := range p.seen {
		if _, ok := live[w]; !ok {
			p.dropped++
			held = append(held, w)
			delete(p.seen, w)
		}
	}
	for len(held) > 0 && collections < pinCollections {
		runtime.GC()
		collections++
		held = slices.DeleteFunc(held, func(w weak.Pointer[byte]) bool { return w.Value() == nil })
	}
	return len(held), collections
}

var _ = holdsScrubTerm("runs", "TestATextTokenQueuesNothingBehindARun")

// textQueues writes line, in 32 KiB pieces, to s's scrub of a unit kept as
// text alone, answering the most runs the writer queued and marks the tap did.
func textQueues(t *testing.T, s scrubber, line []byte) (tokens, marks int) {
	t.Helper()
	m := s.mediaText(io.Discard)
	for at := 0; at < len(line); at += 32 << 10 {
		if _, err := m.Write(line[at:min(at+32<<10, len(line))]); err != nil {
			t.Fatal(err)
		}
		tokens, marks = max(tokens, len(m.w.tokens)), max(marks, len(m.tap.marks))
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	return tokens, marks
}

// A TEXT TOKEN QUEUES NOTHING BEHIND A RUN: while a run of a payload's least
// waits for the shape pass to hand back its end, the empty strings after it
// (two bytes a token, four million of them) queue nothing, so the writer holds
// a unit's runs alone, at most [textRunsMost], within the "runs" term.
//
// Mutation: place a token before its class is known, and the queue holds the
// tokens behind the run.
func TestATextTokenQueuesNothingBehindARun(t *testing.T) {
	t.Parallel()
	line := []byte(`{"cost":NaN,"d":"` + mediaPayload(1, mediaMinBytes+8) + `"` + strings.Repeat(`""`, 4<<20) + "}")
	plan := &mediaPlan{on: true, allowance: math.MaxInt64}
	tokens, _ := textQueues(t, newScrubber(nil).finding(plan), line)
	if tokens > 1 || int64(tokens) > textRunsMost(int64(len(line))) || len(plan.found) != 1 {
		t.Errorf("the writer queued %d tokens for a unit of one run (%d listed)", tokens, len(plan.found))
	}
	if textRunsHeldBytes(int64(len(line))) > termFigure(t, "runs", int64(len(line)), 0) {
		t.Error("the runs a unit holds are past the term the scrub counts them in")
	}
}

// A TEXT TOKEN QUEUES NO MARK BEHIND THE VALUE PASS: the value pass holds
// back the last of the text a mebibyte's configured value may begin in, and
// the empty strings it holds (half a million of them) queue no mark, so the
// tap holds three for each run alone.
//
// Mutation: mark a token before its class is known, and the tap holds a mark
// for every token the value pass holds back.
func TestATextTokenQueuesNoMarkBehindTheValuePass(t *testing.T) {
	t.Parallel()
	value := alnumRun(12, 1<<20)
	line := []byte(`{"cost":NaN,"d":"` + mediaPayload(2, mediaMinBytes+8) + `","e":` + strings.Repeat(`""`, 4<<20) +
		"}")
	plan := &mediaPlan{on: true, allowance: math.MaxInt64}
	_, marks := textQueues(t, newScrubber([]string{value}).finding(plan), line)
	if marks > 3 || len(plan.found) != 1 {
		t.Errorf("the tap queued %d marks for a unit of one run (%d listed)", marks, len(plan.found))
	}
}
