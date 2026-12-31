package redact

import (
	"math/bits"
	"unicode/utf8"
)

// runForm is how a value written over several lines lays its lines out
// ([lineRun], [runLine]).
type runForm uint8

const (
	runNone runForm = iota
	// runBlock is a block scalar's: a header (`|`, `>`) ends the key's line,
	// and every line indented past the key is the value's, as written.
	runBlock
	// runPlain is a plain scalar's: lines indented past the key, none a map's
	// line or holding a keyed rule's key.
	runPlain
	// runSeq is a sequence's: `- ` items no further left than the key, none a
	// map, and the lines indented past the key that go on with them.
	runSeq
)

// lineRun is a value written over several lines, as its key's line and its
// first line fixed it: its form, k the key's column in the gutter's frame
// ([runState]), the gutter its first line matched, count tokens hashed
// ([runToken]), and quote, the backslashes of the escaped break its first
// line follows in a string, 0 after a real one ([runQuote]). A value type of
// fixed size, so a stream carries one per run and holds nothing of the text
// for it.
type lineRun struct {
	hash  uint64
	k     int32
	count uint32
	quote uint32
	form  runForm
}

// runFate is what a line does to a run ([runLine]).
type runFate uint8

const (
	runContinues runFate = iota
	runBlank
	runEnds
)

// FNV-1a, 64 bits: hash/fnv's New64a, written out so a line's gutter is
// hashed without an allocation (TestARunsGutterHashIsFNV1a holds them equal).
const (
	fnvOffset = 14695981039346656037
	fnvPrime  = 1099511628211
)

func fnvByte(h uint64, c byte) uint64 { return (h ^ uint64(c)) * fnvPrime }

// runToken is the token of a gutter that begins at s[i]: its shape and where
// the next begins, as [gutterShapeAt] reads a gutter, a marker being one token
// matched by its own bytes; stop where a password's marker begins, which ends
// every gutter ([gutterLen]). In a run whose quote is set ([lineRun]), a tab
// the string escapes is a blank like the one it stands for ([blankLen]), and
// the string's own quote ends the gutter ([stringCloses]).
func runToken[T textual](s T, i int, quote uint32) (shape byte, next int, marker, stop bool) {
	if m := markerLen(s[i:]); m > 0 {
		if tHasPrefix(s[i:], passwordMarker) {
			return 0, i, false, true
		}
		return '[', i + m, true, false
	}
	if blankLen(s, i, quote) > 0 {
		return ' ', runBlanks(s, i, quote), false, false
	}
	if quote > 0 && s[i] == '"' {
		l := 0
		for i-l > 0 && s[i-l-1] == '\\' {
			l++
		}
		if stringCloses(l, quote) {
			// The string's own quote, which no gutter of its lines holds.
			return 0, i, false, true
		}
	}
	c, n := gutterShapeAt(s, i)
	return c, n, false, false
}

// blankLen is how long the blank at s[i] is: a space or a tab, or, in a run
// whose quote is b, spacing its string escapes, b backslashes and an
// [escapedSpacing]'s escape ([runQuote], [escapedBlankLen]); 0 where none
// begins.
func blankLen[T textual](s T, i int, b uint32) int {
	switch {
	case i >= len(s):
		return 0
	case isSpace(s[i]):
		return 1
	case b == 0:
		return 0
	}
	l := 0
	for i+l < len(s) && s[i+l] == '\\' {
		l++
	}
	if uint32(l) != b {
		return 0
	}
	return escapedBlankLen(s, i)
}

// runBlanks is where the blanks in s from i end ([blankLen]).
func runBlanks[T textual](s T, i int, b uint32) int {
	for n := blankLen(s, i, b); n > 0; n = blankLen(s, i, b) {
		i += n
	}
	return i
}

// hashToken is h with the token s[i:next] added: a marker's bytes, any other
// token's shape.
func hashToken[T textual](h uint64, s T, i, next int, shape byte, marker bool) uint64 {
	if !marker {
		return fnvByte(h, shape)
	}
	for k := i; k < next; k++ {
		h = fnvByte(h, s[k])
	}
	return h
}

// runGutter is the gutter a value's first line, content trimmed, shares with
// its key's line before the key, prefix, where [gutterLen] matched the two up
// to at in prefix: how many tokens up to its last that is no blank run, their
// hash, and where they end in content and in prefix. A blank run after them is
// the value's indentation, never the gutter's: counted as the gutter's, a line
// indented past the key under a timestamp spelled the same frame as the key.
// They END WHERE A WORD OF BOTH DOES, as gutterLen's do, which the tokens of a
// string's lines, matched with no gutterLen, need too: `10→` under `1. key:`
// shares no gutter, and its digits are the value's.
func runGutter[T textual](content, prefix T, n, at int, quote uint32) (count uint32, hash uint64, cEnd, pEnd int) {
	hash = fnvOffset
	h, k := uint64(fnvOffset), uint32(0)
	for i, g := 0, 0; i < n && g < at; {
		c, ci, cm, cs := runToken(content, i, quote)
		w, gi, wm, ws := runToken(prefix, g, quote)
		if cs || ws || c != w || cm != wm || cm && !tEqual(content[i:ci], tString(prefix[g:gi])) {
			break
		}
		wk, wh, wi, wg := k, h, i, g
		h, k = hashToken(h, content, i, ci, c, cm), k+1
		i, g = ci, gi
		switch {
		case c == ' ' && !cm:
			// The word before the blank ends.
			if wk > 0 {
				count, hash, cEnd, pEnd = wk, wh, wi, wg
			}
		case i < len(content) && !utf8.RuneStart(content[i]):
			// Inside a rune.
		case cm || !isAlnum(rune(content[i-1])):
			// A marker, or the gutter's own punctuation, ends a word.
			count, hash, cEnd, pEnd = k, h, i, g
		}
	}
	return count, hash, cEnd, pEnd
}

// runState is the run a value's first line (content trimmed of lineLead
// spaces) fixes under a key whose line held prefix after lead spaces, its last
// head bytes the key word's ([keyHead]), in a string quoted quote deep
// ([runQuote]). A line no deeper than the key's sharing prefix past the head's
// start has the head in its gutter (grep's `conf/app.yml-12-password: |`).
// Else it is the gutter shared with prefix past its `- ` items ([gutterPart],
// [runGutter]), the key's column from its end, or with none shared, from the
// line's start, as a journal's padded continuation lines are. In a string the
// gutter is matched token for token, escaped tabs blanks ([gutterLen] ends at
// them).
func runState[T textual](prefix T, head, lead, lineLead int, content T, quote uint32) lineRun {
	if head > 0 && lineLead <= lead {
		if count, hash, pEnd := sharedGutter(content, prefix, quote); pEnd > len(prefix)-head {
			// The key's word begins where the gutter ends.
			return lineRun{hash: hash, count: count, quote: quote}
		}
	}
	prefix = prefix[:len(prefix)-head]
	count, hash, pEnd := sharedGutter(content, gutterPart(prefix), quote)
	if count == 0 {
		return lineRun{k: int32(lead + len(prefix)), quote: quote}
	}
	return lineRun{hash: hash, count: count, k: int32(len(prefix) - pEnd), quote: quote}
}

// sharedGutter is the gutter content shares with part ([runGutter]): matched
// by its shape as written ([gutterLen]), token for token in a string.
func sharedGutter[T textual](content, part T, quote uint32) (count uint32, hash uint64, pEnd int) {
	n, at := len(content), len(part)
	if quote == 0 {
		n, at = gutterLen(content, part)
	}
	count, hash, _, pEnd = runGutter(content, part, n, at, quote)
	return count, hash, pEnd
}

// runGutterOnly is whether a trimmed line after lineLead spaces is a blank
// line of the wrapping under a key's prefix ([gutterOnly], layered), read as
// [runState] reads it: past the key's head as well where the line stands no
// deeper than the key.
func runGutterOnly[T textual](content, prefix T, head, lead, lineLead int) bool {
	if head > 0 && lineLead <= lead {
		if n, _ := gutterLen(content, prefix); gutterOnly(content, n, false, true) {
			return true
		}
	}
	n, _ := gutterLen(content, prefix[:len(prefix)-head])
	return gutterOnly(content, n, false, true)
}

// keyHead is how far the word a key read from start stands in begins before
// it, on its line from lo: the letters, digits, `_`, `-` and `.` before it,
// and the quote that opens the key's name where the same quote closes it, at
// any layer ([keysOwnQuote]): the key's, never the gutter's.
func keyHead[T textual](text T, lo, start int) int {
	i := start
	for i > lo && start-i < MaxReach && (text[i-1] < utf8.RuneSelf && isAlnum(rune(text[i-1])) || tIndexByte("_-.", text[i-1]) >= 0) {
		if i-2 >= lo && text[i-2] == '\\' {
			// An escape's letter (`\t`), no byte of the word.
			break
		}
		i--
	}
	if i > lo && text[i-1] == '"' {
		q := i - 1
		for q > lo && text[q-1] == '\\' {
			q--
		}
		if keysOwnQuote(text, q, i, start) {
			i = q
		}
	}
	return start - i
}

// gutterPart is prefix, what a key's line holds before the key, without the
// `- ` sequence items it ends in.
func gutterPart[T textual](prefix T) T {
	for {
		p := tTrimRight(prefix, " \t")
		n := len(p)
		if n == len(prefix) || n == 0 || p[n-1] != '-' || n > 1 && !isSpace(p[n-2]) {
			return prefix
		}
		prefix = p[:n-1]
	}
}

// otherSource reports whether content, a value's first line trimmed, is a line
// of another source than its key's, whose line held prefix before the key
// ([runAnotherSource]), its `- ` items no part of the gutter ([gutterPart]).
func otherSource[T textual](prefix, content T) bool {
	return len(prefix) != 0 && runAnotherSource(gutterPart(prefix), content)
}

// shapesPart is where in prefix content stops being shaped like it, read as
// [gutterLen] reads them, a marker matched whole by the same marker; unlike
// gutterLen's end, never moved back to a word both lines end: a value glued
// to the gutter (`(9)Xk9…` under `(1) password:`) parts from it past the
// gutter's punctuation, a line of another source (`db-1 | ` under `web-1 | `)
// before it.
func shapesPart[T textual](content, prefix T) int {
	i, g := 0, 0
	for i < len(content) && g < len(prefix) {
		if m := markerLen(content[i:]); m > 0 || markerLen(prefix[g:]) > 0 {
			if m == 0 || !tHasPrefixOf(prefix[g:], content[i:i+m]) {
				return g
			}
			i, g = i+m, g+m
			continue
		}
		c, ci := gutterShapeAt(content, i)
		w, gi := gutterShapeAt(prefix, g)
		if c != w {
			return g
		}
		i, g = ci, gi
	}
	return g
}

// blockHeader reports whether rest, the text after a key's `:` separator, its
// spaces ending at i, is a block scalar's header alone on the rest of its line: node properties (a tag
// `!x`, an anchor `&a`, in either order), `|` or `>`, a chomping `-` or `+`
// and an indentation digit in either order, and spaces and a comment after
// it. Read up to where the header parts from that, never to the line's end,
// so a line of many keys costs what its bytes do (TestALineOfManyPasswordKeysIsLinear).
func blockHeader[T textual](rest T, i int) bool {
	var tag, anchor bool
	for i < len(rest) && (rest[i] == '!' && !tag || rest[i] == '&' && !anchor) {
		tag, anchor = tag || rest[i] == '!', anchor || rest[i] == '&'
		j := i + 1
		for j < len(rest) && !valueSpace(rest[j]) && !breakAt(rest, j) {
			j++
		}
		if j == i+1 || lineEndAt(rest, j) {
			return false
		}
		i = skipSpaces(rest, j)
	}
	if lineEndAt(rest, i) || rest[i] != '|' && rest[i] != '>' {
		return false
	}
	i++
	var chomp, digit bool
	for i < len(rest) && (!chomp && (rest[i] == '-' || rest[i] == '+') || !digit && '1' <= rest[i] && rest[i] <= '9') {
		chomp, digit = chomp || rest[i] == '-' || rest[i] == '+', digit || '1' <= rest[i] && rest[i] <= '9'
		i++
	}
	if !lineEndAt(rest, i) && !valueSpace(rest[i]) {
		return false
	}
	return lineDone(rest, i)
}

// lineDone reports whether rest's line from i holds spaces alone, or spaces
// and then a comment: a `#` a space or the line's end follows, so `#abc1` is
// no comment but a value.
func lineDone[T textual](rest T, i int) bool {
	i = skipSpaces(rest, i)
	return lineEndAt(rest, i) || rest[i] == '#' && (lineEndAt(rest, i+1) || valueSpace(rest[i+1]))
}

// lineEndAt reports whether s's line ends at i: at s's end or a break.
func lineEndAt[T textual](s T, i int) bool { return i >= len(s) || breakAt(s, i) }

// breakAt reports whether a line break begins at s[i]: a real one, or one of
// [escapedBreaks] written at any depth ([layeredAt]). A run reads the text as
// written, a string escaped in layers included, where the read of a value on
// one line reads a logged string a layer down ([decodedReading]).
func breakAt[T textual](s T, i int) bool {
	// Every escaped spelling opens with a backslash.
	return s[i] == '\n' || s[i] == '\\' && layeredAt(s, i, escapedBreaks[:]) > 0
}

// layeredAt is how long the first of spellings that begins at s[i] is, as a
// string escaped in layers writes it: each backslash in it a run of them,
// every run escaping the byte after it at one layer ([escapeLayer]); or 0.
func layeredAt[T textual](s T, i int, spellings []string) int {
next:
	for _, b := range spellings {
		j, layer := i, 0
		for k := range len(b) {
			if b[k] != '\\' {
				if j >= len(s) || s[j] != b[k] {
					continue next
				}
				j++
				continue
			}
			r := j
			for r < len(s) && s[r] == '\\' {
				r++
			}
			if r == j {
				continue next
			}
			l := escapeLayer(r - j)
			if l == 0 || layer != 0 && l != layer {
				continue next
			}
			j, layer = r, l
		}
		return j - i
	}
	return 0
}

// layeredBefore is where the longest of spellings that ends at s[e] begins, no
// earlier than from, as [layeredAt] reads it: read back, each backslash in it
// a run of them; or e where none ends there.
func layeredBefore[T textual](s T, from, e int, spellings []string) int {
	start := e
next:
	for _, b := range spellings {
		j := e
		for k := len(b) - 1; k >= 0; k-- {
			if b[k] != '\\' {
				if j <= from || s[j-1] != b[k] {
					continue next
				}
				j--
				continue
			}
			r := j
			for r > from && s[r-1] == '\\' {
				r--
			}
			if r == j {
				continue next
			}
			j = r
		}
		if j < start && layeredAt(s, j, spellings) == e-j {
			start = j
		}
	}
	return start
}

// escapeStep undoes one layer of a string's escaping on a run of n
// backslashes: n/2 are left, and the byte after the run is escaped where n is
// odd. A string escaped in layers is read by repeating it ([escapeLayer]).
func escapeStep(n int) (left int, escapes bool) { return n / 2, n%2 == 1 }

// escapeLayer is the layer at which a run of n backslashes escapes the byte
// after it, [escapeStep] repeated from the outermost, or 0 where none does.
// Each step halves n and escapes where it is odd, so the layer is one past
// n's trailing zero bits.
func escapeLayer(n int) int {
	if n <= 0 {
		return 0
	}
	return bits.TrailingZeros(uint(n)) + 1
}

// skipSpaces is where the spaces, tabs and carriage returns in s from i end.
func skipSpaces[T textual](s T, i int) int {
	for i < len(s) && (isSpace(s[i]) || s[i] == '\r') {
		i++
	}
	return i
}

// keyLineForm is the form the line of a key beginning at start in text opens,
// its separator ending at sep and the spaces after it at sep+lead, colon
// whether that is a bare `:`: a block where
// the line's rest is a header after a `:` (never after `=`, `:=` or `=>`), and
// a plain value or a sequence, which its first line decides ([openLines]),
// where it is spaces or a comment alone, or a `#` value YAML reads as a
// comment ([hashValue]). A table's row (`| Password: |`) opens none: the `|`
// closing it is a header only by the lines below ([tableRowClose]).
func keyLineForm[T textual](text T, start, sep, lead int, colon bool) runForm {
	rest := text[sep:]
	// Unless the separator is a bare `:`, a form needs the byte lineDone
	// decides on, past what skipSpaces skips, to end the line or open a
	// comment: any other byte answers none without lineDone's and
	// hashValue's reads, which most keys' lines would pay
	// (TestAKeyLineFormAnsweredFromOneByteIsTheFullReads).
	if j := skipSpaces(rest, lead); !colon && j < len(rest) && rest[j] != '\n' && rest[j] != '\\' && rest[j] != '#' {
		return runNone
	}
	return keyLineFormInFull(text, start, sep, lead, colon)
}

// keyLineFormInFull is [keyLineForm] read in full, every form asked with no
// byte answered ahead: what the one-byte answer is held to, so a form added
// here that opens on another byte turns that answer's test red.
func keyLineFormInFull[T textual](text T, start, sep, lead int, colon bool) runForm {
	rest := text[sep:]
	switch {
	case colon && blockHeader(rest, lead):
		if tableRowClose(text, start, sep, lead) {
			return runNone
		}
		return runBlock
	case lineDone(rest, lead) || hashValue(rest, lead) > 0:
		return runPlain
	}
	return runNone
}

// tableRowClose reports whether the `|` alone after the separator ending at
// sep, past the spaces that end at sep+lead, closes a table's row the key at start stands in, its line opening with
// a `|` after any quote: a row's close, or a block's header where the lines
// below are a block's and no row's ([valueRead.tableRow]).
func tableRowClose[T textual](text T, start, sep, lead int) bool {
	rest := text[sep:]
	if lead == len(rest) || rest[lead] != '|' || !lineDone(rest, lead+1) {
		return false
	}
	opening := text[segmentStart(text, start):start]
	if q := tLastIndexByte(opening, '"'); q >= 0 {
		opening = opening[q+1:]
	}
	return tHasPrefix(tTrimLeft(opening, " \t"), "|")
}

// hashValue is where in rest, a key's line after its separator, its spaces
// ending at i, a value begins that a space and a `#` open (`pwd: #abc1`), or 0: YAML reads it as a
// comment and the rule as a value, so it is hidden, and a run the line below
// opens takes it as its first line's content ([valueRead.runFrom]).
func hashValue[T textual](rest T, i int) int {
	if i == 0 || lineEndAt(rest, i) || rest[i] != '#' || lineDone(rest, i) {
		return 0
	}
	return i
}

// runAnotherSource reports whether content, a value's first line trimmed,
// opens as a line of ANOTHER SOURCE than the key's, whose line held prefix
// before the key, shaped like it as far as [shapesPart] reads: it spells the
// gutter's skeleton, its punctuation and blank runs at the same places, a
// run of letters and digits standing for any, up to the gutter's last
// punctuation, which the shapes part before on a literal byte. Such a
// line names no value and is shown: a multiplexed log's `db-1 | ` under
// `web-1 | password:`. A gutter with no punctuation has no skeleton, so prose
// (`Enter the password:` and the value below) is read as before, and a pod's
// ordinal is a digit, read alike.
func runAnotherSource[T textual](prefix, content T) bool {
	last := -1
	for g := 0; g < len(prefix); {
		c, gi, m, stop := runToken(prefix, g, 0)
		if stop {
			break
		}
		if m || runPunct(c) {
			last = gi
		}
		g = gi
	}
	if last < 0 || shapesPart(content, prefix) >= last {
		return false
	}
	for i, g := 0, 0; g < last; {
		w, gi, ok := skeletonAt(prefix[:last], g)
		if !ok {
			return false
		}
		c, ci, ok := skeletonAt(content, i)
		if !ok || c != w {
			return false
		}
		i, g = ci, gi
	}
	return true
}

// skeletonAt is the skeleton's token of s at i ([runAnotherSource]): a blank
// run, a punctuation byte, a marker as `[`, or a run of anything else as `W`.
func skeletonAt[T textual](s T, i int) (byte, int, bool) {
	if i >= len(s) {
		return 0, i, false
	}
	c, n, m, stop := runToken(s, i, 0)
	switch {
	case stop:
		return 0, i, false
	case m:
		return '[', n, true
	case c == ' ' || runPunct(c):
		return c, n, true
	}
	for n < len(s) {
		c, k, m, stop := runToken(s, n, 0)
		if stop || m || c == ' ' || runPunct(c) {
			break
		}
		n = k
	}
	return 'W', n, true
}

// runPunct reports whether c, a gutter token's shape, is punctuation: ASCII,
// and no letter, digit or blank.
func runPunct(c byte) bool {
	return c < utf8.RuneSelf && c != ' ' && !isAlnum(rune(c))
}

// runItem reports whether s, a line's content past its indent, opens a
// sequence's item: a `-` the line's end or a space follows.
func runItem[T textual](s T) bool {
	return len(s) > 0 && s[0] == '-' && (len(s) == 1 || valueSpace(s[1]))
}

// mapLine reports whether s, a line's content past its indent, is a map's
// line: past any `- ` items, a key, its first word or a quoted string, that a
// `:` ends and a space or the line's end follows, within [MaxReach] of where s
// begins. A KEY OF ONE WORD: a colon past a blank (`hunter2 abc token: x`) is
// a value's words, and the line holding it a value, as it reads hiding more.
func mapLine[T textual](s T) bool {
	s = s[:min(len(s), MaxReach)]
	i := 0
	for runItem(s[i:]) {
		i = skipSpaces(s, i+1)
	}
	if i < len(s) && (s[i] == '"' || s[i] == '\'') {
		i = quoteEnd(s, i) + 1
		return i < len(s) && s[i] == ':' && (i+1 == len(s) || valueSpace(s[i+1]))
	}
	for ; i < len(s) && !valueSpace(s[i]); i++ {
		if s[i] == ':' && (i+1 == len(s) || valueSpace(s[i+1])) {
			return true
		}
	}
	return false
}

// quoteEnd is where the quoted token opening at s[i] closes, or len(s): a `"`
// no backslash escapes, or a `'` no second `'` doubles.
func quoteEnd[T textual](s T, i int) int {
	q := s[i]
	for j := i + 1; j < len(s); j++ {
		switch {
		case q == '"' && s[j] == '\\':
			j++
		case s[j] == q && q == '\'' && j+1 < len(s) && s[j+1] == '\'':
			j++
		case s[j] == q:
			return j
		}
	}
	return len(s)
}

// keyedKeyIn reports whether s holds a keyed rule's key, every rule's with a
// key of its own ([rule.keyHead]): the line then is that rule's to decide, not
// a run's.
func keyedKeyIn[T textual](s T) bool {
	for _, r := range rules() {
		switch {
		case r.keyHead == nil:
		case r.keyed != nil:
			if keyedIndex(r.keyed, s) >= 0 {
				return true
			}
		case reFindIndex(r.pattern, s) != nil:
			return true
		}
	}
	return false
}

// keyedLine reports whether the line from pos, its content from from to
// lineTo, before its break and read whole ([contentEnd]), names keys of its
// own where a value read below a key would run to to: a map's line
// ([mapLine]), or a keyed rule's key before to ([keyedKeyBefore]).
func keyedLine[T textual](text T, pos, from, lineTo, to int) bool {
	return mapLine(text[from:lineTo]) || keyedKeyBefore(text[pos:lineTo], to-pos)
}

// keyedKeyBefore reports whether a keyed rule's key begins in s before by:
// where a value read below its key would begin, which a key there names
// instead ([valueRead.lines]).
func keyedKeyBefore[T textual](s T, by int) bool {
	if by <= 0 {
		return false
	}
	for _, r := range rules() {
		switch {
		case r.keyHead == nil:
		case r.keyed != nil:
			if k := keyedIndex(r.keyed, s); k >= 0 && k < by {
				return true
			}
		default:
			if loc := reFindIndex(r.pattern, s); loc != nil && loc[0] < by {
				return true
			}
		}
	}
	return false
}

// runLine is what the line beginning at at does to run r, and where the
// content its marker replaces begins: past the gutter's count tokens (the
// line's leading spaces first, where it has a gutter), the indent after them,
// and, for a sequence's item, its `- `. Every read is held to [MaxReach] past
// at, and an armour's label past that ([armourAt]); a line whose gutter or
// indent runs past it CONTINUES, hidden, from where the read stopped.
//
// A line ENDS the run where it holds an armour or a key's marker, the two
// readings of one key (the claims', in the text as written, and the rules',
// past the keys' blocks), or where its gutter hashes otherwise (another
// source), or as its form says. Blank (nothing, spaces, or its gutter alone),
// it goes on, and so does the descriptor.
func runLine[T textual](r lineRun, text T, at int) (runFate, int) {
	fate, i, frame, end, done := runFrame(r, text, at)
	if done {
		return fate, i
	}
	return runLineFrom(r, text, i, frame, end)
}

// runLineFrom is [runLine] past the frame [runFrame] read and left undecided:
// the content beginning at i, the gutter ending at frame, the line's read at
// end.
func runLineFrom[T textual](r lineRun, text T, i, frame, end int) (runFate, int) {
	if e, closed := runContentEnd(r, text, i, end); closed && e == i {
		// The string closes where the line's content would begin.
		return runEnds, i
	}
	indent, k := i-frame, int(r.k)
	// What a line's form is read from ends before its break, whole.
	end = contentEnd(text, i, end)
	content := text[i:end]
	switch r.form {
	case runBlock:
		if indent > k {
			return runContinues, i
		}
	case runSeq:
		if runItem(content) && indent >= k {
			j := skipSpaces(text[:end], i+1)
			if mapLine(text[j:end]) || keyedKeyIn(text[frame:end]) {
				return runEnds, i
			}
			return runContinues, j
		}
		fallthrough
	case runPlain:
		if indent > k && !mapLine(content) && !keyedKeyIn(text[frame:end]) {
			return runContinues, i
		}
	}
	return runEnds, i
}

// runFrame reads the line beginning at at up to its content for [runLine]:
// where the content begins (i), where the gutter ends (frame) and where what
// is read of the line ends (end); done where that decides the line, with its
// fate, before its form is asked.
func runFrame[T textual](r lineRun, text T, at int) (fate runFate, i, frame, end int, done bool) {
	limit := min(len(text), at+MaxReach)
	end, _ = breakWithin(text, at, limit)
	cut := end < 0 && at+MaxReach < len(text)
	if end < 0 {
		end = limit
	}
	i, frame = runBlanks(text[:end], at, r.quote), at
	if !cut && len(trimLine(text[i:end])) == 0 {
		return runBlank, end, end, end, true
	}
	for d := tIndex(text[at:end], "-----"); d >= 0; {
		if armourAt(text, at+d) {
			return runEnds, at, at, end, true
		}
		j := tIndex(text[at+d+1:end], "-----")
		if j < 0 {
			break
		}
		d += 1 + j
	}
	if tContains(text[at:end], keyMarker) {
		return runEnds, at, at, end, true
	}
	if r.count > 0 {
		h, k := uint64(fnvOffset), uint32(0)
		for k < r.count && i < end {
			c, n, m, stop := runToken(text[:end], i, r.quote)
			if stop {
				break
			}
			h, k, i = hashToken(h, text, i, n, c, m), k+1, n
		}
		switch {
		case k < r.count && cut && i == end:
			return runContinues, i, i, end, true
		case k < r.count, h != r.hash:
			return runEnds, i, i, end, true
		}
		frame = i
		i = runBlanks(text[:end], i, r.quote)
	}
	switch {
	case i == end && cut:
		return runContinues, i, frame, end, true
	case len(trimLine(text[i:end])) == 0:
		return runBlank, end, frame, end, true
	}
	return 0, i, frame, end, false
}

// openLines is st, a run its key's line opened in form, its gutter fixed,
// with the form its first line, beginning at p, gives it, and whether that
// line opens it ([runLine]): a block's or a plain value's where it is
// indented past the key, and a sequence's where a plain value's first line is
// an item no further left than the key.
func openLines[T textual](form runForm, st lineRun, text T, p int) (lineRun, bool) {
	st.form = form
	fate, i, frame, end, done := runFrame(st, text, p)
	if done {
		return st, fate == runContinues
	}
	if form == runPlain && runItem(text[i:end]) && i-frame >= int(st.k) {
		st.form = runSeq
	}
	fate, _ = runLineFrom(st, text, i, frame, end)
	return st, fate == runContinues
}

// runOn is where run r, its first line beginning at p, ends: the end of the
// content of its last line that holds any (or -1 where none does), and where
// the line that ends it begins, or where its string closes, or bound
// ([runBound]), or len(text) where none is written yet.
func runOn[T textual](r lineRun, text T, p, bound int) (to, stop int) {
	to = -1
	for p >= 0 && p < len(text) {
		if p >= bound {
			return to, bound
		}
		fate, from := runLine(r, text, p)
		lineEnd, next := lineAt(text, p)
		switch fate {
		case runEnds:
			return to, p
		case runContinues:
			e, closed := runContentEnd(r, text, from, lineEnd)
			if e >= bound {
				e, closed = bound, true
			}
			if e > from {
				to = e
			}
			if closed {
				return to, e
			}
		}
		p = next
	}
	return to, min(len(text), max(bound, 0))
}

// runBound is where a run below a key beginning at start ends at the latest:
// [MaxReach] past the start of the key's line, real or a string's
// ([segmentStart]). The run covers [lineStart, lineStart+MaxReach): a line
// beginning before the bound is hidden up to it, and the bytes past it and
// every later line are read afresh. So the key of a run over any byte s
// begins at or after s-MaxReach, which [LookBack] holds: it is keyBehind +
// 4*stageReach, and stageReach alone is MaxReach+512, so a reading begun
// anywhere reads the key's line of any run it begins inside, and that line's
// reads back (TestLookBackHoldsARunsKey).
func runBound[T textual](text T, start int) int {
	return segmentStart(text, start) + MaxReach
}

// runQuote is the quote of a run whose first line begins at p ([lineRun]):
// the backslashes of the escaped break before p, a string's, which a string
// escaped n times writes 2^(n-1) of, or 0 after a real break.
func runQuote[T textual](text T, p int) uint32 {
	b := 0
	for p-2-b >= 0 && text[p-2-b] == '\\' {
		b++
	}
	if b == 0 || layeredAt(text, p-1-b, escapedBreaks[:]) != b+1 {
		return 0
	}
	return uint32(b)
}

// stringCloses reports whether a quote after l backslashes closes the string
// of a run whose quote is b: escaped as often as the string's own break, or
// less, it is no byte of the string's text but its end or an outer one's
// (`"` and `\"` under `\\n`); escaped once more, it is the text's.
func stringCloses(l int, b uint32) bool {
	return b > 0 && uint64(l)%(2*uint64(b)) < uint64(b)
}

// runContentEnd is where the content of a line of run r from from ends, the
// line ending at lineEnd ([contentEnd]), and whether the run's string closes
// there: before the backslashes of the first quote that closes it
// ([stringCloses]).
func runContentEnd[T textual](r lineRun, text T, from, lineEnd int) (int, bool) {
	if r.quote > 0 {
		for i := from; i < lineEnd; i++ {
			if text[i] != '"' {
				continue
			}
			l := 0
			for i-l > from && text[i-l-1] == '\\' {
				l++
			}
			if stringCloses(l, r.quote) {
				return i - l, true
			}
		}
	}
	return contentEnd(text, from, lineEnd), false
}

// contentEnd is where the content of a line from from ends, the line ending
// at lineEnd: there, or before what is its break's, the carriage return a
// real break opens with, or the whole of an escaped one, every backslash a
// string escaped in layers writes in it and the `\r` it opens with at its
// layer included ([layeredBefore]).
func contentEnd[T textual](text T, from, lineEnd int) int {
	switch {
	case lineEnd >= len(text) || lineEnd <= from:
	case text[lineEnd] == '\n' && text[lineEnd-1] == '\r':
		return lineEnd - 1
	case text[lineEnd] == '\\' && lineEnd+1 < len(text) && text[lineEnd+1] == 'n':
		lineEnd = layeredBefore(text, from, lineEnd+2, escapedBreaks[:])
	}
	return max(from, lineEnd)
}

// marksAValue is whether the content of run r's first line from from, ending
// at lineEnd, is marker alone: a value a pass wrote, which leaves a second
// pass none to replace, opening no run, since one opened there reads on into
// lines the first pass left as the text's, nor reading a header or an item's
// markup as the value, as a read on one line would.
func marksAValue[T textual](r lineRun, text T, from, lineEnd int, marker string) bool {
	e, _ := runContentEnd(r, text, from, lineEnd)
	return tEqual(text[from:max(from, e)], marker)
}

// emitRun hands emit, in order, the stretches of text from from, where a
// value read as run r begins on its first line, to to, where it ends: each
// line's content holding any as a marker's, and its frame (gutter and indent),
// the carriage return and the line break after it as written. Each line is
// decided in text whole, as it was read ([runLine]). The one writer of a run,
// for the whole text and a stream's stages alike ([ruleStage.writeRun]).
func emitRun[T textual](r lineRun, text T, from, to int, emit func(a, b int, marker bool)) {
	for p, c := from, from; ; {
		lineEnd, next := lineAt(text, p)
		if p != from {
			_, c = runLine(r, text, p)
			if c > p {
				emit(p, c, false)
			}
		}
		e, _ := runContentEnd(r, text, c, lineEnd)
		e = min(e, to)
		if e > c {
			emit(c, e, true)
		}
		if e >= to || next < 0 || next > to {
			return
		}
		emit(e, next, false)
		p = next
	}
}
