package redact

import (
	"cmp"
	"slices"
	"strings"
	"unicode/utf8"
)

// jsonReach is how far around a password's key [decodedReading] looks for the
// logged string the key stands in, and for an escape after the key: a bound on
// the work a key costs, not on what is redacted, since the text's own reading
// is kept whatever this one finds ([readValue]).
const jsonReach = 1 << 10

// jsonString is a logged JSON string's contents from its opening quote to
// where the read of it stopped, decoded once, and where each escape of it
// stands in the text it was read from: view start, view end, raw start, raw
// end.
type jsonString struct {
	text  string
	from  int
	edits [][4]int
	// end is where the read stopped in the raw text: the string's closing
	// quote, or the bound or the text's end where it did not close before;
	// closed is whether it closed there.
	end    int
	closed bool
}

// raw is where view offset i stands in the raw text: inside an escape, at the
// escape's start, or at its end where end is set, so a range mapped back holds
// every escape it touches whole.
func (j jsonString) raw(i int, end bool) int {
	shift := j.from
	for _, e := range j.edits {
		if i <= e[0] {
			return i + shift
		}
		if i < e[1] {
			if end {
				return e[3]
			}
			return e[2]
		}
		shift = e[3] - e[1]
	}
	return i + shift
}

// view is where raw offset r stands in the view: inside an escape, at the
// escape's start.
func (j jsonString) view(r int) int {
	shift := -j.from
	for _, e := range j.edits {
		if r <= e[2] {
			return r + shift
		}
		if r < e[3] {
			return e[0]
		}
		shift = e[1] - e[3]
	}
	return r + shift
}

// loggedString is the logged JSON string the byte at start stands in, decoded
// once, read from its opening quote to its close or past at+jsonReach at most,
// and whether there is one: the nearest unescaped quote before start opens it
// in value position, in a JSON value that opens at a `{` or a `[` after any
// prefix on the line (a timestamp, a level); every `\` in it begins a JSON
// escape; its first unescaped quote closes it, on its line; and it holds a
// layer of escaping, a `\\`, a `\"` or a `\uXXXX`. A string that is not all of
// that, its lines joined into it raw among them, is read raw ([readValue]).
//
// c is what the reads of the text found before, nil to read afresh
// ([jsonReads]).
func loggedString[T textual](whole T, start, at int, c *jsonReads) (jsonString, bool) {
	floor := max(0, start-jsonReach)
	var quotes *quoteStops
	s := &loggedStrings{}
	if c != nil {
		quotes, s = &c.quotes, &c.str
	}
	open := openQuoteIn(quotes, whole, start, floor)
	if open < 0 {
		return jsonString{}, false
	}
	bound := min(len(whole), at+jsonReach)
	if !s.set || s.open != open || floor < s.low || bound < s.bound {
		*s = loggedStrings{set: true, open: open, low: floor, i: open + 1, runEnd: -1, brace: -1}
		s.k = open - 1
		for s.k >= floor && (whole[s.k] == ' ' || whole[s.k] == '\t') {
			s.k--
		}
		b := s.k
		for ; b >= floor && whole[b] != '\n'; b-- {
			if whole[b] == '{' || whole[b] == '[' {
				s.brace = b
				break
			}
		}
		jsonRead(open - 1 - b)
	}
	if s.k < floor || tIndexByte(":[,{", whole[s.k]) < 0 || s.brace < floor {
		return jsonString{}, false
	}
	s.bound = bound
	closed, ok := decodeString(s, whole, bound)
	if !ok || !s.layered || closed && start >= s.i {
		return jsonString{}, false
	}
	return jsonString{from: open + 1, end: s.i, closed: closed, text: s.text.String(),
		edits: s.edits[:len(s.edits):len(s.edits)]}, true
}

// jsonReads is what the reads of one text found of its logged strings, so that
// each byte is scanned about once however many keys stand in a string
// ([textReads]): where [openQuoteIn] stops, the next line break and backslash
// after a key ([nextByteIn]), and the string the last quote opened
// ([loggedStrings]). Its zero value has read nothing.
type jsonReads struct {
	quotes quoteStops
	nl, bs nextByte
	str    loggedStrings
}

// loggedStrings is [loggedString]'s read of the string one quote opens: back
// to low, the last byte before the quote past spaces, k, and the nearest `{`
// or `[` at or before k on its line, brace (-1 for none); forward, the string
// decoded from open+1 to i, up to bound. The decode is the same at any bound up
// to where it stops, so a later key's read goes on from i; a quote whose
// spaces run to the bound is decided again at the next ([closesAfter]). A
// floor below low or a bound below bound reads afresh: never another answer.
type loggedStrings struct {
	set                        bool
	open, low, bound, k, brace int
	// runEnd is where the spaces after a quote at i end, -1 before it is read.
	i, runEnd               int
	text                    strings.Builder
	edits                   [][4]int
	layered, closed, failed bool
	// lines is the line starts of text, whose bytes only ever grow, for the
	// read of the value in it ([readValuePlain]).
	lines lineStarts
}

// decodeString has s decode whole on to bound, and reports whether the string
// closes at s.i at this bound, and whether it is a string at all: a line
// break, an escape JSON has not or a quote that cannot close it is none.
func decodeString[T textual](s *loggedStrings, whole T, bound int) (closed, ok bool) {
	was := s.i
	defer func() { jsonRead(s.i - was) }()
	for !s.closed && !s.failed && s.i < bound {
		switch c := whole[s.i]; {
		case c == '\n':
			s.failed = true
		case c == '"':
			if s.runEnd < 0 {
				r := s.i + 1
				for r < len(whole) && (whole[r] == ' ' || whole[r] == '\t') {
					r++
				}
				jsonRead(r - s.i - 1)
				s.runEnd = r
			}
			closes := closesAfter(whole, min(s.runEnd, bound))
			if s.runEnd < bound || bound == len(whole) {
				s.closed, s.failed = closes, !closes
				break
			}
			// Spaces to the bound: what follows them decides at a later one.
			return closes, closes
		case c != '\\':
			s.text.WriteByte(c)
			s.i++
		default:
			r, n, valid := jsonEscapeAt(whole, s.i)
			if !valid {
				s.failed = true
				break
			}
			s.layered = s.layered || tIndexByte(`"\u`, whole[s.i+1]) >= 0
			v := s.text.Len()
			s.text.WriteRune(r)
			s.edits = append(s.edits, [4]int{v, s.text.Len(), s.i, s.i + n})
			s.i += n
		}
	}
	return s.closed, !s.failed
}

// jsonRead, where an in-package test sets jsonScanned, tells it of n bytes a
// read of a logged string scanned.
func jsonRead(n int) {
	if jsonScanned != nil {
		jsonScanned(n)
	}
}

// nextByte is what the reads of one text found of the next of one byte at or
// after where they asked: the stretch [from, to) scanned and at, the first
// such byte in it, -1 for none.
type nextByte struct {
	set          bool
	from, to, at int
}

// nextByteIn is where the first b in whole[from:limit] is, or -1, read off c
// where c already scanned there and scanning only what it has not; nil c
// scans afresh.
func nextByteIn[T textual](c *nextByte, whole T, b byte, from, limit int) int {
	var fresh nextByte
	if c == nil {
		c = &fresh
	}
	if !c.set || from < c.from || c.at >= 0 && c.at < from || c.at < 0 && c.to < from {
		*c = nextByte{set: true, from: from, to: from, at: -1}
	}
	if c.at < 0 && c.to < limit {
		if n := tIndexByte(whole[c.to:limit], b); n >= 0 {
			jsonRead(n + 1)
			c.at, c.to = c.to+n, c.to+n+1
		} else {
			jsonRead(limit - c.to)
			c.to = limit
		}
	}
	if c.at >= 0 && c.at < limit {
		return c.at
	}
	return -1
}

// openQuoteAbove is the nearest quote before start, back to floor at most, with
// an even run of backslashes before it counted back to floor: the opening
// quote [loggedString] looks back for, or -1 where a line break or floor comes
// first.
func openQuoteAbove[T textual](whole T, start, floor int) int {
	open := start - 1
	for open >= floor && whole[open] != '\n' && (whole[open] != '"' || backslashesBefore(whole, open, floor)%2 == 1) {
		open--
	}
	if open < floor || whole[open] != '"' {
		return -1
	}
	return open
}

// quoteStops is what the reads of one text found of where [openQuoteAbove]
// stops, so that [openQuoteIn] scans each byte once: the stretch [from, to)
// scanned; q, the last stop in it, a '\n' or a quote after an even run of
// backslashes counted back to from, -1 for none; run, the backslashes straight
// before to, back to from; and [eFloor, e), backslashes all, from a query's
// floor. Its zero value has scanned nothing.
//
// ONE QUOTE IS COUNTED APART: a query counts a quote's backslashes back to its
// own floor, which differs from from only for the quote that ends the run its
// floor falls in, e's.
type quoteStops struct {
	from, to, q, run int
	eFloor, e        int
}

// openQuoteIn is [openQuoteAbove] of whole at start back to floor, read off c
// where c already scanned there and scanning only what it has not; nil c
// scans as openQuoteAbove does. A query below what c covers, or below a stop
// it holds past start, scans afresh: never another answer.
func openQuoteIn[T textual](c *quoteStops, whole T, start, floor int) int {
	if c == nil {
		return openQuoteAbove(whole, start, floor)
	}
	switch {
	case c.to == 0 || floor < c.from || start < c.to && c.q >= start || c.to < floor:
		*c = quoteStops{from: floor, to: floor, q: -1, eFloor: floor, e: floor}
		scanQuoteStops(c, whole, start)
	case start > c.to:
		scanQuoteStops(c, whole, start)
	}
	if floor > c.e || floor < c.eFloor {
		c.e = floor
	}
	c.eFloor = floor
	was := c.e
	for c.e < start && whole[c.e] == '\\' {
		c.e++
	}
	jsonRead(c.e - was)
	q := c.q
	if q < floor {
		q = -1
	}
	if e := min(c.e, start); e < start && whole[e] == '"' {
		switch {
		case (e-floor)%2 == 0:
			q = max(q, e)
		case q == e:
			q = -1
		}
	}
	if q < 0 || whole[q] != '"' {
		return -1
	}
	return q
}

// scanQuoteStops has c scan whole on from where it stands to to.
func scanQuoteStops[T textual](c *quoteStops, whole T, to int) {
	jsonRead(to - c.to)
	for i := c.to; i < to; i++ {
		switch b := whole[i]; {
		case b == '\\':
			c.run++
			continue
		case b == '\n' || b == '"' && c.run%2 == 0:
			c.q = i
		}
		c.run = 0
	}
	c.to = to
}

// jsonScanned, where an in-package test sets it, is told the bytes each read of
// a logged string scans ([jsonReads]).
var jsonScanned func(n int)

// closesAfter reports whether an unescaped quote whose spaces after it end at
// k, or run to the read's bound there, is where a JSON string may close: what
// follows is what may follow a string in a JSON value (a `,`, a `:`, a closing
// bracket) or the line's end, or a marker, which stands for what a pass took
// there, so a second pass closes it where the first did. A quote followed by
// words is one a line joined into the string raw held.
func closesAfter[T textual](whole T, k int) bool {
	return k >= len(whole) || whole[k] == '\n' || whole[k] == '\r' || tIndexByte(",:}]", whole[k]) >= 0 ||
		tHasPrefix(whole[k:], Marker)
}

// backslashesBefore is how many backslashes stand straight before i, back to
// floor at most.
func backslashesBefore[T textual](whole T, i, floor int) int {
	n := 0
	for k := i - 1; k >= floor && whole[k] == '\\'; k-- {
		n++
	}
	return n
}

// jsonEscapeAt is the rune the JSON escape at whole[i:] stands for, its length,
// and whether there is one: `\"`, `\\`, `\/`, `\b`, `\f`, `\n`, `\r`, `\t`, or
// `\u` and four hex digits, a surrogate pair read as one rune and a lone one as
// U+FFFD, which is no letter.
func jsonEscapeAt[T textual](whole T, i int) (rune, int, bool) {
	if i+1 >= len(whole) {
		return 0, 0, false
	}
	switch c := whole[i+1]; c {
	case '"', '\\', '/':
		return rune(c), 2, true
	case 'b':
		return '\b', 2, true
	case 'f':
		return '\f', 2, true
	case 'n':
		return '\n', 2, true
	case 'r':
		return '\r', 2, true
	case 't':
		return '\t', 2, true
	case 'u':
	default:
		return 0, 0, false
	}
	r, ok := hex4(whole, i+2)
	if !ok {
		return 0, 0, false
	}
	if 0xD800 <= r && r < 0xDC00 && i+12 <= len(whole) && whole[i+6] == '\\' && whole[i+7] == 'u' {
		if lo, ok := hex4(whole, i+8); ok && 0xDC00 <= lo && lo < 0xE000 {
			return 0x10000 + (r-0xD800)<<10 + (lo - 0xDC00), 12, true
		}
	}
	if 0xD800 <= r && r < 0xE000 {
		return utf8.RuneError, 6, true
	}
	return r, 6, true
}

// hex4 is the four hex digits at whole[i:] read as a number, and whether they
// are four.
func hex4[T textual](whole T, i int) (rune, bool) {
	if i+4 > len(whole) {
		return 0, false
	}
	var r rune
	for k := i; k < i+4; k++ {
		switch c := whole[k]; {
		case '0' <= c && c <= '9':
			r = r<<4 | rune(c-'0')
		case 'a' <= c && c <= 'f':
			r = r<<4 | rune(c-'a'+10)
		case 'A' <= c && c <= 'F':
			r = r<<4 | rune(c-'A'+10)
		default:
			return 0, false
		}
	}
	return r, true
}

// decodedReading is the value a password's key from start to end names, read
// in the logged JSON string it stands in decoded once ([loggedString]), mapped
// back to the text, and whether there is such a string: a value a logger's
// escaping hid from the text's own reading (a shell line's `\n` written `\\n`,
// its quotes `\"`, a `>` written `\u003e`). Where no escape follows the key
// on its line, or the string is no such one, there is none.
//
// c is what the reads of the text found before, nil to read afresh
// ([jsonReads]).
func decodedReading[T textual](whole T, start, end int, prior [][2]int, c *jsonReads) (aValue, bool) {
	var nl, bs *nextByte
	var lines *lineStarts
	if c != nil {
		nl, bs, lines = &c.nl, &c.bs, &c.str.lines
	}
	// The key's own line alone: what follows it decides nothing here, so a
	// text cut after the line reads as the whole text does.
	near := min(len(whole), end+jsonReach/4)
	if i := nextByteIn(nl, whole, '\n', end, near); i >= 0 {
		near = i
	}
	if nextByteIn(bs, whole, '\\', end, near) < 0 {
		return aValue{}, false
	}
	j, found := loggedString(whole, start, end, c)
	if !found {
		return aValue{}, false
	}
	var vprior [][2]int
	first, _ := slices.BinarySearchFunc(prior, j.from, func(p [2]int, at int) int {
		if p[1] <= at {
			return -1
		}
		return 1
	})
	for _, p := range prior[first:] {
		if p[0] >= j.end {
			break
		}
		if a, b := j.view(max(p[0], j.from)), j.view(min(p[1], j.end)); a < b {
			vprior = append(vprior, [2]int{a, b})
		}
	}
	vs, ve := j.view(start), j.view(end)
	if ve <= vs || ve > len(j.text) || !strings.ContainsAny(j.text[vs:ve], ":=") {
		// The key's separator is an escape, or the key runs past the
		// string: the decoded string names no key here.
		return aValue{}, false
	}
	o := readValuePlain(j.text, vs, ve, vprior, lines)
	v := aValue{unread: o.unread, decided: j.end}
	if o.to > o.from {
		v.from, v.to = j.raw(o.from, false), j.raw(o.to, true)
	}
	if o.also[1] > o.also[0] {
		v.also = [2]int{j.raw(o.also[0], false), j.raw(o.also[1], true)}
	}
	if o.decided < len(j.text) {
		v.decided = j.raw(o.decided, false)
	}
	// The seams go back with the value: a claim without its gutter has a
	// key's block written across it ([claims.apart]).
	v.gutter, v.ending, v.opening = j.seam(o.gutter), j.seam(o.ending), j.seam(o.opening)
	for _, r := range o.runs {
		v.runs = append(v.runs, [2]int{j.raw(r[0], false), j.raw(r[1], true)})
	}
	return v, true
}

// seamedSpan is a range a reading names, with its seams ([unionReading]).
type seamedSpan struct {
	r     [2]int
	seams [3]int
}

// seam is where seam i of a reading of the view stands in the raw text, or 0
// where there is none ([aValue]).
func (j jsonString) seam(i int) int {
	if i == 0 {
		return 0
	}
	return j.raw(i, false)
}

// unionReading is v, the text's own reading, with o, the decoded one's, added:
// every range either reads is hidden, the two that lie earliest kept as the
// value and its second range and any more joined to the one before ([aValue]),
// the value is decided where both are, and each range keeps the seams of the
// reading that named it, so the claims cut a key's block by each.
func unionReading(v, o aValue) aValue {
	v.decided, v.unread = max(v.decided, o.decided), v.unread && o.unread
	v.runs = mergeSpans(append(v.runs, o.runs...))
	if v.run.form != runNone {
		// A run's lines are each read by the run ([writeRun]): a range of
		// the decoded reading's it overlaps, or that lies before it, adds
		// nothing, and one after it is the second range.
		for _, r := range []seamedSpan{{[2]int{o.from, o.to}, [3]int{o.gutter, o.ending, o.opening}}, {o.also, o.alsoSeams}} {
			if r.r[1] <= r.r[0] || r.r[0] < v.to {
				continue
			}
			if v.also[1] <= v.also[0] {
				v.also, v.alsoSeams = r.r, r.seams
			} else {
				v.also = [2]int{min(v.also[0], r.r[0]), max(v.also[1], r.r[1])}
			}
		}
		return v
	}
	type read struct {
		r     [2]int
		seams [3]int
		own   bool
	}
	var rs []read
	for _, r := range []read{
		{[2]int{v.from, v.to}, [3]int{v.gutter, v.ending, v.opening}, true}, {v.also, v.alsoSeams, true},
		{[2]int{o.from, o.to}, [3]int{o.gutter, o.ending, o.opening}, false}, {o.also, o.alsoSeams, false},
	} {
		if r.r[1] > r.r[0] {
			rs = append(rs, r)
		}
	}
	if len(rs) == 0 {
		return v
	}
	slices.SortStableFunc(rs, func(a, b read) int { return a.r[0] - b.r[0] })
	merged := rs[:1]
	for _, r := range rs[1:] {
		last := &merged[len(merged)-1]
		if r.r[0] <= last.r[1] || len(merged) == 2 {
			// One range both readings name keeps the text's own reading's
			// seams, as its claims had them, and the other's where it has none.
			first, second := last.seams, r.seams
			if r.own && !last.own {
				first, second = second, first
			}
			last.r[1], last.own = max(last.r[1], r.r[1]), last.own || r.own
			for i := range last.seams {
				last.seams[i] = cmp.Or(first[i], second[i])
			}
			continue
		}
		merged = append(merged, r)
	}
	if merged[0].r != [2]int{v.from, v.to} {
		v.ran = false
	}
	v.from, v.to, v.also, v.alsoSeams = merged[0].r[0], merged[0].r[1], [2]int{}, [3]int{}
	v.gutter, v.ending, v.opening = merged[0].seams[0], merged[0].seams[1], merged[0].seams[2]
	if len(merged) == 2 {
		v.also, v.alsoSeams = merged[1].r, merged[1].seams
	}
	return v
}
