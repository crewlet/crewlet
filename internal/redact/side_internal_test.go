package redact

import (
	"math/rand/v2"
	"regexp/syntax"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// wordSpan is the fewest bytes a word's key and separator take, which
// TestEveryWordsKeyAndSeparatorTakeFourBytes reads from the rules table.
const wordSpan = 4

// EVERY WORD'S KEY AND SEPARATOR TAKE FOUR BYTES AT LEAST, read from the rules
// table: every rule a reader claims words by, each with a value
// ([newPipeline]), matches nothing shorter, its keys' spellings case-folded,
// so every word spans as much ([claimWord]) and a rule added with a shorter
// key fails here.
//
// Mutation: add a key of two letters to [passwordKeys].
func TestEveryWordsKeyAndSeparatorTakeFourBytes(t *testing.T) {
	for _, r := range rules() {
		if r.value == nil {
			continue
		}
		re, err := syntax.Parse(r.pattern.String(), syntax.Perl)
		if err != nil {
			t.Fatal(err)
		}
		if n := foldedShortest(re.Simplify()); n < wordSpan {
			t.Errorf("%s matches %d bytes, past which a word's entries are held to its span", r.pattern, n)
		}
	}
}

// foldedShortest is [shortestOf] with a literal's runes in their shortest case
// where it folds case.
func foldedShortest(re *syntax.Regexp) int {
	switch re.Op {
	case syntax.OpLiteral:
		n := 0
		for _, r := range re.Rune {
			least := utf8.RuneLen(r)
			for f := unicode.SimpleFold(r); re.Flags&syntax.FoldCase != 0 && f != r; f = unicode.SimpleFold(f) {
				least = min(least, utf8.RuneLen(f))
			}
			n += least
		}
		return n
	case syntax.OpCharClass:
		least := utf8.UTFMax
		for i := 0; i < len(re.Rune); i += 2 {
			least = min(least, utf8.RuneLen(re.Rune[i]))
		}
		return least
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return 1
	case syntax.OpCapture, syntax.OpPlus:
		return foldedShortest(re.Sub[0])
	case syntax.OpRepeat:
		return re.Min * foldedShortest(re.Sub[0])
	case syntax.OpConcat:
		n := 0
		for _, s := range re.Sub {
			n += foldedShortest(s)
		}
		return n
	case syntax.OpAlternate:
		least := -1
		for _, s := range re.Sub {
			if n := foldedShortest(s); least < 0 || n < least {
				least = n
			}
		}
		return least
	}
	return 0
}

// NO WORD'S OWN BYTES ARE ANOTHER'S, read from the rules table. (a) Only the
// last rule, the one the reads stage claims by ([newPipeline]), has a read
// ([valueRead.gutterIn]), so only its words hold seams or a second range.
// (b) That read stops at a line holding any spelling of its keys
// ([valueRead.lines]), so no two of its words decide by one line. (c) No
// spelling of any word's key, case-folded, holds a backslash or a quote, or
// can overlap another in a text: none holds another, and no non-empty proper
// suffix of one is a prefix of another. An AWS secret's key needs no stop:
// its word holds nothing beside it and its key's bytes are its own by (c).
//
// Mutation: give an AWS secret's rule a read; stop the read at no key; spell
// a key with a quote, or overlapping another.
func TestNoWordsKeysOverlap(t *testing.T) {
	table := rules()
	var spellings []string
	aws := 0
	for i, r := range table {
		switch {
		case r.read != nil && i != len(table)-1:
			t.Errorf("rule %d, %s, reads its values but claims none by the reads stage", i, r.pattern)
		case r.read != nil:
			spellings = append(spellings, r.keyed.words...)
		case r.value != nil:
			if aws >= len(awsSecretKeys) || r.pattern.String() != awsSecret(awsSecretKeys[aws].key, awsSecretKeys[aws].what).pattern.String() {
				t.Fatalf("rule %d, %s, claims words but is no AWS secret's: spell its keys here", i, r.pattern)
			}
			spellings = append(spellings, keySpellings(awsSecretKeys[aws].key)...)
			aws++
		}
	}
	for _, key := range table[len(table)-1].keyed.words {
		for _, spelled := range []string{key, strings.ToUpper(key), strings.ToUpper(key[:1]) + key[1:]} {
			text := "pwd:\n  " + spelled + ": x\n"
			_, words, _ := claimed(text)
			if len(words) != 2 || words[0][3] > words[0][2] || words[1][0] != strings.LastIndex(text, spelled) {
				t.Errorf("%q: the first key's read went on past the line holding %q: %v", text, spelled, words)
			}
		}
	}
	folded := make([]string, len(spellings))
	for i, s := range spellings {
		folded[i] = strings.Map(func(r rune) rune {
			least := r
			for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
				least = min(least, f)
			}
			return least
		}, s)
	}
	slices.Sort(folded)
	folded = slices.Compact(folded)
	for _, a := range folded {
		if strings.ContainsAny(a, "\\\"'`") {
			t.Errorf("the key %q holds a backslash or a quote", a)
		}
		for _, b := range folded {
			if a == b {
				continue
			}
			if strings.Contains(a, b) {
				t.Errorf("the key %q holds the key %q", a, b)
			}
			for n := 1; n < len(a) && n <= len(b); n++ {
				if a[len(a)-n:] == b[:n] {
					t.Errorf("the key %q ends as the key %q begins: %q", a, b, b[:n])
				}
			}
		}
	}
}

// EVERY WORD'S ENTRIES FIT ITS SPAN at [claimsPerByte]: each combination of
// what a word holds beside it ([sideNeeds]) is listed with the span its word
// takes at least, argued at the type cited, and costs no more per byte, or is
// one no word holds; an entry grown or a combination added fails here.
// Drawn: places near, far and past each entry's reach, as no word holds near
// seams with far, nor a second range with its seams both ways.
//
// Mutation: grow an entry a byte; let a word hold its seams near and far.
func TestEveryWordsEntriesFitItsSpan(t *testing.T) {
	spans := map[uint8]struct {
		bytes int
		at    string
	}{
		sideNone:               {wordSpan, "claimWord"},
		sideNear:               {wordSpan + 1, "claimNear"},
		sideFar:                {wordSpan + 1, "claimFar"},
		sideAlso:               {wordSpan + 3, "claimAlso"},
		sideNear | sideAlso:    {wordSpan + 3, "claimAlso"},
		sideAlsoFar:            {wordSpan + 4, "claimAlsoFar"},
		sideNear | sideAlsoFar: {wordSpan + 4, "claimAlsoFar"},
		sideFar | sideAlso:     {wordSpan + 4, "claimAlsoFar"},
		sideFar | sideAlsoFar:  {wordSpan + 4, "claimAlsoFar"},
	}
	held := func(side uint8) bool {
		_, ok := spans[side&^sideWhole]
		return ok
	}
	for side := range uint8(1 << sides) {
		span, ok := spans[side]
		switch {
		case side&sideWhole != 0 && held(side):
			span.bytes, span.at = 1<<15, "claimWhole"
		case !ok:
			continue
		}
		if b := wordBytes + sideBytes(side); b > claimsPerByte*span.bytes {
			t.Errorf("a word holding %05b takes %d bytes in a span of %d ([%s]), past %d a byte", side, b, span.bytes, span.at, claimsPerByte)
		}
	}
	r := rand.New(rand.NewPCG(2511, 18))
	place := func(key int32) int32 {
		switch r.IntN(5) {
		case 0:
			return openAt
		case 1:
			return key + int32(r.IntN(2*farReach+64)) - farReach - 32
		case 2:
			return key + int32(r.IntN(1<<17)) - 1<<16
		}
		return key + int32(r.IntN(96)) - 8
	}
	for range 100000 {
		key := int32(1 << 22)
		w := [12]int32{key, key + 4, key + 4, key + int32(r.IntN(wordOpen+64))}
		for i := 4; i < len(w); i++ {
			w[i] = place(key)
		}
		if side := sideNeeds(w); !held(side) || side&sideWhole != 0 && side != sideWhole {
			t.Fatalf("a word at %v holds %05b beside it, a combination no span is argued for", w, side)
		}
	}
}

// A DENSE TEXT'S WORDS ARE COUNTED AT WHAT THEY TAKE AND FIT THEIR CAP: handed
// the words of a text dense with words holding their seams far, or a second
// range, a keys' stage counts each at the bytes its entries take
// ([sideBytes]), its queues holding those entries and nothing more, and with
// the cap lowered to that count holds every word and refuses one more.
//
// Mutation: count a far seams' entry a byte short or long; hold far seams, or
// a second range near its key, in a whole.
func TestADenseTextsWordsAreCountedAtWhatTheyTakeAndFitTheirCap(t *testing.T) {
	for _, c := range []struct {
		name  string
		text  string
		holds func(l *claimList[int32]) int
	}{
		{"far seams", "\"" + strings.Repeat("pwd=\\n\"", 12000) + "\n",
			func(l *claimList[int32]) int { return l.far.len() }},
		{"a second range", strings.Repeat("\"pwd=\\n\" h\n", 6000),
			func(l *claimList[int32]) int { return min(l.near.len(), l.also.len()) }},
	} {
		_, words, _ := claimed(c.text)
		hand := func(cap int) (*keyStage, *claimSource) {
			t.Helper()
			lowerClaimsCap(t, cap)
			k := &keyStage{hold: 1 << 40, floor: -1}
			src := &claimSource{keys: k}
			k.sources = []*claimSource{src}
			for _, p := range words {
				src.valued([3]int{p[0], p[1], p[3]}, p[2], [6]int{p[4], p[5], p[6], p[9], p[10], p[11]}, [2]int{p[7], p[8]}, nil)
			}
			return k, src
		}
		k, src := hand(1 << 40)
		l := &src.list
		took := l.words.len()*sizeOf[claimWord[int32]]() + l.near.len()*sizeOf[claimNear]() + l.far.len()*sizeOf[claimFar]() +
			l.also.len()*sizeOf[claimAlso]() + l.alsoFar.len()*sizeOf[claimAlsoFar]() + l.whole.len()*sizeOf[claimWhole[int32]]()
		if k.missed != nil || l.words.len() != len(words) || c.holds(l) < len(words)/3 || k.holding != took {
			t.Fatalf("%s: %d words handed, %d held, %d with the entries the text is dense with, counted at %d bytes, their entries taking %d (stopped with %v)",
				c.name, len(words), l.words.len(), c.holds(l), k.holding, took, k.missed)
		}
		k, src = hand(took)
		src.word([3]int{1 << 30, 1<<30 + 4, 1<<30 + 4})
		if l := &src.list; l.words.len() != len(words) || k.missed == nil {
			t.Errorf("%s: with the cap at what its words take, %d of %d held, then one more: stopped with %v", c.name, l.words.len(), len(words), k.missed)
		}
	}
}

// A FAR SEAM OUT OF ITS ENTRY'S REACH HOLDS ITS WORD WHOLE: [packFar] refuses
// a place [farReach] or more from its key either way, which its 21 bits would
// spill into the next place's, and packs one just within it to read back as
// handed; a word holding a seam out of that reach is held in its whole
// ([sideNeeds]) and reads back as handed, one just within it in a [claimFar].
//
// Mutation: let packFar pack a place out of its reach.
func TestAFarSeamOutOfItsEntrysReachHoldsItsWordWhole(t *testing.T) {
	const key = int32(1 << 24)
	for _, d := range []int32{farReach, -farReach, farReach + 9} {
		if _, ok := packFar(key, []int32{openAt, key + d, openAt}); ok {
			t.Errorf("a seam %d from its key packed into a far entry, whose reach is %d", d, farReach)
		}
	}
	for _, c := range []struct {
		d    int32
		side uint8
	}{{farReach - 1, sideFar}, {-farReach + 1, sideFar}, {farReach, sideWhole}, {-farReach, sideWhole}, {1 << 22, sideWhole}} {
		w := [12]int32{key, key + 4, key + 4, key + 9}
		for i := 4; i < len(w); i++ {
			w[i] = openAt
		}
		w[4], w[5] = key+c.d, key+3
		var l claimList[int32]
		l.addWord(w)
		if got := l.words.at(0).side; got != c.side || l.word(0) != w {
			t.Errorf("a word with a seam %d from its key holds %05b beside it, not %05b, and reads back %v, handed %v", c.d, got, c.side, l.word(0), w)
		}
	}
}
