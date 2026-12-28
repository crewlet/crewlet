package mailread

import (
	"bytes"
	"cmp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// pdfFont says what the bytes of a text stand for. A PDF holds no text but places in its
// fonts, and says beside them which letters these are, or does not.
type pdfFont struct {
	like    string // the font whose widths it has where it says none
	names   [256]string
	drawn   bool      // whether a program draws the letters that have these names, since the file holds none
	sense   *pdfCodes // what its codes say (ToUnicode)
	cut     *pdfCodes // how long its codes are, for one whose codes take more than a byte
	set     string    // the character set that its codes are of, where that is one
	widths  *pdfCodes // how wide its letters are
	unit    float64   // how large one of the widths is, in letters of size 1
	usual   float64   // the width of those that widths leaves out, or -1
	upright bool      // whether its lines go down the page
	file    *pdfFile
	letters map[uint32]pdfLetter // those that were looked up
}

// pdfLetter is one code of a font.
type pdfLetter struct {
	text  string // what it says, or nothing where the file does not say it
	other bool   // whether the file says beside its encoding that it is another letter
	width float64
}

// pdfCodes is a table about ranges of codes (section 9.7.5).
type pdfCodes struct {
	spaces []pdfRange // which codes there are, by their length
	ranges []pdfRange // in the order of their first code
}

// pdfRange is the codes from low to high.
type pdfRange struct {
	low, high uint32
	size      int       // of each, in bytes
	text      pdfString // what the first one says. The last sign counts up from one to the next
	width     float64   // or how wide each is
	each      []any     // or what each of them says, or how wide it is
}

// lostFont is what Chrome writes in where a page names a font that it doesn't have.
var lostFont = pdfDict{"Subtype": pdfName("Type1"), "BaseFont": pdfName("Helvetica"), "Encoding": pdfName("WinAnsiEncoding")}

// fontNamed is the font that v stands for, or nil where no more work may be done. Each is read
// once, but for one that stands in the page itself.
func (f *pdfFile) fontNamed(v any) *pdfFont {
	d := f.dict(v)
	if d == nil {
		d, v = lostFont, pdfRef(0) // which no object has
	}
	ref, ok := v.(pdfRef)
	if t := f.fonts[ref]; ok && t != nil {
		return t
	}
	if !f.r.spend(50 * workKept) { // its table of names alone takes four kilobytes
		return nil
	}
	t := f.font(d)
	if ok {
		f.fonts[ref] = t
	}
	return t
}

// font reads a font.
func (f *pdfFile) font(d pdfDict) *pdfFont {
	base := string(f.name(d["BaseFont"]))
	if _, own, ok := strings.Cut(base, "+"); ok {
		base = own
	}
	f.r.spend(len(base))
	t := &pdfFont{like: standardFont(base), unit: 0.001, usual: -1, file: f, letters: map[uint32]pdfLetter{}}
	t.sense = f.codes(d["ToUnicode"])
	if f.name(d["Subtype"]) == "Type0" {
		f.wideFont(t, d)
		return t
	}
	about := f.dict(d["FontDescriptor"])
	if first, ok := integer(f.get(d["FirstChar"])); ok || d["FirstChar"] == nil {
		widths := f.list(d["Widths"])
		t.widths = &pdfCodes{ranges: widthsFrom(first, slices.Clone(widths[:min(len(widths), len(t.names))]))}
	}
	if n, ok := f.get(about["MissingWidth"]).(float64); ok {
		t.usual = n
	}
	if f.name(d["Subtype"]) == "Type3" {
		if m := numbers(f.list(d["FontMatrix"]), 6); m != nil {
			t.unit = m[0]
		}
	}
	encoding := f.dict(d["Encoding"])
	name := f.name(d["Encoding"])
	if encoding != nil {
		name = f.name(encoding["BaseEncoding"])
	}
	t.drawn = (name != "" || encoding["Differences"] != nil) && f.name(d["Subtype"]) != "Type3" &&
		about["FontFile"] == nil && about["FontFile2"] == nil && about["FontFile3"] == nil
	switch {
	case name != "":
	case strings.HasPrefix(base, "Symbol"):
		name = "Symbol"
	case strings.Contains(base, "Dingbats"):
		name = "ZapfDingbats"
	}
	t.names = *lettersetOf(name)
	if name == "" {
		f.ownNames(t, about)
	}
	code := 0
	for _, v := range f.list(encoding["Differences"]) {
		if !f.r.spend(20) {
			break
		}
		switch v := v.(type) {
		case float64:
			code, _ = integer(v)
		case pdfName:
			if code < len(t.names) {
				if t.names[code] = letterNamed(string(v)); t.names[code] == "" {
					t.names[code], t.drawn = letterCounted(string(v), code), false
				}
			}
			code++
		}
	}
	return t
}

// letterCounted is what a letter says that a writer only counted, as a65 or C65: where the
// number is the code itself, the codes are still those of the text.
func letterCounted(name string, code int) string {
	digits := strings.TrimLeft(name, "abcgABCG")
	if n, err := strconv.Atoi(digits); err != nil || n != code || len(name)-len(digits) != 1 {
		return ""
	}
	return standardSet()[code]
}

// widthsFrom are the widths of the codes from one on, each by itself, or nothing where the
// file has none.
func widthsFrom(first int, each []any) []pdfRange {
	if len(each) == 0 {
		return nil
	}
	return []pdfRange{{low: uint32(first), high: uint32(first + len(each) - 1), each: each}}
}

// ownNames reads what the letters of an old font are called from the font itself, which
// says so in clear text (Adobe Type 1 Font Format, section 2.2).
func (f *pdfFile) ownNames(t *pdfFont, about pdfDict) {
	s := f.stream(about["FontFile"])
	if s == nil {
		return
	}
	program, err := f.unpack(s)
	if err != nil {
		return
	}
	_, table, ok := bytes.Cut(program, []byte("/Encoding"))
	if !ok {
		return
	}
	l := f.r.lexer(table[:min(len(table), 64<<10)])
	word, _ := l.next()
	if _, ok := word.(float64); !ok { // StandardEncoding
		return
	}
	t.names = [256]string{}
	for {
		v, ok := l.next()
		if !ok || v == pdfWord("def") || v == pdfWord("readonly") {
			return
		}
		if v != pdfWord("dup") {
			continue
		}
		place, _ := l.next()
		name, _ := l.next()
		if code, ok := integer(place); ok && code < len(t.names) {
			called, _ := name.(pdfName)
			t.names[code] = letterNamed(string(called))
		}
	}
}

// wideFont reads a font whose codes take one byte or more.
func (f *pdfFile) wideFont(t *pdfFont, d pdfDict) {
	inner := pdfDict{}
	if all := f.list(d["DescendantFonts"]); len(all) > 0 {
		inner = f.dict(all[0])
	}
	name := string(f.name(d["Encoding"]))
	if s := f.stream(d["Encoding"]); s != nil {
		t.cut = f.codes(s)
		name = string(f.name(s.dict["CMapName"]))
		t.upright = f.number(s.dict["WMode"]) == 1
	} else {
		t.cut, t.set = codesNamed(name)
	}
	t.upright = t.upright || strings.HasSuffix(name, "-V")
	t.usual = 1000
	if n, ok := f.get(inner["DW"]).(float64); ok {
		t.usual = n
	}
	// A code and the widths from there on, or two codes and the width of all between them
	// (section 9.7.4.3).
	t.widths = &pdfCodes{}
	for list := f.list(inner["W"]); len(list) >= 2 && f.r.spend(workKept); {
		first, ok := integer(list[0])
		if each, all := list[1].([]any); ok && all {
			t.widths.ranges = append(t.widths.ranges, widthsFrom(first, each)...)
			list = list[2:]
			continue
		}
		last, whole := integer(list[1])
		if !ok || !whole || len(list) < 3 {
			break
		}
		width, _ := list[2].(float64)
		t.widths.ranges = append(t.widths.ranges, pdfRange{low: uint32(first), high: uint32(last), width: width})
		list = list[3:]
	}
	t.widths.sort()
}

// codesNamed is how long the codes are of one of the tables that PDF has names for, and
// the character set that they are of, or nothing for one that counts the letters of a
// font (section 9.7.5.2).
func codesNamed(name string) (cut *pdfCodes, set string) {
	one := func(low, high uint32) pdfRange { return pdfRange{low: low, high: high, size: 1} }
	two := func(low, high uint32) pdfRange { return pdfRange{low: low<<8 | 0x21, high: high<<8 | 0xff, size: 2} }
	has := func(part string) bool { return strings.Contains(name, part) }
	switch {
	case has("UCS2"), has("UTF16"):
		return &pdfCodes{spaces: []pdfRange{{low: 0, high: 0xffff, size: 2}}}, "utf-16be"
	case has("RKSJ"):
		return &pdfCodes{spaces: []pdfRange{one(0, 0x80), one(0xa0, 0xdf), two(0x81, 0x9f), two(0xe0, 0xfc)}}, "shift_jis"
	case has("GBK"), has("GB-EUC"), has("GBpc-EUC"):
		return &pdfCodes{spaces: []pdfRange{one(0, 0x80), two(0x81, 0xfe)}}, "gbk"
	case has("B5"):
		return &pdfCodes{spaces: []pdfRange{one(0, 0x80), two(0x81, 0xfe)}}, "big5"
	case has("KSC"):
		return &pdfCodes{spaces: []pdfRange{one(0, 0x80), two(0x81, 0xfe)}}, "euc-kr"
	case name == "EUC-H", name == "EUC-V":
		return &pdfCodes{spaces: []pdfRange{one(0, 0x80), two(0x8e, 0x8e), two(0xa1, 0xfe)}}, "euc-jp"
	}
	return &pdfCodes{spaces: []pdfRange{{low: 0, high: 0xffff, size: 2}}}, ""
}

// codes reads a table about codes, or returns nil where there is none.
func (f *pdfFile) codes(v any) *pdfCodes {
	s := f.stream(v)
	if s == nil {
		return nil
	}
	data, err := f.unpack(s)
	if err != nil {
		return nil
	}
	c := &pdfCodes{}
	l := f.r.lexer(data)
	l.price, l.each = 4, workKept
	var list []any
	for {
		v, ok := l.next()
		if !ok {
			break
		}
		word, isWord := v.(pdfWord)
		if !isWord {
			list = append(list, v)
			continue
		}
		switch word {
		case "endcodespacerange":
			c.spaces = append(c.spaces, rangesOf(list, 2)...)
		case "endbfchar":
			c.ranges = append(c.ranges, rangesOf(list, 1)...)
		case "endbfrange":
			c.ranges = append(c.ranges, rangesOf(list, 3)...)
		}
		list = list[:0]
	}
	c.sort()
	return c
}

func (c *pdfCodes) sort() {
	slices.SortStableFunc(c.ranges, func(a, b pdfRange) int { return cmp.Compare(a.low, b.low) })
}

// rangesOf are the ranges of codes that values say: each by one code and what that says, by
// the first and the last code, or by these and what they say.
func rangesOf(list []any, how int) (ranges []pdfRange) {
	step := max(how, 2)
	for ; len(list) >= step; list = list[step:] {
		low, ok := list[0].(pdfString)
		if !ok || len(low) > 4 {
			continue
		}
		r := pdfRange{low: codeOf(low), size: len(low)}
		high, says := low, list[step-1]
		if how > 1 {
			high, _ = list[1].(pdfString)
		}
		r.high = codeOf(high)
		switch says := says.(type) {
		case pdfString:
			r.text = says
		case []any:
			r.each = says
		case pdfName:
			r.each = []any{says}
		}
		ranges = append(ranges, r)
	}
	return ranges
}

// codeOf is the code that at most four bytes write.
func codeOf(s pdfString) (code uint32) {
	for i := range min(len(s), 4) {
		code = code<<8 | uint32(s[i])
	}
	return code
}

// find is the range that a code is in and what it says of that code alone, or false where
// it is in none.
func (c *pdfCodes) find(code uint32) (r pdfRange, own any, ok bool) {
	if c == nil {
		return r, nil, false
	}
	at, _ := slices.BinarySearchFunc(c.ranges, code, func(r pdfRange, code uint32) int {
		if r.low <= code {
			return -1
		}
		return 1
	})
	for i := at - 1; i >= max(0, at-4); i-- { // of ranges that hold one another the last one counts
		if r = c.ranges[i]; code <= r.high {
			if up := int(code - r.low); up < len(r.each) {
				own = r.each[up]
			}
			return r, own, true
		}
	}
	return pdfRange{}, nil, false
}

// says is what the table says that a code stands for, and whether it says anything of it.
func (c *pdfCodes) says(code uint32) (string, bool) {
	r, own, ok := c.find(code)
	if !ok || r.each == nil {
		return r.text.letters(code - r.low), ok
	}
	switch own := own.(type) {
	case pdfString:
		return own.letters(0), true
	case pdfName:
		return letterNamed(string(own)), true
	}
	return "", true
}

// letters is what a table says that a code stands for: text in UTF-16, whose last sign is
// up places further.
func (s pdfString) letters(up uint32) string {
	if len(s) == 1 {
		return string(rune(uint32(s[0]) + up))
	}
	signs := []rune(fromUTF16(string(s)))
	if len(signs) == 0 {
		return ""
	}
	signs[len(signs)-1] += rune(up)
	return string(signs)
}

// next cuts the first code from a text: the code, how many bytes it takes, and what it
// stands for.
func (t *pdfFont) next(text pdfString) (letter pdfLetter, code uint32, size int) {
	size = 1
	if t.cut != nil {
		size = t.cut.sizeOf(text)
		t.file.r.spend(len(t.cut.spaces) / 4)
	}
	code = codeOf(text[:size])
	letter, ok := t.letters[code]
	if ok {
		return letter, code, size
	}
	letter = pdfLetter{width: t.widthOf(code)}
	letter.text, letter.other = t.says(code, text[:size])
	t.file.r.spend(workKept + 2*len(letter.text))
	t.letters[code] = letter
	return letter, code, size
}

// sizeOf is how many bytes the first code of a text takes.
func (c *pdfCodes) sizeOf(text pdfString) int {
	for size := 1; size <= min(4, len(text)); size++ {
		code := codeOf(text[:size])
		for _, r := range c.spaces {
			if r.size == size && r.low <= code && code <= r.high {
				return size
			}
		}
	}
	if len(c.spaces) == 0 || c.spaces[0].size > len(text) {
		return min(2, len(text))
	}
	return c.spaces[0].size
}

// says is what a code stands for, or nothing where the file does not say it. A font may be asked
// for by its name and its encoding alone. Then every program draws the letters of that encoding,
// and if the file says besides that they are others, nobody sees that.
func (t *pdfFont) says(code uint32, bytes pdfString) (text string, other bool) {
	said, ok := t.sense.says(code)
	switch {
	case ok:
	case t.set != "":
		said = mailtext.Decode(t.set, []byte(bytes))
	case t.cut == nil:
		said = t.names[code]
	}
	said = asLetters(said)
	if ok && t.cut == nil && t.drawn && t.names[code] != "" {
		// Of a sign it can say more, such as that a colon marks a long vowel.
		isWord := func(c rune) bool { return unicode.IsLetter(c) && !unicode.Is(unicode.Lm, c) || unicode.IsDigit(c) }
		drawn := asLetters(t.names[code])
		if !strings.EqualFold(norm.NFKC.String(said), norm.NFKC.String(drawn)) && strings.ContainsFunc(said+drawn, isWord) {
			said, other = drawn, said != ""
		}
	}
	return asPainted(said), other
}

// asLetters is what a file says of a letter in the signs that a person would write it with.
func asLetters(text string) string {
	return plainLetters(strings.Map(func(c rune) rune {
		if c = symbolOf(c); c == 0 || c == utf8.RuneError {
			return -1
		}
		return c
	}, text))
}

// widthOf is how wide a code is, in letters of size 1.
func (t *pdfFont) widthOf(code uint32) float64 {
	if r, own, ok := t.widths.find(code); ok {
		if r.each != nil {
			r.width, _ = own.(float64)
		}
		return r.width * t.unit
	}
	if t.usual >= 0 {
		return t.usual * t.unit
	}
	return standardWidth(t.like, t.names[code&0xff])
}
