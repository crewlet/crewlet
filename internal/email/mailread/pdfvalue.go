package mailread

import (
	"bytes"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"
)

// The values that a PDF is made of (ISO 32000-1, section 7.3). Beside these a number is a
// float64, an array a []any, true and false a bool, and null, like whatever is missing or
// broken, nil.
type (
	pdfName   string
	pdfString string
	pdfDict   map[pdfName]any
	pdfRef    int      // the number of the object that stands elsewhere in its place
	pdfWord   string   // none of them: a word such as obj, or an operator of a page
	pdfStream struct { // a dictionary with bytes behind it
		dict pdfDict
		raw  []byte
		id   pdfID // of its object
	}
)

// pdfID is what an object is called: its number, and how often that was given anew.
type pdfID struct{ number, generation int }

const (
	// maxPDFDepth is how deep values may stand in one another. What stands deeper is
	// nothing. Trees of pages and of names go deeper by their references, so a value has
	// some five.
	maxPDFDepth = 50
	// pdfKept is the work that a value costs which is kept, beside that of reading it, and
	// pdfPlaced what the place of an object does. They are what each takes in bytes, so what
	// may be done for a message comes to 100 MB. A book of 350 pages has 50,000 values.
	pdfKept   = 100
	pdfPlaced = 40
)

// pdfLexer reads the values that stand one behind another in data, and pays for each.
type pdfLexer struct {
	data  []byte
	at    int
	r     *reader
	price int // what a byte costs,
	each  int // and what a value does

	// Of what stands before an operator nothing is kept, so it costs no more than its bytes.
	most int  // how many values its lists may have, or 0 where that isn't bounded
	had  int  // how many they had since the last operator
	cut  bool // whether they had more than that
}

// lexer reads what stands in data.
func (r *reader) lexer(data []byte) *pdfLexer { return &pdfLexer{data: data, r: r, price: 1} }

// isPDFBlank and isPDFSign are whether a sign ends a word, a name or a number: as a blank,
// or as one that means something itself (tables 1 and 2).
func isPDFBlank(c byte) bool {
	return c == ' ' || c == '\n' || c == '\r' || c == '\t' || c == '\f' || c == 0
}

func isPDFSign(c byte) bool {
	switch c {
	case '(', ')', '<', '>', '[', ']', '{', '}', '/', '%':
		return true
	}
	return false
}

// blanks passes over blanks and remarks.
func (l *pdfLexer) blanks() {
	for l.at < len(l.data) {
		switch c := l.data[l.at]; {
		case isPDFBlank(c):
			l.at++
		case c == '%':
			for l.at < len(l.data) && l.data[l.at] != '\n' && l.data[l.at] != '\r' {
				l.at++
			}
		default:
			return
		}
	}
}

// next reads the next value or word. It returns false where nothing is left, or no more work
// may be done.
func (l *pdfLexer) next() (v any, ok bool) { return l.value(0) }

func (l *pdfLexer) value(depth int) (v any, ok bool) {
	from := l.at
	if l.blanks(); l.at >= len(l.data) {
		return nil, false
	}
	end := ""
	switch rest := l.data[l.at:]; {
	case rest[0] != '[' && !bytes.HasPrefix(rest, []byte("<<")):
		v = l.scalar(rest[0])
	case depth > maxPDFDepth:
		l.pass()
	case rest[0] == '[':
		end, l.at = "]", l.at+1
	default:
		end, l.at = ">", l.at+2
	}
	if !l.r.spend(l.each + l.price*(l.at-from)) {
		l.at = len(l.data)
		return nil, false
	}
	switch end {
	case "]":
		v = l.list(end, depth)
	case ">":
		v = pdfDictOf(l.list(end, depth))
	}
	return v, true
}

// scalar reads a value that holds no others, or a word, which begins with c.
func (l *pdfLexer) scalar(c byte) any {
	switch {
	case '0' <= c && c <= '9' || c == '+' || c == '-' || c == '.':
		return l.number()
	case isPDFSign(c):
		switch l.at++; c {
		case '/':
			return l.name()
		case '(':
			return l.text()
		case '<':
			return l.hex()
		}
		return pdfWord(c) // one that nothing opened
	}
	switch word := l.word(); word {
	case "null":
		return nil
	case "true", "false":
		return word == "true"
	default:
		return pdfWord(word)
	}
}

// pass passes over a list or a dictionary.
func (l *pdfLexer) pass() {
	for open := 0; l.at < len(l.data); {
		switch l.data[l.at] {
		case '%':
			l.blanks()
			continue
		case '(':
			l.at++
			l.text()
			continue
		case '[', '<': // of which a dictionary has two
			open++
		case ']', '>':
			open--
		}
		if l.at++; open == 0 {
			return
		}
	}
}

// word reads on to the next sign that ends one.
func (l *pdfLexer) word() string {
	from := l.at
	for l.at < len(l.data) && !isPDFBlank(l.data[l.at]) && !isPDFSign(l.data[l.at]) {
		l.at++
	}
	return string(l.data[from:l.at])
}

// name reads a name behind its slash. In it #41 stands for A.
func (l *pdfLexer) name() pdfName {
	name := l.word()
	if !strings.Contains(name, "#") {
		return pdfName(name)
	}
	return pdfName(unescaped(strings.ReplaceAll(name, "#", "%")))
}

// number reads a number. Writers with a fault put a second sign before one or in it, or
// write a very small one as 1e-5, and readers take both.
func (l *pdfLexer) number() float64 {
	negative, fraction := l.data[l.at] == '-', false
	n, scale := 0.0, 1.0
	for ; l.at < len(l.data); l.at++ {
		c := l.data[l.at]
		switch {
		case '0' <= c && c <= '9':
			if n < 1e15 { // more digits say nothing
				n = n*10 + float64(c-'0')
				if fraction {
					scale *= 10
				}
			}
			continue
		case c == '.':
			fraction = true
			continue
		case c == '-' || c == '+':
			continue
		case c == 'e' || c == 'E':
			end := l.at + 1
			for end < len(l.data) && (l.data[end] == '-' || '0' <= l.data[end] && l.data[end] <= '9') {
				end++
			}
			if power, err := strconv.Atoi(string(l.data[l.at+1 : end])); err == nil && power < 15 {
				l.at, n = end, n*math.Pow10(power)
			}
		}
		break
	}
	if n /= scale; negative {
		return -n
	}
	return n
}

// text reads a string behind its opening bracket.
func (l *pdfLexer) text() pdfString {
	var b []byte
	open := 1
	for ; l.at < len(l.data); l.at++ {
		c := l.data[l.at]
		switch c {
		case '(':
			open++
		case ')':
			if open--; open == 0 {
				l.at++
				return pdfString(b)
			}
		case '\r': // each line end is one sign
			if l.at++; l.at == len(l.data) || l.data[l.at] != '\n' {
				l.at--
			}
			c = '\n'
		case '\\':
			if l.at++; l.at == len(l.data) {
				return pdfString(b)
			}
			var ok bool
			if c, ok = l.escape(); !ok {
				continue
			}
		}
		b = append(b, c)
	}
	return pdfString(b)
}

// escape is the sign that stands behind a backslash, or false for a line end that is none
// of the text.
func (l *pdfLexer) escape() (c byte, ok bool) {
	switch c = l.data[l.at]; c {
	case 'n':
		return '\n', true
	case 'r':
		return '\r', true
	case 't':
		return '\t', true
	case 'b':
		return '\b', true
	case 'f':
		return '\f', true
	case '\n':
		return 0, false
	case '\r':
		if bytes.HasPrefix(l.data[l.at:], crlf) {
			l.at++
		}
		return 0, false
	}
	if c < '0' || c > '7' {
		return c, true
	}
	n := c - '0'
	for range 2 {
		if l.at+1 == len(l.data) || l.data[l.at+1] < '0' || l.data[l.at+1] > '7' {
			break
		}
		l.at++
		n = n<<3 | (l.data[l.at] - '0') // of more than eight bits the first go
	}
	return n, true
}

// hex reads a string written in hexadecimal digits behind its opening bracket.
func (l *pdfLexer) hex() pdfString {
	var b []byte
	half, high := false, 0
	for ; l.at < len(l.data); l.at++ {
		c := l.data[l.at]
		if c == '>' {
			l.at++
			break
		}
		digit := hexDigit(c)
		if digit < 0 {
			continue
		}
		if half {
			b = append(b, byte(high<<4|digit))
		}
		half, high = !half, digit
	}
	if half {
		b = append(b, byte(high<<4))
	}
	return pdfString(b)
}

// list reads values up to the sign that ends them. A reference is written as two numbers
// and an R.
func (l *pdfLexer) list(end string, depth int) []any {
	list := []any{}
	for {
		v, ok := l.value(depth + 1)
		if !ok {
			return list
		}
		word, isWord := v.(pdfWord)
		switch {
		case !isWord:
			if l.had++; l.most > 0 && l.had > l.most {
				l.cut = true
				continue
			}
			list = append(list, v)
		case string(word) == end:
			if end == ">" && l.at < len(l.data) && l.data[l.at] == '>' {
				l.at++
			}
			return list
		case word == "R" && len(list) >= 2:
			if n, ok := integer(list[len(list)-2]); ok {
				list = append(list[:len(list)-2], pdfRef(n))
			}
		case word == "endobj" || word == "stream": // the end was forgotten
			l.at -= len(word)
			return list
		}
	}
}

// pdfDictOf is a dictionary of the names and values that follow one another in list. Of two
// with one name the last counts.
func pdfDictOf(list []any) pdfDict {
	d := make(pdfDict, len(list)/2)
	for i := 0; i+1 < len(list); {
		name, ok := list[i].(pdfName)
		if !ok {
			i++
			continue
		}
		d[name] = list[i+1]
		i += 2
	}
	return d
}

// integer is a value as a whole number that is not negative and fits everywhere.
func integer(v any) (int, bool) {
	n, ok := v.(float64)
	if !ok || n < 0 || n > math.MaxInt32 || n != math.Trunc(n) {
		return 0, false
	}
	return int(n), true
}

// numbers are the values of a list that are all numbers, count of them, or nil.
func numbers(v any, count int) []float64 {
	list, ok := v.([]any)
	if !ok || len(list) < count {
		return nil
	}
	ns := make([]float64, count)
	for i := range ns {
		if ns[i], ok = list[i].(float64); !ok {
			return nil
		}
	}
	return ns
}

// words is a string that a person reads, such as a remark: UTF-16 or UTF-8 behind a mark
// that says so, and otherwise a set of its own that is Latin 1 with some more signs (annex
// D.3).
func (s pdfString) words() string {
	switch {
	case strings.HasPrefix(string(s), markBig):
		return fromUTF16(string(s)[2:])
	case strings.HasPrefix(string(s), markLittle), strings.HasPrefix(string(s), markUTF8):
		return decode("", []byte(s))
	}
	low, high := []rune("\u02d8\u02c7\u02c6\u02d9\u02dd\u02db\u02da\u02dc"),
		[]rune("\u2022\u2020\u2021\u2026\u2014\u2013\u0192\u2044\u2039\u203a\u2212\u2030\u201e\u201c\u201d\u2018"+
			"\u2019\u201a\u2122\ufb01\ufb02\u0141\u0152\u0160\u0178\u017d\u0131\u0142\u0153\u0161\u017e\ufffd\u20ac")
	var b strings.Builder
	for i := range len(s) {
		switch c := s[i]; {
		case 0x18 <= c && c < 0x20:
			b.WriteRune(low[c-0x18])
		case 0x80 <= c && c <= 0xa0:
			b.WriteRune(high[c-0x80])
		default:
			b.WriteRune(rune(c))
		}
	}
	return b.String()
}

// fromUTF16 is text of two bytes each, the higher one first.
func fromUTF16(text string) string {
	units := make([]uint16, 0, len(text)/2)
	for i := 0; i+1 < len(text); i += 2 {
		units = append(units, uint16(text[i])<<8|uint16(text[i+1]))
	}
	return string(utf16.Decode(units))
}
