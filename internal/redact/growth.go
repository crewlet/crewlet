package redact

import (
	"regexp/syntax"
	"unicode/utf8"
)

// GrowthBound is the most [Secrets] makes of a text, per byte it reads, as
// the fraction num/den: over every rule, what its shortest occurrence becomes
// over that occurrence's own bytes. A token's rule writes its marker for its
// whole match, or for its bytes before a key it ran into ([cutGrowth]); a
// key's rule (a password's, an AWS secret's, an address's) keeps its key and separator and
// writes its marker for the shortest value it takes, and again for each piece
// of a value read on across an escaped break, the break kept ([valuePiece]);
// a private key's block is its marker for both armour lines. A reader holding
// a text's size before its redaction holds what the redaction keeps of it
// within this (internal/sandbox/executor's box count of a session's text).
func GrowthBound() (num, den int) {
	num, den = 1, 1
	most := func(out, in int) {
		if out*den > num*in {
			num, den = out, in
		}
	}
	for _, r := range rules() {
		short := shortestMatch(r.pattern)
		if r.value != nil {
			most(short+len(r.with), short+valueLeast(r))
			for _, b := range escapedBreaks {
				if valueCrosses(r, b) {
					most(valuePiece(r, b))
				}
			}
			continue
		}
		most(len(r.with), short)
		for _, k := range rules() {
			if k.keyHead != nil {
				most(cutGrowth(r, k))
			}
		}
	}
	most(len(keyMarker), shortestMatch(keyBegin())+shortestMatch(keyEnd()))
	return num, den
}

// valuePiece is what a key's rule r makes of a piece of its value after the
// escaped break b: the break as it stands and r's marker, for the break and
// the one byte a piece holds at least, a piece with none having no marker.
func valuePiece(r rule, b string) (out, in int) {
	return len(b) + len(r.with), len(b) + 1
}

// valueCrosses reports whether a rule r's value can hold the escaped break b:
// a password's, which [valueEnd] reads on across one, or a run of bytes
// ([rule.valueIn]) that admits every byte of b; and an address's none.
func valueCrosses(r rule, b string) bool {
	if r.valueIn == nil {
		return r.read
	}
	for i := range len(b) {
		if !r.valueIn(b[i]) {
			return false
		}
	}
	return true
}

// valueLeast is the fewest bytes of value a key's rule r takes.
func valueLeast(r rule) int {
	if r.valueIn != nil {
		return awsSecretMin
	}
	return 1
}

// cutGrowth is the most token rule t and key rule k make of what they read
// where t's match is cut at k's key ([keyCut]): t's marker for at least a
// byte, then k's key and separator kept and its marker. Over t's shortest
// match s, with A the two markers and v k's fewest value bytes, out/in is
// greatest with no separator and the key all of the match but its first byte,
// (A+s−1)/(s+v); or with the key and its value both inside the match, which
// the token's run goes on through, (A+s−1−v)/s. The greater bounds them all.
func cutGrowth(t, k rule) (out, in int) {
	short, least := shortestMatch(t.pattern), valueLeast(k)
	markers := len(t.with) + len(k.with)
	out, in = markers+short-1, short+least
	if inside := markers + short - 1 - least; short-1-least >= 1 && inside*in > out*short {
		return inside, short
	}
	return out, in
}

// shortestMatch is the fewest bytes re matches.
func shortestMatch(re interface{ String() string }) int {
	parsed, err := syntax.Parse(re.String(), syntax.Perl)
	if err != nil {
		panic("redact: a rule's pattern does not parse again: " + err.Error())
	}
	return shortestOf(parsed.Simplify())
}

// shortestOf is the fewest bytes re matches, read off its simplified syntax:
// Simplify writes a counted repeat out as copies and optional ones, so none is
// left to read, and an optional or starred part matches no bytes.
func shortestOf(re *syntax.Regexp) int {
	switch re.Op {
	case syntax.OpLiteral:
		n := 0
		for _, r := range re.Rune {
			n += utf8.RuneLen(r)
		}
		return n
	case syntax.OpCharClass:
		n := utf8.UTFMax
		for i := 0; i < len(re.Rune); i += 2 {
			n = min(n, utf8.RuneLen(re.Rune[i]))
		}
		return n
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return 1
	case syntax.OpConcat:
		n := 0
		for _, sub := range re.Sub {
			n += shortestOf(sub)
		}
		return n
	case syntax.OpAlternate:
		n := -1
		for _, sub := range re.Sub {
			if s := shortestOf(sub); n < 0 || s < n {
				n = s
			}
		}
		return max(n, 0)
	case syntax.OpCapture, syntax.OpPlus:
		return shortestOf(re.Sub[0])
	}
	return 0
}
