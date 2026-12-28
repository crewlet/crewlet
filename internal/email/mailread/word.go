package mailread

import (
	"cmp"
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
	styles   map[string]officeLook
	usual    officeLook // of a paragraph that names no style
	around   officeLook // what is said of the paragraph that began last from outside it
	lists    map[string]*wordList
	colored  bool // whether its pages are seen in their color, which Word shows only where it is told to
	fields   []wordField
	notes    map[string]int // the footnotes that the text named so far, by what they are counted as
	comments map[string]string

	wide, high float64 // of a slide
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
	w := &officeText{sheet: s, o: o, styles: map[string]officeLook{}, lists: map[string]*wordList{}, notes: map[string]int{}}
	page := officeLook{behind: &white}
	w.readStyles(o.uses.first("styles"), &page)
	w.readLists(o.uses.first("numbering"))
	o.read(o.uses.first("settings"), func(x *officeXML) {
		x.each(func(*officeTag) {
			x.each(func(e *officeTag) {
				w.colored = w.colored || e.name == "w:displayBackgroundShape" && isOn(e.attr("val"))
			})
		})
	})
	w.comments = o.texts(o.uses.first("comments"), "w:comment", "id")
	w.show(o.main, page)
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
	w.uses = w.o.usesOf(part)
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
		if w.show(u.target, l); u.kind == "drawing" {
			w.showUsed(u.target, l, "chart", "diagramData")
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
		w.newline()
		w.around = next
		next = next.with(w.usual)
		first := true
		w.x.each(func(e *officeTag) {
			if first && e.name != "w:pPr" { // which would say of which list it is
				w.label(&next)
			}
			first = false
			w.element(e, &next)
		})
		w.lineEnd()
		w.item = ""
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
		if code, err := strconv.ParseUint(e.attr("char"), 16, 16); err == nil {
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

	case "w:r", "a:r", "a:fld", "sp":
		w.linked(&next, false)
	case "w:hyperlink":
		next.link = w.r.linkOf(w.uses, e.used())
		w.linked(&next, false)
	case "w:fldSimple":
		next.link = w.linkIn(e.attr("instr"))
		w.linked(&next, false)
	case "inline", "anchor", "graphicFrame", "w:pict", "w:object":
		w.linked(&next, true)
	case "pic": // in a letter what is around it says what it shows
		w.linked(&next, w.styles == nil)
	case "grpSp":
		wide := w.wide
		w.x.each(func(e *officeTag) {
			if w.element(e, &next); e.name == "grpSpPr" {
				w.wide = 0 // the places in a group are not those of the slide
			}
		})
		w.wide = wide
	case "w:instrText":
		if n := len(w.fields) - 1; n >= 0 {
			w.fields[n].code = textcut.Bytes(w.fields[n].code+w.x.text(), maxLink)
		}
	case "w:fldChar":
		w.field(e.attr("fldCharType"))
	case "w:tr", "a:tr":
		w.row(&next)

	case "w:pPr", "w:rPr", "w:tcPr", "w:trPr", "w:tblPr":
		if w.wordLook(e, l); e.name == "w:pPr" {
			w.label(l)
		}
	case "w:background":
		if w.colored {
			l.behind = w.o.inked(e, "color", "themeColor")
		}
	case "a:rPr":
		w.drawnLook(e, l)
	case "a:pPr":
		w.x.each(func(e *officeTag) {
			if e.name == "a:buChar" || e.name == "a:buAutoNum" {
				w.item = "- "
			}
		})
	case "positionH", "positionV":
		w.x.each(func(e *officeTag) {
			// In 635 parts of what farAway is in.
			if n, err := strconv.ParseFloat(strings.TrimSpace(w.x.text()), 64); err == nil && math.Abs(n) >= farAway*635 {
				l.way = SignOffPage
			}
		})
	case "nvSpPr", "nvPicPr", "nvGrpSpPr", "nvGraphicFramePr":
		w.x.each(func(e *officeTag) {
			if e.name == "cNvPr" {
				w.named(e, l)
			}
		})
	case "docPr", "cNvPr":
		w.named(e, l)
	case "extent": // of a box in a letter, which cuts off what has no room in it; 12,700 of its parts are a point
		if min(e.number("cx", math.Inf(1)), e.number("cy", math.Inf(1))) <= tinyPoints*12_700 {
			l.way = SignNoRoom
		}
	case "spPr", "grpSpPr":
		w.shape(l)
	case "w:sectPr", "w:tblGrid", "w:sdtPr", "style", "a:lstStyle", "a:endParaRPr": // they have no text
	default:
		w.inside(&next)
	}
}

// noteID is what a footnote is known by, or one that stands at the end of the letter.
func noteID(e *officeTag) string {
	return strings.TrimSuffix(e.name, "Reference") + e.attr("id")
}

// linked writes what stands in an element that can be a link, and behind it where that leads.
// picture is whether it shows a picture, if it has no words.
func (w *officeText) linked(l *officeLook, picture bool) {
	said, seen, line := w.said, w.seen, len(w.lines)
	w.said = nil
	w.inside(l)
	if picture && w.seen == seen {
		alt := w.r.name(l.alt, maxAlt)
		switch {
		case l.way != "":
			w.conceal(l.way, alt)
		case alt == "":
			w.mark("picture")
		default:
			w.mark("picture: " + alt)
		}
	}
	if l.link != nil && w.seen > seen {
		w.leads(l.link, string(w.said), line)
	}
	w.sayAgain(said)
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
}

// readStyles reads the looks that a letter has names for, and puts into page the one that all
// of it has.
func (w *officeText) readStyles(part string, page *officeLook) {
	type style struct { // which says only what is other than in the one it is based on
		base string
		look officeLook
	}
	styles, usual := map[string]style{}, ""
	w.o.read(part, func(x *officeXML) {
		w.x = x
		var look func(e *officeTag)
		var now *style
		table := false
		look = func(e *officeTag) {
			switch {
			case e.name == "w:style":
				now, table = &style{}, e.attr("type") == "table"
				x.each(look)
				styles[e.named("styleId")] = *now
				if e.attr("type") == "paragraph" && e.has("default") {
					usual = e.named("styleId")
				}
				now = nil
			case e.name == "w:basedOn" && now != nil:
				now.base = e.named("val")
			case table && now != nil:
				// Which cells a table fills goes by where they stand in it, so what is behind
				// them is not known.
				if e.name == "w:shd" {
					now.look.behind = &pattern
				}
				x.each(look)
			case (e.name == "w:rPr" || e.name == "w:pPr") && now != nil:
				w.wordLook(e, &now.look)
			case e.name == "w:rPr":
				w.wordLook(e, page)
			default:
				x.each(look)
			}
		}
		x.each(look)
	})
	delete(styles, "")            // which nobody names, and is the base of those that have none
	for name, s := range styles { // so that no paragraph has to go through what its style is based on
		look := s.look
		for range maxOfficeStyles {
			if s = styles[s.base]; s.look != (officeLook{}) {
				look = s.look.with(look)
			}
		}
		w.styles[name] = look
	}
	w.usual = w.styles[usual]
}

// wordLook reads what an element with properties says into l.
func (w *officeText) wordLook(of *officeTag, l *officeLook) {
	w.x.each(func(e *officeTag) {
		value := e.attr("val")
		switch e.name {
		case "w:pStyle":
			*l = w.around.with(w.styles[e.named("val")])
		case "w:rStyle":
			*l = l.with(w.styles[e.named("val")])
		case "w:tblStyle":
			*l = l.with(officeLook{behind: w.styles[e.named("val")].behind})
		case "w:vanish":
			l.hidden = new(isOn(value))
		case "w:hidden": // a row
			if isOn(value) {
				l.way = SignNotShown
			}
		case "w:del": // a row, or otherwise only the end of a paragraph
			if of.name == "w:trPr" {
				l.way = SignDeleted
			}
		case "w:color":
			l.ink = w.o.inked(e, "val", "themeColor")
		case "w:highlight":
			if c, ok := hexColor(namedColors()[strings.ToLower(value)]); ok {
				l.behind = &c
			}
		case "w:shd":
			switch fill := e.attr("fill"); {
			case value == "solid":
				l.behind = w.o.inked(e, "color", "themeColor")
			case value != "clear" && value != "nil":
				l.behind = &pattern
			case fill != "auto" && fill != "" || e.attr("themeFill") != "":
				l.behind = w.o.inked(e, "fill", "themeFill")
			}
		case "w:sz":
			l.size = new(e.number("val", 20) / 2)
		case "w:szCs":
			l.complexSize = new(e.number("val", 20) / 2)
		case "w:cs", "w:rtl":
			l.complex = new(isOn(value))
		case "w14:textFill":
			l.fill = &pattern
			w.x.each(func(e *officeTag) {
				switch e.name {
				case "w14:solidFill":
					l.fill = w.filled()
				case "w14:noFill":
					l.fill = &color{}
				}
			})
		case "w:w": // how wide its letters are, in hundredths
			if e.number("val", 100) <= 10 {
				l.size = new(0.0)
			}
		case "w:spacing", "w:trHeight": // lines and rows, which cut off what is higher where theirs is exact
			if e.attr("lineRule")+e.attr("hRule") == "exact" && e.number("line", e.number("val", 240)) <= tinyPoints*20 {
				l.way = SignNoRoom
			}
		case "w:ind", "w:framePr", "w:tblInd", "w:tblpPr":
			for _, side := range strings.Fields(wordPlaces[e.name]) {
				if math.Abs(e.number(side, 0)) >= farAway {
					l.way = SignOffPage
				}
			}
		case "w:numPr":
			w.x.each(func(e *officeTag) {
				switch e.name {
				case "w:numId":
					l.list = e.named("val")
				case "w:ilvl":
					l.level = new(levelOf(e, "val"))
				}
			})
		}
	})
}

// wordPlaces are the attributes that move a paragraph, a frame or a table.
var wordPlaces = map[string]string{"w:ind": "left start firstLine hanging", "w:framePr": "x y", "w:tblInd": "w", "w:tblpPr": "tblpX tblpY"}

// drawnLook reads what is said of the look of a text in a drawing into l.
func (w *officeText) drawnLook(e *officeTag, l *officeLook) {
	if e.attr("sz") != "" {
		l.size = new(e.number("sz", 1800) / 100)
	}
	w.x.each(func(e *officeTag) {
		switch e.name {
		case "a:solidFill":
			l.ink = w.filled()
		case "a:noFill":
			l.ink = &color{}
		case "a:gradFill", "a:blipFill", "a:pattFill":
			l.ink = &pattern
		case "a:highlight":
			l.behind = w.filled()
		case "a:hlinkClick":
			l.link = w.r.linkOf(w.uses, e.used())
		}
	})
}

// filled is the color in the element begun last.
func (w *officeText) filled() *color {
	c := pattern
	w.x.each(func(e *officeTag) {
		switch e.name {
		case "a:srgbClr", "a:sysClr", "w14:srgbClr":
			if own, ok := hexColor(cmp.Or(e.attr("lastClr"), e.attr("val"))); ok {
				c = own
			}
		case "a:schemeClr", "w14:schemeClr":
			c = *w.o.themed(e.attr("val"))
		}
		w.x.each(func(e *officeTag) {
			switch e.name {
			case "a:alpha":
				c.a = e.number("val", 100_000) / 100_000
			case "w14:alpha": // how much is seen of what is behind it: a shadow has 60,000 here and 40,000 there
				c.a = 1 - e.number("val", 0)/100_000
			default: // lighter, darker, and more like that
				c.any = true
			}
		})
	})
	return &c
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

// shape reads what a shape fills itself with, and where on a slide it stands. One that does not
// say what it is filled with has that from elsewhere.
func (w *officeText) shape(l *officeLook) {
	was := l.behind
	l.behind = &pattern
	w.x.each(func(e *officeTag) {
		switch e.name {
		case "a:solidFill":
			l.behind = w.filled()
		case "a:noFill":
			l.behind = was
		case "a:xfrm":
			var x, y, wide, high float64
			w.x.each(func(e *officeTag) {
				switch e.name {
				case "a:off":
					x, y = e.number("x", 0), e.number("y", 0)
				case "a:ext":
					wide, high = e.number("cx", 0), e.number("cy", 0)
				}
			})
			if w.wide > 0 && (x >= w.wide || y >= w.high || wide > 0 && x+wide <= 0 || high > 0 && y+high <= 0) {
				l.way = SignOffPage
			}
		}
	})
}
