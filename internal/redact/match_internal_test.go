package redact

import (
	"regexp/syntax"
	"strings"
	"testing"
	"unicode/utf8"
)

// shortestText is a text re matches of the fewest bytes, read off its
// simplified syntax: each class's narrowest first rune, an optional or
// starred part left out (Simplify writes a counted repeat out as copies).
func shortestText(t *testing.T, re *syntax.Regexp) string {
	t.Helper()
	switch re.Op {
	case syntax.OpLiteral:
		return string(re.Rune)
	case syntax.OpCharClass:
		pick := re.Rune[0]
		for i := 0; i < len(re.Rune); i += 2 {
			if utf8.RuneLen(re.Rune[i]) < utf8.RuneLen(pick) {
				pick = re.Rune[i]
			}
		}
		return string(pick)
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return "a"
	case syntax.OpConcat:
		var b strings.Builder
		for _, sub := range re.Sub {
			b.WriteString(shortestText(t, sub))
		}
		return b.String()
	case syntax.OpAlternate:
		best := ""
		for i, sub := range re.Sub {
			if s := shortestText(t, sub); i == 0 || len(s) < len(best) {
				best = s
			}
		}
		return best
	case syntax.OpCapture, syntax.OpPlus:
		return shortestText(t, re.Sub[0])
	}
	return ""
}

// shortestOfRule is the shortest text the pattern re reads.
func shortestOfRule(t *testing.T, re interface{ String() string }) string {
	t.Helper()
	parsed, err := syntax.Parse(re.String(), syntax.Perl)
	if err != nil {
		t.Fatal(err)
	}
	return shortestText(t, parsed.Simplify())
}

// ruleTexts is, for each rule of the table and a key's block, the shortest
// text it reads: a keyed rule's key and separator with the shortest value it
// takes, a key's block its two armour lines; each with where its match
// begins and whether its rule keeps a prefix it does not mark.
func ruleTexts(t *testing.T) []ruleText {
	t.Helper()
	var all []ruleText
	for _, r := range rules() {
		short := shortestOfRule(t, r.pattern)
		all = append(all, ruleText{r.with, short + shortestValue(r), r.value != nil})
	}
	block := shortestOfRule(t, keyBegin()) + "\n" + shortestOfRule(t, keyEnd())
	return append(all, ruleText{keyMarker, block, false})
}

// shortestValue is the shortest value the rule r takes after its key, and what
// ends one that needs an end; nothing for a token's rule.
func shortestValue(r rule) string {
	switch {
	case r.value == nil:
		return ""
	case r.valueIn != nil:
		return strings.Repeat("aB3/", awsSecretMin/4)
	case r.keyed == addressRule():
		return "x@"
	}
	return "x"
}

type ruleText struct {
	with, text string
	keyed      bool
}

type matchLog struct{ pieces []matchPiece }

type matchPiece struct {
	from, to, match int
	marker          bool
}

func (l *matchLog) WriteMatch(_ []byte, from, to, match int, marker bool) error {
	l.pieces = append(l.pieces, matchPiece{from, to, match, marker})
	return nil
}

// EVERY MARKER NAMES WHERE ITS RULE BEGAN READING IT, never inside the stretch
// it marks: for each rule of the table and a key's block, generated from the
// table so a new rule is read too, its shortest text, after other words and
// written whole and a byte at a time, is marked by a marker whose match is
// where the text begins; at the marker for a rule that replaces all it
// matches, and before it, at its key, for a keyed rule, which keeps its key
// and separator. A reader holding a stretch apart from the rules
// (internal/sandbox/executor's text way) judges a marker by its match, so a
// keyed rule whose key lies before the stretch redacts it.
//
// Mutation: name a keyed marker's match where its value begins, or a match
// past its marker, and a case goes red.
func TestEveryMarkerNamesWhereItsRuleBeganReadingIt(t *testing.T) {
	t.Parallel()
	const lead = "some words then "
	read := 0
	for _, rt := range ruleTexts(t) {
		text := lead + rt.text + "\n"
		if Secrets(text) == text {
			continue
		}
		read++
		for _, step := range []int{len(text), 1} {
			var log matchLog
			s := NewMatchStream(&log)
			for at := 0; at < len(text); at += step {
				if _, err := s.Write([]byte(text[at:min(len(text), at+step)])); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, p := range log.pieces {
				switch {
				case !p.marker:
					continue
				case p.match > p.from:
					t.Errorf("%s, written %d at a time: a marker at %d..%d names its match at %d, inside it",
						rt.with, step, p.from, p.to, p.match)
				case p.match == len(lead) && (p.match < p.from) == rt.keyed:
					found = true
				}
			}
			if !found {
				t.Errorf("%s, written %d at a time, %q: no marker names its match at %d, where the text begins "+
					"(keyed %v): %+v", rt.with, step, text, len(lead), rt.keyed, log.pieces)
			}
		}
	}
	if read < len(rules())/2 {
		t.Errorf("the premise: only %d of %d rules' shortest texts are redacted", read, len(rules()))
	}
}

// A MATCH STREAM'S OPEN MARKER IS NAMED BEFORE IT IS HANDED: a keyed value
// still being read, once the text has run past every stage's hold, is open at
// the stream's end with its match at its key, and one closed is no longer
// open.
//
// Mutation: answer no open marker, or its value's start as its match, and the
// case goes red.
func TestAMatchStreamNamesTheMarkerItHoldsOpen(t *testing.T) {
	t.Parallel()
	const key = `"password": "`
	text := "words " + key + strings.Repeat("A", 2*holdBytes())
	var log matchLog
	s := NewMatchStream(&log)
	if _, err := s.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	// The key's word begins past its quote, and the value's marker takes
	// the quote that opens it.
	raw, match, ok := s.OpenMatch()
	if wantRaw, wantMatch := len("words "+key)-1, len(`words "`); !ok || match != wantMatch || raw != wantRaw {
		t.Fatalf("the open marker: raw %d, match %d, open %v; want raw %d, match %d", raw, match, ok,
			wantRaw, wantMatch)
	}
	if _, err := s.Write([]byte("\" and on\n")); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := s.OpenMatch(); ok {
		t.Error("a closed stream still names a marker open")
	}
}
