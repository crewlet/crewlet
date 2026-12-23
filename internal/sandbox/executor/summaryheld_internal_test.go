package executor

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// summaryHeldBox is one harness's box whose newest summary is a text given,
// its record padded by pad bytes no reader reads (where its read asks no
// count), so a short summary's file is a long one's size; counts says its read
// asking the count alone walks the same record, the base a summary is
// measured beyond (Grok Build's and Muse Code's read none).
type summaryHeldBox struct {
	name   string
	counts bool
	box    func(t *testing.T, text string, pad int) summaryBox
}

// summaryHeldBoxes is every harness that reads a summary, each box's newest
// summary the text given, written in place of its recorded one.
func summaryHeldBoxes() []summaryHeldBox {
	pad := 0
	in := func(marker string, set func(m map[string]any, text string)) func(t *testing.T, text string,
		lines [][]byte) [][]byte {
		return func(t *testing.T, text string, lines [][]byte) [][]byte {
			i, line := lineWith(t, lines, marker)
			lines[i] = edited(t, line, func(m map[string]any) {
				set(m, text)
				if pad > 0 {
					m["unreadPadding"] = strings.Repeat("p", pad)
				}
			})
			return lines
		}
	}
	under := func(path ...string) func(m map[string]any, text string) {
		return func(m map[string]any, text string) {
			for _, p := range path[:len(path)-1] {
				m = m[p].(map[string]any)
			}
			m[path[len(path)-1]] = text
		}
	}
	lines := func(build func(*testing.T, func([][]byte) [][]byte) summaryBox,
		edit func(*testing.T, string, [][]byte) [][]byte) func(*testing.T, string, int) summaryBox {
		return func(t *testing.T, text string, n int) summaryBox {
			pad = n
			defer func() { pad = 0 }()
			return build(t, func(l [][]byte) [][]byte { return edit(t, text, l) })
		}
	}
	return []summaryHeldBox{
		{"claude code", true, lines(claudeSummaryBox, in(`"isCompactSummary":true`, under("message", "content")))},
		{"codex", true, lines(codexSummaryBox, in(`"type":"compacted"`, under("payload", "message")))},
		{"qwen code", true, lines(qwenSummaryBox, func(t *testing.T, text string, l [][]byte) [][]byte {
			i, line := lineWith(t, l, `"chat_compression"`)
			l[i] = bytes.ReplaceAll(line, []byte("SUMMARY-BY-STUB"), []byte(text))
			return l
		})},
		{"opencode", true, func(t *testing.T, text string, _ int) summaryBox {
			return openCodeSummaryBox(t, func(doc map[string]any) {
				for _, m := range doc["messages"].([]any) {
					if m.(map[string]any)["type"] == "compaction" {
						m.(map[string]any)["summary"] = text
					}
				}
			})
		}},
		{"grok build", false, lines(grokSummaryBox, in(grokSummaryOpen, func(m map[string]any, text string) {
			valueAt(m, "user", "content", 0, "text").(map[string]any)["text"] = grokSummaryOpen + text
		}))},
		{"muse code", false, lines(museSummaryBox, in("context_compaction_installed",
			under("payload", "event", "replacement", "text")))},
		{"copilot", false, lines(copilotSummaryBox, in("session.compaction_complete", under("data", "summaryContent")))},
		{"kimi code", false, lines(func(t *testing.T, edit func([][]byte) [][]byte) summaryBox {
			return kimiSummaryBox(t, "compacted.wire.jsonl", edit)
		}, in("context.apply_compaction", under("summary")))},
		{"hermes agent", false, lines(hermesSummaryBox, in(`"_compressed_summary": 1`, under("r", "content")))},
		{"pi", false, lines(piSummaryBox, in(`"type":"compaction"`, under("summary")))},
	}
}

// summaryWords is n bytes of a summary's words, none white space at its ends
// and none said twice: a box's gzip of a repeated text is one piece, which
// [mostHeldBy] sees nothing within.
func summaryWords(n int) string {
	r, b := rand.New(rand.NewPCG(1, 1)), make([]byte, n)
	for i := range b {
		if b[i] = byte('a' + r.IntN(26)); i%8 == 7 {
			b[i] = ' '
		}
	}
	b[n-1] = '.'
	return string(b)
}

// mostHeldBy is the most heap ask's read may hold at any instant beyond what
// was live before it. The collector is off but for a whole collection at each
// piece the box hands the read, and between two of those the heap only grows:
// its size just before each is the most held since the last, a buffer beside
// the one it grows into among it, and what a read allocates and drops between
// two counts as held.
//
// NEVER WHAT THE COLLECTOR'S OWN CYCLES MARKED, however often it is set to
// run: a read of mebibytes can end before any cycle does, and reads as holding
// nothing. It fails t where the box hands too few pieces to tell.
func mostHeldBy(t testing.TB, ask summaryAsk) uint64 {
	t.Helper()
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	requireNoStrays(t)
	var heap runtime.MemStats
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&heap)
	before, most, pieces := heap.HeapAlloc, uint64(0), 0
	collect := func() {
		runtime.ReadMemStats(&heap)
		most = max(most, heap.HeapAlloc)
		runtime.GC()
	}
	ask.box.Streams = func(_ string, r io.Reader) io.Reader {
		return eachPiece{r, func() {
			pieces++
			collect()
		}}
	}
	defer func() { ask.box.Streams = nil }()
	ask.run(t.Context())
	collect()
	if pieces < summaryReadMaxBytes/lineChunkBytes {
		t.Fatalf("the box handed a read of %d bytes in %d pieces, too few to tell what it holds between them",
			summaryReadMaxBytes, pieces)
	}
	return most - min(most, before)
}

// eachPiece is r, calling before ahead of each piece it hands.
type eachPiece struct {
	r      io.Reader
	before func()
}

func (e eachPiece) Read(p []byte) (int, error) {
	e.before()
	return e.r.Read(p)
}

// asking is b's read within ctx, asking the count where counts and the
// summary where summary.
func (b summaryBox) asking(ctx context.Context, counts, summary bool) sandbox.MainThreadReading {
	return b.h.readMainThread(ctx, b.box, PathsFor(b.box), sandbox.MainThreadAsk{Session: b.session,
		Release: b.release, Count: counts, Summary: summary})
}

// summaryAsk is a box's read asking the count where counts and the summary
// where summary.
type summaryAsk struct {
	summaryBox
	counts, summary bool
}

func (a summaryAsk) run(ctx context.Context) { a.asking(ctx, a.counts, a.summary) }

// growingRead reads a box's file to its end and, asked for a summary, holds a
// buffer of [growingReadBytes] beside one twice its size that it grows into,
// halfway, and neither after.
type growingRead struct{}

const growingReadBytes = 1 << 20

func (growingRead) readMainThread(ctx context.Context, box sandbox.Sandbox, _ Paths,
	ask sandbox.MainThreadAsk) sandbox.MainThreadReading {
	f, err := box.OpenFile(ctx, "record")
	if err != nil {
		return sandbox.MainThreadReading{Summary: summaryUnread(err.Error())}
	}
	defer func() { _ = f.Close() }()
	piece, read := make([]byte, lineChunkBytes), 0
	for err == nil {
		var n int
		n, err = f.Read(piece)
		if was := read; ask.Summary && was < summaryReadMaxBytes/2 && was+n >= summaryReadMaxBytes/2 {
			held := bytes.Repeat(piece[:1], growingReadBytes)
			grown := append(make([]byte, 0, 2*growingReadBytes), held...)
			runtime.KeepAlive(held)
			runtime.KeepAlive(grown)
		}
		read += n
	}
	return sandbox.MainThreadReading{}
}

// THE MOST A READ HOLDS IS SEEN HOWEVER BRIEFLY IT HOLDS IT, on every
// measurement alike: a buffer beside the one it grows into, both let go of
// before the read's next piece, in a read too short for the collector to run
// by itself.
//
// Mutation: read the heap after each collection, or by the collector's own
// cycles: this goes red.
func TestTheMostAReadHoldsIsSeen(t *testing.T) {
	if !measuredApart(t) {
		return
	}
	box := sandbox.NewFakeSandbox("b")
	box.Put("record", strings.Repeat("r", summaryReadMaxBytes))
	b := summaryBox{h: growingRead{}, box: box}
	for range 5 {
		before := mostHeldBy(t, summaryAsk{b, false, false})
		with := mostHeldBy(t, summaryAsk{b, false, true})
		// Within a piece: the two reads' own few allocations differ.
		held, want := int64(with)-int64(before), int64(3*growingReadBytes)
		if held < want-lineChunkBytes || held > want+lineChunkBytes {
			t.Errorf("a read that holds %d bytes at most measures as %d", want, held)
		}
	}
}

// A BOX READ'S SUMMARY IS BUDGETED: each of the ten readers holds a
// summary's words within their share ([summaryBaseBytes]) in the base tier,
// taking no large slot, allocating within the base tier's term for it; and
// past it, to [summaryReadMaxBytes] and a Claude Code summary's line at its
// bound, waits for the slot before it holds more, never past
// [summaryLargeHeldBytes]: beyond the read asking no summary, or one of 64.
//
// Not parallel: it holds the process's large slot, and turns the collector off
// ([mostHeldBy]).
//
// Mutation: drop the share's term from the base tier, or never take the slot
// past the share: a case fails.
func TestABoxReadsSummaryIsBudgeted(t *testing.T) {
	if !measuredApart(t) {
		return
	}
	for _, h := range summaryHeldBoxes() {
		got := h.box(t, summaryWords(64), 0).read(t)
		if !strings.Contains(got.Text, summaryWords(64)) {
			t.Fatalf("%s reads %.40q (%s), want the small summary", h.name, got.Text, got.Unread)
		}
		around := len(got.Text) - 64
		// Hermes Agent counts each word twice toward its claim, its part's and
		// the join's ([hermesSummaryWords]).
		share := summaryBaseBytes - 4<<10
		if h.name == "hermes agent" {
			share /= 2
		}
		for _, c := range []struct {
			name        string
			words, term int
			slot        bool
			held        func(t testing.TB, ask summaryAsk) uint64
		}{
			{" within its share", share - around, baseTierReadBytes - baseTierPassBytes, false, allocatedBy},
			{" past its share", summaryReadMaxBytes - around, summaryLargeHeldBytes, true, mostHeldBy},
		} {
			b := h.box(t, summaryWords(c.words), 0)
			base := summaryAsk{b, true, false}
			if !h.counts {
				base = summaryAsk{h.box(t, summaryWords(64), c.words-64), false, true}
			}
			summaryHeldWithin(t, h.name+c.name, summaryAsk{b, h.counts, true}, base, int64(c.term), c.slot, c.held)
		}
	}
	line := claudeSummaryBox(t, func(l [][]byte) [][]byte {
		i, line := lineWith(t, l, `"isCompactSummary":true`)
		// Each line break is two bytes written, so the line meets its bound.
		l[i] = edited(t, line, func(m map[string]any) {
			m["message"].(map[string]any)["content"] = strings.Repeat("\n", claudeSummaryLineMaxBytes/2-len(line))
		})
		return l
	})
	summaryHeldWithin(t, "a claude code summary's line at its bound", summaryAsk{line, true, true},
		summaryAsk{line, true, false}, summaryLargeHeldBytes, true, mostHeldBy)
}

// allocatedBy is what ask's read allocates beside its pools' churn, the fewest
// bytes of three ([allocationsBesidePools]): what a read allocates for its
// summary bounds what it holds of it, where the box hands its words in too few
// pieces for [mostHeldBy]. Claude Code's walk churns json v2's decoders, 4 KiB
// each, at random.
func allocatedBy(t testing.TB, ask summaryAsk) uint64 {
	return allocationsBesidePools(t, func() { ask.run(t.Context()) })
}

// summaryHeldWithin holds ask, a read of its summary, to term beyond base, as
// held measures it, and to the large slot: taken where slot, which it waits
// for while held elsewhere, its summary unread for that, never as past its
// bound, where the wait ends unmet; and else never. The wait ends itself on the
// case's goroutine ([selfWait]): one of its own could still be exiting when the
// next measurement counts goroutines ([requireNoStrays]).
func summaryHeldWithin(t *testing.T, name string, ask, base summaryAsk, term int64, slot bool,
	held func(t testing.TB, ask summaryAsk) uint64) {
	t.Helper()
	free := holdLargeSlot(t)
	leaving, leave := context.WithCancel(t.Context())
	ctx := &selfWait{Context: leaving, cancel: leave}
	waited := ask.asking(ctx, ask.counts, ask.summary)
	leave()
	free()
	switch {
	case slot && !ctx.waited.Load():
		t.Errorf("%s read to its end with the large slot held elsewhere", name)
	case !slot && ctx.waited.Load():
		t.Errorf("%s waited for the large slot", name)
	}
	if slot && (waited.Summary.Unread == "" || waited.Summary.Unread == errSummaryPast.Error()) {
		t.Errorf("%s reads %.40q (%q) once its wait for the large slot ended unmet, want it unread for that",
			name, waited.Summary.Text, waited.Summary.Unread)
	}
	before := held(t, base)
	with := held(t, ask)
	t.Logf("%s holds %d bytes for its summary", name, with-min(with, before))
	if with > before+uint64(term) {
		t.Errorf("%s holds %d bytes for its summary, past the %d it is counted at", name, with-before, term)
	}
}

// A TRIMMED TEXT'S HELD RUN COUNTS TOWARD ITS CLAIM: white space a summary's
// trim holds ([textTrim]), which it lets go of should the text end there, is
// held all the same, so a run past the share waits for the large slot as
// words do, and is let go of where the wait ends unmet.
//
// Not parallel: it holds the process's large slot.
//
// Mutation: count none of a trim's run: this goes red.
func TestATrimsHeldRunCountsTowardItsClaim(t *testing.T) {
	free := holdLargeSlot(t)
	leaving, leave := context.WithCancel(t.Context())
	ctx := &selfWait{Context: leaving, cancel: leave}
	var large passBudget
	defer large.release()
	trim := textTrim{claim: newSummaryClaim(ctx, &large)}
	var words summaryText
	_, _ = trim.begin(&words, summaryReadMaxBytes).Write([]byte("words" + strings.Repeat(" ", 2*summaryBaseBytes)))
	leave()
	free()
	if !ctx.waited.Load() {
		t.Errorf("a run of %d bytes of white space held took no large slot", 2*summaryBaseBytes)
	}
	if trim.claim.err() == nil || len(trim.run) != 0 {
		t.Errorf("a run whose wait ended unmet is held at %d bytes (%v), want none and the wait's end",
			len(trim.run), trim.claim.err())
	}
}

// A SUMMARY WHOSE WAIT FOR THE LARGE SLOT ENDED UNMET IS UNREAD FOR THAT, never
// as one past its bound: the words past the share were never held, and the
// read says why.
//
// Mutation: read a failed wait's words as past the bound: this goes red.
func TestASummaryWhoseWaitEndedUnmetIsUnreadForIt(t *testing.T) {
	t.Parallel()
	read := summaryRead{claim: &summaryClaim{waited: true, failed: errLargeWait}}
	words := read.newWords()
	_, _ = words.Write([]byte("the work so far."))
	read.taken(words)
	if got := read.reading(); got.Text != "" || !strings.Contains(got.Unread, "large read slot") {
		t.Errorf("a summary whose wait ended unmet reads %q (%q), want it unread for the wait", got.Text, got.Unread)
	}
}

// A CHAIN'S PASS HOLDS ITS SUMMARY WITHIN ITS TERM: a Claude Code collection's
// pass past both its bases, its chain past [collectionBaseRecords] records and
// its summary at [summaryReadMaxBytes], holds beyond the same pass asking
// no summary at most what [chainPassHeldBytes] counts beside the chain, the
// large slot's figure whichever of its holders is the larger.
//
// Not parallel: it holds the process's large slot, and turns the collector off
// ([mostHeldBy]).
//
// Mutation: drop the summary's term from the chain pass's figure: this goes
// red.
func TestAChainsPassHoldsItsSummaryWithinItsTerm(t *testing.T) {
	if !measuredApart(t) {
		return
	}
	words := summaryWords(summaryReadMaxBytes)
	b := claudeSummaryBox(t, func(l [][]byte) [][]byte {
		i, line := lineWith(t, l, `"isCompactSummary":true`)
		l[i] = edited(t, line, func(m map[string]any) { m["message"].(map[string]any)["content"] = words })
		_, record := lineWith(t, l, `"type":"assistant"`)
		parent := ""
		for n := range collectionBaseRecords + 64 {
			id := fmt.Sprintf("5e55100a-0000-4000-8000-%012d", n)
			l = append(l, edited(t, record, func(m map[string]any) {
				m["uuid"] = id
				if parent != "" {
					m["parentUuid"] = parent
				}
			}))
			parent = id
		}
		return l
	})
	if got := b.read(t); got.Text != words {
		t.Fatalf("the pass reads a summary of %d bytes (%s), want its words", len(got.Text), got.Unread)
	}
	summaryHeldWithin(t, "a chain's pass past both its bases", summaryAsk{b, true, true}, summaryAsk{b, true, false},
		chainPassHeldBytes-threadChainHeldBytes, true, mostHeldBy)
}
