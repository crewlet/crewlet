package mailread

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/textcut"
)

// excelBook is a file of tables that is being read onto a sheet.
type excelBook struct {
	*sheet
	o     *officeFile
	texts [][]excelText // of the cells, which name one by its place
	looks []excelLook   // which they name as well
	late  bool          // whether its days are counted from 1904 on
}

// excelText is a piece of the text of a cell, with a look of its own or none.
type excelText struct {
	text string
	look *officeLook
}

// excelLook is how a cell looks, and how a number in it is written.
type excelLook struct {
	officeLook
	format []excelFormat // for one above 0, for one below it, for 0, and for a text
}

// excelTable is one of the tables of a book.
type excelTable struct {
	name, part string
	hidden     bool
}

// excelRow is what is known of a table while its rows are read.
type excelRow struct {
	look   officeLook
	hidden [][2]int // the columns that nobody sees, from one to the other
	first  int      // the first column with a text
	last   int      // of this row
	cells  []string // of this row that are seen, by their names,
	words  []string // and what they say
}

// maxExcelGap is how many empty cells are shown between two: a table for print has fewer
// columns.
const maxExcelGap = 20

// showExcel writes what stands in the cells of a book, a line for each row.
func (o *officeFile) showExcel(s *sheet) (whole string) {
	b := &excelBook{sheet: s, o: o}
	var tables []excelTable
	o.read(o.main, func(x *officeXML) {
		x.each(func(*officeTag) {
			x.each(func(e *officeTag) {
				switch e.name {
				case "s:workbookPr":
					b.late = e.has("date1904")
				case "s:sheets":
					x.each(func(e *officeTag) {
						state := cmp.Or(e.attr("state"), "visible")
						tables = append(tables, excelTable{e.attr("name"), o.uses.part(e.used()), state != "visible"})
					})
				}
			})
		})
	})
	b.readLooks(o.uses.first("styles"))
	o.read(o.uses.first("sharedStrings"), func(x *officeXML) {
		x.each(func(*officeTag) {
			x.each(func(*officeTag) { b.texts = append(b.texts, b.text(x)) })
		})
	})
	for i, t := range tables {
		if s.isFull() {
			o.err = cmp.Or(o.err, error(unreadLong))
			break
		}
		s.end()
		s.gap = true
		s.mark("sheet " + strconv.Itoa(i+1) + ": " + cmp.Or(s.r.name(t.name, maxName), "without a name"))
		s.newline()
		b.showTable(t)
	}
	return whose(len(tables), "sheet")
}

// showTable writes the rows of a table, and what lies on it: pictures and boxes with text.
func (b *excelBook) showTable(t excelTable) {
	page := officeLook{behind: &white}
	if t.hidden {
		page.way = SignNotShown
	}
	uses := b.o.usesOf(t.part)
	notes := b.o.texts(uses.first("comments"), "s:comment", "ref")
	places := map[string]int{} // the lines of the cells
	words := map[string]string{}
	row := excelRow{look: page}
	b.o.read(t.part, func(x *officeXML) {
		x.each(func(*officeTag) {
			x.each(func(list *officeTag) {
				x.each(func(e *officeTag) {
					switch {
					case e.name == "s:col" && (e.has("hidden") || e.number("width", 1) == 0):
						row.hidden = append(row.hidden, [2]int{int(e.number("min", 0)), int(e.number("max", 0))})
					case e.name == "s:row":
						lines := len(b.lines)
						b.showRow(x, e, row.look, &row, notes)
						if len(b.lines) > lines {
							for i, cell := range row.cells {
								places[cell], words[cell] = len(b.lines)-1, row.words[i]
							}
						}
					case e.name == "s:hyperlink":
						cell, _, _ := strings.Cut(e.attr("ref"), ":")
						at, ok := places[cell]
						if to := b.r.linkOf(uses, e.used()); ok && to != nil && b.r.spend(len(b.lines[at].text)/8) {
							delete(places, cell) // it has only one
							b.lines[at].text += strings.TrimRight(" "+b.linkMark(to, words[cell]), " ")
						}
					}
				})
			})
		})
	})
	for _, cell := range slices.Sorted(maps.Keys(notes)) { // those of empty cells
		b.comment(notes[cell])
		b.newline()
	}
	w := &officeText{sheet: b.sheet, o: b.o}
	w.showUsed(t.part, page, "drawing")
	b.end()
}

// showRow writes the cells of a row that begins with e.
func (b *excelBook) showRow(x *officeXML, e *officeTag, look officeLook, row *excelRow, notes map[string]string) {
	if b.isFull() {
		x.err = unreadLong
		return
	}
	if e.has("hidden") || e.number("ht", 15) <= tinyPoints {
		look.way = SignNotShown
	}
	row.cells, row.words, row.last = row.cells[:0], row.words[:0], 0
	column := 0
	x.each(func(e *officeTag) {
		name := e.attr("r")
		if column++; name != "" {
			column = columnOf(name)
		}
		texts, way, link := b.cell(x, e)
		if len(texts) == 0 && notes[name] == "" || !b.r.spend(len(row.hidden)) {
			return
		}
		look := look.with(b.lookOf(e).officeLook)
		look.way = cmp.Or(look.way, way)
		for _, hidden := range row.hidden {
			if hidden[0] <= column && column <= hidden[1] {
				look.way = SignNotShown
			}
		}
		var words strings.Builder
		line := len(b.lines)
		for _, t := range texts {
			if !b.r.spend(40+len(t.text)) || b.isFull() { // many cells can name one long text
				x.err = unreadLong
				return
			}
			look := look
			if t.look != nil {
				look = look.with(*t.look)
			}
			if look.hides() != "" {
				b.say(t.text, look.hides())
				continue
			}
			if words.Len() == 0 {
				b.toColumn(row, column)
			}
			b.say(t.text, "")
			words.WriteString(textcut.Bytes(t.text, max(0, maxLine-words.Len())))
		}
		if words.Len() > 0 {
			row.cells, row.words = append(row.cells, name), append(row.words, words.String())
			if link != nil {
				b.leads(link, words.String(), line)
			}
		}
		if note := notes[name]; note != "" {
			b.comment(note)
			delete(notes, name)
		}
	})
	b.newline()
}

// toColumn writes the signs between the last cell of a row and the one that comes next.
func (b *excelBook) toColumn(row *excelRow, column int) {
	if row.first == 0 || column < row.first {
		row.first = column
	}
	for range min(column-cmp.Or(row.last, row.first), maxExcelGap) {
		b.blank = true
		b.put("|")
	}
	b.blank, row.last = true, column
}

// columnOf is the number of the column in the name of a cell, such as 28 of AB7.
func columnOf(cell string) (column int) {
	for _, c := range cell {
		if c < 'A' || c > 'Z' || column > 1<<20 {
			break
		}
		column = column*26 + int(c-'A') + 1
	}
	return column
}

// lookOf is the look that a cell names.
func (b *excelBook) lookOf(e *officeTag) (look excelLook) {
	if n := int(e.number("s", 0)); 0 <= n && n < len(b.looks) {
		look = b.looks[n]
	}
	return look
}

// cell is what stands in a cell, or nothing for an empty one, whether its format hides that, and
// where it leads.
func (b *excelBook) cell(x *officeXML, e *officeTag) (texts []excelText, way SignKind, to *link) {
	value := ""
	x.each(func(e *officeTag) {
		switch e.name {
		case "s:v":
			value = strings.TrimSpace(x.text())
		case "s:is":
			texts = b.text(x)
		case "s:f":
			// The formula of a link has the address in it, if it was not worked out.
			if _, rest, ok := strings.Cut(x.text(), `HYPERLINK("`); ok {
				address, _, _ := strings.Cut(rest, `"`)
				to = b.r.linkTo(targetOf(origin{}, address))
			}
		}
	})
	format := b.lookOf(e).format
	switch kind := e.attr("t"); kind {
	case "s":
		if n, err := strconv.Atoi(value); err == nil && 0 <= n && n < len(b.texts) {
			texts = b.texts[n]
		}
	case "", "n":
		if n, err := strconv.ParseFloat(value, 64); err == nil {
			return []excelText{b.written(n, value, format)}, "", to
		}
	case "b":
		value = map[string]string{"0": "FALSE", "1": "TRUE"}[value]
	}
	if texts == nil && value != "" {
		texts = []excelText{{text: value}}
	}
	if len(format) == 4 && !format[3].plain { // it has no place for the text
		way = SignNotShown
	}
	return texts, way, to
}

// text reads a text of a cell, in the table of them all or in the cell itself.
func (b *excelBook) text(x *officeXML) (texts []excelText) {
	x.each(func(e *officeTag) {
		switch e.name {
		case "s:t":
			texts = append(texts, excelText{text: x.text()})
		case "s:r":
			var look *officeLook
			x.each(func(e *officeTag) {
				switch e.name {
				case "s:rPr":
					look = new(b.font(x))
				case "s:t":
					texts = append(texts, excelText{x.text(), look})
				}
			})
		}
	})
	return texts
}

// readLooks reads the looks that cells name.
func (b *excelBook) readLooks(part string) {
	formats := map[string][]excelFormat{}
	for id, code := range excelFormats {
		formats[id] = formatsOf(code)
	}
	var fonts, fills []officeLook
	b.o.read(part, func(x *officeXML) {
		x.each(func(*officeTag) {
			x.each(func(list *officeTag) {
				x.each(func(e *officeTag) {
					switch list.name {
					case "s:numFmts":
						formats[e.attr("numFmtId")] = formatsOf(e.attr("formatCode"))
					case "s:fonts":
						fonts = append(fonts, b.font(x))
					case "s:fills":
						fills = append(fills, b.fill(x))
					case "s:cellXfs":
						look := excelLook{format: formats[e.attr("numFmtId")]}
						if n := int(e.number("fontId", 0)); 0 <= n && n < len(fonts) {
							look.officeLook = fonts[n]
						}
						if n := int(e.number("fillId", 0)); 0 <= n && n < len(fills) {
							look.officeLook = look.with(fills[n])
						}
						b.looks = append(b.looks, look)
					}
				})
			})
		})
	})
}

// font reads the font of a cell, or of a piece of its text.
func (b *excelBook) font(x *officeXML) (look officeLook) {
	x.each(func(e *officeTag) {
		switch e.name {
		case "s:color":
			look.ink = b.color(e)
		case "s:sz":
			look.size = new(e.number("val", 11))
		}
	})
	return look
}

// fill reads what is behind the text of a cell.
func (b *excelBook) fill(x *officeXML) (look officeLook) {
	x.each(func(e *officeTag) {
		kind := e.attr("patternType")
		if e.name == "s:gradientFill" || kind != "" && kind != "none" {
			look.behind = &pattern
		}
		x.each(func(e *officeTag) {
			if e.name == "s:fgColor" && kind == "solid" {
				look.behind = b.color(e)
			}
		})
	})
	return look
}

// excelColors are the names in the theme of the colors that a cell counts.
var excelColors = strings.Fields("lt1 dk1 lt2 dk2 accent1 accent2 accent3 accent4 accent5 accent6 hlink folHlink")

// color is the color that a tag says, or one that is not known: a shade of another, or one of
// the old table of 64, but for its black and white.
func (b *excelBook) color(e *officeTag) *color {
	if argb := e.attr("rgb"); len(argb) == 8 {
		if c, ok := hexColor(argb[2:]); ok { // the first two are how much of it shows, and nobody goes by them
			return &c
		}
	}
	if n := int(e.number("theme", -1)); 0 <= n && n < len(excelColors) && e.number("tint", 0) == 0 {
		return b.o.themed(excelColors[n])
	}
	switch e.attr("indexed") {
	case "0", "8", "64":
		return &black
	case "1", "9", "65":
		return &white
	}
	return &pattern
}

// excelFormats are those that a book need not write out (ECMA-376, part 1, section 18.8.30),
// without the signs that part thousands.
var excelFormats = map[string]string{
	"1": "0", "2": "0.00", "3": "0", "4": "0.00", "9": "0%", "10": "0.00%", "14": "yyyy-mm-dd", "15": "yyyy-mm-dd", "16": "mm-dd",
	"17": "yyyy-mm", "18": "h:mm", "19": "h:mm:ss", "20": "h:mm", "21": "h:mm:ss", "22": "yyyy-mm-dd h:mm", "37": "0;(0)", "38": "0;(0)",
	"39": "0.00;(0.00)", "40": "0.00;(0.00)", "45": "h:mm:ss", "46": "h:mm:ss", "47": "h:mm:ss",
}

// maxExcelFormat is how long a format is read: Excel takes 255 characters.
const maxExcelFormat = 4 * 255

// formatsOf reads the parts of a format, or none of an empty one, which says nothing.
func formatsOf(code string) (parts []excelFormat) {
	if code = textcut.Bytes(code, maxExcelFormat); code == "" {
		return nil
	}
	from, quoted := 0, false
	for i := 0; i < len(code); i++ {
		switch c := code[i]; {
		case c == '"':
			quoted = !quoted
		case quoted:
		case c == '\\':
			i++
		case c == ';':
			parts = append(parts, readFormat(code[from:i]))
			from = i + 1
		}
	}
	return append(parts, readFormat(code[from:]))
}

// written is a number as a person sees it, or value where its format does not show it. Dates
// are written alike, whichever way the format has them in, and thousands are not parted.
func (b *excelBook) written(n float64, value string, format []excelFormat) excelText {
	f, sign := excelFormat{plain: true}, ""
	if len(format) > 0 {
		f = format[0]
	}
	switch {
	case n < 0 && len(format) > 1:
		f, n = format[1], -n
	case n < 0:
		n, sign = -n, "-"
	case n == 0 && len(format) > 2:
		f = format[2]
	}
	text := f.before
	const last = 2_958_465 // the end of the year 9999
	switch {
	case (f.day || f.time) && n <= last && sign == "":
		text = b.dated(n, f)
	case f.day || f.time:
		text = sign + plainNumber(n)
	case f.plain:
		text = sign + f.before + plainNumber(n) + f.behind
	case f.digits >= 0:
		if f.hundredths {
			n *= 100
		}
		text = sign + f.before + strconv.FormatFloat(n, 'f', min(f.digits, 15), 64) + f.behind
	}
	switch {
	case strings.TrimSpace(text) == "": // it has no place for a number, and says nothing in its stead
		return excelText{value, &officeLook{way: SignNotShown}}
	case f.white:
		return excelText{text, &officeLook{ink: &white}}
	}
	return excelText{text: text}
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
func (b *excelBook) dated(n float64, f excelFormat) string {
	from := time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)
	if b.late {
		from = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	days, part := math.Modf(n)
	if f.span {
		seconds := int(math.Round(n * 24 * 60 * 60))
		return fmt.Sprintf("%d:%02d:%02d", seconds/3600, seconds/60%60, seconds%60)
	}
	at := from.AddDate(0, 0, int(days)).Add(time.Duration(math.Round(part*24*60*60)) * time.Second)
	switch {
	case !f.time:
		return at.Format(time.DateOnly)
	case !f.day:
		return at.Format(time.TimeOnly)
	}
	return at.Format("2006-01-02 15:04:05")
}

// excelFormat is what a part of a format says.
type excelFormat struct {
	before, behind string // what stands around the number
	digits         int    // how many stand behind its point, or -1 where it has no place for one
	plain          bool   // whether it is written as it is
	hundredths     bool
	day, time      bool
	span           bool // whether it counts hours, and not from midnight
	white          bool
}

// readFormat reads a part of a format. What it does not know is written as it is, such as a
// number in fractions.
func readFormat(part string) excelFormat {
	f := excelFormat{digits: -1}
	around, point := &f.before, false
	begin := func() {
		if around = &f.behind; f.digits < 0 {
			f.digits = 0
		}
	}
	months := false
	for i := 0; i < len(part); i++ {
		rest := part[i:]
		switch c := part[i]; {
		case strings.HasPrefix(rest, "General"):
			f.plain, around = true, &f.behind
			i += len("General") - 1
		case c == '"':
			text, _, _ := strings.Cut(rest[1:], `"`)
			*around += text
			i += len(text) + 1
		case c == '\\' && len(rest) > 1:
			*around += rest[1:2]
			i++
		case (c == '_' || c == '*') && len(rest) > 1: // a blank as wide as the next sign, or as many of it as there is room for
			i++
		case c == '[': // a color, a condition, or a currency with the language that it is of
			text, _, _ := strings.Cut(rest[1:], "]")
			if money, ok := strings.CutPrefix(text, "$"); ok {
				money, _, _ = strings.Cut(money, "-")
				*around += money
			}
			f.span = f.span || strings.Trim(text, "hHmMsS") == "" && text != ""
			f.time = f.time || f.span
			f.white = f.white || strings.EqualFold(text, "White") || strings.EqualFold(text, "Color2")
			i += len(text) + 1
		case c == '0' || c == '#':
			if begin(); point {
				f.digits++
			}
		case c == '.':
			point = true
		case c == '%':
			f.hundredths = true
			*around += "%"
		case strings.IndexByte("yYdD", c) >= 0:
			f.day = true
		case strings.IndexByte("hHsS", c) >= 0:
			f.time = true
		case c == 'm' || c == 'M':
			months = true
		case strings.IndexByte("?/eE@", c) >= 0:
			f.plain = true
		case c != ',':
			*around += rest[:1]
		}
	}
	f.day = f.day || months && !f.time
	return f
}
