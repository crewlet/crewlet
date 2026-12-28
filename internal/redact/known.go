package redact

import (
	"bytes"
	"cmp"
	"fmt"
	"math"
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
// again, so a list of forms is one encoder short however long it is. NONE
// ESCAPES A LETTER OR A DIGIT ([plain]), the one rule here about encoders: an
// escape that spells one is no spelling of a value.
type Known struct {
	// byFirst is the values by their first byte, longest first, so one that
	// begins with another is found whole.
	byFirst [256][]knownValue
	values  []knownValue
	longest int
	// escapes says some value begins with a character an encoder may escape.
	escapes bool
}

// knownDepth is how many JSON strings deep a value is found: a tool that prints
// a document holding a document, in a record kept as its text.
const knownDepth = 3

type knownValue struct {
	b []byte
	// most is the longest text read for it.
	most int
	core []byte // [Core]
}

// plain reports whether r is a letter or a digit of ASCII, which every encoder
// writes as it is.
func plain(r rune) bool {
	return r >= '0' && r <= '9' || r|0x20 >= 'a' && r|0x20 <= 'z'
}

// Core is v's longest run of letters and digits ([plain]), which every spelling
// of it holds as it is: a text without it holds no v. Empty where v has none.
func Core(v string) string {
	core := ""
	for run := range strings.FieldsFuncSeq(v, func(r rune) bool { return !plain(r) }) {
		if len(run) > len(core) {
			core = run
		}
	}
	return core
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
				core: []byte(Core(v))})
		}
	}
	slices.SortStableFunc(k.values, func(a, b knownValue) int { return cmp.Compare(len(b.b), len(a.b)) })
	for _, v := range k.values {
		k.byFirst[v.b[0]] = append(k.byFirst[v.b[0]], v)
		k.longest = max(k.longest, v.most)
		k.escapes = k.escapes || !plain(rune(v.b[0]))
	}
	return k
}

// Withhold is text with marker for each of values in it, as [Known] finds them:
// for a line that quotes what somebody answered who was sent them.
func Withhold(text, marker string, values ...string) string {
	return NewKnown(values, math.MaxInt).Replace(text, marker)
}

// spelledMost is the most bytes [knownDepth] JSON strings spell v in, by any
// encoder: a letter or a digit itself; a quote its escape and that escape's own
// (`\"`, then `\\\"`, then `\\\\\\\u0022`); any other character a `\uXXXX` whose
// backslash is doubled twice, one past U+FFFF two of them.
func spelledMost(v string) int {
	n := 0
	for _, r := range v {
		switch {
		case plain(r):
			n++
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

// letters is the escapes that spell a character by a letter, not by its hex.
var letters = map[rune]string{'\b': "b", '\f': "f", '\n': "n", '\r': "r", '\t': "t"}

// Pattern is v as a POSIX extended regular expression, for a box with grep
// alone: every spelling [Known] finds, at any depth. A [plain] character stands
// for itself, any other for itself or for its escape, each after a run of
// backslashes. It reads bytes, so grep runs in the C locale.
func Pattern(v string) string {
	var b strings.Builder
	for at, r := range v {
		if plain(r) {
			b.WriteRune(r)
			continue
		}
		_, size := utf8.DecodeRuneInString(v[at:])
		raw := v[at : at+size]
		switch {
		case r == '\\':
			raw = `\\+`
		case r == '^':
			raw = `\\*\^`
		case r >= ' ' && r < 0x7f:
			// In brackets, never behind a backslash: `\<` is an operator of GNU's.
			raw = `\\*[` + raw + `]`
		case r == utf8.RuneError && size == 1:
			raw += "|\ufffd"
		}
		b.WriteString("(" + raw)
		if l := letters[r]; l != "" {
			b.WriteString(`|\\+` + l)
		}
		b.WriteByte('|')
		for _, unit := range utf16.Encode([]rune{r}) {
			b.WriteString(`\\+u`)
			for _, digit := range fmt.Sprintf("%04x", unit) {
				if digit >= 'a' {
					b.WriteString("[" + string(digit) + string(digit-0x20) + "]")
				} else {
					b.WriteRune(digit)
				}
			}
		}
		b.WriteByte(')')
	}
	return b.String()
}

// KeyLines is the body of every private key value holds in PEM armour, a line at
// a time: a key a tool wrote again, indented or one line to a string, holds each
// line and never the whole. A HEADER OF THE BLOCK IS NO LINE OF IT, nor is a
// body's first line where more follow, which a key's format fills: the same in
// every key of OpenSSH's, so another key's file would read as this one's.
func KeyLines(value string) []string {
	var out []string
	// A key in a JSON document is one string of it, its line breaks escaped.
	for _, block := range keyBegin().Split(strings.ReplaceAll(value, `\n`, "\n"), -1)[1:] {
		if end := keyEnd().FindStringIndex(block); end != nil {
			block = block[:end[0]]
		}
		var body []string
		for line := range strings.Lines(block) {
			if line = strings.TrimSpace(line); line != "" && !strings.ContainsAny(line, " :") {
				body = append(body, line)
			}
		}
		if len(body) > 1 {
			body = body[1:]
		}
		out = append(out, body...)
	}
	return out
}

// Lines is what a reader of one line at a time looks for of values: each of their
// lines at least [minDerivedSecret] bytes long, once, trimmed. A PRIVATE KEY IS
// LOOKED FOR BY ITS OWN LINES ([KeyLines]): never its armour, a header or a first
// line that another key may share.
func Lines(values []string) []string {
	var lines []string
	add := func(from []string) (any bool) {
		for _, l := range from {
			if l = strings.TrimSpace(l); len(l) < minDerivedSecret || len(Unarmoured(l)) == 0 {
				continue
			}
			any = true
			if !slices.Contains(lines, l) {
				lines = append(lines, l)
			}
		}
		return any
	}
	for _, v := range values {
		for _, piece := range KeysApart(v) {
			own := add(KeyLines(piece))
			// A key on one line is a line of its value, looked for as it is too.
			if !own || !strings.Contains(strings.TrimSpace(piece), "\n") {
				add(slices.Collect(strings.Lines(piece)))
			}
		}
	}
	return lines
}

// KeysApart is value a line at a time, a private key's block that runs over
// several lines kept as one piece, from its BEGIN line to its END line or
// value's end: for a reader that looks for a value by its lines, and for a key
// by its own ([KeyLines]).
func KeysApart(value string) []string {
	var out []string
	from, at, inKey := 0, 0, false
	for line := range strings.Lines(value) {
		at += len(line)
		switch begins := keyBegin().FindAllStringIndex(line, -1); {
		case inKey:
			inKey = !keyEnd().MatchString(line)
		case len(begins) > 0:
			inKey = !keyEnd().MatchString(line[begins[len(begins)-1][1]:])
		}
		if !inKey {
			out, from = append(out, value[from:at]), at
		}
	}
	if inKey {
		out = append(out, value[from:])
	}
	return out
}

// Longest is the most bytes of text [Known.Match] reads.
func (k *Known) Longest() int { return k.longest }

// Match is how many bytes of text, from its start, spell a value, the longest
// that do, and 0 for none. It reads no byte past [Known.Longest], so a text that
// arrives in pieces is decided by that many. escaped says an odd run of
// backslashes stands before text ([Known.Replace] counts it): the first of text
// is then the second of a pair, and where the value also begins past that pair,
// or past whole pairs after it, it is found there.
func (k *Known) Match(text []byte, escaped bool) int {
	if len(text) == 0 || k.longest == 0 || text[0] == '\\' && !k.escapes {
		return 0
	}
	text = text[:min(len(text), k.longest)]
	n := k.match(text)
	for at := 1; escaped && at < n && text[at-1] == '\\'; at += 2 {
		if k.match(text[at:n]) == n-at {
			return 0
		}
	}
	return n
}

// match is [Known.Match] of the text alone. EACH VALUE IS TRIED ONCE A DEPTH, at
// the depths whose first byte is its own, against a head decoded once for
// them all: a box's code may hand the scrub thousands of values that begin
// alike.
func (k *Known) match(text []byte) int {
	n, same := 0, 0
	for i := range k.byFirst[text[0]] {
		v := &k.byFirst[text[0]][i]
		at := 0
		for at < len(v.b) && at < len(text) && text[at] == v.b[at] {
			at++
		}
		if at == len(v.b) {
			n = max(n, at)
		}
		same = max(same, at)
	}
	if text[0] != '\\' && bytes.IndexByte(text[:min(same+1, len(text))], '\\') < 0 {
		return n // no escape up to where they part, so none spells one
	}
	for depth := 1; depth <= knownDepth; depth++ {
		o := decodedHead{unescaper: unescaper{text: text}, depth: depth}
		if !o.read(1) {
			break
		}
		values := k.byFirst[o.b[0]]
		if len(values) > 0 {
			o.read(len(o.b))
		}
		past := false
		for i := range values {
			end, on := o.spells(&values[i])
			// THE LONGEST SPELLING, not the first: a value ending in a backslash
			// is spelled by one backslash of a JSON string's two, and taking that
			// one out leaves the other to escape what follows.
			n, past = max(n, end), past || on
		}
		if !past && bytes.IndexByte(o.b[:o.n], '\\') < 0 {
			break // nothing is escaped again, so each depth past this reads the same
		}
	}
	return n
}

// decodedHead is a text's first bytes decoded depth times, read once for every
// value tried there.
type decodedHead struct {
	unescaper // where b ends
	depth     int
	b         [8]byte
	n         int
	// ends is where in the text each byte of b is read to.
	ends [8]int
}

// read decodes the head to n bytes, and reports whether it holds them.
func (o *decodedHead) read(n int) bool {
	for o.n < n {
		c, ok := o.next(o.depth)
		if !ok {
			return false
		}
		o.b[o.n], o.ends[o.n] = c, o.at
		o.n++
	}
	return true
}

// spells is how many bytes of the text spell v, 0 where they do not, and whether
// it read past the head to say so.
func (o *decodedHead) spells(v *knownValue) (int, bool) {
	k := min(len(v.b), o.n)
	if !bytes.Equal(o.b[:k], v.b[:k]) {
		return 0, false
	}
	end, past := o.ends[k-1], k < len(v.b)
	if past {
		if o.n < len(o.b) {
			return 0, false // the text ended, or stopped being JSON
		}
		rest := o.unescaper
		for _, want := range v.b[k:] {
			if c, ok := rest.next(o.depth); !ok || c != want {
				return 0, true
			}
		}
		end = rest.at
	}
	if end > v.most {
		return 0, past
	}
	return end, past
}

// Within reports whether b holds a value, in any spelling [Known.Match] finds.
func (k *Known) Within(b []byte) bool {
	escaped := false
	for i := range k.values {
		// ONLY A VALUE WHOSE CORE IS THERE is looked for a place at a time: a
		// home's files run to hundreds of megabytes.
		v := &k.values[i]
		if !bytes.Contains(b, v.core) {
			continue
		}
		if bytes.Contains(b, v.b) {
			return true
		}
		escaped = escaped || len(v.core) < len(v.b)
	}
	for at := 0; escaped && at < len(b); at++ {
		if k.Match(b[at:], false) > 0 {
			return true
		}
	}
	return false
}

// Begun is how many bytes at the end of text may be the beginning of a value written as
// it is: what a reader of a text that is still being written waits with.
func (k *Known) Begun(text string) int {
	b := []byte(text)
	for at := max(0, len(b)-k.longest); at < len(b); at++ {
		for _, v := range k.byFirst[b[at]] {
			if len(v.b) > len(b)-at && bytes.HasPrefix(v.b, b[at:]) {
				return len(b) - at
			}
		}
	}
	return 0
}

// Replace is text with marker for each value in it, leftmost first.
func (k *Known) Replace(text, marker string) string { return k.Opening(text, marker, len(text)) }

// Opening is the first most bytes of text with marker for each value that begins
// in them. A text cut before it is read keeps the opening of a value the cut runs
// through, so text goes on for [Known.Longest] more where it can.
func (k *Known) Opening(text, marker string, most int) string {
	b := []byte(text)
	var out strings.Builder
	last, escaped := 0, false
	for at := 0; at < most; {
		n := k.Match(b[at:], escaped)
		if n == 0 {
			escaped = b[at] == '\\' && !escaped
			at++
			continue
		}
		escaped = false
		out.Write(b[last:at])
		out.WriteString(marker)
		at += n
		last = at
	}
	if last < most {
		out.Write(b[last:most])
	}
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
	if !ok || plain(r) {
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
