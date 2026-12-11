package redact

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// builtClaims is the claims over a text as they were read before the keys'
// stage kept an index: every claim copied, and merged ranges built from the
// copy ([claims.build]). The index's answers are held to it.
type builtClaims struct {
	text                  string
	whole, named, endings [][2]int
	passwords             [][12]int
}

// built is tokens and passwords, the claims over text, built as they were
// before the index, taken the blocks read forward ([claims.take]).
func built(text string, tokens [][2]int, passwords [][12]int, taken [][2]int) builtClaims {
	b := builtClaims{text: text, passwords: slices.Clone(passwords)}
	slices.SortFunc(b.passwords, func(x, y [12]int) int { return cmp.Compare(x[0], y[0]) })
	whole, named := slices.Clone(tokens), slices.Clone(tokens)
	for _, p := range b.passwords {
		if p[5] > 0 && p[3] > p[2] {
			b.endings = append(b.endings, [2]int{p[5], p[3]})
		}
		if p[10] > 0 && p[8] > p[7] {
			b.endings = append(b.endings, [2]int{p[10], p[8]})
		}
	}
	slices.SortFunc(b.endings, func(x, y [2]int) int { return cmp.Compare(x[0], y[0]) })
	for _, p := range b.passwords {
		named = append(named, [2]int{p[0], p[1]})
		whole = append(whole, [2]int{p[0], p[1]})
		if p[3] <= p[2] {
			continue
		}
		i, _ := slices.BinarySearchFunc(taken, p[0], func(b [2]int, at int) int {
			if b[1] <= at {
				return -1
			}
			return 1
		})
		if i < len(taken) && taken[i][0] <= p[0] && p[3] > taken[i][1] {
			continue
		}
		whole = append(whole, [2]int{p[2], p[3]})
		if p[8] > p[7] {
			whole = append(whole, [2]int{p[7], p[8]})
		}
	}
	b.whole, b.named = mergeSpans(whole), mergeSpans(named)
	return b
}

// builtOverlaps reports whether any of ranges, in order and apart, takes any
// of [start, end).
func builtOverlaps(ranges [][2]int, start, end int) bool {
	i, _ := slices.BinarySearchFunc(ranges, start, func(r [2]int, at int) int {
		if r[1] <= at {
			return -1
		}
		return 1
	})
	return i < len(ranges) && ranges[i][0] < end
}

// builtWithin is the range of ranges, in order and apart, that at falls
// strictly inside, and whether there is one.
func builtWithin(ranges [][2]int, at int) ([2]int, bool) {
	i, _ := slices.BinarySearchFunc(ranges, at, func(r [2]int, at int) int {
		if r[1] <= at {
			return -1
		}
		return 1
	})
	if i < len(ranges) && ranges[i][0] < at {
		return ranges[i], true
	}
	return [2]int{}, false
}

// endingsOn is the endings that begin on the line from lineS, as
// [claims.endingApart] read them from the endings built.
func (b builtClaims) endingsOn(lineS int) [][2]int {
	i, _ := slices.BinarySearchFunc(b.endings, lineS, func(e [2]int, at int) int { return cmp.Compare(e[0], at) })
	var out [][2]int
	for ; i < len(b.endings); i++ {
		e := b.endings[i]
		if e[0] > len(b.text) || segmentStart(b.text, e[0]) != lineS {
			break
		}
		out = append(out, e)
	}
	return out
}

// claimsIn is the claims over the window text, which begins at lo, copied from
// tokens and words, every claim a keys' stage was handed, as the stage copied
// them for each window before it kept an index: every claim that reaches into
// the window, placed in it, its end one past the window's where it is still
// to come or lies past it, and a value that begins past the window beginning
// at its end.
func claimsIn(text string, lo int, tokens [][2]int, words [][12]int) ([][2]int, [][12]int) {
	hi := lo + len(text)
	clip := func(end int) int {
		if end < 0 || end > hi {
			return hi + 1 - lo
		}
		return end - lo
	}
	var ts [][2]int
	var ps [][12]int
	for _, t := range tokens {
		if (t[1] < 0 || t[1] > lo) && t[0] <= hi {
			ts = append(ts, [2]int{t[0] - lo, clip(t[1])})
		}
	}
	for _, w := range words {
		if (w[3] < 0 || w[3] > lo) && w[0] <= hi {
			start := clip(w[2])
			if w[2] > hi && w[3] != w[2] {
				start = len(text)
			}
			var seams [6]int
			for i, seam := range [6]int{w[4], w[5], w[6], w[9], w[10], w[11]} {
				if seam > lo && seam <= hi {
					seams[i] = seam - lo
				}
			}
			var also [2]int
			if w[8] > lo && w[7] <= hi {
				also = [2]int{max(w[7]-lo, 0), clip(w[8])}
			}
			ps = append(ps, [12]int{w[0] - lo, clip(w[1]), start, clip(w[3]), seams[0], seams[1], seams[2], also[0], also[1], seams[3], seams[4], seams[5]})
		}
	}
	return mergeSpans(ts), ps
}

// heldClaims is every claim k holds, at its place in the text, -1 still to
// come, as its sources would have kept them before the index.
func (k *keyStage) heldClaims() (tokens [][2]int, words [][12]int) {
	abs := func(v int32) int {
		if v == openAt {
			return -1
		}
		return int(v) + k.origin
	}
	for _, s := range k.sources {
		l := &s.list
		for i := l.tokens.gone; i < l.tokens.end; i++ {
			t := l.tokens.at(i)
			tokens = append(tokens, [2]int{abs(t[0]), abs(t[1])})
		}
		for i := l.words.gone; i < l.words.end; i++ {
			var a [12]int
			for j, v := range l.word(i) {
				a[j] = abs(v)
				if j >= 4 && v == openAt {
					a[j] = 0
				}
			}
			words = append(words, a)
		}
	}
	return tokens, words
}

// inOrder reports on t a source of k's that holds a claim beginning before
// the one before it: the index reads each source's claims as a list in the
// order of their starts ([keyStage.view]).
func inOrder(t *testing.T, k *keyStage) {
	t.Helper()
	for i, s := range k.sources {
		l := &s.list
		for j := l.tokens.gone + 1; j < l.tokens.end; j++ {
			if l.tokens.at(j)[0] < l.tokens.at(j - 1)[0] {
				t.Errorf("source %d holds a token beginning before the one before it", i)
			}
		}
		for j := l.words.gone + 1; j < l.words.end; j++ {
			if l.key(j) < l.key(j-1) {
				t.Errorf("source %d holds a word beginning before the one before it", i)
			}
		}
	}
}

// viewed is every password the window text, which begins at lo, reads of
// what k holds, in the order of their keys ([keyStage.view]).
func viewed(k *keyStage, text string, lo int) [][12]int {
	return slices.Collect(k.view(text, lo).keyed(math.MinInt, math.MaxInt))
}

// placesIn is where c and b are asked of: the window's ends, and each place
// the claims built begin or end at, a byte either side, and every place in a
// window of at most 512 bytes, at most most of them drawn from r.
func placesIn(b builtClaims, r *rand.Rand, most int) []int {
	n := len(b.text)
	set := map[int]bool{0: true, n: true}
	add := func(v int) {
		for d := -1; d <= 1; d++ {
			if x := v + d; x >= 0 && x <= n {
				set[x] = true
			}
		}
	}
	for _, s := range slices.Concat(b.whole, b.named, b.endings) {
		add(s[0])
		add(s[1])
	}
	for _, p := range b.passwords {
		for _, v := range p {
			add(v)
		}
	}
	if n <= 512 {
		for x := range n + 1 {
			set[x] = true
		}
	}
	for range 32 {
		set[r.IntN(n+1)] = true
	}
	places := make([]int, 0, len(set))
	for x := range set {
		places = append(places, x)
	}
	slices.Sort(places)
	if len(places) > most {
		r.Shuffle(len(places), func(i, j int) { places[i], places[j] = places[j], places[i] })
		places = places[:most]
		slices.Sort(places)
	}
	return places
}

// sortedTuples is v in order of its whole tuples: the order of two claims
// alike in where their keys begin is none the readers rely on.
func sortedTuples[T [2]int | [12]int](v []T) []T {
	v = slices.Clone(v)
	slices.SortFunc(v, func(x, y T) int {
		for i := range len(x) {
			if c := cmp.Compare(x[i], y[i]); c != 0 {
				return c
			}
		}
		return 0
	})
	return v
}

// agree reports on t each answer of c's at places that the claims built, b,
// answer otherwise: what a rule replaces of and what names a stretch, the
// start of what names it that a place lies strictly inside, the endings on
// its line, and the passwords. It leaves c's footprint as it found it.
func agree[O offset](t *testing.T, what string, c *claims[O], b builtClaims, places []int) bool {
	t.Helper()
	foot, begins := c.footprint, c.begins
	c.footprint, c.begins = nil, nil
	defer func() { c.footprint, c.begins = foot, begins }()
	bad := 0
	fail := func(format string, args ...any) {
		if bad++; bad <= 3 {
			t.Errorf(what+": "+format, args...)
		}
	}
	for i, s := range places {
		for _, e := range places[i:min(len(places), i+12)] {
			if got, want := c.covers(s, e, true), builtOverlaps(b.whole, s, e); got != want {
				fail("what a rule replaces of [%d, %d): %v, built %v", s, e, got, want)
			}
			if got, want := c.covers(s, e, false), builtOverlaps(b.named, s, e); got != want {
				fail("what names [%d, %d): %v, built %v", s, e, got, want)
			}
		}
		got, ok := c.within(s)
		want, wantOK := builtWithin(b.named, s)
		if ok != wantOK || ok && got != want[0] {
			fail("what names %d strictly inside it begins at %d (%v), built %v (%v)", s, got, ok, want, wantOK)
		}
		lineS := segmentStart(c.text, s)
		lineEnd, _ := lineAt(c.text, s)
		if got, want := sortedTuples(c.endingsOn(lineS, lineEnd)), sortedTuples(b.endingsOn(lineS)); !slices.Equal(got, want) {
			fail("the endings on the line from %d: %v, built %v", lineS, got, want)
		}
	}
	if got, want := sortedTuples(slices.Collect(c.keyed(math.MinInt, math.MaxInt))), sortedTuples(b.passwords); !slices.Equal(got, want) {
		fail("the passwords %v, built %v", got, want)
	}
	return bad == 0
}

// agreeIn holds the window text, which begins at lo, to the claims built from
// tokens and words, every claim the stage was handed, at absolute places, and
// taken, the blocks read forward in it: c, the window's view, and the whole
// text's index of the same claims copied ([claims.build]), each having taken
// them.
func agreeIn(t *testing.T, what string, c *claims[int32], lo int, tokens [][2]int, words [][12]int, taken [][2]int, r *rand.Rand, most int) bool {
	t.Helper()
	ts, ps := claimsIn(c.text, lo, tokens, words)
	b := built(c.text, ts, ps, taken)
	places := placesIn(b, r, most)
	whole := &claims[int]{text: c.text, read: true, tokens: ts, passwords: ps}
	whole.build()
	whole.take(taken)
	return agree(t, what+", the window's view", c, b, places) && agree(t, what+", the whole text's index", whole, b, places)
}

// indexText is n bytes of lines, some broken by an escaped break, for claims
// drawn over it to be read on.
func indexText(r *rand.Rand, n int) string {
	var b strings.Builder
	for b.Len() < n {
		switch x := r.IntN(12); {
		case x == 0:
			b.WriteByte('\n')
		case x == 1:
			b.WriteString(`\n`)
		case x < 4:
			b.WriteByte(' ')
		default:
			b.WriteByte('a' + byte(r.IntN(26)))
		}
	}
	return b.String()[:n]
}

// drawnSource is one source's claims, drawn in the order a source hands them:
// each beginning at or past where the one before it began, as a rule reads
// on from where it wrote ([ruleStage.apply]), some overlapping it, some read
// open and ended once the next is due, some with seams or a second range, and
// some ending past what a word's record reaches ([claimWord]).
type drawnSource struct {
	src    *claimSource
	at     int
	open   int // 0 none, 1 a token, 2 a word
	tokens [][2]int
	words  [][12]int
}

// next hands the source's next claim at or past from, its record kept in d.
func (d *drawnSource) next(r *rand.Rand, from int, words bool) {
	d.end(r)
	d.at = max(d.at, from) + r.IntN(24)
	a := d.at
	if !words {
		t := [2]int{a, a + 1 + r.IntN(48)}
		if r.IntN(6) == 0 {
			t[1], d.open = -1, 1
		}
		d.tokens = append(d.tokens, t)
		d.src.token(t)
		return
	}
	sep := a + 1 + r.IntN(8)
	start := sep + r.IntN(4)
	end := start + r.IntN(40)
	seam := func() int {
		if r.IntN(3) == 0 {
			return 0
		}
		return a + r.IntN(end-a+8)
	}
	seams := [6]int{seam(), seam(), seam(), seam(), seam(), seam()}
	var also [2]int
	if r.IntN(3) == 0 {
		also[0] = end + r.IntN(8)
		also[1] = also[0] + 1 + r.IntN(16)
	}
	if r.IntN(32) == 0 {
		// A value past what its key's record reaches ([claimWord]).
		end += wordOpen
	}
	switch r.IntN(8) {
	case 0:
		end, d.open = -1, 2
	case 1:
		sep, start, end, d.open, also, seams = -1, -1, -1, 2, [2]int{}, [6]int{}
	}
	w := [12]int{a, sep, start, end, seams[0], seams[1], seams[2], also[0], also[1], seams[3], seams[4], seams[5]}
	d.words = append(d.words, w)
	d.src.valued([3]int{a, sep, end}, start, seams, also, nil)
}

// end ends the claim the source read open, if any.
func (d *drawnSource) end(r *rand.Rand) {
	switch d.open {
	case 1:
		t := &d.tokens[len(d.tokens)-1]
		t[1] = t[0] + 1 + r.IntN(400)
		d.src.endToken(t[1])
	case 2:
		w := &d.words[len(d.words)-1]
		if w[1] < 0 {
			// A key whose separator was to come ends with its value: the
			// value's start stays to come, as the readers leave it.
			w[1] = w[0] + 1 + r.IntN(8)
			w[3] = w[1]
			d.src.endWord(w[1], w[1])
		} else {
			w[3] = w[2] + r.IntN(400) + r.IntN(2)*r.IntN(2)*wordOpen
			d.src.endWord(-1, w[3])
		}
	}
	d.open = 0
}

// drawIndex drives k, a keys' stage that decides no window early, over text
// whose places begin at origin: sources drawn interleaved, each a lag behind
// or ahead of the window read, some claims handed after a window behind them
// was read, the floor moved to where windows begin or one short of where the
// oldest token held ends, the claims behind it let go, and each window it
// reads handed to read with the blocks it takes and every claim handed so
// far, at its place in the text, -1 still to come.
func drawIndex(r *rand.Rand, k *keyStage, text string, origin int, read func(c *claims[int32], lo int, tokens [][2]int, words [][12]int, taken [][2]int)) {
	n := len(text)
	sources := make([]*drawnSource, 1+r.IntN(4))
	for i := range sources {
		sources[i] = &drawnSource{src: &claimSource{keys: k}, at: max(0, origin-32)}
		k.sources = append(k.sources, sources[i].src)
	}
	window := max(64, n/3)
	for lo := origin; lo < origin+n; lo += 1 + r.IntN(window/2) {
		hi := min(lo+window, origin+n)
		for i, d := range sources {
			to := hi + (i-1)*window/2
			for d.at < to && r.IntN(16) != 0 {
				d.next(r, lo-window/4, i%2 == 1)
			}
		}
		k.floor = max(k.floor, lo-r.IntN(2)*window/8)
		if ts := &sources[0].src.list.tokens; r.IntN(2) == 0 && ts.len() > 0 && ts.at(ts.gone)[1] != openAt {
			k.floor = max(k.floor, min(lo, k.origin+int(ts.at(ts.gone)[1])-1))
		}
		for _, s := range k.sources {
			s.release(k.floor)
		}
		k.rebase()
		view := max(lo, k.floor)
		c := k.view(text[view-origin:hi-origin], view)
		var taken [][2]int
		for at := r.IntN(64); at < hi-view; at += 1 + r.IntN(96) {
			end := min(hi-view, at+1+r.IntN(80))
			taken = append(taken, [2]int{at, end})
			at = end
		}
		c.take(taken)
		var tokens [][2]int
		var words [][12]int
		for _, d := range sources {
			tokens, words = append(tokens, d.tokens...), append(words, d.words...)
		}
		read(c, view, tokens, words, taken)
	}
}

// A KEYS' STAGE'S INDEX READS AS ITS CLAIMS COPIED AND BUILT: each window's
// view ([keyStage.view]) answers every question the keys' reading asks as a
// copy of every claim reaching into the window, built into merged ranges, did
// ([claimsIn], [built]), and so does the whole text's index of that copy
// ([claims.build]): sources interleaved and overlapping, some ahead of the
// window, claims handed late, read open and ended, values a block taken cuts,
// and claims let go of behind the floor ([claimSource.release]).
//
// Mutation: read an end past the window as itself ([claims.end]), a claim
// let go of or past the window ([claims.holds]), a value a block cuts
// ([claims.cut]), or a token ending before the window as reaching into it
// ([claims.within]); or stop before a claim a reach hides ([claims.covers]).
func TestAKeysStagesIndexReadsAsItsClaimsCopiedAndBuilt(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(2511, 1))
	text := indexText(r, 200+r.IntN(1600))
	k := &keyStage{hold: 1 << 40}
	window := 0
	drawIndex(r, k, text, 0, func(c *claims[int32], lo int, tokens [][2]int, words [][12]int, taken [][2]int) {
		window++
		if !agreeIn(t, fmt.Sprintf("window %d at %d", window, lo), c, lo, tokens, words, taken, r, 400) {
			t.FailNow()
		}
	})
}

// A KEYS' STAGE'S INDEX READS CLAIMS PAST 2 GiB WHERE THEY LIE: its places
// count from an origin it moves with the floor ([keyStage.rebase]), so a
// claim past int32 from the text's start reads as one at its start does. The
// draw begins 3 GiB in, the floor moved there before the first claim; no
// byte of the text before it is read.
//
// Mutation: count the index's places from the text's start ([keyStage.place]),
// or never move the origin, and a place past 2 GiB wraps.
func TestAKeysStagesIndexReadsClaimsPastTwoGiBWhereTheyLie(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(2511, 2))
	const far = 3 << 30
	text := indexText(r, 400+r.IntN(800))
	k := &keyStage{hold: 1 << 40, floor: far}
	k.rebase()
	window := 0
	drawIndex(r, k, text, far, func(c *claims[int32], lo int, tokens [][2]int, words [][12]int, taken [][2]int) {
		window++
		if !agreeIn(t, fmt.Sprintf("window %d at %d", window, lo), c, lo, tokens, words, taken, r, 400) {
			t.FailNow()
		}
	})
}

// keyHeadsText is a tool result's string of lines that each set a password
// of 200 bytes, so that one runs past a window's end, the head of an
// armoured key every 16 KiB of it, as JSON writes it, just past the length a
// stream redacts whole ([wholeBytes]).
func keyHeadsText() string {
	const head = "-----BEGIN RSA PRIVATE KEY-----\nthe key is kept in the vault, not here\n"
	line := "pwd=" + strings.Repeat("x", 200) + "\n"
	unit, _ := json.Marshal(head + strings.Repeat(line, (16<<10)/len(line)))
	body := string(unit[1 : len(unit)-1])
	var b strings.Builder
	b.WriteString(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_01","content":"`)
	for b.Len() <= wholeBytes {
		b.WriteString(body)
	}
	b.WriteString(`"}]}}` + "\n")
	return b.String()
}

// streamWindows runs text through a stream, in pieces of 64 KiB, each window
// its keys' stage reads handed to read with the stage, and answers the stage
// and what Close answered.
func streamWindows(text string, read func(k *keyStage, c *claims[int32], lo int)) (*keyStage, error) {
	s := NewStream(io.Discard)
	var k *keyStage
	s.observe = &keyObserver{read: func(c *claims[int32], lo int) {
		k = s.p.keys
		read(k, c, lo)
	}}
	for at := 0; at < len(text); at += 64 << 10 {
		if _, err := s.Write([]byte(text[at:min(len(text), at+64<<10)])); err != nil {
			return k, err
		}
	}
	return k, s.Close()
}

// A STREAM'S WINDOWS READ THE CLAIMS THEIR KEYS' STAGE HOLDS AS COPIED AND
// BUILT: at every window that reads an armour or writes a block, the view
// ([keyStage.view]) and the whole text's index of a copy of the claims over
// it ([claims.build]) answer as the claims copied and built did ([claimsIn],
// [built]), over a string of password keys among the heads of armoured keys
// just past the length a stream redacts whole ([keyHeadsText]).
//
// Mutation: read a claim's end past the window as itself ([claims.end]), or
// read a claim that begins past the window ([claims.holds]).
func TestAStreamsWindowsReadTheClaimsTheirStageHoldsAsCopiedAndBuilt(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(2511, 4))
	windows, failed := 0, false
	_, err := streamWindows(keyHeadsText(), func(k *keyStage, c *claims[int32], lo int) {
		windows++
		inOrder(t, k)
		tokens, words := k.heldClaims()
		if !failed && !agreeIn(t, fmt.Sprintf("the window at %d", lo), c, lo, tokens, words, c.taken, r, 2000) {
			failed = true
		}
	})
	if err != nil {
		t.Fatalf("Close answered %v", err)
	}
	if windows == 0 {
		t.Fatal("no window read the claims, so the test tests nothing")
	}
}

// A KEYS' STAGE WRITES EACH CLAIM ONCE: it holds a claim where it was put
// until the floor passes its end ([claimQueue]), and reads each window where the claims lie
// ([keyStage.view]), so each claim it takes is written once and never copied
// or moved after: over password keys among the heads of armoured keys, and
// where sources interleave and claims come a lag late. The bound is two
// writes a claim; the index makes it one.
//
// Mutation: move the claims as a list grows ([claimQueue.add]), let go of a claim
// before the floor passes its end ([claimSource.release]), or count a claim
// taken twice.
func TestAKeysStageWritesEachClaimOnce(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, k *keyStage) {
		t.Helper()
		switch {
		case k == nil || k.added == 0:
			t.Error("the keys' stage took no claim, so the test tests nothing")
		case k.touched > 2*k.added:
			t.Errorf("%d claims taken were written %d times, past two each", k.added, k.touched)
		case k.touched != k.added:
			t.Errorf("%d claims taken were written %d times", k.added, k.touched)
		}
	}
	t.Run("heads of armoured keys", func(t *testing.T) {
		t.Parallel()
		var kept func()
		k, err := streamWindows(keyHeadsText(), func(k *keyStage, _ *claims[int32], _ int) {
			if kept == nil {
				kept = keptInPlace(t, k)
			}
			kept()
		})
		if err != nil {
			t.Fatalf("Close answered %v", err)
		}
		check(t, k)
	})
	t.Run("interleaved and late", func(t *testing.T) {
		t.Parallel()
		r := rand.New(rand.NewPCG(2511, 3))
		k := &keyStage{hold: 1 << 40}
		var kept func()
		drawIndex(r, k, indexText(r, 4000), 0, func(*claims[int32], int, [][2]int, [][12]int, [][2]int) {
			if kept == nil {
				kept = keptInPlace(t, k)
			}
			kept()
		})
		check(t, k)
	})
}

// heldBy is every claim s holds, by where it lies in memory, with where it
// ends in the text as its source lets go of it ([claimSource.release]), read
// there when asked: a word at the later of its value's end and its second
// range's, and a claim still open at [math.MaxInt].
func heldBy(k *keyStage, s *claimSource) map[any]func() int {
	at := map[any]func() int{}
	end := func(v, also int32) int {
		if v == openAt {
			return math.MaxInt
		}
		return int(max(v, also)) + k.origin
	}
	l := &s.list
	for i := l.tokens.gone; i < l.tokens.end; i++ {
		t := l.tokens.at(i)
		at[t] = func() int { return end(t[1], openAt) }
	}
	for i := l.words.gone; i < l.words.end; i++ {
		w := l.words.at(i)
		if w.side == sideWhole {
			e := sideAt(&l.whole, i, func(e *claimWhole[int32]) uint32 { return e.seq })
			at[w] = func() int { return end(e.w[3], e.w[8]) }
			continue
		}
		at[w] = func() int {
			if w.to[2] == wordOpen {
				return math.MaxInt
			}
			return end(w.key+int32(w.to[2]), openAt)
		}
	}
	return at
}

// keptInPlace answers a check, called at each window k reads, that reports
// on t a claim no longer where it lay at the window before though the floor
// has not passed its end, read where it lay: moved, or let go of early. A
// window after the origin moved ([keyStage.rebase]) begins afresh.
func keptInPlace(t *testing.T, k *keyStage) func() {
	t.Helper()
	was, origin := map[*claimSource]map[any]func() int{}, k.origin
	return func() {
		t.Helper()
		if k.origin != origin {
			was, origin = map[*claimSource]map[any]func() int{}, k.origin
		}
		for i, s := range k.sources {
			now := heldBy(k, s)
			for p, endOf := range was[s] {
				if _, held := now[p]; !held && endOf() > k.floor {
					t.Errorf("source %d moved or let go of a claim ending at %d, past the floor at %d", i, endOf(), k.floor)
					return
				}
			}
			was[s] = now
		}
	}
}

// lowerClaimsCap has the keys' stage hold at most n bytes of claims until t ends: a
// test that calls it runs alone, before the package's parallel tests.
func lowerClaimsCap(t *testing.T, n int) {
	was := claimsCap
	claimsCap = n
	t.Cleanup(func() { claimsCap = was })
}

// A CLAIMS LIST READS EACH CLAIM AS HANDED AND FINDS THE FIRST THAT REACHES
// PAST A PLACE: a word held in its record and what it needs beside it
// ([claimWord]) reads back whole, with how far it reaches and where it ends;
// and a search by reach ([reaching]) answers as reading every claim from the
// first held does, and after claims are let go of passes none held that
// reaches past the place. Drawn: words handed open and ended, separators
// and values near and past a record's reach, seams near and far, second
// ranges, and tokens overlapping, some open, the last word left open.
//
// Mutation: hold a place past a record's reach in it, read a seam, an end or
// a reach otherwise, or count an end in its entry of reach otherwise.
func TestAClaimsListReadsEachClaimAsHandedAndFindsTheFirstThatReachesPastAPlace(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(2511, 5))
	var l claimList[int32]
	var words [][12]int32
	var tokens [][2]int32
	past := func(from int32) int32 {
		if r.IntN(5) == 0 {
			return from + wordOpen + int32(r.IntN(64))
		}
		return from + int32(r.IntN(48))
	}
	seam := func(key int32) int32 {
		switch r.IntN(4) {
		case 0:
			return openAt
		case 1:
			return key - int32(r.IntN(1<<16))
		}
		return key + int32(r.IntN(96)) - 8
	}
	const n = 3000
	for i := range n {
		key := int32(i*6 + r.IntN(6))
		w := [12]int32{key}
		for j := 1; j < len(w); j++ {
			w[j] = openAt
		}
		w[1] = past(key + 1)
		if r.IntN(8) != 0 {
			w[2] = w[1] + int32(r.IntN(4))
		}
		w[3] = past(max(w[1], w[2]))
		if r.IntN(3) == 0 {
			w[4], w[5], w[6] = seam(key), seam(key), seam(key)
		}
		if r.IntN(8) == 0 {
			w[7] = w[3] + int32(r.IntN(8))
			w[8] = w[7] + 1 + int32(r.IntN(16))
			w[9], w[10], w[11] = seam(key), seam(key), seam(key)
		}
		open := w
		open[3] = openAt
		if r.IntN(2) == 0 {
			open[1] = openAt
		}
		switch {
		case i == n-1:
			w = open
			l.addWord(w)
		case r.IntN(4) == 0:
			l.addWord(open)
			l.setWord(w)
		default:
			l.addWord(w)
		}
		words = append(words, w)
		tok := [2]int32{int32(i * 6), int32(i*6 + r.IntN(200))}
		if r.IntN(4) == 0 {
			l.addToken([2]int32{tok[0], openAt})
			l.endToken(tok[1])
		} else {
			l.addToken(tok)
		}
		tokens = append(tokens, tok)
	}
	c := &claims[int32]{lists: []*claimList[int32]{&l}}
	check := func(when string, exact bool) {
		t.Helper()
		for s := l.words.gone; s < l.words.end; s++ {
			w := words[s]
			end, open := l.ends(s)
			if got := l.word(s); got != w || l.reach(s) != wordReach(w) || open != (w[3] == openAt) || !open && end != max(w[3], w[8]) {
				t.Fatalf("%s: word %d reads %v, reaching %v and ending at %d (open %v), handed %v", when, s, got, l.reach(s), end, open, w)
			}
		}
		for range 400 {
			at := r.IntN(n*6+wordOpen+256) - 8
			for i, named := range []bool{false, true} {
				first, run := l.words.end, int32(openAt)
				for s := l.words.gone; s < l.words.end; s++ {
					if run = max(run, wordReach(words[s])[i]); run > int32(at) {
						first = s
						break
					}
				}
				if got := c.wordsReaching(&l, at, l.words.end, named); got > first || exact && got != first {
					t.Fatalf("%s: the first word reaching past %d (named %v) found at %d, read at %d", when, at, named, got, first)
				}
			}
			first, run := l.tokens.end, int32(openAt)
			for s := l.tokens.gone; s < l.tokens.end; s++ {
				if run = max(run, tokens[s][1]); run > int32(at) {
					first = s
					break
				}
			}
			if got := c.spansReaching(&l, at, l.tokens.end); got > first || exact && got != first {
				t.Fatalf("%s: the first token reaching past %d found at %d, read at %d", when, at, got, first)
			}
		}
	}
	check("all held", true)
	l.dropWords(n/3 + 5)
	l.dropTokens(n/2 + 3)
	check("some let go of", false)
}

// A KEYS' STAGE HOLDS CLAIMS UP TO ITS BOUND AND STOPS PAST IT: it takes as
// many bytes of claims as [claimsMost] counts, a word's with what it holds
// beside it, room let go of behind the floor taken again, and refuses the
// next, stopping with [errClaimsBound] and holding no claim it was handed
// since ([keyStage.admit]).
//
// Mutation: hold one claim past the bound, or none up to it, or let go of a
// word without what it holds beside it.
func TestAKeysStageHoldsClaimsUpToItsBoundAndStopsPastIt(t *testing.T) {
	seamed := wordBytes + sideBytes(sideSeams)
	lowerClaimsCap(t, 2*tokenBytes+seamed)
	k := &keyStage{hold: 1 << 40, floor: -1}
	src := &claimSource{keys: k}
	k.sources = []*claimSource{src}
	src.valued([3]int{0, 4, 6}, 4, [6]int{1}, [2]int{}, nil)
	src.token([2]int{10, 15})
	src.token([2]int{20, 25})
	k.floor = 7
	src.release(k.floor)
	src.valued([3]int{30, 34, 36}, 34, [6]int{31}, [2]int{}, nil)
	l := &src.list
	if k.missed != nil || l.tokens.len() != 2 || l.words.len() != 1 || l.seams.len() != 1 {
		t.Fatalf("a word with a seam, two tokens, the word let go of, then another: stopped with %v, holding %d tokens and %d words",
			k.missed, l.tokens.len(), l.words.len())
	}
	src.token([2]int{50, -1})
	src.endToken(60)
	src.word([3]int{70, 75, 75})
	if !errors.Is(k.missed, errClaimsBound) || l.tokens.len() != 2 || l.words.len() != 1 {
		t.Fatalf("a claim past the bound: stopped with %v, holding %d tokens and %d words", k.missed, l.tokens.len(), l.words.len())
	}
}

// A KEYS' STAGE HOLDS EVERY CLAIM OVER ITS FULL LEAD: a stream's claims lie
// past its keys' stage's floor and within what has arrived, keysBytes and the
// stages' hold past it ([keyStage.in]), and with every source of a stream's
// keys' stage that far ahead, the stage holds every claim and stops on none,
// alternately in each source, open and ended: a password's key every five
// bytes over all of it, the most claims a text makes, and a key with a seam
// every six, the most bytes of claims ([claimsBound]).
//
// Mutation: count the bound a hold short, over keysBytes alone.
func TestAKeysStageHoldsEveryClaimOverItsFullLead(t *testing.T) {
	t.Parallel()
	for _, shape := range []struct {
		span  int
		seams bool
	}{{5, false}, {6, true}} {
		k := newPipeline(&endSink{}, true, holdBytes()).keys
		lead := k.in.bound
		for i, at := 0, 0; at+shape.span <= lead; i, at = i+1, at+shape.span {
			src, end := k.sources[i%len(k.sources)], at+shape.span-1
			var seams [6]int
			if shape.seams {
				seams[0] = end
			}
			if i%2 == 0 {
				src.valued([3]int{at, at + 4, end}, end, seams, [2]int{}, nil)
				continue
			}
			src.valued([3]int{at, at + 4, -1}, end, seams, [2]int{}, nil)
			src.endWord(-1, end)
		}
		if k.missed != nil || k.added != lead/shape.span {
			t.Fatalf("a claim every %d bytes (seams %v) over a lead of %d bytes: the stage took %d of %d and stopped with %v",
				shape.span, shape.seams, lead, k.added, lead/shape.span, k.missed)
		}
	}
}

// NOTHING PAST THE CLAIMS' BOUND IS WRITTEN: a stream whose keys' stage is
// handed more claims than it holds answers [errClaimsBound] from the call
// that met it and every later one, having written the text redacted up to
// the last window it decided ([Stream.stopOnMiss]) and nothing after, and so
// no password's value, live as well as not. The bound is lowered to 256
// claims over a text of password keys and values among the heads of armoured
// keys, after plain lines.
//
// Mutation: drop the bound, or let a stopped stream write on.
func TestNothingPastTheClaimsBoundIsWritten(t *testing.T) {
	lowerClaimsCap(t, 256*wordBytes)
	text := strings.Repeat("the build passed ok\n", (256<<10)/20)
	var values strings.Builder
	for i := range 4000 {
		if i%400 == 0 {
			values.WriteString("-----BEGIN RSA PRIVATE KEY-----\nthe key is kept in the vault, not here\n")
		}
		fmt.Fprintf(&values, "pwd=Qz9v%05d\n", i)
	}
	text += values.String()
	want := Secrets(text)
	if strings.Contains(want, "Qz9v") {
		t.Fatal("the text's redaction holds a value, so the test tests nothing")
	}
	for _, liveStream := range []bool{false, true} {
		var out bytes.Buffer
		s := NewStream(&out)
		if liveStream {
			s = NewLiveStream(&out)
		}
		var err error
		at := 0
		for ; at < len(text) && err == nil; at += 16 << 10 {
			_, err = s.Write([]byte(text[at:min(len(text), at+16<<10)]))
			if liveStream && err == nil {
				_, _, err = s.Flush()
			}
		}
		written := out.Len()
		if err == nil {
			err = s.Close()
		} else if _, again := s.Write([]byte("pwd=Qz9vafter\n")); !errors.Is(again, errClaimsBound) {
			t.Errorf("live %v: a write after the bound answered %v", liveStream, again)
		} else if closed := s.Close(); !errors.Is(closed, errClaimsBound) {
			t.Errorf("live %v: Close after the bound answered %v", liveStream, closed)
		}
		if !errors.Is(err, errClaimsBound) || !errors.Is(err, ErrStageBound) {
			t.Fatalf("live %v: the stream answered %v, not the claims' bound", liveStream, err)
		}
		if out.Len() != written {
			t.Errorf("live %v: the stream wrote %d bytes after answering the bound", liveStream, out.Len()-written)
		}
		if got := out.String(); !strings.HasPrefix(want, got) || strings.Contains(got, "Qz9v") {
			t.Errorf("live %v: the stream wrote %d bytes that are not the text redacted up to there", liveStream, len(got))
		}
	}
}

// A WINDOW'S VIEW COPIES NO CLAIM: it reads the claims where its keys' stage
// holds them ([keyStage.view]), so what it makes is the same few bytes
// however many claims the stage holds. It runs alone, so the bytes are the
// view's.
//
// Mutation: copy the claims into the view, as each window once did.
func TestAWindowsViewCopiesNoClaim(t *testing.T) {
	text := strings.Repeat("x", 64<<10)
	viewBytes := func(n int) uint64 {
		k := &keyStage{hold: 1 << 40}
		src := &claimSource{keys: k}
		k.sources = []*claimSource{src}
		for i := range n {
			src.token([2]int{16 * i, 16*i + 4})
			src.word([3]int{16*i + 8, 16*i + 10, 16*i + 12})
		}
		var least uint64 = math.MaxUint64
		for range 5 {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			for range 16 {
				_ = k.view(text, 0)
			}
			runtime.ReadMemStats(&after)
			least = min(least, (after.TotalAlloc-before.TotalAlloc)/16)
		}
		return least
	}
	// A copy of 8000 claims is some 270 KiB; the view names a list a source.
	few, many := viewBytes(8), viewBytes(4000)
	if many > 16<<10 {
		t.Errorf("a view over 8000 claims made %d bytes, over 16 %d: it copies what the stage holds", many, few)
	}
}
