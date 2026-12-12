package redact

import (
	"strings"
	"testing"
)

// THE GROWTH BOUND IS THE MOST ANY RULE MAKES OF THE TEXT IT READS: over the
// rule and marker tables, the shortest text each rule's pattern reads (a
// keyed rule's with the shortest value it takes, a key's block its two armour
// lines, a token cut at a key, [cutTokensGrow]) is no longer than
// [shortestMatch] says, and what [Secrets] makes of it grows by at most
// [GrowthBound]'s num/den, as does each piece a value adds after an escaped
// break; and a piece of a value or a rule's shortest text reaches the bound.
//
// Mutation: count a keyed rule's value as its marker's length, or leave out
// of the bound the piece or the rule that reaches it, and a case goes red. A
// key's block is below the bound, so its case, not the bound's reach, holds it.
func TestTheGrowthBoundIsTheMostAnyRuleMakesOfWhatItReads(t *testing.T) {
	t.Parallel()
	num, den := GrowthBound()
	if num < den || den < 1 {
		t.Fatalf("the growth bound %d/%d is below one", num, den)
	}
	reached, read := false, 0
	check := func(what, text string) {
		t.Helper()
		got := Secrets(text)
		if got == text {
			return
		}
		read++
		if len(got)*den > num*len(text) {
			t.Errorf("%s: %q becomes %q, %d bytes of %d, past %d/%d", what, text, got, len(got), len(text),
				num, den)
		}
		if len(got)*den == num*len(text) {
			reached = true
		}
	}
	for _, r := range rules() {
		short := shortestOfRule(t, r.pattern)
		if len(short) != shortestMatch(r.pattern) {
			t.Errorf("%s: its shortest text %q is %d bytes, and shortestMatch says %d", r.with, short, len(short),
				shortestMatch(r.pattern))
		}
		switch {
		case r.value == nil:
			check(r.with, short)
		case r.valueIn != nil:
			check(r.with, short+strings.Repeat("aB3/", awsSecretMin/4))
		default:
			check(r.with, short+"x")
		}
		for _, b := range escapedBreaks {
			if !valueCrosses(r, b) {
				continue
			}
			// In a string, whose breaks a value is written apart at
			// ([keyLayer]).
			one := `"` + short + "x" + b + "x"
			two := one + b + "x"
			check(r.with+" across "+b, two)
			piece, in := len(Secrets(two))-len(Secrets(one)), len(b)+1
			if piece*den > num*in {
				t.Errorf("%s: a piece after %s adds %d bytes for %d, past %d/%d", r.with, b, piece, in, num, den)
			}
			if piece*den == num*in {
				reached = true
			}
		}
	}
	check(keyMarker, shortestOfRule(t, keyBegin())+"\n"+shortestOfRule(t, keyEnd()))
	cutTokensGrow(t, check)
	if read < len(rules())/2 {
		t.Errorf("the premise: only %d of %d rules' shortest texts are redacted", read, len(rules()))
	}
	if !reached {
		t.Errorf("no rule's shortest text grows by %d/%d, so the bound is looser than the tables make it", num, den)
	}
}

// cutTokensGrow checks, under check, every token's rule joined to every key a
// rule with a value reads, its first separator and the shortest value that
// rule takes, the key spelling as much of the token's shortest match as the
// token's rule still reads, and holds each, the token cut at the key and the
// value redacted, within the most [cutGrowth] says of that token's rule; and
// with no separator, the key and its value inside the token's run
// ([keyAndValueInsideARun]). [cutGrowth] covers both shapes for every pair.
//
// Mutation: leave the key's marker or the token's bytes out of [cutGrowth],
// or the shape with the value inside the run, and a case goes red.
func cutTokensGrow(t *testing.T, check func(what, text string)) {
	t.Helper()
	read := 0
	for _, tr := range rules() {
		if tr.value != nil {
			continue
		}
		num, den := 0, 1
		for _, k := range rules() {
			if k.value == nil {
				continue
			}
			out, in := cutGrowth(tr, k)
			if out*den > num*in {
				num, den = out, in
			}
			s, least, markers := shortestMatch(tr.pattern), valueLeast(k), len(tr.with)+len(k.with)
			if s-1-least >= 1 && (markers+s-1-least)*in > out*s {
				t.Errorf("%s cut at %s's key: its figure %d/%d is short of a key and value inside its run, %d/%d",
					tr.with, k.with, out, in, markers+s-1-least, s)
			}
		}
		short := shortestOfRule(t, tr.pattern)
		for _, k := range keyedTexts(t) {
			value := "x"
			if strings.HasPrefix(strings.ToLower(k.text), "aws_s") {
				value = strings.Repeat("aB3/", awsSecretMin/4)
			}
			o := min(len(k.text), len(short)-1)
			for ; o > 0; o-- {
				if loc := tr.pattern.FindStringIndex(short[:len(short)-o] + k.text); loc != nil && loc[0] == 0 &&
					loc[1] == len(short)-o+len(k.text) {
					break
				}
			}
			text := short[:len(short)-o] + k.text + k.separators[0] + value
			got := Secrets(text)
			if !strings.HasPrefix(got, tr.with) || strings.HasSuffix(got, value) {
				continue
			}
			read++
			check(tr.with+" cut at "+k.text, text)
			if len(got)*den > num*len(text) {
				t.Errorf("%s cut at %q: %q becomes %q, past its cut's %d/%d", tr.with, k.text, text, got, num, den)
			}
		}
	}
	if read < len(rules())/2 {
		t.Errorf("the premise: only %d tokens cut at a key are redacted so", read)
	}
	keyAndValueInsideARun(t, check)
}

// keyAndValueInsideARun checks, under check, every token's rule whose shortest
// match holds, from its second byte on, a key a rule with a value reads, no
// separator, and that rule's shortest value or a few bytes more, the rest of
// the match after it or not: each redacted text within the bound.
func keyAndValueInsideARun(t *testing.T, check func(what, text string)) {
	t.Helper()
	for _, tr := range rules() {
		if tr.value != nil {
			continue
		}
		short := shortestOfRule(t, tr.pattern)
		for _, k := range keyedTexts(t) {
			values := []string{"x", "x7", "x7Zq"}
			if strings.HasPrefix(strings.ToLower(k.text), "aws_s") {
				values = []string{strings.Repeat("aB3/", awsSecretMin/4)}
			}
			for _, v := range values {
				for o := 1; o < len(short); o++ {
					for _, rest := range []string{"", short[len(short)-o:]} {
						check(tr.with+" running into "+k.text, short[:len(short)-o]+k.text+v+rest)
					}
				}
			}
		}
	}
}

// A VALUE READ ON ACROSS ITS ESCAPED BREAKS GROWS WITHIN THE BOUND, however
// many it holds: each piece between them is its own marker
// ([escapedBreaks], [valuePiece]), so a password's value of one byte after
// each break, in a string or in JSON written in that string, approaches the
// bound and never passes it.
//
// Mutation: leave the pieces out of [GrowthBound] and every spelling goes red.
func TestTheGrowthBoundHoldsAcrossAValuesEscapedBreaks(t *testing.T) {
	t.Parallel()
	num, den := GrowthBound()
	read := 0
	for _, r := range rules() {
		if r.value == nil {
			continue
		}
		short := shortestOfRule(t, r.pattern)
		for _, b := range []struct{ quote, brk string }{{`"`, `\n`}, {`"`, `\r\n`}, {`\"`, `\\n`}, {`\"`, `\\r\\n`}} {
			in := b.quote + short + "a" + strings.Repeat(b.brk+"a", 1000)
			got := Secrets(in)
			if strings.Count(got, r.with) > 1 {
				read++
			}
			if len(got)*den > num*len(in) {
				t.Errorf("%s across %s: %d bytes become %d, past %d/%d", r.with, b.brk, len(in), len(got), num, den)
			}
		}
	}
	if read == 0 {
		t.Error("the premise: no value is read on across an escaped break")
	}
}
