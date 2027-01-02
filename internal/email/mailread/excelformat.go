package mailread

import (
	"fmt"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// excelFormat is how a cell writes what is in it (ECMA-376, part 1, section 18.8.31).
type excelFormat struct {
	numbers []excelPart // for one above 0, for one below it and for 0, or as their conditions say
	words   *excelWords // how a text is written, or nil for one that stands as it is
}

// excelPart is a part of a format, which writes a number.
type excelPart struct {
	// text is what it writes. A zero byte in it and the sign behind that stand for a piece of
	// the number: the place of a digit, as the format has it, its point, or all of it.
	text        string
	whole, part int     // how many digits have a place before the point, and behind it
	power       int     // of ten, which the number is written times
	compares    string  // its condition, such as >=, or nothing
	limit       float64 // and what the number is compared with
	unclear     bool    // whether it says something that nobody can tell
	day, time   bool
	span        bool   // whether it counts hours, and not from midnight
	ink         string // the name of its color, or nothing where it has that of the cell
}

// excelWords is what a format writes around a text.
type excelWords struct {
	before, behind string
	holds          bool // whether the text itself has a place there
	ink            string
}

// The pieces of a number that a format writes whole, beside the place of a digit and the point.
const (
	excelAll = 'G' // as it is
	excelDay = 'D' // as a date or a time
)

// The bounds of a format.
const (
	// maxExcelPlaces is how many digits a number has behind its point, and how many places its
	// point is moved by, which are both more than Excel lets anybody write.
	maxExcelPlaces = 30
	// lastExcelDay is the last day of the year 9999, behind which there is none.
	lastExcelDay = 2_958_465
)

// excelFormats are those that a book need not write out (ECMA-376, part 1, section 18.8.30),
// without the signs that part thousands. The ones from 27 on are East Asian: of them only
// those are here that mean the same in all of these languages.
var excelFormats = map[string]string{
	"1": "0", "2": "0.00", "3": "0", "4": "0.00", "9": "0%", "10": "0.00%", "14": "d", "15": "d", "16": "d", "17": "d", "18": "h",
	"19": "h", "20": "h", "21": "h", "22": "d h", "27": "d", "28": "d", "29": "d", "30": "d", "31": "d", "32": "h", "33": "h", "36": "d",
	"37": "0;(0)", "38": "0;(0)", "39": "0.00;(0.00)", "40": "0.00;(0.00)", "45": "h", "46": "[h]", "47": "h", "50": "d", "51": "d",
	"52": "d", "53": "d", "54": "d", "57": "d", "58": "d",
}

// formatOf reads a format. An empty one says nothing.
func formatOf(code string) (f excelFormat) {
	signs := excelSigns(code)
	if len(signs) == 0 {
		return f
	}
	var last []excelSign
	for more := true; more && len(f.numbers) < 4; { // it has no more than these
		end := slices.IndexFunc(signs, func(s excelSign) bool { return s.code == ';' })
		if more = end >= 0; more {
			last, signs = signs[:end], signs[end+1:]
		} else {
			last = signs
		}
		f.numbers = append(f.numbers, excelPartOf(last))
	}
	// A text has the fourth part, or the last one where that has a place for it. One that has
	// words alone writes them in the place of a text too.
	holds := slices.ContainsFunc(last, func(s excelSign) bool { return s.code == '@' })
	only := len(f.numbers) == 1 && !slices.ContainsFunc(last, func(s excelSign) bool { return s.code != 0 && s.code != 'C' })
	if holds || only || len(f.numbers) == 4 {
		f.words = excelWordsOf(last)
	}
	if holds || len(f.numbers) == 4 {
		f.numbers = f.numbers[:len(f.numbers)-1]
	}
	return f
}

// excelSign is one sign of a format that means something, or a text that it writes.
type excelSign struct {
	code byte   // or 0 for a text
	text string // that text, a letter as it stands, a condition, or the name of a color
}

// excelSigns takes a format apart. What is written by several letters has one here: G is the
// number as it is, E a power of ten, S counts hours, C is a color, and A is a letter that is a
// part of a date where other signs make it one.
func excelSigns(code string) (signs []excelSign) {
	for len(code) > 0 {
		s, size := excelSign{code: code[0]}, 1
		_, wide := utf8.DecodeRuneInString(code[1:])
		switch c := code[0]; {
		case c == '"':
			text, _, _ := strings.Cut(code[1:], `"`)
			s, size = excelSign{text: text}, len(text)+2
		case c == '\\' && wide > 0:
			s, size = excelSign{text: code[1 : 1+wide]}, 1+wide
		case c == '_' && wide > 0: // a blank as wide as the next sign
			s, size = excelSign{text: " "}, 1+wide
		case c == '*' && wide > 0: // as many of the next sign as there is room for
			s, size = excelSign{}, 1+wide
		case c == '[':
			text, _, _ := strings.Cut(code[1:], "]")
			s, size = excelBracket(text), len(text)+2
		case c == '/': // of a fraction, or between the parts of a date
			s.code, size = '/', 1+len(code[1:])-len(strings.TrimLeft(code[1:], "0123456789#?"))
		case hasFold(code, "General"):
			s.code, size = 'G', len("General")
		case hasFold(code, "AM/PM"):
			s.code, size = 'h', len("AM/PM")
		case hasFold(code, "A/P"):
			s.code, size = 'h', len("A/P")
		case hasFold(code, "E+"), hasFold(code, "E-"):
			s.code, size = 'E', 2
		case strings.IndexByte("0#?.,%;@", c) >= 0:
		case strings.IndexByte("yYdD", c) >= 0:
			s = excelSign{'d', code[:1]}
		case strings.IndexByte("hHsS", c) >= 0:
			s = excelSign{'h', code[:1]}
		case c == 'm' || c == 'M':
			s = excelSign{'m', code[:1]}
		case strings.IndexByte("aAbBeEgG", c) >= 0: // weekdays and the years of other calendars
			s = excelSign{'A', code[:1]}
		default:
			_, size = utf8.DecodeRuneInString(code)
			s = excelSign{text: code[:size]}
		}
		signs = append(signs, s)
		code = code[min(size, len(code)):]
	}
	return signs
}

func hasFold(text, begins string) bool {
	return len(text) >= len(begins) && strings.EqualFold(text[:len(begins)], begins)
}

// excelBracket is what stands in brackets: a currency with the language that it is of, a
// condition, hours that are counted, or a color.
func excelBracket(text string) excelSign {
	money, isMoney := strings.CutPrefix(text, "$")
	switch {
	case isMoney:
		money, _, _ = strings.Cut(money, "-")
		return excelSign{text: money}
	case strings.HasPrefix(text, "<"), strings.HasPrefix(text, ">"), strings.HasPrefix(text, "="):
		return excelSign{'<', text}
	case text != "" && strings.Trim(text, "hHmMsS") == "":
		return excelSign{code: 'S'}
	}
	name := strings.ToLower(strings.ReplaceAll(text, " ", "")) // as in [Color 12]
	if strings.HasPrefix(name, "color") || formatInks()[name] != "" {
		return excelSign{'C', name}
	}
	return excelSign{}
}

// excelPartOf reads a part of a format that writes numbers.
func excelPartOf(signs []excelSign) (p excelPart) {
	odd := false // whether it writes a fraction or a power of ten, for which a number stands as it is
	for _, s := range signs {
		p.day = p.day || s.code == 'd'
		p.time = p.time || s.code == 'h' || s.code == 'S'
		p.span = p.span || s.code == 'S'
		odd = odd || s.code == '/' || s.code == 'E'
	}
	p.day = p.day || !p.time && slices.ContainsFunc(signs, func(s excelSign) bool { return s.code == 'm' })
	var b strings.Builder
	piece := func(c byte) { b.Write([]byte{0, c}) }
	point, digits, commas := false, false, 0 // whether a digit had its place just before, and how many commas stand behind it
	for _, s := range signs {
		switch s.code {
		case '0', '#', '?':
			if commas = 0; point {
				p.part++
			} else {
				p.whole++
			}
			piece(s.code)
		case ',': // between digits it parts thousands, and behind them it divides by one
			if digits {
				commas++
				continue
			}
			b.WriteByte(',')
		case '.':
			p.power, commas, point = p.power-3*commas, 0, true
			piece('.')
		case '%':
			p.power += 2
			b.WriteByte('%')
		case 'G', '@':
			piece(excelAll)
		case 'd', 'h', 'm', 'S':
			piece(excelDay)
		case 'A':
			if p.day || p.time {
				piece(excelDay)
			} else {
				b.WriteString(s.text)
			}
		case '<':
			p.compares = s.text[:len(s.text)-len(strings.TrimLeft(s.text, "<>="))]
			limit, err := strconv.ParseFloat(strings.TrimSpace(s.text[len(p.compares):]), 64)
			p.limit, p.unclear = limit, err != nil || !slices.Contains([]string{"<", "<=", ">", ">=", "=", "<>"}, p.compares)
		case 'C':
			p.ink = s.text
		default:
			b.WriteString(s.text)
		}
		digits = strings.IndexByte("0#?", s.code) >= 0
	}
	p.power -= 3 * commas
	p.unclear = p.unclear || p.part > maxExcelPlaces || p.power > maxExcelPlaces || p.power < -maxExcelPlaces
	switch p.text = b.String(); {
	case p.day || p.time:
		p.inOnePiece(excelDay)
	case odd:
		p.inOnePiece(excelAll)
	}
	return p
}

// inOnePiece writes the number whole in the place of its first piece, and not piece by piece.
// Between the pieces of a date stands what joins them, such as a point or the word of: that is
// left out up to two letters, since all dates are written alike.
func (p *excelPart) inOnePiece(piece byte) {
	var b strings.Builder
	behind, begun := 0, false // where the words begin that stand behind the last piece
	flush := func(words string) {
		letters := 0
		for _, c := range words {
			if unicode.IsLetter(c) || unicode.IsDigit(c) {
				letters++
			}
		}
		if !begun || piece == excelAll || letters > 2 {
			b.WriteString(words)
		}
	}
	for i := 0; i < len(p.text); i++ {
		if p.text[i] != 0 {
			continue
		}
		flush(p.text[behind:i])
		i++
		if behind = i + 1; !begun {
			begun = true
			b.Write([]byte{0, piece})
		}
	}
	flush(p.text[behind:])
	p.text, p.whole, p.part = b.String(), 0, 0
}

// excelWordsOf reads a part of a format that writes texts.
func excelWordsOf(signs []excelSign) *excelWords {
	w := &excelWords{}
	var before, behind strings.Builder
	for _, s := range signs {
		switch {
		case s.code == '@':
			w.holds = true
		case s.code == 'C':
			w.ink = s.text
		case s.code == '<': // a condition of a number
		case w.holds:
			behind.WriteString(s.text)
		default:
			before.WriteString(s.text)
		}
	}
	w.before, w.behind = before.String(), behind.String()
	return w
}

// takes is whether a part writes a number: by its condition, or as usual where it has none.
func (p *excelPart) takes(n float64, usual bool) bool {
	switch p.compares {
	case "":
		return usual
	case "<":
		return n < p.limit
	case "<=":
		return n <= p.limit
	case ">":
		return n > p.limit
	case ">=":
		return n >= p.limit
	case "=":
		return n == p.limit
	}
	return n != p.limit
}

// partFor is the part that writes a number, or nil where Excel fills the cell with # because
// none does, and whether a minus stands before it. A part that is only for numbers below 0
// has one of its own, or brackets.
func (f *excelFormat) partFor(n float64) (p *excelPart, minus bool) {
	parts := f.numbers
	below := len(parts) > 0 && (parts[0].compares == "" || parts[0].limit == 0 && strings.HasPrefix(parts[0].compares, ">"))
	switch {
	case len(parts) == 1 && parts[0].takes(n, true):
		return &parts[0], n < 0
	case len(parts) < 2:
		return &excelPart{text: string([]byte{0, excelAll})}, n < 0
	case parts[0].takes(n, n > 0 || n == 0 && len(parts) == 2):
		return &parts[0], n < 0 && !parts[0].takesOnlyBelow()
	case parts[1].takes(n, n < 0 || len(parts) == 2):
		return &parts[1], n < 0 && !below && !parts[1].takesOnlyBelow()
	case len(parts) == 3:
		return &parts[2], n < 0
	}
	return nil, false
}

// takesOnlyBelow is whether the condition of a part holds for no number of 0 or more.
func (p *excelPart) takesOnlyBelow() bool {
	return p.compares == "<" && p.limit <= 0 || (p.compares == "<=" || p.compares == "=") && p.limit < 0
}

// written is a number as a person sees it, or value where its format does not show it. Dates
// are written alike, whichever way the format has them in, and thousands are not parted.
func (b *excelBook) written(n float64, value string, f *excelFormat) excelText {
	p, minus := f.partFor(n)
	hidden := excelText{text: value, look: &officeLook{way: SignNotShown}}
	switch {
	case p == nil:
		return hidden
	case p.unclear:
		return excelText{text: value}
	}
	b.r.spend(100 + len(p.text)) // of which a fifth is for the digits, and the rest for what holds them
	var all, whole, part string
	switch {
	case (p.day || p.time) && 0 <= n && n <= lastExcelDay:
		all = b.dated(n, p)
	case p.whole+p.part == 0:
		all = plainNumber(math.Abs(n))
	default:
		whole, part = digitsOf(math.Abs(n), p.power, p.part)
	}
	text := p.fill(all, whole, part)
	if minus {
		text = "-" + text
	}
	switch {
	case strings.TrimSpace(text) == "": // it has no place for a number, and says nothing in its stead
		return hidden
	case p.ink != "":
		return excelText{text: text, look: &officeLook{ink: b.inkOf(p.ink)}}
	}
	return excelText{text: text}
}

// digitsOf are the digits of a number times a power of ten, before its point without a zero in
// front and so many behind it. Excel has fifteen of a number, and rounds a half up.
func digitsOf(n float64, power, behind int) (whole, part string) {
	digits, exponent, _ := strings.Cut(strconv.FormatFloat(n, 'e', 14, 64), "e")
	by, _ := strconv.Atoi(exponent)
	exact, _ := new(big.Rat).SetString(digits + "e" + strconv.Itoa(by+power))
	whole, part, _ = strings.Cut(exact.FloatString(behind), ".")
	return strings.TrimLeft(whole, "0"), part
}

// fill is the text of a part with a number in it: all of it at once, or its digits before and
// behind the point. For a digit that the number lacks a 0 stands where the format has one, and
// what it has more of before the point stands before the first.
func (p *excelPart) fill(all, whole, part string) string {
	var b strings.Builder
	place, behind := len(whole)-p.whole, -1 // of the digit that comes next before the point, and behind it
	said := len(strings.TrimRight(part, "0"))
	for i := 0; i < len(p.text); i++ {
		if p.text[i] != 0 {
			b.WriteByte(p.text[i])
			continue
		}
		i++
		switch c := p.text[i]; {
		case c == excelAll || c == excelDay:
			b.WriteString(all)
			all = ""
		case c == '.':
			if p.whole == 0 {
				b.WriteString(whole)
			}
			b.WriteByte('.')
			behind = 0
		case behind >= 0:
			if behind < said {
				b.WriteByte(part[behind])
			} else if c == '0' {
				b.WriteByte('0')
			}
			behind++
		default:
			if place > 0 && place == len(whole)-p.whole {
				b.WriteString(whole[:place])
			}
			if place >= 0 {
				b.WriteByte(whole[place])
			} else if c == '0' {
				b.WriteByte('0')
			}
			place++
		}
	}
	return b.String()
}

// plainNumber is a number as it is written where nothing says how: with twelve digits, which
// is what Excel shows of one that is not whole.
func plainNumber(n float64) string {
	if n != math.Trunc(n) {
		n, _ = strconv.ParseFloat(strconv.FormatFloat(n, 'g', 12, 64), 64)
	}
	if n >= 1e21 {
		return strconv.FormatFloat(n, 'g', -1, 64)
	}
	return strconv.FormatFloat(n, 'f', -1, 64)
}

// dated is a number of days as a date, as a time, or as both.
func (b *excelBook) dated(n float64, p *excelPart) string {
	from := time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)
	switch {
	case b.late:
		from = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
	case n < 60: // Excel has a 29th of February in 1900, and these days are before it
		from = from.AddDate(0, 0, 1)
	}
	days, part := math.Modf(n)
	if p.span {
		seconds := int(math.Round(n * 24 * 60 * 60))
		return fmt.Sprintf("%d:%02d:%02d", seconds/3600, seconds/60%60, seconds%60)
	}
	at := from.AddDate(0, 0, int(days)).Add(time.Duration(math.Round(part*24*60*60)) * time.Second)
	switch {
	case !p.time:
		return at.Format(time.DateOnly)
	case !p.day:
		return at.Format(time.TimeOnly)
	}
	return at.Format("2006-01-02 15:04:05")
}
