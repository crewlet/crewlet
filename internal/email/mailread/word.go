package mailread

import (
	"cmp"
	"encoding/xml"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/textcut"
)

// officeText goes through a part, and writes on a sheet what a person sees of its text. Word
// has its own elements for that, and drawings have others, of which slides are made and the
// shapes on a table. Both are built alike, so both are read here.
type officeText struct {
	*sheet
	o    *officeFile
	x    *officeXML
	uses *officeUses // of the part

	// Of a letter:
	styles map[string]*wordStyle // by their names, and the usual one of paragraphs by none
	first  officeLook            // of all its paragraphs, whatever their styles say besides
	wordParagraph
	lists    map[string]*wordList
	forms    map[string]oldLook // how the drawings of before 2010 look that take one of these forms of their part
	simple   bool               // whether the drawing that floats now says its place in the simple way
	painted  int                // how many things were drawn so far that can lie behind others
	group    *color             // what fills the group of things that is read now, or nil outside of one
	colored  bool               // whether its pages are seen in their color, which Word shows only where it is told to
	paper    *color             // and that color, or nil where they have none
	fields   []wordField
	notes    map[string]int // the footnotes that the text named so far, by what they are counted as
	comments map[string]string

	slide  *slideLook       // the slide whose text is written now, or nil
	drawn  *drawnThing      // and the shape on it
	titles map[int64]*color // what the titles of the chart stand on whose text is written now, or nil
}

// wordParagraph is what is known of the paragraph that is read now.
type wordParagraph struct {
	around officeLook // what is said of it from outside
	bare   officeLook // and how its words look that say nothing else
	ending wordSaid   // what it says of its end, which holds for its label as well
}

// wordField is a part of a text that Word works out, such as the number of a page: how that
// is done, and behind it what came of it. Many links are one.
type wordField struct {
	code       string
	link       *link
	said       []byte // these are what the sheet had when the result began
	seen, line int
}

// farAway is how far a text has to be moved to be off its page: the length of an A4 page, in
// twentieths of a point. Nobody sends letters with a wider one.
const farAway = 16_838

// showWord writes what stands in a letter.
func (o *officeFile) showWord(s *sheet) (whole string) {
	w := &officeText{sheet: s, o: o, styles: map[string]*wordStyle{}, lists: map[string]*wordList{}, notes: map[string]int{}}
	page := officeLook{behind: &white}
	w.readSettings(o.uses.first("settings"))
	w.readStyles(o.uses.first("styles"))
	w.readLists(o.uses.first("numbering"))
	w.comments = o.texts(o.uses.first("comments"), "w:comment", "id")
	w.show(o.main, page)
	page.behind = cmp.Or(w.paper, page.behind) // for what its other parts put on them
	w.apart("footnotes", func() {
		w.show(o.uses.first("footnotes"), page)
		w.show(o.uses.first("endnotes"), page)
	})
	w.apart("the top and the foot of the pages, and what stands in drawings", func() {
		w.showUsed(o.main, page, "header", "footer", "diagramData", "chart")
	})
	return "whose text stands below"
}

// show writes the text of a part.
func (w *officeText) show(part string, l officeLook) {
	x, uses := w.x, w.uses
	w.uses, w.forms = w.o.usesOf(part), nil
	w.o.read(part, func(x *officeXML) {
		w.x = x
		x.strange = func() { w.inside(&officeLook{way: SignNotShown}) }
		w.inside(&l)
	})
	w.newline()
	w.x, w.uses, w.fields = x, uses, nil
}

// showUsed writes the text of all parts of some kinds that another one uses, and of the charts
// in them.
func (w *officeText) showUsed(by string, l officeLook, kinds ...string) {
	for _, u := range w.o.usesOf(by).all {
		if !slices.Contains(kinds, u.kind) || u.outside {
			continue
		}
		switch u.kind {
		case "chart":
			w.showChart(u.target, l)
		case "drawing":
			w.show(u.target, l)
			w.showUsed(u.target, l, "chart", "diagramData")
		case "diagramData": // what its words stand on is in a part that isn't read
			on := l
			on.behind = &pattern
			w.show(u.target, on)
		default:
			w.show(u.target, l)
		}
	}
}

// apart writes what stands beside the text of a file, below a heading. A line counts once:
// each kind of page has a top of its own, and most say the same.
func (w *officeText) apart(heading string, write func()) {
	w.end()
	from := len(w.lines)
	w.gap = true
	w.mark(heading)
	w.newline()
	first := len(w.lines)
	write()
	w.end()
	had := map[string]bool{}
	w.lines = append(w.lines[:first], slices.DeleteFunc(w.lines[first:], func(l line) bool {
		was := had[l.text]
		had[l.text] = true
		return was
	})...)
	if len(w.lines) == first {
		w.lines = w.lines[:from]
	}
}

// inside writes what stands in the element begun last. What that says of itself goes into l,
// and so holds for all that stands behind it there.
func (w *officeText) inside(l *officeLook) {
	w.x.each(func(e *officeTag) {
		if w.isFull() {
			w.x.err = unreadLong
			return
		}
		w.element(e, l)
	})
}

// element writes what stands in an element. One that is not known is looked through.
func (w *officeText) element(e *officeTag, l *officeLook) {
	next := *l
	next.link, next.alt = nil, ""
	switch e.name {
	case "sld": // which can be one that is passed over
		if e.attr("show") != "" && !e.has("show") {
			next.way = SignNotShown
		}
		w.inside(&next)
	case "w:p", "a:p":
		around := next.within()
		around.boxInk = next.boxInk
		w.paragraph(e.name == "w:p", around, next.table)
	case "w:t", "a:t", "m:t":
		w.say(w.x.text(), l.hides())
	case "w:delText":
		w.say(w.x.text(), SignDeleted)
	case "w:del", "w:moveFrom":
		next.way = SignDeleted
		w.inside(&next)
	case "w:tab":
		w.blank = true
	case "w:br", "w:cr", "a:br":
		if l.hides() == "" {
			w.lineEnd()
		}
	case "w:noBreakHyphen":
		w.say("-", l.hides())
	case "w:sym":
		if code, err := strconv.ParseUint(strings.TrimSpace(e.attr("char")), 16, 16); err == nil {
			w.say(string(symbolOf(rune(code))), l.hides())
		}
	case "w:footnoteReference", "w:endnoteReference":
		id := noteID(e)
		w.notes[id] = cmp.Or(w.notes[id], len(w.notes)+1)
		w.say("["+strconv.Itoa(w.notes[id])+"]", l.hides())
	case "w:footnote", "w:endnote":
		if number, ok := w.notes[noteID(e)]; ok {
			w.newline()
			w.item = "[" + strconv.Itoa(number) + "] "
			w.inside(&next)
		}
	case "w:commentReference":
		w.comment(w.comments[e.attr("id")])
	case "w:altChunk":
		w.mark("a part in another format, which was not read")

	case "w:r", "a:r", "a:fld":
		w.bare = *l
		w.linked(&next)
	case "w:ruby":
		w.guided(&next)
	case "sp", "pic", "graphicFrame", "a:graphicFrame", "cxnSp":
		if t := w.slide.thing(w.x.at); t != nil {
			next.way = cmp.Or(next.way, t.way)
			if e.name == "sp" {
				w.drawn, next.behind = t, w.slide.groundOf(w.r, t)
			}
		}
		write := func() { w.inside(&next) }
		switch {
		case strings.HasSuffix(e.name, "graphicFrame"): // the words of a table stand on its cells, which are not read
			next.behind = &pattern
		case e.name == "pic" && w.slide == nil:
			write = func() { w.box(e, &next) }
		}
		w.drawnBy(&next, e.name == "graphicFrame" || e.name == "pic" && w.styles == nil, write)
		w.drawn = nil
	case "wsp", "a:sp", "a:pic", "a:cxnSp":
		w.drawnBy(&next, false, func() { w.box(e, &next) })
	case "chart", "relIds": // what a frame shows, which is a chart or a diagram
		w.paint(w.hasPart(e), l)
		w.inside(&next)
	case "a:tbl":
		w.paint(true, l)
		w.inside(&next)
	case "w:hyperlink":
		next.link = w.r.linkOf(w.uses, e.used())
		w.linked(&next)
	case "w:fldSimple":
		next.link = w.linkIn(e.attr("instr"))
		w.linked(&next)
	case "inline", "anchor", "w:pict", "w:object":
		next = next.within()
		w.drawing(e, &next)
	case "v:shape", "v:shapetype", "v:rect", "v:roundrect", "v:oval", "v:group", "v:arc", "v:curve", "v:line", "v:polyline", "v:image":
		w.oldShape(e, &next)
	case "wgp", "grpSp", "a:grpSp", "wpc", "lockedCanvas":
		w.drawnBy(&next, false, func() {
			group := w.group
			w.group = cmp.Or(group, &color{}) // that of the group around it, until it says its own
			w.x.each(func(e *officeTag) { w.stacked(e, &next) })
			w.group = group
		})
	case "grpSpPr", "a:grpSpPr":
		w.group = cmp.Or(w.fillIn(), &color{})
	case "bg": // of a canvas
		if w.styles == nil {
			return
		}
		if fill := w.fillIn(); fill != nil && areApart(fill.on(l.ground()), l.ground()) {
			l.behind, l.boxInk = fill.on(l.ground()), &pattern // by which LibreOffice picks no ink, and of Word no source says
		}
	case "w:instrText":
		if n := len(w.fields) - 1; n >= 0 {
			w.fields[n].code = textcut.Bytes(w.fields[n].code+w.x.text(), maxLink)
		}
	case "w:fldChar":
		w.field(e.attr("fldCharType"))
	case "w:tbl":
		next = next.within()
		w.styleTable(&next, "")
		w.inside(&next)
	case "w:tr", "a:tr":
		w.row(&next)

	case "w:pPr", "w:rPr", "w:tcPr", "w:trPr", "w:tblPr":
		if w.wordLook(e, l, ""); e.name == "w:pPr" {
			w.label(l)
		}
	case "w:tblPrEx":
		// The first row moves the whole table, and Word passes over what others say (its notes on section 17.4.51).
		if l.table != nil && !l.table.hasRow {
			l.table.moved = w.wordSays(e, l, "").own.says
		}
	case "w:background": // which is none where it says no color (section 17.2.1)
		_, isColored := e.said(e.space, "color")
		isColored = w.colored && (isColored || cmp.Or(e.attr("themeColor"), "none") != "none")
		if isColored {
			l.behind = cmp.Or(w.o.inked(e, "color", "themeColor"), l.behind)
		}
		w.x.each(func(e *officeTag) {
			switch {
			case e.name != "v:background": // one of today, which Word shows on the first page (its notes on section 17.2.1)
				w.element(e, l)
			case isColored: // what lies over that color
				on := *l
				w.oldShape(e, &on)
				l.behind = on.behind
			}
		})
		w.paper = l.behind
	case "a:rPr":
		w.drawnLook(e, l)
	case "positionH", "positionV", "simplePos":
		if (e.name == "simplePos") == w.simple {
			w.placeFloat(e, l)
		}
	case "nvSpPr", "nvPicPr", "nvGrpSpPr", "nvGraphicFramePr", "nvCxnSpPr",
		"a:nvSpPr", "a:nvPicPr", "a:nvGrpSpPr", "a:nvGraphicFramePr", "a:nvCxnSpPr":
		w.x.each(func(e *officeTag) {
			if e.name == "cNvPr" || e.name == "a:cNvPr" {
				w.named(e, l)
			}
		})
	case "docPr", "cNvPr":
		w.named(e, l)
	case "extent": // of a box in a letter, which cuts off what has no room in it; 12,700 of its parts are a point
		if min(e.number("cx", math.Inf(1)), e.number("cy", math.Inf(1))) <= tinyPoints*12_700 {
			l.way = SignNoRoom
		}
	case "title": // of a chart
		next.behind = cmp.Or(w.titles[w.x.at], next.behind)
		w.inside(&next)
	case "spPr", "a:spPr":
		if w.slide != nil || w.titles != nil { // where this was read before
			w.x.leave(e)
			return
		}
		look, ground := w.shape(), l.ground()
		look.fill = cmp.Or(look.fill, &pattern) // which its style can say
		l.behind = look.fill.under(look.area, ground)
		w.paint(look.isDrawn(ground), l)
	case "w:sectPr", "w:tblGrid", "w:sdtPr", "style", "a:lstStyle", "a:pPr", "a:endParaRPr": // they have no text
	default:
		w.inside(&next)
	}
}

// paragraph writes the paragraph begun last, by what is said of it from outside and by what the style of its
// table says. isWord is whether it is one of Word's own, and not one in a drawing.
func (w *officeText) paragraph(isWord bool, around officeLook, table *wordTable) {
	w.newline()
	w.around, w.ending = around, wordSaid{}
	var l officeLook
	if isWord {
		// What holds for all of the letter comes first, then the style of a table, then its own (section 17.7.2).
		if w.around = w.around.with(w.first); table != nil {
			w.around = w.around.with(table.style)
		}
		l = w.around.with(w.style("paragraph", ""))
	} else { // to which the styles of a letter say nothing
		l = w.around.with(w.slide.look(w.drawn, 0))
	}
	first := true
	w.x.each(func(e *officeTag) {
		if first && e.name != "w:pPr" { // which would say of which list it is
			w.label(&l)
		}
		if first = false; e.name == "a:pPr" {
			w.drawnParagraph(e, &l)
			return
		}
		w.element(e, &l)
	})
	if first { // Word counts one with nothing in it as well
		w.label(&l)
	}
	w.lineEnd()
	w.item = ""
}

// drawing writes what stands in a drawing on a line. A box in it has paragraphs of its own.
func (w *officeText) drawing(e *officeTag, l *officeLook) {
	was, group := w.wordParagraph, w.group
	w.group = nil
	if e.name == "anchor" {
		w.simple = e.has("simplePos")
		w.afloat(l, frameSide|frameTop)
	}
	w.drawnBy(l, true, func() { w.inside(l) })
	w.wordParagraph, w.group = was, group
}

// noteID is what a footnote is known by, or one that stands at the end of the letter.
func noteID(e *officeTag) string {
	return strings.TrimSuffix(e.name, "Reference") + e.attr("id")
}

// linked writes what stands in the element begun last, and behind that where it leads if it is a link.
func (w *officeText) linked(l *officeLook) {
	w.linkedBy(l, func() { w.inside(l) })
}

// linkedBy does that where write writes what stands there.
func (w *officeText) linkedBy(l *officeLook, write func()) {
	said, seen, line := w.said, w.seen, len(w.lines)
	w.said = nil
	write()
	if l.link != nil && w.seen > seen {
		w.leads(l.link, string(w.said), line)
	}
	w.sayAgain(said)
}

// drawnBy does that for something that is drawn. Where nobody sees a word of it, it is a picture, which is told if isTold is
// set or if it leads somewhere. Of one in a letter that is in no group its drawing says where.
func (w *officeText) drawnBy(l *officeLook, isTold bool, write func()) {
	w.linkedBy(l, func() {
		seen := w.seen
		write()
		leads := l.link != nil && l.link.place >= 0 && (w.styles == nil || w.group != nil)
		if !isTold && !leads || w.seen > seen {
			return
		}
		alt := w.r.name(l.alt, maxAlt)
		switch way := l.within().way; {
		case way != "":
			w.conceal(way, alt)
		case alt == "":
			w.mark("picture")
		default:
			w.mark("picture: " + alt)
		}
	})
}

// sayAgain puts what was said before a link in front of what was said since, which is a part
// of the words of a link around it too.
func (w *officeText) sayAgain(before []byte) {
	all := slices.Concat(before, w.said)
	w.said = all[:min(len(all), maxLine)]
}

// linkIn is where a field leads that is a link, or nil.
func (w *officeText) linkIn(code string) *link {
	name, rest, _ := strings.Cut(strings.TrimSpace(code), " ")
	address, ok := strings.CutPrefix(strings.TrimSpace(rest), `"`)
	if !ok || !strings.EqualFold(name, "HYPERLINK") {
		return nil
	}
	address, _, _ = strings.Cut(address, `"`)
	return w.r.linkTo(targetOf(origin{}, address))
}

// field goes on in the field that began last.
func (w *officeText) field(turn string) {
	n := len(w.fields) - 1
	switch {
	case turn == "begin" && n < maxOfficeDepth:
		w.fields = append(w.fields, wordField{})
	case n < 0:
	case turn == "separate" && w.fields[n].link == nil: // from here on stands what came of it
		f := &w.fields[n]
		if f.link = w.linkIn(f.code); f.link != nil {
			f.said, f.seen, f.line, w.said = w.said, w.seen, len(w.lines), nil
		}
	case turn == "end":
		f := w.fields[n]
		w.fields = w.fields[:n]
		if f.link == nil {
			return
		}
		if w.seen > f.seen {
			w.leads(f.link, string(w.said), f.line)
		}
		w.sayAgain(f.said)
	}
}

// row writes the cells of a row, on one line where each has at most one.
func (w *officeText) row(l *officeLook) {
	w.newline()
	from, gap := len(w.lines), w.gap
	var ends []int
	w.x.each(func(e *officeTag) {
		switch w.element(e, l); e.name {
		case "w:tc", "a:tc", "w:sdt", "w:customXml":
			w.newline()
			ends = append(ends, len(w.lines))
		}
	})
	if n := len(ends); n > 0 && ends[n-1] == len(w.lines) {
		w.join(from, ends, gap)
	}
	if l.table != nil {
		l.table.hasRow = true
	}
}

// readSettings reads what a letter says of itself as a whole.
func (w *officeText) readSettings(part string) {
	w.o.read(part, func(x *officeXML) {
		x.each(func(*officeTag) {
			x.each(func(e *officeTag) {
				switch e.name {
				case "w:displayBackgroundShape":
					w.colored = isOn(e.attr("val"))
				case "w:clrSchemeMapping":
					w.o.names = map[string]string{}
					for own, names := range wordColors {
						for name := range strings.FieldsSeq(names) {
							w.o.names[name] = cmp.Or(themeNames[e.attr(own)], e.attr(own))
						}
					}
				}
			})
		})
	})
}

// wordColors are the names of colors of which a letter can say what its theme calls them, by the
// attributes that do (ECMA-376, part 1, section 17.15.1.20): those of Word, and of its drawings.
var wordColors = map[string]string{
	"bg1": "background1 bg1", "t1": "text1 tx1", "bg2": "background2 bg2", "t2": "text2 tx2",
	"accent1": "accent1", "accent2": "accent2", "accent3": "accent3", "accent4": "accent4", "accent5": "accent5", "accent6": "accent6",
	"hyperlink": "hyperlink hlink", "followedHyperlink": "followedHyperlink folHlink",
}

// wordStyle is a look that a letter has a name for.
type wordStyle struct {
	kind string      // what it is for: a paragraph, letters, which it calls a character, a table or a numbering
	base string      // the style that it is based on, or nothing
	own  officeLook  // what is other in it than in that one,
	look *officeLook // and all of it
}

// style is the look of a kind that a letter names. A paragraph that names none, or one that is not there,
// has the usual one (section 17.7.4.17 of the format, and GetCurrentParaStyleName in LibreOffice's
// DomainMapper_Impl.cxx). A table then has none at all (section 17.4.62).
func (w *officeText) style(kind, name string) officeLook {
	for _, name := range []string{name, ""} {
		if s := w.styles[name]; s != nil && s.kind == kind {
			return *s.look
		}
	}
	return officeLook{}
}

// Word passes over what the styles with these names say (its notes on section 17.7.4.17 of the format).
const emptyStyles = " DefaultParagraphFont TableNormal NoList "

// readStyles reads the looks that a letter has names for, and the one that all of it has. One that
// doesn't say its kind is for paragraphs, and of two with one name the first has it, whatever their
// kinds are (section 17.7.4.17).
func (w *officeText) readStyles(part string) {
	w.o.read(part, func(x *officeXML) {
		w.x = x
		var look func(e *officeTag)
		var now *wordStyle
		look = func(e *officeTag) {
			switch {
			case e.name == "w:style" && now != nil:
				// None stands in another.
			case e.name == "w:style":
				name := e.attr("styleId")
				now = &wordStyle{kind: e.attr("type")}
				now.look = &now.own
				if !isAmong(now.kind, " character table numbering ") {
					now.kind = "paragraph"
				}
				if !isAmong(name, emptyStyles) {
					x.each(look)
				}
				if name != "" && w.styles[name] == nil {
					w.styles[name] = now
				}
				// What Word does with one that is usual for letters, and has another name than its own, no source says.
				if e.has("default") && now.kind == "paragraph" {
					w.styles[""] = now
				}
				now = nil
			case e.name == "w:basedOn" && now != nil:
				now.base = e.attr("val")
			case now != nil && now.kind == "table":
				w.x.each(func(in *officeTag) {
					if in.name != "w:shd" {
						look(in)
					} else if w.shading(in).isPaint() {
						now.fill(e.name)
					}
				})
			case e.name == "w:pPr" && now != nil && now.kind == "character":
				// Words have nothing of a paragraph (section 17.7.9).
			case e.name == "w:rPr" || e.name == "w:pPr":
				l := &w.first
				if now != nil {
					l = &now.own
				}
				w.wordLook(e, l, notInStyles)
			default:
				x.each(look)
			}
		}
		x.each(look)
	})
	for _, s := range w.styles { // so that no paragraph has to go through what its style is based on
		look := s.own
		for on, n := s, 0; on.base != "" && n < maxOfficeStyles && w.r.seek(on.base); n++ {
			if on = w.styles[on.base]; on == nil || on.kind != s.kind {
				break
			}
			if on.own != (officeLook{}) {
				look = on.own.with(look)
			}
		}
		if look != s.own {
			s.look = new(look)
		}
	}
}

// fill says that the style of a table lays something behind what the properties in an element are of: its
// cells, its paragraphs or their letters. Which of them that are goes by where they stand in the table,
// so the color is not known. What lies behind the table itself shows between its cells alone.
func (s *wordStyle) fill(in string) {
	switch in {
	case "w:tcPr":
		s.own.under = &pattern
	case "w:pPr":
		s.own.behind = &pattern
	case "w:rPr":
		s.own.shade = &pattern
	}
}

// wordTable is what all that stands in a table has of it.
type wordTable struct {
	style  officeLook // what its style says of its paragraphs
	moved  answers    // what its first row says of where it stands
	hasRow bool       // whether that was read
}

// styleTable gives a table with the look l, and all that stands in it, the style with a name.
func (w *officeText) styleTable(l *officeLook, name string) {
	s := w.style("table", name)
	l.behind, l.table = s.under, &wordTable{style: officeLook{behind: s.behind, shade: s.shade}}
}

// What Word passes over in the look that the labels of a list have, in what a list says of its paragraphs,
// and in what a style or a letter as a whole says of its words and paragraphs (Microsoft's notes on
// sections 17.9.24, 17.9.22, 17.7.5.2, 17.7.5.4, 17.7.8.2 and 17.7.9.1 of the format).
const (
	notInLabels = " w:highlight w:rStyle "
	notInLists  = " w:spacing w:framePr "
	notInStyles = notInLabels + "w:cs w:rtl w:pStyle "
)

// notOfEnds is what the end of a paragraph says of itself alone, and not of the label before it. An end
// that is not shown joins two paragraphs into one, whose label stays (IsIgnoredCharFormatForNumbering in
// LibreOffice's sw/source/core/txtnode/thints.cxx has the shading).
const notOfEnds = " w:shd w:vanish "

// wordSaid is what an element with properties says of a text: the style it names, and the rest.
type wordSaid struct {
	style string
	own   officeLook
}

// wordLook reads what an element with properties says into l, but for what Word passes over there.
// What it says itself holds before what its style does, whichever of the two comes first (section
// 17.7.2 of the format).
func (w *officeText) wordLook(of *officeTag, l *officeLook, passed string) {
	said := w.wordSays(of, l, passed)
	*l = w.inStyle(*l, w.style("character", said.style)).with(said.own)
}

// wordSays is what an element with properties says, but for the style of a paragraph or a table, which
// goes into l.
func (w *officeText) wordSays(of *officeTag, l *officeLook, passed string) (said wordSaid) {
	own, properties := &said.own, wordProperties[of.name]
	w.x.each(func(e *officeTag) {
		if !slices.Contains(properties, e.name) || passed != "" && isAmong(e.name, passed) {
			return
		}
		value := e.attr("val")
		switch e.name {
		case "w:pStyle":
			*l = w.around.with(w.style("paragraph", value))
		case "w:rStyle":
			said.style = value
		case "w:rPr": // of the end of a paragraph
			w.ending = w.wordSays(e, &officeLook{}, notOfEnds)
		case "w:tblStyle":
			w.styleTable(l, value)
		case "w:vanish", "w:cs", "w:rtl", "w:shadow", "w:emboss", "w:imprint":
			own.says.say(wordSwitches[e.name], isOn(value))
		case "w:hidden": // a row
			if isOn(value) {
				own.way = SignNotShown
			}
		case "w:del":
			own.way = SignDeleted
		case "w:color":
			own.ink = cmp.Or(w.o.inked(e, "val", "themeColor"), &automatic)
		case "w:highlight":
			if c, ok := hexColor(wordHighlights()[value]); ok {
				own.marker = &c
			}
		case "w:shd":
			over := &own.behind
			if of.name == "w:rPr" {
				over = &own.shade
			}
			*over = cmp.Or(w.shading(e), *over)
		case "w:sz":
			own.size = new(e.length("val", 2, 20) / 2)
		case "w:szCs":
			own.complexSize = new(e.length("val", 2, 20) / 2)
		case "w14:textFill":
			own.fill = cmp.Or(w.wordFill(), &pattern)
		case "w14:textOutline":
			own.line = cmp.Or(w.wordFill(), own.line)
		case "w14:shadow":
			own.lights[outerShadow] = w.cast(e)
		case "w14:glow":
			own.lights[glowAround] = w.cast(e)
		case "w14:props3d":
			own.lights[otherLight] = &color{}
			if w.isBody(e) {
				own.lights[otherLight] = &pattern
			}
		case "w:w": // how wide its letters are. Word takes nothing below 1 percent (its notes on section 17.18.95)
			share := e.share("val", 100, 1)
			own.says.say(thin, share >= 0.01 && share <= 0.1)
		case "w:spacing":
			// Lines of an exact height cut off what is higher. One below 0 is exact where it isn't said to be,
			// and the reverse (testTdf125469_singleSpacing in LibreOffice's ooxmlexport21.cxx). One without a
			// rule is not exact, whatever its style says (section 17.3.1.33 of the format). LibreOffice takes
			// the rule of the style there (DomainMapper.cxx).
			if line := e.length("line", 20, math.NaN()); !math.IsNaN(line) {
				own.says.say(lineHeight, (e.attr("lineRule") == "exact") != (line < 0) && math.Abs(line) <= tinyPoints*20)
			}
		case "w:trHeight": // of a row, which does so too
			if e.attr("hRule") == "exact" && e.length("val", 20, 240) <= tinyPoints*20 {
				own.way = SignNoRoom
			}
		case "w:framePr": // a frame does so too, but Word takes a height of 0 for none (its notes on section 17.3.1.11)
			if height := e.length("h", 20, math.NaN()); !math.IsNaN(height) {
				own.says.say(frameHeight, e.attr("hRule") == "exact" && height > 0 && height <= tinyPoints*20)
			}
			fallthrough
		case "w:ind", "w:tblInd", "w:tblpPr":
			// An indent of a table in percent, or as the program likes, says nothing (section 17.4.50), and nil is none.
			if e.name == "w:tblInd" && isAmong(e.attr("type"), " auto nil pct ") {
				return
			}
			for _, side := range wordPlaces[e.name] {
				if at := e.length(side.name, 20, math.NaN()); !math.IsNaN(at) { // of two words for one the farther counts
					own.says.say(side.place, math.Abs(at) >= farAway || own.says.is(side.place))
				}
			}
		case "w:numPr":
			w.x.each(func(e *officeTag) {
				switch e.name {
				case "w:numId":
					own.list = e.attr("val")
				case "w:ilvl":
					own.level = new(levelOf(e, "val"))
				}
			})
		}
	})
	return said
}

// wordProperties are the elements that are read of each that has properties. One in another is none there.
// The shading of a table is left out, since it lies between its cells alone (Microsoft's notes on section 17.4.31).
var wordProperties = map[string][]string{
	"w:pPr": strings.Fields("w:pStyle w:numPr w:framePr w:shd w:spacing w:ind w:rPr"),
	"w:rPr": strings.Fields("w:rStyle w:vanish w:cs w:rtl w:shadow w:emboss w:imprint w:color w:highlight w:shd w:sz w:szCs w:w " +
		"w14:textFill w14:textOutline w14:shadow w14:glow w14:props3d"),
	"w:tblPr": strings.Fields("w:tblStyle w:tblInd w:tblpPr"),
	"w:trPr":  strings.Fields("w:hidden w:del w:trHeight"),
	"w:tcPr":  {"w:shd"},

	"w:tblPrEx": {"w:tblInd"}, // what a row says of its table
}

// wordSwitches are the switches of Word by the elements that turn them.
var wordSwitches = map[string]uint16{"w:vanish": vanished, "w:cs": ofComplex, "w:rtl": toLeft, "w:shadow": shadowed, "w:emboss": raised, "w:imprint": sunk}

// inStyle is the look l of a paragraph for letters in it that have a style of their own. What that
// turns otherwise than the letter as a whole is turned once more: of two styles that both turn a switch
// on, the second turns it off (section 17.7.3 of the format, and Microsoft's notes on it).
func (w *officeText) inStyle(l, style officeLook) officeLook {
	next, turned := l.with(style), style.says.given&(vanished|shadowed|raised|sunk)
	isOther := (style.says.yes ^ w.first.says.yes) & turned
	next.says.yes = next.says.yes&^turned | (l.says.yes&turned ^ isOther)
	return next
}

// wordPatterns are the kinds of shadings that have two colors (section 17.18.78 of the format).
const wordPatterns = " horzStripe vertStripe reverseDiagStripe diagStripe horzCross diagCross thinHorzStripe thinVertStripe thinReverseDiagStripe " +
	"thinDiagStripe thinHorzCross thinDiagCross pct5 pct10 pct12 pct15 pct20 pct25 pct30 pct35 pct37 pct40 pct45 pct50 pct55 pct60 pct62 pct65 " +
	"pct70 pct75 pct80 pct85 pct87 pct90 pct95 "

// shading is what a shading of Word lays behind a text: a color, or a clear one where it takes away
// what a style laid there. It is nil for the one that Word passes over, with its colors (Microsoft's
// notes on section 17.18.78). A pattern has two, black on white where it leaves them to the program,
// and is known where nobody can tell them apart. One that says no kind, or none that there is, has its
// fill alone, as in LibreOffice (CellColorHandler.cxx).
func (w *officeText) shading(e *officeTag) *color {
	fill, ink, kind := w.o.inked(e, "fill", "themeFill"), cmp.Or(w.o.inked(e, "color", "themeColor"), &black), e.attr("val")
	isPattern := isAmong(kind, wordPatterns)
	switch {
	case kind == "nil":
		return nil
	case kind == "solid", isPattern && !ink.isSeenOn(*cmp.Or(fill, &white)):
		return ink
	case isPattern:
		return &pattern
	}
	return cmp.Or(fill, &color{})
}

// wordFill is what the element begun last fills letters or the line around them with, or nil
// where it doesn't say it.
func (w *officeText) wordFill() (fill *color) {
	w.x.each(func(e *officeTag) {
		switch e.name {
		case "w14:solidFill":
			fill = w.filled()
		case "w14:gradFill":
			fill = &pattern
		case "w14:noFill":
			fill = &color{}
		}
	})
	return fill
}

// wordHighlights are the colors that Word can lay behind a text, by their names in a file (ECMA-376,
// part 1, section 17.18.40), some of which are others in CSS. LibreOffice shows them as Word does
// (writerfilter/source/dmapper/DomainMapper.cxx).
var wordHighlights = colorTable("black 000000 blue 0000ff cyan 00ffff darkBlue 000080 darkCyan 008080 darkGray 808080 darkGreen 008000 " +
	"darkMagenta 800080 darkRed 800000 darkYellow 808000 green 00ff00 lightGray c0c0c0 magenta ff00ff red ff0000 white ffffff yellow ffff00")

// wordPlaces are the attributes that move a paragraph, a frame or a table. Those in characters say
// hundredths of one, which are wider than a twentieth of a point, and none of the others takes them back
// (Microsoft's notes on section 17.3.1.12).
var wordPlaces = map[string][]struct {
	name  string
	place uint16
}{
	"w:ind": {{"left", leftSide}, {"start", leftSide}, {"firstLine", firstLine}, {"hanging", firstLine},
		{"leftChars", leftLetters}, {"startChars", leftLetters}, {"firstLineChars", firstLetters}, {"hangingChars", firstLetters}},
	"w:framePr": {{"x", frameSide}, {"y", frameTop}}, "w:tblInd": {{"w", leftSide}}, "w:tblpPr": {{"tblpX", frameSide}, {"tblpY", frameTop}},
}

// drawnParagraph reads what is said of a paragraph in a drawing into l.
func (w *officeText) drawnParagraph(e *officeTag, l *officeLook) {
	if level := levelOf(e, "lvl"); level > 0 && w.drawn != nil {
		*l = w.around.with(w.slide.look(w.drawn, level))
	}
	w.x.each(func(e *officeTag) {
		switch e.name {
		case "a:buChar", "a:buAutoNum":
			w.item = "- "
		case "a:defRPr":
			w.drawnLook(e, l)
		}
	})
}

// drawnLook reads what is said of the look of a text in a drawing into l.
func (w *officeText) drawnLook(e *officeTag, l *officeLook) {
	if e.attr("sz") != "" {
		l.size = new(e.number("sz", 1800) / 100)
	}
	w.x.each(func(e *officeTag) {
		switch e.name {
		case "a:ln":
			w.x.each(func(e *officeTag) { l.line = cmp.Or(w.fillOf(e), l.line) })
		case "a:solidFill":
			l.ink = w.filled()
		case "a:noFill", "a:grpFill": // which Office takes for none in a text
			l.ink = &color{}
		case "a:gradFill", "a:blipFill", "a:pattFill":
			l.ink = &pattern
		case "a:effectLst", "a:effectDag":
			l.lights = w.effects()
		case "a:highlight":
			l.shade = w.filled()
		case "a:hlinkClick":
			l.link = w.r.linkOf(w.uses, e.used())
			l.ink = w.linkInk(l.ink)
		case "a:hlinkMouseOver": // which no source says the color of
			l.ink = &pattern
		}
	})
}

// effects are the lights in the element begun last, which has all that there are: what was said
// before it does not count.
func (w *officeText) effects() lights {
	none := &color{}
	l := lights{none, none, none, none}
	w.x.each(func(e *officeTag) {
		switch e.name {
		case "a:blur", "a:reflection", "a:softEdge": // which have no color but that of the letters
		case "a:outerShdw":
			l[outerShadow] = w.cast(e)
		case "a:innerShdw":
			l[innerShadow] = w.cast(e)
		case "a:glow":
			l[glowAround] = w.cast(e)
		default:
			l[otherLight] = w.filled()
		}
	})
	return l
}

// leastEdge is the least that gives letters an edge, in the units of a drawing: half a point. Of
// 2,700 shadows in public presentations each reaches a whole one or more.
const leastEdge = 12_700 / 2

// cast is the color of a shadow or a glow, or a clear one where nobody sees it: where it lies right
// behind what has it, or has no size, as the one that Word writes for none.
func (w *officeText) cast(e *officeTag) *color {
	const degree = 60_000
	wide, high := e.share("sx", 100_000, 1), e.share("sy", 100_000, 1)
	isLarger := math.Abs(wide-1) > 0.05 || math.Abs(high-1) > 0.05 // which is half a point of a letter of ten
	isSlanted := math.Abs(e.number("kx", 0)) >= degree || math.Abs(e.number("ky", 0)) >= degree
	isBeside := max(e.number("dist", 0), e.number("blurRad", 0), e.number("rad", 0)) >= leastEdge
	if wide == 0 || high == 0 || !isLarger && !isSlanted && !isBeside {
		return &color{}
	}
	return w.filled()
}

// isBody is whether an element makes bodies of letters, whose sides have a shade of their own. One
// that is flat and of a dull stuff changes nothing.
func (w *officeText) isBody(e *officeTag) bool {
	is := max(e.number("extrusionH", 0), e.number("contourW", 0)) >= leastEdge || !isAmong(cmp.Or(e.attr("prstMaterial"), "none"), " none flat matte warmMatte ")
	w.x.each(func(e *officeTag) {
		const usual = 76_200
		is = is || strings.Contains(e.name, ":bevel") && min(e.number("w", usual), e.number("h", usual)) >= leastEdge
	})
	return is
}

// linkInk is what the link begun last is written in: the theme's color for links, whichever its
// letters have themselves, unless it says that it keeps that one.
func (w *officeText) linkInk(own *color) *color {
	ink := w.slide.named(w.o.themed("hlink"))
	var look func(e *officeTag)
	look = func(e *officeTag) {
		if e.name == "hlinkClr" && e.attr("val") == "tx" {
			ink = own
		}
		w.x.each(look)
	}
	w.x.each(look)
	return ink
}

// filled is the color in the element begun last.
func (w *officeText) filled() *color {
	c, by := pattern, []colorStep(nil)
	w.x.each(func(e *officeTag) { c, by = w.o.readColor(w.x, e) })
	return new(w.o.shaded(*w.slide.named(&c), by))
}

// named reads what a drawing says about one of its things.
func (w *officeText) named(e *officeTag, l *officeLook) {
	if e.has("hidden") {
		l.way = SignNotShown
	}
	l.alt = cmp.Or(e.attr("descr"), e.attr("title"))
	w.x.each(func(e *officeTag) {
		if e.name == "a:hlinkClick" {
			l.link = w.r.linkOf(w.uses, e.used())
		}
	})
}

// shapeLook is how a shape looks that is on no slide.
type shapeLook struct {
	fill *color     // what fills it, or nil where it doesn't say it,
	area filledArea // and how much of what its words stand on that is
	line *color     // what the line around it is drawn with that is thick, or nil
}

// isDrawn is whether there is anything to see of it where ground is behind it.
func (l shapeLook) isDrawn(ground *color) bool {
	return l.line.isPaint() || l.area > along && areApart(l.fill.on(ground), ground)
}

// shape reads that from the element begun last.
func (w *officeText) shape() shapeLook {
	l, place := shapeLook{area: wholeArea}, everywhere
	w.x.each(func(e *officeTag) {
		switch e.name {
		case "a:xfrm":
			place, _ = w.placed()
		case "a:prstGeom":
			l.area = w.formArea(e)
		case "a:custGeom":
			l.area = w.drawnArea(e, place)
		case "a:ln":
			l.line = w.thickLine(e)
		default:
			l.fill = cmp.Or(w.fillOf(e), l.fill)
		}
	})
	return l
}

// box writes a shape or a picture of a letter, and the words in it. Where a shape doesn't say itself what fills it, its
// style can (section 20.1.4.2.10 of the format), and else nothing does. The style can have an ink as well, for words
// that say none (section 20.1.4.1.17), but not for those on a shading (LibreOffice's WpsContext.cxx). On a locked canvas
// it stands behind the words, so there all of that is read before them.
func (w *officeText) box(e *officeTag, l *officeLook) {
	ground, around := l.ground(), l.boxInk
	look := shapeLook{area: wholeArea}
	var ofStyle, ink, picture *color // the last lies over what fills its frame
	fill := func() *color { return cmp.Or(look.fill, ofStyle, &color{}) }
	isLook := func(e *officeTag) bool { // and what e says of it is read
		switch e.name {
		case "spPr", "a:spPr":
			look = w.shape()
		case "blipFill", "a:blipFill":
			picture = w.fillOf(e)
		case "style", "a:style":
			w.x.each(func(e *officeTag) {
				switch e.name {
				case "a:fillRef":
					fill, number := w.styled(e)
					ofStyle = w.o.painted(w.o.theme, nil, fill, number)
				case "a:fontRef": // which can name a font alone
					w.x.each(func(e *officeTag) { ink = new(w.o.changed(w.o.readColor(w.x, e))) })
				}
			})
		default:
			return false
		}
		l.behind, l.boxInk = fill().under(look.area, ground), around
		if look.area >= someArea && fill().isPaint() {
			l.boxInk = nil // the program picks one by this
		}
		l.boxInk = cmp.Or(ink, l.boxInk)
		return true
	}
	isDone := e.name == "a:sp"
	if isDone {
		w.x.ahead(func(e *officeTag) { isLook(e) })
	}
	w.x.each(func(e *officeTag) {
		if isDone && isAmong(e.name, " a:spPr a:style ") || !isDone && isLook(e) {
			return
		}
		w.element(e, l)
	})
	look.fill = fill()
	w.paint(picture.isPaint() || look.isDrawn(ground), l)
}

// stacked writes one of several things that lie over each other as they stand in the file: in a group,
// or on a canvas. What is behind them all is behind each, until one was drawn that can lie behind the next.
// Whether it does takes laying them out.
func (w *officeText) stacked(e *officeTag, l *officeLook) {
	painted := w.painted
	if w.element(e, l); w.painted > painted {
		l.behind = &pattern
	}
}

// paint notes that something with the look l was drawn that can lie behind others, if there is anything of it to see.
func (w *officeText) paint(isThere bool, l *officeLook) {
	if isThere && l.way == "" {
		w.painted++
	}
}

// hasPart is whether the element e names a part that is in the file, and that a program draws.
func (w *officeText) hasPart(e *officeTag) bool {
	return slices.ContainsFunc(e.attrs, func(a xml.Attr) bool {
		one := w.uses.byID[a.Value]
		return one != nil && !one.outside && prefixOf(a.Name.Space) == "r:" && isAmong(one.kind, " chart chartEx diagramData ") &&
			w.r.seek(one.target) && w.o.parts[one.target] != nil
	})
}

// afloat takes from the look l of a drawing what it has of its line where it floats over the page and
// is only anchored to that (sections 20.4.2.3 and 20.4.2.8 of the format). How high the line is and
// where it stands says nothing of it, but for the places that it has of its paragraph: it goes with the
// frame around that until it says another place. Nor does what lies behind the line, but for the page itself.
func (w *officeText) afloat(l *officeLook, places uint16) {
	if l.way == SignNoRoom || l.way == SignOffPage {
		l.way = w.around.way
	}
	l.says = w.bare.says.without(^places)
	if areApart(l.ground(), cmp.Or(w.paper, &white)) {
		l.behind = &pattern
	}
}

// goesBy are the places of its paragraph that a drawing that floats has too, by what it says that its own
// goes by (sections 20.4.3.4 and 20.4.3.5 of the format). By the page, or a margin of it, it has none.
var goesBy = map[string]uint16{
	"character": leftSide | firstLine | leftLetters | firstLetters | frameSide,
	"column":    frameSide, "paragraph": frameTop, "line": frameTop,
}

// placeFloat reads one of the places of a drawing that floats, which has the look l. The simple one counts
// alone, by the page, where the drawing says so (sections 20.4.2.3 and 20.4.2.13 of the format, of which
// Microsoft's notes say nothing else). LibreOffice does so with a picture, but takes the others for a box
// (GraphicImport.cxx).
func (w *officeText) placeFloat(e *officeTag, l *officeLook) {
	const far = farAway * 635 // in parts of which a point has 12,700
	isFar := w.bare.says.is(goesBy[e.attr("relativeFrom")]) || max(math.Abs(e.length("x", 12_700, 0)), math.Abs(e.length("y", 12_700, 0))) >= far
	w.x.each(func(*officeTag) { isFar = isFar || math.Abs(numberOr(w.x.text(), 0)) >= far })
	if isFar {
		l.way = SignOffPage
	}
	if e.name != "positionV" {
		l.says = l.says.without(frameSide)
	}
	if e.name != "positionH" {
		l.says = l.says.without(frameTop)
	}
}

// guided writes words with a guide above them that says how they are spoken. Both have runs of their
// own, which look as those of their paragraph do where they say nothing else. The run around them
// hides them. Whether its shading lies behind them no source says, so what they stand on is not known
// where that could be told from what is there without it.
func (w *officeText) guided(l *officeLook) {
	bare := w.bare
	words := bare
	words.way = l.within().way
	if areApart(l.ground(), words.ground()) {
		words.shade = &pattern
	}
	guide := words
	w.x.each(func(e *officeTag) {
		switch e.name {
		case "w:rubyPr":
			w.x.each(func(e *officeTag) {
				if size := e.length("val", 2, 0); e.name == "w:hps" && size > 0 { // whatever its runs say (section 17.3.3.10)
					guide.guideSize = new(size / 2)
				}
			})
		case "w:rt":
			w.element(e, &guide)
		default:
			w.element(e, &words)
		}
	})
	w.bare = bare
}
