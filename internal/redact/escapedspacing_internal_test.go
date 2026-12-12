package redact

import (
	"fmt"
	"strings"
	"testing"
)

// spacingSpellings are escapes that spell whitespace or a control character in
// each syntax [escapedSpacing] reads, alone and in runs.
var spacingSpellings = []string{
	`\t`, `\r`, `\f`, `\v`, `\b`, `\a`, `\e`, `\0`,
	`\u0009`, `\u000d`, `\u000a`, `\u000b`, `\u000c`, `\u0020`, `\u001b`, `\u007F`,
	`\x09`, `\x0d`, `\x1B`, `\x7f`, `\U00000009`, `\u{9}`, `\u{1b}`, `\u{00001B}`,
	`\r\r`, `\t\t`, `\t\u0009`, `\T`, `\N`, `\R`, `\R\N`, `\X0D`, `\U0009`,
}

// A WORD OF ESCAPED SPACING IS NEVER A PASSWORD'S VALUE: wherever a value is
// read from — the key's line, past markup on it, a line below, past markup
// there, a string's piece after an escaped break, a logged JSON string — an
// escape that spells whitespace or a control character, standing as a word of
// its own, is passed as the space it spells, and the value after it is hidden,
// by [Secrets] and by a [Stream] whole or cut inside the escape. Read as a
// word, its letter made `\t` the value and the password was published.
//
// Mutation: read the key's line, a line below, or the words after markup past
// spaces and tabs alone ([pastSpacing]), and a value here is shown.
func TestAWordOfEscapedSpacingIsNeverAPasswordsValue(t *testing.T) {
	t.Parallel()
	const value = "hunter2x9"
	shapes := []struct{ name, before, after string }{
		{"the key's line", "password: ", " " + value + "\n"},
		{"glued to the separator", "password:", " " + value + "\n"},
		{"a tab after", "password: ", "\t" + value + "\n"},
		{"an env line", "DB_PASSWORD=", " " + value + "\n"},
		{"past the key's markup", "**Password:** ", " " + value + "\n"},
		{"a line below", "password:\n", " " + value + "\n"},
		{"an indented line below", "password:\n  ", " " + value + "\n"},
		{"past markup below", "password:\n- ", " " + value + "\n"},
		{"before a line below", "password: ", "\n" + value + "\n"},
		{"before an escaped break", "password: ", `\n` + value + "\n"},
		{"after an escaped break", `msg="password:\n`, " " + value + `"` + "\n"},
		{"in a logged JSON string", `{"log": "password:\n`, " " + value + `"}` + "\n"},
	}
	for _, e := range spacingSpellings {
		for _, s := range shapes {
			text := s.before + e + s.after
			want := Secrets(text)
			if strings.Contains(want, value) {
				t.Errorf("%s, %s: the value is shown:\n%q\n%q", e, s.name, text, want)
			}
			cuts := [][]int{nil, {len(s.before) + 1}, {len(s.before) + len(e) - 1}}
			for _, cut := range cuts {
				if got := streamed(text, cut); got != want {
					t.Errorf("%s, %s, cut at %v: the stream wrote\n%q\nwhere Secrets wrote\n%q", e, s.name, cut, got, want)
				}
			}
		}
	}
}

// A LINE'S OWN SPACING BEFORE A VALUE IS PASSED AS THE TRAIL PASSES IT: a CR
// or a form feed a line below opens with, after its gutter or its markup, is
// spacing, as `\s` after the separator is, and the value glued after it is
// hidden; read from the CR, the value ended where it began and nothing was.
//
// Mutation: read past spaces and tabs alone ([pastSpacing]), and a value
// here is shown.
func TestALinesOwnSpacingBeforeAValueIsPassed(t *testing.T) {
	t.Parallel()
	const value = "hunter2x9"
	for _, text := range []string{
		"password:\n\r" + value + "\n",
		"password:\n\f" + value + "\n",
		"password\n:\n\r" + value + " abc\n",
		"password:\n- \r" + value + "\n",
		"10:00 password:\n10:00 \r" + value + "\n",
		"pwd\n:\n\r" + value + " ' pwd\n:\n\r' ",
	} {
		want := Secrets(text)
		if strings.Contains(want, value) {
			t.Errorf("%q: the value is shown: %q", text, want)
		}
		for _, cut := range [][]int{nil, {strings.Index(text, value)}} {
			if got := streamed(text, cut); got != want {
				t.Errorf("%q, cut at %v: the stream wrote %q where Secrets wrote %q", text, cut, got, want)
			}
		}
	}
}

// AN ESCAPE GLUED TO A WORD IS THAT WORD'S, and only `\n` and `\r\n` are an
// escaped break: glued to the separator, a value that opens with an escape is
// hidden whole, a lone `\r` or `\N` with it, and a path is read as it is; a
// word of escaped spacing in either case (`\N`, `\T`) is spacing; and the
// escaped breaks read the value after them as before.
//
// Mutation: take a word that opens with escaped spacing for spacing, or put a
// lone `\r` or `\N` back in the trail ([passwordTrail]), and an output here
// changes.
func TestAnEscapeGluedToAWordIsThatWords(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ text, want string }{
		{"password:\\thunter2x9\n", "password:[REDACTED:password]\n"},
		{"password:\\rhunter2x9\n", "password:[REDACTED:password]\n"},
		{"password:\\u0009hunter2x9\n", "password:[REDACTED:password]\n"},
		{"password:\\N hunter2x9\n", "password:\\N [REDACTED:password]\n"},
		{"password: \\T hunter2x9\n", "password: \\T [REDACTED:password]\n"},
		{"password:\n\\R hunter2x9\n", "password:\n\\R [REDACTED:password]\n"},
		{"password:\\Nhunter2x9\n", "password:[REDACTED:password]\n"},
		{"password: C:\\Names\\Tmp\n", "password: [REDACTED:password]\n"},
		{"password:\\nhunter2x9\n", "password:\\n[REDACTED:password]\n"},
		{"password:\\r\\nhunter2x9\n", "password:\\r\\n[REDACTED:password]\n"},
		{"password: \\r\\n hunter2x9\n", "password: \\r\\n [REDACTED:password]\n"},
		{"password: \\t\\nhunter2x9\n", "password: \\t\\n[REDACTED:password]\n"},
	} {
		if got := Secrets(c.text); got != c.want {
			t.Errorf("%q: Secrets wrote %q, want %q", c.text, got, c.want)
		}
		if got := streamed(c.text, nil); got != c.want {
			t.Errorf("%q: the stream wrote %q, want %q", c.text, got, c.want)
		}
	}
}

// THE TRAIL SPLITS WHERE THE VALUE'S LINES DO: what a password's match reads
// after its separator is whitespace and the escaped breaks [escapedBreakAt]
// reads, in that case alone, by its pattern and by hand alike; no escaped
// spacing that is no break is the trail's, and every spelling of it alone is
// spacing to the value's read ([pastSpacing]). Read apart, the
// trail took a lone `\r` a line below began with, and the read of that line
// took it for the value.
//
// Mutation: read the trail in either case, or put a lone `\r` in it, and a
// spelling here ends elsewhere.
func TestTheTrailSplitsWhereTheValuesLinesDo(t *testing.T) {
	t.Parallel()
	candidates := append([]string{`\n`, `\r\n`, `\N`, `\R`, `\R\N`, `\r\N`, `\r\r\n`, `\`, `\\n`, `\n\n`, `\r\n\n`}, spacingSpellings...)
	for _, e := range candidates {
		text := "password:" + e + "x"
		sep := len("password:")
		want := sep
		for n := escapedBreakAt(text, want); n > 0; n = escapedBreakAt(text, want) {
			want += n
		}
		if got := sep + passwordTrailAt().FindStringIndex(text[sep:])[1]; got != want {
			t.Errorf("%q: the trail's pattern ends at %d, the escaped breaks at %d", text, got, want)
		}
		if got := passwordTrailEnd(text, sep); got != want {
			t.Errorf("%q: the trail read by hand ends at %d, the escaped breaks at %d", text, got, want)
		}
	}
	for _, e := range spacingSpellings {
		for _, text := range []string{e, e + " ", e + "\n", e + `\n`} {
			if got := pastSpacing(text, 0, len(text), false, false); got < len(e) {
				t.Errorf("%q: read past to %d, short of the spacing's %d", text, got, len(e))
			}
		}
	}
}

// THE LIST SAYS WHAT ITS COMMENT SAYS: [escapedSpacing] reads an escape as
// spacing exactly where it spells a code point at or below U+0020 or U+007F, in
// each of its syntaxes and in either case, and a single letter only among
// `0abefnrtv`.
//
// Mutation: drop a syntax, widen a code's range, or add a letter, and a
// spelling here is read otherwise.
func TestEscapedSpacingIsWhitespaceAndControlCharactersAlone(t *testing.T) {
	t.Parallel()
	spacing := func(c int) bool { return c <= 0x20 || c == 0x7F }
	check := func(word string, want bool) {
		t.Helper()
		if got := spacingWordPattern().MatchString(word); got != want {
			t.Errorf("%q: read as spacing %v, want %v", word, got, want)
		}
	}
	for c := 0x21; c < 0x7F; c++ {
		check(`\`+string(rune(c)), strings.ContainsRune("0abefnrtvABEFNRTV", rune(c)))
	}
	for c := range 0x100 {
		check(fmt.Sprintf(`\x%02x`, c), spacing(c))
		check(fmt.Sprintf(`\X%02X`, c), spacing(c))
	}
	for c := range 0x10000 {
		check(fmt.Sprintf(`\u%04x`, c), spacing(c))
		check(fmt.Sprintf(`\U%04X`, c), spacing(c))
	}
	for _, c := range []int{0, 0x9, 0x1b, 0x20, 0x21, 0x7E, 0x7F, 0x80, 0x120, 0x10009} {
		check(fmt.Sprintf(`\U%08X`, c), spacing(c))
		for width := 1; width <= 6; width++ {
			if w := fmt.Sprintf("%0*x", width, c); len(w) == width {
				check(`\u{`+w+`}`, spacing(c))
			}
		}
		check(fmt.Sprintf(`\u{%07x}`, c), false)
	}
}

// A RUN OF ESCAPED SPACING THE READ'S REACH CUTS IS A WORD: one that reaches
// [MaxReach] past the key with text beyond it may be glued to a value there,
// so it is read as the value and hidden; at the text's true end it is
// spacing, and nothing is hidden. Secrets and a Stream, cut across the run,
// agree on both.
//
// Mutation: read a word the reach cuts as spacing ([pastSpacing]'s cut), and
// the run is shown.
func TestARunOfEscapedSpacingTheReachCutsIsAWord(t *testing.T) {
	t.Parallel()
	run := strings.Repeat(`\t`, 40)
	key := "password:"
	pad := strings.Repeat(" ", MaxReach-len(key)-len(run)/2)
	for _, tail := range []string{"hunter2x9\n", " hunter2x9\n"} {
		text := key + pad + run + tail
		want := Secrets(text)
		if strings.Contains(want, `\t`) {
			t.Errorf("tail %q: the run the reach cuts is shown", tail)
		}
		if !strings.HasSuffix(tail, " hunter2x9\n") && strings.Contains(want, "hunter2x9") {
			t.Errorf("tail %q: the value glued to the run is shown", tail)
		}
		at := len(key) + len(pad)
		for _, cut := range [][]int{nil, {at + 1}, {at + len(run)/2}, {at + len(run) - 1}} {
			if got := streamed(text, cut); got != want {
				t.Errorf("tail %q, cut at %v: the stream wrote %s", tail, cut, parted(got, want))
			}
		}
	}
	for _, text := range []string{key + " " + run, key + " " + `\t`, key + " " + run + "\n"} {
		if got := Secrets(text); got != text {
			t.Errorf("%q: Secrets wrote %q at the text's end, where the run is spacing", text, got)
		}
		if got := streamed(text, []int{len(text) - 1}); got != text {
			t.Errorf("%q: the stream wrote %q at the text's end", text, got)
		}
	}
}

// A PASSWORD'S TRAIL IS CLAIMED IN PIECES AS THE WHOLE TEXT CLAIMS IT, across
// a window's end inside an escaped break: a trail longer than a stage's reach
// runs to a window's end, which can part `\r` from the `\n` that makes it a
// break, and the key's claim still ends where the whole text's does
// ([ruleStage.carryTrail]).
//
// Mutation: wait on a lone backslash alone at a window's end, and a claim ends
// short of the whole text's.
func TestAPasswordsTrailIsClaimedAcrossAWindowsEndInsideAnEscapedBreak(t *testing.T) {
	t.Parallel()
	password := rules()[len(rules())-1]
	for _, unit := range []string{`\r\n`, ` \r\n`, `\r\n `, `  \r\n`, `\r\n   `} {
		for pad := range 2 * len(unit) {
			text := strings.Repeat("x", pad) + " password:" +
				strings.Repeat(unit, (stageReach+2*stageStep)/len(unit)) + "hunter2x9\n"
			want := map[int]int{}
			_, words, _ := claimed(text)
			for _, w := range words {
				want[w[0]] = w[1]
			}
			src := &claimSource{keys: &keyStage{hold: 1 << 40, floor: -1}}
			st := newRuleStage(ruleStage{r: password, mode: reads, raw: &rawMap{}, src: src})
			for at := 0; at < len(text); at += pieceBytes {
				// In pieces, as a stream hands them: a stage holds a few
				// windows of its input and a piece ([stageBytes]), and
				// the trail runs past more.
				st.putString(text[at:min(len(text), at+pieceBytes)])
				st.took(nil)
			}
			st.close()
			l := &src.list
			if l.words.len() == 0 {
				t.Errorf("unit %q, pad %d: the stage claimed no key", unit, pad)
			}
			for i := l.words.gone; i < l.words.end; i++ {
				cw := l.word(i)
				if end, ok := want[int(cw[0])]; !ok || end != int(cw[1]) {
					t.Errorf("unit %q, pad %d: the stage claimed the key at %d to %d, the whole text to %d (%v)",
						unit, pad, cw[0], cw[1], end, ok)
				}
			}
		}
	}
}
