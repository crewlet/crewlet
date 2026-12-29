package module

import (
	"fmt"
	"regexp/syntax"
	"strings"
	"unicode"
)

// InBrowser is the shape's pattern for a form that marks a wrong value as its
// field is left: a JavaScript one for the `u` flag, held to the whole value.
// "" is one that only the save judges, as it judges every value either way.
//
// WRITTEN FROM THE PARSED PATTERN, since JavaScript reads `(?P<name>…)` not at
// all and `\s` as more than Go does. A browser tries a wrong value every way a
// pattern can take it, so ONE RULE keeps the ways from doubling with each
// character: a group that may come more than once holds no `|` and no repeat of
// a varying length.
func (s *Shape) InBrowser() string {
	if s == nil || s.source == "" {
		return ""
	}
	tree, err := syntax.Parse(s.source, syntax.Perl)
	if err != nil {
		return ""
	}
	var b strings.Builder
	if !script(&b, tree, false) {
		return ""
	}
	return b.String()
}

// script writes one node, and reports false for what a browser is not given.
// again is inside a group that may come more than once.
func script(b *strings.Builder, re *syntax.Regexp, again bool) bool {
	lo, hi, between := 1, 1, ""
	switch re.Op {
	case syntax.OpEmptyMatch:
		return true
	case syntax.OpLiteral:
		for _, r := range re.Rune {
			writeRune(b, r)
		}
		return re.Flags&syntax.FoldCase == 0
	case syntax.OpCharClass:
		b.WriteString("[")
		for i := 0; i+1 < len(re.Rune); i += 2 {
			writeRune(b, re.Rune[i])
			b.WriteString("-")
			writeRune(b, re.Rune[i+1])
		}
		b.WriteString("]")
		return len(re.Rune) > 0
	case syntax.OpCapture, syntax.OpConcat:
	case syntax.OpAlternate:
		between = "|"
	case syntax.OpStar:
		lo, hi = 0, -1
	case syntax.OpPlus:
		hi = -1
	case syntax.OpQuest:
		lo = 0
	case syntax.OpRepeat:
		lo, hi = re.Min, re.Max
	default:
		return false
	}
	if again && (lo != hi || between != "") {
		return false
	}
	b.WriteString("(?:")
	for i, sub := range re.Sub {
		if i > 0 {
			b.WriteString(between)
		}
		if !script(b, sub, again || hi < 0 || hi > 1) {
			return false
		}
	}
	b.WriteString(")")
	switch {
	case hi < 0:
		fmt.Fprintf(b, "{%d,}", lo)
	case lo != 1 || hi != 1:
		fmt.Fprintf(b, "{%d,%d}", lo, hi)
	}
	return true
}

// writeRune writes a letter or a digit as it is, and all else by its number,
// which means itself in a class and outside one.
func writeRune(b *strings.Builder, r rune) {
	if r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
		b.WriteRune(r)
		return
	}
	fmt.Fprintf(b, `\u{%x}`, r)
}
