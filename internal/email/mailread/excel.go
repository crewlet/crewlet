package mailread

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/textcut"
)

// excelBook is a file of tables that is being read onto a sheet.
type excelBook struct {
	*sheet
	o     *officeFile
	texts [][]excelText // of the cells, which name one by its place
	looks []excelLook   // which they name as well
	late  bool          // whether its days are counted from 1904 on
	anew  bool          // whether a program works out every formula when it opens the book

	palette []color // the colors that it names by their number
}

// excelText is a piece of the text of a cell, with a look of its own or none.
type excelText struct {
	text    string
	look    *officeLook
	formula bool // whether it is how the cell is worked out, and not what came of that
}

// excelLook is how a cell looks, and how it writes what is in it.
type excelLook struct {
	officeLook
	format excelFormat
}

// excelTable is one of the tables of a book.
type excelTable struct {
	name, part string
	hidden     bool
}

// excelGrid is what was read of a table. Only behind its rows stands which cells are merged
// with others and where they lead, so it is written once all of it was read.
type excelGrid struct {
	look    officeLook // of all that is in it
	columns []excelColumns
	usual   float64 // how wide the columns are that these don't name
	rows    []excelRow
	last    int // the number of the last row, which may have nothing in it
	links   map[excelPlace]*link
	merged  []excelRange
	notes   map[excelPlace]string
	first   int  // the first column with a text
	room    int  // how many bytes more of it are read
	long    bool // whether there were more
}

// excelColumns are some columns next to one another that are equally wide.
type excelColumns struct {
	from, to int
	wide     float64
}

// excelPlace is where a cell stands, counted from 1, and excelRange is a rectangle of cells
// from one corner to the other.
type (
	excelPlace struct{ row, column int }
	excelRange struct{ from, to excelPlace }
)

// excelRow is a row with something in it.
type excelRow struct {
	number int
	cells  []excelCell
}

// excelCell is a cell with something in it.
type excelCell struct {
	column int
	look   officeLook
	texts  []excelText
	words  *excelWords // what its format writes around them, or nil
	link   *link
}

// The bounds of a book.
const (
	// maxExcelGap is how many empty cells are shown between two: a table for print has fewer
	// columns.
	maxExcelGap = 20
	// noColumn is how wide a column is that gets no pixel of a screen, of which a width of 1,
	// which is that of a digit, takes seven (ECMA-376, part 1, section 18.3.1.13).
	noColumn = 0.07
)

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
				case "s:calcPr":
					b.anew = e.has("fullCalcOnLoad")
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
		if o.err != nil || s.isFull() {
			o.err = cmp.Or(o.err, error(unreadLong))
			break
		}
		t.name = "sheet " + strconv.Itoa(i+1) + ": " + cmp.Or(s.r.name(t.name, maxName), "without a name")
		b.showTable(t)
	}
	return whose(len(tables), "sheet")
}

// showTable writes the rows of a table, and what lies on it: pictures and boxes with text.
func (b *excelBook) showTable(t excelTable) {
	uses := b.o.usesOf(t.part)
	g := &excelGrid{look: officeLook{behind: &white}, usual: 9, links: map[excelPlace]*link{}, notes: map[excelPlace]string{}, room: b.r.room - b.length}
	if t.hidden {
		g.look.way = SignNotShown
	}
	for name, note := range b.o.texts(uses.first("comments"), "s:comment", "ref") {
		g.notes[placeOf(name)] = note
	}
	b.o.read(t.part, func(x *officeXML) {
		x.each(func(*officeTag) {
			x.each(func(list *officeTag) {
				if list.name == "s:sheetFormatPr" {
					g.usual = list.number("defaultColWidth", g.usual)
				}
				x.each(func(e *officeTag) {
					if list.name == "s:sheetData" {
						b.readRow(x, e, g)
						return
					}
					b.r.spend(workKept)
					from, to, _ := strings.Cut(e.attr("ref"), ":")
					switch e.name {
					case "s:col":
						wide := e.number("width", g.usual)
						if e.has("hidden") {
							wide = 0
						}
						g.columns = append(g.columns, excelColumns{int(e.number("min", 0)), int(e.number("max", 0)), wide})
					case "s:mergeCell":
						g.merged = append(g.merged, excelRange{placeOf(from), placeOf(to)})
					case "s:hyperlink":
						if leads := b.r.linkOf(uses, e.used()); leads != nil {
							g.links[placeOf(from)] = leads
						}
					}
				})
			})
		})
		g.long = g.long || x.passed
	})
	if b.o.err != nil {
		return // nobody can tell what of it is hidden, so none of it is shown
	}
	b.end()
	b.gap = true
	b.mark(t.name)
	b.newline()
	slices.SortStableFunc(g.rows, func(a, b excelRow) int { return cmp.Compare(a.number, b.number) })
	for _, all := range g.merged {
		b.hideCells(g, all, all.from, SignNotShown)
	}
	w := &officeText{sheet: b.sheet, o: b.o}
	for _, u := range uses.all {
		if u.kind == "drawing" && !u.outside {
			b.coverCells(g, w, u.target)
		}
	}
	b.showRows(g)
	w.showUsed(t.part, g.look, "drawing")
	b.end()
	if g.long {
		b.o.err = cmp.Or(b.o.err, error(unreadLong))
	}
}

// readRow reads the cells of a row that begins with e. A row that is hidden unless it says
// otherwise is not written out by Excel (ECMA-376, part 1, section 18.3.1.81).
func (b *excelBook) readRow(x *officeXML, e *officeTag, g *excelGrid) {
	g.last = int(e.number("r", float64(g.last+1)))
	hidden := e.has("hidden") || e.number("ht", 15) <= tinyPoints
	row, column := excelRow{number: g.last}, 0
	x.each(func(e *officeTag) {
		if g.room <= 0 {
			g.long = true
			return
		}
		if column++; e.attr("r") != "" {
			column = placeOf(e.attr("r")).column
		}
		c := b.readCell(x, e)
		if len(c.texts) == 0 && g.notes[excelPlace{g.last, column}] == "" || !b.r.spend(2*workKept) {
			return
		}
		c.column = column
		if c.look = g.look.with(c.look); hidden || b.isNarrow(g, column) {
			c.look.way = cmp.Or(c.look.way, SignNotShown)
		}
		if c.look.hides() == "" {
			for _, t := range c.texts[:min(len(c.texts), g.room)] {
				g.room -= len(t.text) + len(" | ")
			}
		}
		row.cells = append(row.cells, c)
	})
	if len(row.cells) > 0 {
		g.rows = append(g.rows, row)
	}
	if g.room <= 0 { // but which cells are merged, and where they lead, stands behind the rows
		x.pass = "sheetData"
	}
}

// isNarrow is whether a column is hidden, or so narrow that nobody sees it.
func (b *excelBook) isNarrow(g *excelGrid, column int) bool {
	b.r.spend(len(g.columns) / 4)
	known := false
	for _, c := range g.columns {
		if c.from <= column && column <= c.to {
			known = true
			if c.wide < noColumn {
				return true
			}
		}
	}
	return !known && g.usual < noColumn
}

// placeOf is where the cell with a name stands, such as 7 and 28 of AB7.
func placeOf(cell string) (at excelPlace) {
	for _, c := range cell {
		switch {
		case 'A' <= c && c <= 'Z' && at.column < 1<<20:
			at.column = at.column*26 + int(c-'A') + 1
		case '0' <= c && c <= '9' && at.row < 1<<30:
			at.row = at.row*10 + int(c-'0')
		}
	}
	return at
}

// readCell reads what stands in the cell that begins with e.
func (b *excelBook) readCell(x *officeXML, e *officeTag) (c excelCell) {
	var look excelLook
	if n := int(e.number("s", 0)); 0 <= n && n < len(b.looks) {
		look = b.looks[n]
	}
	c.look, c.words = look.officeLook, look.format.words
	kind, value, formula, saved := e.attr("t"), "", "", true
	x.each(func(e *officeTag) {
		switch e.name {
		case "s:v":
			value = strings.TrimSpace(x.text())
			saved = value != "" || kind == "str" // whose result is an empty text
		case "s:is":
			c.texts = b.text(x)
		case "s:f":
			formula, saved = x.text(), false
			// The formula of a link has the address in it, if it was not worked out.
			if _, rest, ok := strings.Cut(formula, `HYPERLINK("`); ok {
				address, _, _ := strings.Cut(rest, `"`)
				c.link = b.r.linkTo(targetOf(origin{}, address))
			}
			formula = "=" + strings.Clone(textcut.Bytes(formula, maxLink))
		}
	})
	switch kind {
	case "s":
		if n, err := strconv.Atoi(value); err == nil && 0 <= n && n < len(b.texts) {
			c.texts = b.texts[n]
		}
	case "", "n":
		if n, err := strconv.ParseFloat(value, 64); err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) {
			c.texts, c.words = []excelText{b.written(n, value, &look.format)}, nil
		}
	case "b":
		value = map[string]string{"0": "FALSE", "1": "TRUE"}[value]
	case "e":
		c.words = nil // an error is shown in every format
	}
	if c.texts == nil && value != "" {
		c.texts = []excelText{{text: value}}
	}
	if formula != "" && (!saved || b.anew) {
		c.texts = append(c.texts[:len(c.texts):len(c.texts)], excelText{text: formula, formula: true})
	}
	return c
}

// showRows writes the rows of a table that was read, and behind them what people wrote on its
// empty cells.
func (b *excelBook) showRows(g *excelGrid) {
	for _, row := range g.rows {
		last := 0
		for i := range row.cells {
			if b.isFull() {
				break
			}
			c := &row.cells[i]
			at := excelPlace{row.number, c.column}
			c.link = cmp.Or(g.links[at], c.link)
			if last = b.showCell(g, c, last); g.notes[at] != "" {
				b.comment(g.notes[at])
				delete(g.notes, at)
			}
		}
		if b.newline(); b.isFull() {
			return
		}
	}
	places := slices.SortedFunc(maps.Keys(g.notes), func(a, b excelPlace) int {
		return cmp.Or(cmp.Compare(a.row, b.row), cmp.Compare(a.column, b.column))
	})
	for _, at := range places {
		b.comment(g.notes[at])
		b.newline()
	}
}

// coverCells notes that nobody sees the cells behind the pictures and the boxes that lie on a
// table. Of a cell that has to be the middle half, and of its size only the usual one is known.
func (b *excelBook) coverCells(g *excelGrid, w *officeText, drawing string) {
	w.uses = b.o.usesOf(drawing)
	corner := func(x *officeXML) point {
		at := map[string]float64{}
		x.each(func(e *officeTag) { at[e.name], _ = strconv.ParseFloat(strings.TrimSpace(x.text()), 64) })
		const wide, high = 609_600, 190_500 // 64 and 20 pixels, of which one has 9,525 of these parts
		return point{at["col"] + min(at["colOff"]/wide, 1), at["row"] + min(at["rowOff"]/high, 1)}
	}
	b.o.read(drawing, func(x *officeXML) {
		w.x = x
		x.each(func(*officeTag) {
			x.each(func(e *officeTag) {
				var from, to point // counted from 0, and to 0 where it doesn't say one
				x.each(func(e *officeTag) {
					switch e.name {
					case "from":
						from = corner(x)
					case "to":
						to = corner(x)
					case "sp", "pic":
						if w.thing(e, unmoved).covers {
							b.hideCells(g, excelRange{
								excelPlace{int(math.Ceil(from.y + 0.75)), int(math.Ceil(from.x + 0.75))},
								excelPlace{int(to.y + 0.25), int(to.x + 0.25)},
							}, excelPlace{}, SignCovered)
						}
					}
				})
			})
		})
	})
}

// hideCells notes that nobody sees the cells of a range, but for one: that into which others
// were merged has the room of them all.
func (b *excelBook) hideCells(g *excelGrid, all excelRange, but excelPlace, way SignKind) {
	from, _ := slices.BinarySearchFunc(g.rows, all.from.row, func(r excelRow, n int) int { return cmp.Compare(r.number, n) })
	for _, row := range g.rows[from:] {
		if row.number > all.to.row || !b.r.spend(1+len(row.cells)) {
			return
		}
		for i := range row.cells {
			c := &row.cells[i]
			if all.from.column <= c.column && c.column <= all.to.column && (excelPlace{row.number, c.column}) != but {
				c.look.way = cmp.Or(c.look.way, way)
			}
		}
	}
}

// showCell writes what stands in a cell, and what its format writes around that. last is the
// column of the row that the last words stand in, and what it returns is the same behind it.
func (b *excelBook) showCell(g *excelGrid, c *excelCell, last int) int {
	line, words := len(b.lines), strings.Builder{}
	begin := func() { // writes the signs between the last words and these
		if last == c.column {
			return
		}
		if g.first == 0 || c.column < g.first {
			g.first = c.column
		}
		for range min(c.column-cmp.Or(last, g.first), maxExcelGap) {
			b.blank = true
			b.put("|")
		}
		b.blank, last = true, c.column
	}
	say := func(text string, l officeLook) {
		way := l.hides()
		if way == "" && strings.TrimSpace(text) != "" {
			begin()
			words.WriteString(textcut.Bytes(text, max(0, maxLine-words.Len())))
		}
		b.say(text, way)
	}
	around, format := c.look, cmp.Or(c.words, &excelWords{holds: true})
	b.r.spend(len(format.before) + len(format.behind)) // many cells can have one long format
	around.ink = cmp.Or(b.inkOf(format.ink), around.ink)
	say(format.before, around)
	for _, t := range c.texts {
		if !b.r.spend(40+len(t.text)) || b.isFull() { // many cells can name one long text
			return last
		}
		one := around
		if t.look != nil {
			one = around.with(*t.look)
		}
		if !format.holds {
			one.way = cmp.Or(one.way, SignNotShown)
		}
		if t.formula && one.hides() == "" {
			begin()
			b.mark("formula: " + b.r.name(t.text, maxAlt))
			continue
		}
		say(t.text, one)
	}
	if say(format.behind, around); c.link != nil && last == c.column {
		b.leads(c.link, words.String(), line)
	}
	return last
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
					texts = append(texts, excelText{text: x.text(), look: look})
				}
			})
		}
	})
	return texts
}

// readLooks reads the looks that cells name. Where the book has a palette of its own, that stands
// behind all that goes by it, so all is read once more then.
func (b *excelBook) readLooks(part string) {
	for digits := range strings.FieldsSeq(excelPalette) {
		c, _ := hexColor(digits)
		b.palette = append(b.palette, c)
	}
	if own := b.looksIn(part); own != nil {
		copy(b.palette[:64], own)
		b.looks = nil
		b.looksIn(part)
	}
}

// looksIn reads the looks by the palette that is known, and returns the one that stands there.
func (b *excelBook) looksIn(part string) (palette []color) {
	formats := map[string]excelFormat{}
	for id, code := range excelFormats {
		formats[id] = formatOf(code)
	}
	var fonts, fills []officeLook
	b.o.read(part, func(x *officeXML) {
		x.each(func(*officeTag) {
			x.each(func(list *officeTag) {
				x.each(func(e *officeTag) {
					b.r.spend(3 * workKept) // a look is that much larger than what is kept elsewhere
					switch list.name {
					case "s:numFmts":
						code := e.attr("formatCode")
						b.r.spend(4*workKept + 6*len(code)) // taking it apart takes as long as reading it did
						formats[e.attr("numFmtId")] = formatOf(code)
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
					case "s:colors":
						x.each(func(c *officeTag) {
							if e.name == "s:indexedColors" && len(palette) < 64 {
								palette = append(palette, excelDigits(c))
							}
						})
					}
				})
			})
		})
	})
	return palette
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

// excelPalette are the colors that a cell can name by a number, from 0 on: 64, of which the first
// eight stand there twice, and the two of a window, for its text and for what is behind that (ECMA-376,
// part 1, section 18.8.27).
const excelPalette = "000000 ffffff ff0000 00ff00 0000ff ffff00 ff00ff 00ffff 000000 ffffff ff0000 00ff00 0000ff ffff00 ff00ff 00ffff " +
	"800000 008000 000080 808000 800080 008080 c0c0c0 808080 9999ff 993366 ffffcc ccffff 660066 ff8080 0066cc ccccff " +
	"000080 ff00ff ffff00 00ffff 800080 800000 008080 0000ff 00ccff ccffff ccffcc ffff99 99ccff ff99cc cc99ff ffcc99 " +
	"3366ff 33cccc 99cc00 ffcc00 ff9900 ff6600 666699 969696 003366 339966 003300 333300 993300 993366 333399 333333 " +
	"000000 ffffff"

// color is the color that a tag says: by its number in the theme, in digits, or by its number in the
// palette. Excel goes by the first of these that is there (Microsoft's notes on section 18.8.19), and
// makes it lighter or darker then.
func (b *excelBook) color(e *officeTag) *color {
	c, n := pattern, int(e.number("indexed", -1))
	switch theme := int(e.number("theme", -1)); {
	case e.attr("theme") != "":
		if 0 <= theme && theme < len(themeColors) {
			c = *b.o.themed(themeColors[theme])
		}
	case e.attr("rgb") != "":
		c = excelDigits(e)
	case 0 <= n && n < len(b.palette):
		c = b.palette[n]
	}
	tint := 0.0
	if e.attr("tint") != "" {
		tint = e.number("tint", math.NaN())
	}
	return new(b.o.changed(c, lit(tint)))
}

// excelDigits is the color that a tag says in digits. The first two of eight are how much of it
// shows, and nobody goes by them.
func excelDigits(e *officeTag) color {
	digits := e.attr("rgb")
	if len(digits) == 8 {
		digits = digits[2:]
	}
	return sixDigits(digits)
}

// formatInks are the colors that the format of a number calls by a name. Those of the palette it
// counts from 1 on, as color1, of which that is the eighth.
var formatInks = colorTable("black 000000 blue 0000ff cyan 00ffff green 00ff00 magenta ff00ff red ff0000 white ffffff yellow ffff00")

// inkOf is the color that a format names, or nil where it names none.
func (b *excelBook) inkOf(name string) *color {
	if c, ok := hexColor(formatInks()[name]); ok {
		return &c
	}
	if n, err := strconv.Atoi(strings.TrimPrefix(name, "color")); err == nil && 1 <= n && n <= 56 {
		return &b.palette[7+n]
	}
	return nil
}
