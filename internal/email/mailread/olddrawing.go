package mailread

import (
	"cmp"
	"math"
	"strconv"
	"strings"
)

// oldLook is how a drawing in the form of before 2010 looks (VML, in part 4 of ECMA-376). What it doesn't say
// itself it has from the form that it names, one by one, and else from the format.
type oldLook struct {
	isForm            bool    // whether it is a form for others
	number            int     // of its form, or -1 where nobody says it
	own, path         oldArea // those of an outline that is drawn point by point: its own, and whoever's it is
	area              oldArea // how much of what its words stand on is its fill
	filled, mayFill   bool    // whether it is filled, and whether its outline lets it be
	lined, mayLine    bool    // the same of the line around it,
	written, mayWrite bool    // and of words that it shows itself, as WordArt does
	shadowed          bool    // whether these have a shadow,
	beside, turned    bool    // and whether that lies beside them, or is larger or slanted
	isBody, isDeep    bool    // and whether they are a body, of which one sees other sides as well
	paints            [oldPaints]oldPaint
	kind              string // of its fill, where that is not one color
	between           *color // what a run of colors goes through between its ends, where it says more of that
	picture           bool   // whether its fill names a picture that is in the file,
	covered           bool   // and whether it shows one itself, which then lies behind its words

	// These no other drawing has from it:
	words string // that it shows itself
	title string // of its picture
}

// plainOld is how one looks that says nothing.
var plainOld = oldLook{number: -1, filled: true, mayFill: true, lined: true, mayLine: true, beside: true, isDeep: true, paints: [oldPaints]oldPaint{
	oldFill: {own: white, covers: 1}, oldFill2: {own: white, covers: 1}, oldLine: {own: black, covers: 1},
	oldLine2: {own: white, covers: 1}, oldShadow: {own: color{r: 0.5, g: 0.5, b: 0.5, a: 1}, covers: 1},
}}

// oldArea is how much of what the words in such a drawing stand on is its fill. It is nothing where nobody
// says what outline it has.
type oldArea uint8

const (
	noArea   oldArea = iota + 1 // nothing, as of a line or a group
	along                       // nothing either, since WordArt writes along that line
	someArea                    // nobody knows how much
	wholeArea
)

// oldOutlines are those that the elements have by their names, whatever they say of it.
var oldOutlines = map[string]oldArea{"v:rect": wholeArea, "v:roundrect": wholeArea, "v:oval": wholeArea, "v:background": wholeArea,
	"v:line": noArea, "v:image": noArea, "v:arc": someArea, "v:curve": someArea, "v:polyline": someArea}

// oldHollow are the forms of [hollowForms] by their numbers of before 2010 ([MS-ODRAW], section 2.4.24).
const oldHollow = " 19 23 57 90 91 95 99 101 102 103 104 105 125 "

// areaOf is that of the form with a number there. The frame of a picture is none that LibreOffice fills, and some
// numbers are no form, or one that only a path gives its outline.
func areaOf(n int) oldArea {
	switch {
	case n >= 24 && n <= 31, n >= 136 && n <= 175:
		return along
	case n == 20, n >= 32 && n <= 40, n == 75:
		return noArea
	case n < 1, n == 14, n == 100, n == 129, n == 201, n > 202:
		return 0
	case isAmong(strconv.Itoa(n), oldHollow):
		return someArea
	}
	return wholeArea
}

// isYes is whether a word switches something on. Any other one than these two switches it off, as in LibreOffice
// (decodeBool in oox/source/vml/vmlformatting.cxx).
func isYes(word string) bool { return word == "t" || word == "true" }

// read reads what an element says, which is the drawing itself, or one with the name in, and a blank behind it, that
// stands in it.
func (l *oldLook) read(r *reader, in string, e *officeTag) {
	for _, a := range e.attrs {
		name, isOn := in+prefixOf(a.Name.Space)+a.Name.Local, isYes(a.Value)
		switch name {
		case "o:spt": // which its form says first, as in LibreOffice (ShapeTypeModel::assignUsed in vmlshape.cxx)
			if l.number < 0 {
				l.formed(a.Value)
			}
		case "filled", "v:fill on":
			l.filled = isOn
		case "v:path fillok":
			l.mayFill = isOn
		case "v:fill type":
			l.kind = a.Value
		case "v:fill colors":
			l.between = oldRun(r, a.Value)
		case "stroked", "v:stroke on":
			l.lined = isOn
		case "v:path strokeok":
			l.mayLine = isOn
		case "v:textpath on":
			l.written = isOn
		case "v:path textpathok":
			l.mayWrite = isOn
		case "v:textpath string":
			l.words = a.Value
		case "v:shadow on":
			l.shadowed = isOn
		case "v:shadow offset":
			l.beside = isLong(a.Value)
		case "v:shadow matrix":
			l.turned = isTurned(a.Value)
		case "o:extrusion on":
			l.isBody = isOn
		case "o:extrusion backdepth":
			l.isDeep = isLong(a.Value)
		case "v:imagedata o:title":
			l.title = a.Value
		case "path", "v:path v":
			if a.Value != "" {
				l.path = someArea
				if !l.isForm {
					l.own = someArea
				}
			}
		default:
			if which := oldAttributes[name]; which > 0 {
				l.say(which, a.Value)
			} else if which := oldCovers[name]; which > 0 {
				l.paints[which].covers = max(0, min(fractionOf(a.Value, 1), 1))
			}
		}
	}
}

// formed gives it the form with a number, which for some is WordArt.
func (l *oldLook) formed(number string) {
	l.number = max(0, int(numberOr(number, 0)))
	l.written = areaOf(l.number) == along
	l.mayWrite = l.written
}

// isLong is whether one of some lengths is enough to give letters an edge ([leastEdge]). A pixel is nearly a point,
// and so is a hundredth of a word.
func isLong(lengths string) bool {
	for text := range strings.SplitSeq(lengths, ",") {
		if math.Abs(lengthIn(oldUnits.Replace(strings.TrimSpace(text)), 12_700, 0)) >= leastEdge {
			return true
		}
	}
	return false
}

var oldUnits = strings.NewReplacer("px", "pt", "%", "pt")

// isTurned is whether a matrix, of which the first four numbers say that, makes a shadow larger or slants it.
func isTurned(matrix string) bool {
	usual := []float64{1, 0, 0, 1}
	for i, text := range strings.SplitN(matrix, ",", 5) {
		if i < 4 && math.Abs(fractionOf(text, usual[i])-usual[i]) > 0.05 {
			return true
		}
	}
	return false
}

// fill is what fills the drawing where it lies on behind, or a clear color where nothing does. What a picture shows
// is not known, and neither is a run of colors, but for one that looks the same from end to end.
func (l *oldLook) fill(behind *color) *color {
	if !l.filled || !l.mayFill {
		return &color{}
	}
	first := l.paint(oldFill)
	switch l.kind {
	case "tile", "pattern", "frame": // which are one color without a picture (Microsoft's notes on section 19.1.2.5)
		if l.picture {
			return &pattern
		}
	case "gradient", "gradientRadial":
		others := []color{l.paint(oldFill2)}
		if l.between != nil {
			one, two := *l.between, *l.between
			one.a, two.a = first.a, others[0].a
			others = append(others, one, two)
		}
		for _, c := range others {
			if c.on(behind).isSeenOn(*first.on(behind)) {
				return &pattern
			}
		}
	}
	return &first
}

// ground is what the words in the drawing stand on, where behind is what is behind it.
func (l *oldLook) ground(behind *color) *color {
	fill := l.fill(behind).on(behind)
	switch {
	case l.covered:
		return &pattern
	case l.area == wholeArea:
		return fill
	case l.area == someArea && fill.isSeenOn(*cmp.Or(behind, &pattern)):
		return &pattern
	}
	return behind
}

// oldLook is how the drawing looks that begins with e, by all that stands in it. Some of that can stand behind its
// words, so it is read before them.
func (w *officeText) oldLook(e *officeTag) oldLook {
	if e.name == "v:group" { // what fills one Office leaves out (its notes on section 19.1.2.7)
		return oldLook{area: noArea}
	}
	l, isForm := plainOld, e.name == "v:shapetype"
	if !isForm { // which takes from no other (section 19.1.2.20)
		name := strings.TrimPrefix(e.attr("type"), "#")
		w.r.seek(name)
		if form, ok := w.forms[name]; ok {
			l = form
		} else if number := strings.TrimPrefix(strings.TrimPrefix(name, "_x0000_t"), "shapetype_"); number != name {
			l.formed(number) // by which Word knows it as well: it writes letters in which such a form is not there
		}
	}
	l.isForm = isForm
	l.read(w.r, "", e)
	if said, isThere := e.said("", "fill"); isThere && e.name == "v:background" {
		l.filled = isYes(said) // for that is the name of filled there, as Office has it (its notes on section 19.1.2.2)
	}
	w.x.ahead(func(e *officeTag) {
		l.read(w.r, e.name+" ", e)
		isHere := w.o.parts[w.uses.part(e.used())] != nil
		l.picture = l.picture || isHere && e.name == "v:fill"
		l.covered = l.covered || isHere && e.name == "v:imagedata"
	})
	l.area = cmp.Or(oldOutlines[e.name], l.own, areaOf(l.number), l.path) // the path of a form counts where its number gives it no outline
	return l
}

// oldShape writes what stands in a drawing in the form of before 2010.
func (w *officeText) oldShape(e *officeTag, l *officeLook) {
	w.r.spend(6 * workKept)                    // for its look, whether a form keeps that or not
	inGroup := l.behind != nil                 // and so it stands where that does
	var position, side, top, visibility string // of which the last that it says counts (Microsoft's notes on section 19.1.2.1)
	for said := range strings.SplitSeq(e.attr("style"), ";") {
		name, value, _ := strings.Cut(said, ":")
		switch name, value = strings.TrimSpace(name), strings.TrimSpace(value); {
		case value == "":
		case name == "position":
			position = value
		case name == "mso-position-horizontal-relative":
			side = value
		case name == "mso-position-vertical-relative":
			top = value
		case name == "visibility":
			visibility = value
		}
	}
	if position == "absolute" && !inGroup {
		w.afloat(l, oldPlaces(side, top))
	}
	look := w.oldLook(e)
	if visibility == "hidden" || look.isForm { // which is not shown itself
		l.way = SignNotShown
	}
	art := l.within() // how the words look that it shows itself, which stand on what is behind it
	l.behind = look.ground(art.under)
	if look.area >= someArea && look.fill(art.under).isPaint() {
		l.boxInk = nil // for the program picks one by this, as in a box of today
	}
	if look.isForm {
		if id := e.attr("id"); id != "" {
			if w.forms == nil {
				w.forms = map[string]oldLook{}
			}
			form := look
			form.words, form.title = "", ""
			w.forms[id] = form
		}
	} else {
		l.alt = cmp.Or(e.attr("alt"), e.attr("title"), look.title)
		if address := e.attr("href"); address != "" {
			l.link = w.r.linkTo(targetOf(origin{}, address))
		}
	}
	w.linkedBy(l, l.alt != "" || l.link != nil, func() {
		w.oldWords(&look, art)
		w.x.each(func(e *officeTag) { w.stacked(e, l) })
	})
}

// oldPlaces are the places of its paragraph that one that floats has too ([goesBy]), by the words for what it goes by at
// a side and down the page. That is a letter, the page, a margin of it, or else the text (section 19.1.2.19, and
// Microsoft's notes on it and on section 19.1.2.1).
func oldPlaces(side, top string) (places uint16) {
	const byPage = " page margin inner-margin inner-margin-area outer-margin outer-margin-area "
	switch {
	case side == "char":
		places = goesBy["character"]
	case !isAmong(side, byPage+"left-margin left-margin-area right-margin right-margin-area "):
		places = goesBy["column"]
	}
	if !isAmong(top, byPage+"top-margin top-margin-area bottom-margin bottom-margin-area ") {
		places |= goesBy["paragraph"]
	}
	return places
}

// oldWords writes the words that a drawing shows itself, as WordArt does, where l is how it is hidden and what is behind
// it. Its fill, its line and its shadow are theirs. Whether it shows them it says, and its outline (sections 19.1.2.23 and
// 19.1.2.14).
func (w *officeText) oldWords(look *oldLook, l officeLook) {
	if look.words == "" {
		return
	}
	l.ink, l.line = look.fill(l.under), &color{}
	if look.lined && look.mayLine {
		l.line = new(look.paint(oldLine))
	}
	if look.shadowed && (look.beside || look.turned) {
		l.lights[outerShadow] = new(look.paint(oldShadow))
	}
	if look.isBody && look.isDeep {
		l.lights[otherLight] = &pattern
	}
	if !look.written || !look.mayWrite {
		l.way = cmp.Or(l.way, SignNotShown)
	}
	way, spoken := l.hides(), w.spoken
	w.newline()
	for line := range strings.FieldsFuncSeq(look.words, func(c rune) bool { return c == '\n' || c == '\r' }) {
		if w.isFull() || !w.r.spend(workKept) {
			return
		}
		w.say(line, way)
		w.newline()
	}
	if w.spoken > spoken { // where one sees them they can lie behind what stands after them
		w.painted++
	}
}
