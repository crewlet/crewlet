package redact

import (
	"bytes"
	"cmp"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Known finds values the caller KNOWS are secret in text, whatever wrote it:
// as they are, and as a JSON string holds them, up to [knownDepth] strings deep.
//
// THE TEXT IS DECODED, NEVER THE VALUE ENCODED: encoders differ in what they
// escape (Go `&`, `<` and `>`, Python every character past ASCII, PHP `/`, .NET
// `+` and `'`, its hex in capitals), and each string around another escapes
// again, so a list of forms is one encoder short however long it is.
type Known struct {
	// byFirst is the values by their first byte, longest first, so one that
	// begins with another is found whole.
	byFirst [256][]knownValue
	values  []knownValue
	longest int
}

// knownDepth is how many JSON strings deep a value is found: a tool that prints
// a document holding a document, in a record kept as its text.
const knownDepth = 3

type knownValue struct {
	b []byte
	// most is the longest text read for it.
	most int
	// escaped says some encoder escapes a byte of it.
	escaped bool
}

// NewKnown is the finder of values, empty ones dropped, none read further than
// most bytes of text, or than its own length where that is more. A value that is
// not UTF-8 is also found as an encoder writes it, U+FFFD for each invalid byte.
func NewKnown(values []string, most int) *Known {
	k := &Known{}
	seen := map[string]bool{"": true}
	for _, v := range values {
		for _, v := range []string{v, string([]rune(v))} {
			if seen[v] {
				continue
			}
			seen[v] = true
			k.values = append(k.values, knownValue{b: []byte(v), most: max(len(v), min(spelledMost(v), most)),
				escaped: strings.ContainsFunc(v, func(r rune) bool {
					return r < ' ' || r >= 0x7f || strings.ContainsRune("\"\\/&<>+='`", r)
				})})
		}
	}
	slices.SortStableFunc(k.values, func(a, b knownValue) int { return cmp.Compare(len(b.b), len(a.b)) })
	for _, v := range k.values {
		k.byFirst[v.b[0]] = append(k.byFirst[v.b[0]], v)
		k.longest = max(k.longest, v.most)
	}
	return k
}

// spelledMost is the most bytes [knownDepth] JSON strings spell v in, by any
// encoder: a quote its escape and that escape's own (`\"`, then `\\\"`, then
// `\\\\\\\u0022`), any other character a `\uXXXX` whose backslash is doubled
// twice, one past U+FFFF two of them.
func spelledMost(v string) int {
	n := 0
	for _, r := range v {
		switch {
		case r < utf8.RuneSelf:
			n += 12
		case r <= 0xffff:
			n += 9
		default:
			n += 18
		}
	}
	return n
}

// Longest is the most bytes of text [Known.Match] reads.
func (k *Known) Longest() int { return k.longest }

// Match is how many bytes of text, from its start, spell a value, the longest
// value that begins there, and 0 for none. It reads no byte past
// [Known.Longest], so a text that arrives in pieces is decided by that many.
func (k *Known) Match(text []byte) int {
	if len(text) == 0 {
		return 0
	}
	if text[0] != '\\' {
		return first(k.byFirst[text[0]], text)
	}
	// AN ESCAPE, or a value's own backslash: what it stands for at each depth
	// says which values may begin here.
	n := first(k.byFirst['\\'], text)
	for depth := 1; depth <= knownDepth; depth++ {
		d := unescaper{text: text}
		if c, ok := d.next(depth); ok {
			n = max(n, first(k.byFirst[c], text))
		}
	}
	return n
}

// first is how many bytes of text spell the first of values it begins with.
func first(values []knownValue, text []byte) int {
	for i := range values {
		if n := values[i].spelled(text); n > 0 {
			return n
		}
	}
	return 0
}

// spelled is how many bytes of text, from its start, spell v, 0 where none do.
// THE LONGEST SPELLING, not the first: a value ending in a backslash is spelled
// by one backslash of a JSON string's two, and taking that one out leaves the
// other to escape what follows.
func (v *knownValue) spelled(text []byte) int {
	text = text[:min(len(text), v.most)]
	same := 0
	for same < len(v.b) && same < len(text) && text[same] == v.b[same] {
		same++
	}
	n := 0
	if same == len(v.b) {
		n = same
	}
	if bytes.IndexByte(text[:min(same+1, len(text))], '\\') < 0 {
		return n // no escape up to where they part, so none spells it
	}
	for depth := 1; depth <= knownDepth; depth++ {
		d := unescaper{text: text}
		at := 0
		for at < len(v.b) {
			if c, ok := d.next(depth); !ok || c != v.b[at] {
				break
			}
			at++
		}
		if at == len(v.b) {
			n = max(n, d.at)
		}
	}
	return n
}

// Within reports whether b holds a value, in any spelling [Known.Match] finds.
func (k *Known) Within(b []byte) bool {
	for i := range k.values {
		v := &k.values[i]
		if bytes.Contains(b, v.b) {
			return true
		}
		// ONLY A VALUE AN ENCODER ESCAPES is looked for a place at a time: a
		// home's files run to hundreds of megabytes.
		if v.escaped && (v.from(b, v.b[0]) || v.b[0] != '\\' && v.from(b, '\\')) {
			return true
		}
	}
	return false
}

// from reports whether b spells v from one of its bytes c.
func (v *knownValue) from(b []byte, c byte) bool {
	for {
		at := bytes.IndexByte(b, c)
		if at < 0 {
			return false
		}
		if b = b[at:]; v.spelled(b) > 0 {
			return true
		}
		b = b[1:]
	}
}

// Replace is text with marker for each value in it, leftmost first.
func (k *Known) Replace(text, marker string) string {
	b := []byte(text)
	var out strings.Builder
	last := 0
	for at := 0; at < len(b); {
		n := k.Match(b[at:])
		if n == 0 {
			at++
			continue
		}
		out.Write(b[last:at])
		out.WriteString(marker)
		at += n
		last = at
	}
	if last == 0 {
		return text
	}
	out.Write(b[last:])
	return out.String()
}

// unescaper reads text as the string that many JSON strings around it hold, a
// byte at a time: each depth decodes what the one outside it answers.
type unescaper struct {
	text []byte
	at   int
	// pending is what is left at each depth of a character decoded past ASCII,
	// from its next byte to its end.
	pending  [knownDepth][utf8.UTFMax]byte
	from, to [knownDepth]int
}

// next is the next byte of the text decoded depth times, false where the text
// ends or holds what no encoder writes.
func (d *unescaper) next(depth int) (byte, bool) {
	if depth == 0 {
		if d.at >= len(d.text) {
			return 0, false
		}
		d.at++
		return d.text[d.at-1], true
	}
	in := depth - 1
	if at := d.from[in]; at < d.to[in] {
		d.from[in]++
		return d.pending[in][at], true
	}
	c, ok := d.next(in)
	if !ok || c != '\\' {
		return c, ok
	}
	if c, ok = d.next(in); !ok {
		return 0, false
	}
	switch c {
	case '"', '\\', '/':
		return c, true
	case 'b':
		return '\b', true
	case 'f':
		return '\f', true
	case 'n':
		return '\n', true
	case 'r':
		return '\r', true
	case 't':
		return '\t', true
	case 'u':
	default:
		return 0, false
	}
	r, ok := d.hex(in)
	if ok && utf16.IsSurrogate(r) {
		r, ok = d.pair(in, r)
	}
	if !ok {
		return 0, false
	}
	d.from[in], d.to[in] = 1, utf8.EncodeRune(d.pending[in][:], r)
	return d.pending[in][0], true
}

// pair is the character high and the escape after it spell together.
func (d *unescaper) pair(in int, high rune) (rune, bool) {
	for _, want := range []byte(`\u`) {
		if c, ok := d.next(in); !ok || c != want {
			return 0, false
		}
	}
	low, ok := d.hex(in)
	r := utf16.DecodeRune(high, low)
	return r, ok && r != utf8.RuneError
}

// hex is the four hex digits of a `\u` escape, in either case.
func (d *unescaper) hex(in int) (rune, bool) {
	var r rune
	for range 4 {
		c, ok := d.next(in)
		switch {
		case !ok:
			return 0, false
		case c >= '0' && c <= '9':
			r = r<<4 | rune(c-'0')
		case c|0x20 >= 'a' && c|0x20 <= 'f':
			r = r<<4 | rune(c|0x20-'a'+10)
		default:
			return 0, false
		}
	}
	return r, true
}
