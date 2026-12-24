package textindex

import (
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// formsIn is each form text reads, as r reads it, in order.
func formsIn(r Reading, text string) []string {
	var out []string
	r.tokenize(text, func(form []byte, _ int) bool {
		out = append(out, string(form))
		return true
	})
	return out
}

// A WORD IS READ AS ITS SCRIPT WRITES ONE, AND AS EVERY SPELLING OF IT. Accents, case, ligatures and full
// widths are one spelling; a mark that is part of its word stays on it; a script without spaces is read as each
// two neighbouring characters, the marks each wears among them, and one that stands alone as itself; and a run
// ends where the other kind of script begins.
//
// Mutation: read a mark as the end of its word, keep an accent, read a pair across two scripts or a space, or
// hand over every character beside the pairs, and a case goes red.
func TestAWordIsReadAsItsScriptWritesOne(t *testing.T) {
	t.Parallel()
	const accent, virama = "\u0301", "\u094d"
	for _, c := range []struct{ name, text, forms string }{
		{"an accent is dropped", "Café ÜBERSICHT", "cafe ubersicht"},
		{"and one written as a mark of its own", "Cafe" + accent + "s", "cafes"},
		{"a letter with no accent to lose", "Søren Łukasz Straße Þór Æsir", "soren lukasz strasse thor aesir"},
		{"Greek as Latin", "ΑΘΗΝΑ Αθήνα ΟΔΟΣ οδός", "αθηνα αθηνα οδοσ οδοσ"},
		{"a ligature and full widths", "ﬁnd ＡＷＳ １２３", "find aws 123"},
		{"another script's letters stay", "Мой ёлка", "мой ёлка"},
		{"a mark that is part of its word", "हिन्दी में", "हिन्दी में"},
		{"an Arabic vowel point is not", "كَتَبَ كتب", "كتب كتب"},
		{"a mark on no letter begins no word", accent + "ab " + virama + "cd", "ab cd"},
		{"a script without spaces, each two characters", "集群管理", "集群 群管 管理"},
		{"two characters are one word", "集群", "集群"},
		{"one alone is a word", "请 看", "请 看"},
		{"a run ends at a gap", "集群。管理", "集群 管理"},
		{"and where another kind of script begins", "Kubernetes集群v2用", "kubernetes 集群 v2 用"},
		{"kana, its long vowel among them", "サーバーを", "サー ーバ バー ーを"},
		{"Korean, so a particle hides no word", "서버를", "서버 버를"},
		{"Thai, each character with its marks", "น้ำแข็ง", "น้ำ ำแ แข็ ข็ง"},
		{"a digit is no part of a pair", "2026年12月", "2026 年 12 月"},
		{"one letter is no word", "a é b1", "b1"},
	} {
		if got := strings.Join(formsIn(Plain, c.text), " "); got != c.forms {
			t.Errorf("%s: %q reads as %q, want %q", c.name, c.text, got, c.forms)
		}
	}
}

// EVERY LETTER AND DIGIT FOLDS TO A FEW LETTERS OF ITS OWN: at least one character of a word, at most
// utf8.UTFMax bytes, which is the room a wordReader leaves past MaxTermLength, and to what folds to itself, so
// a form analyzed again is itself.
//
// Mutation: append a letter's whole decomposition, its marks among it, and a letter goes red.
func TestEveryLetterFoldsToAFewLetters(t *testing.T) {
	t.Parallel()
	letters := 0
	for c := rune(0); c <= unicode.MaxRune; c++ {
		if k := kindOf(c); k != spaced && k != unspaced {
			continue
		}
		letters++
		folded := appendFolded(nil, c)
		if len(folded) == 0 || len(folded) > utf8.UTFMax || !utf8.Valid(folded) {
			t.Errorf("%U %q folds to %q, want 1 to %d bytes of letters", c, c, folded, utf8.UTFMax)
		}
		var again []byte
		for _, part := range string(folded) {
			if k := kindOf(part); k != spaced && k != unspaced {
				t.Errorf("%U %q folds to %q, which holds no letter %q", c, c, folded, part)
			}
			again = appendFolded(again, part)
		}
		if string(again) != string(folded) {
			t.Errorf("%U %q folds to %q, and that to %q", c, c, folded, again)
		}
	}
	if letters < 100_000 {
		t.Errorf("folded %d letters, want every one of Unicode's", letters)
	}
}

// A LETTER KEEPS SO MANY MARKS AND NO MORE, so a text that stacks thousands on one makes no word of them, and
// two characters that each keep all they may are a pair no reader cuts.
//
// Mutation: keep every mark, and the pair is cut at MaxTermLength.
func TestALetterKeepsSoManyMarks(t *testing.T) {
	t.Parallel()
	const tone = "\u0e48"
	stacked := "ก" + strings.Repeat(tone, 500)
	want := "ก" + strings.Repeat(tone, maxMarks)
	if got := formsIn(Plain, stacked+stacked); !slices.Equal(got, []string{want + want}) {
		t.Errorf("two characters of 500 marks read as %q, want one pair of %d marks each", got, maxMarks)
	}
}

// ANY STRETCH'S WORDS ARE PIECES OF THE TEXT'S RUNS, in every script and under both readings: every term any
// stretch reads is one MayHold says the text may hold, cut inside a word, a pair or a run of marks.
//
// Mutation: leave marks out of a run, or drop them past maxMarks in one of the two readers only, and a term
// goes red.
func TestAStretchReadsPiecesOfTheTextsRuns(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"Deployments, deploying the capabilities", "Kubernetes集群管理v2を使うサーバー",
		"हिन्दी में น้ำแข็ง", "Cafe\u0301s Łódź ﬁnding ΟΔΟΣ", "ก" + strings.Repeat("\u0e48", maxMarks+3) + "ข dying",
		`{"a":"cd\nगित \u0e01\u0e48\u0e02 \\u00e9tat \\nप"}`,
	} {
		for _, r := range Readings {
			seen := map[string]bool{}
			for from := range len(text) {
				for to := from + 1; to <= len(text); to++ {
					for _, form := range formsIn(r, text[from:to]) {
						term := termString(form)
						if seen[term] {
							continue
						}
						seen[term] = true
						if !r.MayHold(text, []string{term}) {
							t.Errorf("%s reading: the stretch %q reads %q, and MayHold of %q says it may not",
								r, text[from:to], term, text)
						}
					}
				}
			}
			if len(seen) < 10 {
				t.Errorf("%s reading: the stretches of %q read %d terms, too few to have tried it", r, text, len(seen))
			}
		}
	}
}
