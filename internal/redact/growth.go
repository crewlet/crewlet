package redact

import (
	"regexp/syntax"
	"unicode/utf8"
)

// GrowthBound is the most [Secrets] makes of a text, per byte it reads, as
// the fraction num/den: over every rule, what its shortest occurrence becomes
// over that occurrence's own bytes. A token's rule writes its marker for its
// whole match; a key's rule (a password's, an AWS secret's) keeps its key and
// separator and writes its marker for the shortest value it takes; a private
// key's block is its marker for both armour lines. A reader holding a text's
// size before its redaction holds what the redaction keeps of it within this
// (internal/sandbox/executor's box count of a session's text).
func GrowthBound() (num, den int) {
	num, den = 1, 1
	most := func(out, in int) {
		if out*den > num*in {
			num, den = out, in
		}
	}
	for _, r := range rules() {
		short := shortestMatch(r.pattern)
		switch {
		case r.value == nil:
			most(len(r.with), short)
		case r.valueIn != nil:
			most(short+len(r.with), short+awsSecretMin)
		default:
			most(short+len(r.with), short+1)
		}
	}
	most(len(keyMarker), shortestMatch(keyBegin())+shortestMatch(keyEnd()))
	return num, den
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
