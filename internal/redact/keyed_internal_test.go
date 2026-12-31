package redact

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"unicode"
)

// A KEYED SCAN FINDS EXACTLY WHAT ITS PATTERN FINDS. A [keyed] pattern is tried
// only where one of its words opens ([keyed.begins]) rather than stepped
// through every byte, which is exact only if no match can begin elsewhere and
// the scan reads a word as (?i) does. Fed every way a word's spellings, case
// folds, fragments, separators (escaped line breaks included) and surrounding
// bytes can follow one another, the scan's matches, replacement, "is there one"
// and first-match start are the pattern's own, for the password rule's patterns
// and a list whose words fold outside ASCII (k to the Kelvin sign, s to ſ). Texts
// are built from the list, so a word added to [passwordKeys] is in them. Seeded.
// Mutation: compare runes by ASCII case alone; leave the last word out of
// [keyed.begins]; resume after a match from its start; measure the widest word
// in bytes, not its widest spelling.
func TestAKeyedScanFindsWhatItsPatternFinds(t *testing.T) {
	t.Parallel()
	for name, k := range map[string]*keyed{
		"the password rule":           passwordRule(),
		"the pending password key":    pendingKey(),
		"a password's prompt":         passwordPrompt(),
		"words folding outside ASCII": keyedOn([]string{"key", "ſecret", "sk"}, `\s*=\S+`),
		"an address's user":           addressRule(),
	} {
		atEnd := k == pendingKey() || k == passwordPrompt()
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pieces := []string{
				":", "=", " ", "\t", "\n", "\r\n", `\n`, `\r`, `\`, "x", "日", "\xff", "hunter2", Marker + "password]",
				// What closes a key and what its separator is written with,
				// and the names and the words a quote can close it after.
				`"`, "'", "`", "*", "_", ">", "-", "/", "db",
				// What an address's password ends at, and is not one by.
				"@", "[", "]", "?", "#", "8080", "${A}",
				// What a program fills in, whose `:` ends no address's user.
				"${A:-b}", "${", "$(", "{env:", "{", "}", ")",
			}
			for _, word := range k.words {
				pieces = append(pieces, spellings(word)...)
				runes := []rune(word)
				for n := 1; n < len(runes); n++ {
					pieces = append(pieces, string(runes[:n]), string(runes[n:]))
				}
			}
			r := k.rule(Marker + "test]")
			rng := rand.New(rand.NewPCG(20261008, 1))
			for trial := range 2_000 {
				var b strings.Builder
				for range 1 + rng.IntN(12) {
					b.WriteString(pieces[rng.IntN(len(pieces))])
				}
				text := b.String()

				want := found(k, text)
				var got [][]int
				for start, end, found := k.next(text, 0); found; start, end, found = k.next(text, end) {
					got = append(got, []int{start, end})
				}
				if !slices.EqualFunc(got, want, slices.Equal[[]int]) {
					t.Fatalf("trial %d, %q: the scan matched %v, the pattern %v", trial, text, got, want)
				}
				wantIndex := -1
				if len(want) > 0 {
					wantIndex = want[0][0]
				}
				if got := k.index(text); got != wantIndex {
					t.Fatalf("trial %d, %q: the scan's first match begins at %d, the pattern's at %d",
						trial, text, got, wantIndex)
				}
				if got := k.indexAtEnd(text); atEnd && got != wantIndex {
					t.Fatalf("trial %d, %q: the scan at the end finds a match at %d, the pattern at %d",
						trial, text, got, wantIndex)
				}
				if got, want := r.apply(text), replaced(text, want, r.with); got != want {
					t.Fatalf("trial %d, %q: the scan replaced to %q, the pattern to %q", trial, text, got, want)
				}
				if got, want := r.in(text), len(want) > 0; got != want {
					t.Fatalf("trial %d, %q: the scan says a match is there %v, the pattern %v", trial, text, got, want)
				}
			}
		})
	}
}

// found is every match k's pattern finds in text, leftmost first and taken one
// after another from each one's end: the pattern's own scan, or, where k
// refuses some ([keyed.refuses]), the pattern held to begin at every place in
// turn, a refused match no match.
func found(k *keyed, text string) [][]int {
	if k.refuses == nil {
		return k.pattern.FindAllStringIndex(text, -1)
	}
	var matches [][]int
	for i := 0; i < len(text); {
		if loc := k.anchored.FindStringIndex(text[i:]); loc != nil && !k.refuses.s(text, i) {
			matches = append(matches, []int{i, i + loc[1]})
			i += loc[1]
			continue
		}
		i = beyond(text, i)
	}
	return matches
}

// replaced is text with each of matches replaced by with.
func replaced(text string, matches [][]int, with string) string {
	var b strings.Builder
	at := 0
	for _, m := range matches {
		b.WriteString(text[at:m[0]])
		b.WriteString(with)
		at = m[1]
	}
	b.WriteString(text[at:])
	return b.String()
}

// spellings is word as (?i) reads it in several hands: as written, in capitals,
// alternating case, and with every rune moved one and two steps along its
// [unicode.SimpleFold] orbit — which is how password's s becomes ſ and a k the
// Kelvin sign.
func spellings(word string) []string {
	fold := func(s string) string {
		return strings.Map(unicode.SimpleFold, s)
	}
	alternating := []rune(word)
	for i := range alternating {
		if i%2 == 1 {
			alternating[i] = unicode.ToUpper(alternating[i])
		}
	}
	return []string{word, strings.ToUpper(word), string(alternating), fold(word), fold(fold(word))}
}

// EVERY RULE OPENS WITH A LITERAL OR IS KEYED. Go's regexp skips ahead to a
// pattern's literal prefix with a byte scan and starts its machine only there;
// a pattern with none steps it through every byte of every text redacted (42 ms
// of a 45 ms pass over 2 MiB for the password rule before it was [keyed]), which
// no other test would notice.
//
// AND THE LITERAL IS TWO BYTES AT LEAST: an `A` is one byte in 64 of base64,
// which transcripts carry by the mebibyte. Folding the AWS key ids into
// `A[KS]IA` leaves RE2 the `A` alone. Mutation: build the password rule plain,
// or fold the key ids into one rule over `A[KS]IA`.
func TestEveryRuleOpensWithALiteralOrIsKeyed(t *testing.T) {
	t.Parallel()
	for _, r := range rules() {
		if r.keyed != nil {
			continue
		}
		if prefix, _ := r.pattern.LiteralPrefix(); len(prefix) < 2 {
			t.Errorf("rule %q opens with the literal %q, which leaves the regexp less than two bytes to "+
				"skip ahead on, and is not keyed: it would start on every few bytes of every text — open "+
				"it with a longer literal, or build it with keyedOn", r.pattern, prefix)
		}
	}
}

// A KEYED PATTERN'S TAIL CANNOT ESCAPE ITS WORDS. The scan's whole claim is that
// no match begins anywhere but at a word, and that holds because the words open
// a group the rest of the pattern sits after. A tail that closed that group —
// `)|secret=(\S+` spliced in whole — would compile into a pattern matching
// secret=… where the scan never looks, so the redaction a reader of the pattern
// expects would silently not happen; [keyedOn] refuses it instead.
//
// Mutation: drop the compile of after on its own in [keyedOn] and the tail is
// accepted.
func TestAKeyedPatternsTailCannotEscapeItsWords(t *testing.T) {
	t.Parallel()
	for _, after := range []string{`)|secret=(\S+`, `\s*=\S+)|(?:token`} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("keyedOn accepted the tail %q, which lets a match begin outside the words", after)
				}
			}()
			keyedOn(passwordKeys, after)
		}()
	}
}

// BenchmarkSecrets is the pass over two mebibytes of an executor's
// transcript, the largest text it is handed, which [keyed]'s doc comment cites
// for the password rule stepping through every byte.
//
// Measured on a shared 4-CPU box: 45 ms an op with the password rule stepped
// through every byte (42 ms of it that one rule), 5.7 ms with the scan; under
// the race detector 0.67 s before.
func BenchmarkSecrets(b *testing.B) {
	text := strings.Repeat("[tool] bash: go test ./pkg/000123/... "+strings.Repeat("-", 40)+"\n", 2<<20/80)
	b.SetBytes(int64(len(text)))
	for b.Loop() {
		_ = Secrets(text)
	}
}

// A PASSWORD KEY IS READ BY HAND AS ITS PATTERN READS IT: at every byte of
// texts built from each spelling of the password's words and every byte the
// pattern reads after one (the closing quotes, backslashes, whitespace,
// operators, escaped breaks, and escapes in the other case) and bytes it does
// not, [passwordKeyEnd] ends where [passwordRule]'s anchored pattern does, or
// answers -1 where it matches none, over a string and over bytes alike.
//
// Mutation: take a lone `:` before `:=`, close a key with one quote at most, or
// read `\N` or a lone `\r` as an escaped break, and a text here ends elsewhere.
func TestAPasswordKeyIsReadByHandAsItsPatternReadsIt(t *testing.T) {
	t.Parallel()
	pieces := []string{
		`\`, `"`, "'", "`", "*", "_", " ", "\t", "\n", "\r", "\f", "\v", ":", "=", ">", "<", ":=", "==", "=>",
		`\n`, `\N`, `\r`, `\R`, `\t`, "n", "N", "x", "日", "\xff", "\xc5",
	}
	for _, word := range passwordKeys {
		pieces = append(pieces, spellings(word)...)
		pieces = append(pieces, word[:len(word)-1])
	}
	r := rand.New(rand.NewPCG(1170, 121))
	for trial := range 10_000 {
		var b strings.Builder
		for range 1 + r.IntN(10) {
			b.WriteString(pieces[r.IntN(len(pieces))])
		}
		if text := b.String(); !passwordKeyEndIsItsPattern(t, text) {
			t.Fatalf("trial %d, %q", trial, text)
		}
	}
}

// FuzzAPasswordKeyIsReadByHandAsItsPatternReadsIt is
// [TestAPasswordKeyIsReadByHandAsItsPatternReadsIt] over any text.
func FuzzAPasswordKeyIsReadByHandAsItsPatternReadsIt(f *testing.F) {
	for _, seed := range []string{"pwd=x", `PassWord\"*: \n\R x`, "paſſwd :=\t\\n", `password\\\'_==>`, "pwd\v=", "pwd:"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, text string) {
		passwordKeyEndIsItsPattern(t, text)
	})
}

// passwordKeyEndIsItsPattern is whether [passwordKeyEnd] answers as
// [passwordRule]'s anchored pattern at every byte of text, failing t where not.
func passwordKeyEndIsItsPattern(t *testing.T, text string) bool {
	t.Helper()
	for i := range len(text) + 1 {
		want := -1
		if loc := passwordRule().anchored.FindStringIndex(text[i:]); loc != nil {
			want = i + loc[1]
		}
		if got, gotBytes := passwordKeyEnd(text, i), passwordKeyEnd([]byte(text), i); got != want || gotBytes != want {
			t.Errorf("%q at %d: read by hand to %d (over bytes %d), the pattern to %d", text, i, got, gotBytes, want)
			return false
		}
	}
	return true
}

// BenchmarkAPasswordKeysRead is a key's end found at every key of a line dense
// in them, read by hand ([passwordKeyEnd]) and by the pattern it reads as.
func BenchmarkAPasswordKeysRead(b *testing.B) {
	text := strings.Repeat("pwd=x ", 64<<10)
	byPattern := *passwordRule()
	byPattern.end = nil
	for name, k := range map[string]*keyed{"by hand": passwordRule(), "by its pattern": &byPattern} {
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(text)))
			for b.Loop() {
				n := 0
				for _, end, found := keyedNext(k, text, 0); found; _, end, found = keyedNext(k, text, end) {
					n++
				}
				if n != 64<<10 {
					b.Fatalf("%s read %d keys of %d", name, n, 64<<10)
				}
			}
		})
	}
}
