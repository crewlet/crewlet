package mailread

import (
	"errors"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// pdfLook is how what a page paints next looks (sections 8.4 and 9.3).
type pdfLook struct {
	place  matrix // from its own units to those of the page
	clip   rect   // what shows of it
	fill   color
	stroke color
	paint  [2]pdfPaint // how the numbers of a color are read, for filling and for stroking
	tile   *pdfStream  // the pattern that is filled with, where that is one of tiles
	pen    pen
	dashed bool
	cover  float64 // how much of the ink is there: of what is around it,
	filled float64 // of what is filled,
	drawn  float64 // and of what is drawn
	mixed  bool    // whether it is mixed with what is below, as a marker does, and doesn't cover it
	masked bool    // whether a mask can let show what is below

	font              *pdfFont
	size, scale, rise float64
	letter, word      float64 // the room that is added behind each letter, and behind a blank
	leading           float64
	mode              int
}

// firstPDFLook is what a page begins with.
func firstPDFLook(place matrix, clip rect) pdfLook {
	return pdfLook{place: place, clip: clip, fill: black, stroke: black, pen: pen{width: 1}, cover: 1, filled: 1, drawn: 1, scale: 1}
}

// covers is whether nothing shows of what is below a paint of which so much is there.
func (l *pdfLook) covers(ink float64) bool { return !l.mixed && !l.masked && l.cover*ink > 1-faint }

// pdfPage is what one page of a PDF shows.
type pdfPage struct {
	f       *pdfFile
	named   pdfDict // what it has names for: fonts, forms, colors
	box     rect    // what shows of it
	runs    []pdfRun
	areas   []pdfArea
	links   []pdfLink
	remarks []string     // what people wrote beside its text
	picture float64      // how much of it the largest picture takes
	hidden  int          // how many of the parts around are ones that are not shown
	forms   []*pdfStream // that stand around what is read
	missed  error        // why not all of it is read, or nil
}

// pdfRun is a piece of text in one look on a page, with a word in it at most.
type pdfRun struct {
	text     string
	from, to point // of its line
	along    point // the direction it goes in, of length 1
	size     float64
	letters  int      // how many it has,
	unknown  int      // and of how many the file does not say what they are
	other    bool     // whether it says of some that they are others than are seen
	way      SignKind // how it is hidden, or nothing
	color    color
	painted  int // how many areas were painted before it
	link     int // which link it is of, counted from 1, or 0
}

// The bounds of a page.
const (
	// maxPDFForms is how deep forms may stand in one another: pieces of a page that are
	// written once and shown in several places. Writers come to five, and Chrome goes to this.
	maxPDFForms = 40
	// maxOperands is how many values before an operator are kept, of which the last ones count.
	// The one that takes the most, a color of 32 inks and a pattern, has 33.
	maxOperands = 33
	// maxPDFWord is after how many letters a run ends that has no blank in it: a word is judged as
	// a whole, and in some writings nothing stands between two.
	maxPDFWord = 12
	// tinyPoints is how small letters are that nobody reads: tiny in points.
	tinyPoints = tiny * 0.75
)

// miss notes that something of the page is not read.
func (p *pdfPage) miss(why error) {
	if p.missed == nil || errors.Is(why, unreadLong) {
		p.missed = why
	}
}

// pdfPainter goes through what a page, or a form on it, says to paint.
type pdfPainter struct {
	p     *pdfPage
	named pdfDict // where it finds what it names, before it looks for that in the page's own
	l     pdfLook
	saved []pdfLook
	most  int   // how many of these there were at a time
	args  []any // what stands before the operator

	text, line matrix // where the next letter goes, and where its line began
	path       pdfPath
	clipping   bool   // whether the path is one that cuts what comes behind it
	marks      []bool // for each marked part around, whether it is one that is not shown
}

// run paints what data says.
func (p *pdfPage) run(data []byte, named pdfDict, l pdfLook) {
	x := &pdfPainter{p: p, named: named, l: l, text: unmoved, line: unmoved}
	lexer := p.f.r.lexer(data)
	lexer.price, lexer.listed = 4, workKept/3 // an operator takes 40 nanoseconds for a byte
	for {
		v, ok := lexer.next()
		if !ok {
			break
		}
		word, isWord := v.(pdfWord)
		if !isWord {
			if len(x.args) == maxOperands {
				x.args = slices.Delete(x.args, 0, 1)
			}
			x.args = append(x.args, v)
			continue
		}
		switch word {
		case "BI":
			x.paintInline(lexer)
		case "EI": // the end of a picture for which another was taken
			p.miss(unreadForm)
		}
		_ = x.setLook(word) || x.paintPath(word) || x.setColor(word) || x.setText(word) || x.showText(word) || x.paintNamed(word)
		x.args = x.args[:0]
	}
	for _, hidden := range x.marks {
		if hidden {
			p.hidden--
		}
	}
}

// arg is one of the values before the operator, counted from the last one, or nil.
func (x *pdfPainter) arg(i int) any {
	if i >= len(x.args) {
		return nil
	}
	return x.args[len(x.args)-1-i]
}

func (x *pdfPainter) number(i int) float64 {
	n, _ := x.arg(i).(float64)
	return n
}

func (x *pdfPainter) name(i int) pdfName {
	name, _ := x.arg(i).(pdfName)
	return name
}

// point is the place that two numbers before the operator say, the first of them counted from the
// last one.
func (x *pdfPainter) point(i int) point { return x.l.place.apply(x.number(i), x.number(i-1)) }

// matrix is the last six numbers before the operator.
func (x *pdfPainter) matrix() matrix {
	return matrix{x.number(5), x.number(4), x.number(3), x.number(2), x.number(1), x.number(0)}
}

// find is what the page has a name for. A form has names of its own, and Chrome looks for one that
// it lacks among those of the page.
func (x *pdfPainter) find(kind, name pdfName) any {
	if v := x.p.f.dict(x.named[kind])[name]; v != nil {
		return v
	}
	return x.p.f.dict(x.p.named[kind])[name]
}

// setLook does what an operator says about the look as a whole, if it is one that does.
func (x *pdfPainter) setLook(word pdfWord) bool {
	l := &x.l
	switch word {
	case "q":
		if x.saved = append(x.saved, *l); len(x.saved) > x.most {
			x.most = len(x.saved)
			x.p.f.r.spend(10 * workKept) // files go some twenty deep
		}
	case "Q":
		if n := len(x.saved) - 1; n >= 0 {
			x.l, x.saved = x.saved[n], x.saved[:n]
		}
	case "cm":
		l.place = x.matrix().then(l.place)
	case "w":
		l.pen.width = x.number(0)
	case "J":
		l.pen.long = x.number(0) != 0
	case "d":
		dashes, _ := x.arg(1).([]any)
		l.dashed = len(dashes) > 0
	case "gs":
		x.useSettings(x.p.f.dict(x.find("ExtGState", x.name(0))))
	default:
		return false
	}
	return true
}

// useSettings reads a set of settings that a page has a name for (section 8.4.5).
func (x *pdfPainter) useSettings(set pdfDict) {
	f, l := x.p.f, &x.l
	if n, ok := f.get(set["ca"]).(float64); ok {
		l.filled = n
	}
	if n, ok := f.get(set["CA"]).(float64); ok {
		l.drawn = n
	}
	if n, ok := f.get(set["LW"]).(float64); ok {
		l.pen.width = n
	}
	if v := f.get(set["BM"]); v != nil {
		if list := f.list(v); len(list) > 0 { // the first that a viewer knows
			v = list[0]
		}
		l.mixed = v != pdfName("Normal") && v != pdfName("Compatible")
	}
	if v := f.get(set["SMask"]); v != nil {
		l.masked = v != pdfName("None")
	}
	if list, _ := f.get(set["Font"]).([]any); len(list) == 2 {
		l.font, l.size = f.fontNamed(list[0]), f.number(list[1])
	}
}

// paintPath does what an operator says about a path.
func (x *pdfPainter) paintPath(word pdfWord) bool {
	l, path := &x.l, &x.path
	switch word {
	case "m":
		x.p.f.r.spend(workKept)
		path.begin(x.point(1))
	case "l":
		path.to(x.point(1))
	case "c":
		path.curve(x.point(5), x.point(3), x.point(1))
	case "v":
		path.curve(path.end(), x.point(3), x.point(1))
	case "y":
		path.curve(x.point(3), x.point(1), x.point(1))
	case "re":
		x.p.f.r.spend(workKept)
		left, low := x.number(3), x.number(2)
		*path = append(*path, pathAround(rect{left, low, left + x.number(1), low + x.number(0)}, l.place)...)
	case "h":
		path.close()
	case "W", "W*":
		x.clipping = len(*path) > 0
	case "f", "F", "f*", "B", "B*", "b", "b*", "s", "S", "n":
		if word == "b" || word == "b*" || word == "s" {
			path.close()
		}
		if word != "s" && word != "S" && word != "n" {
			x.p.fill(*path, strings.HasSuffix(string(word), "*"), l)
		}
		if word[0] != 'f' && word != "F" && word != "n" {
			x.p.draw(*path, l)
		}
		if x.clipping {
			l.clip = l.clip.and(path.around())
		}
		x.clipping, x.path = false, nil
	case "sh":
		x.p.shade(x.p.f.dict(x.find("Shading", x.name(0))), l)
	default:
		return false
	}
	return true
}

// setColor does what an operator says about colors.
func (x *pdfPainter) setColor(word pdfWord) bool {
	l := &x.l
	switch word {
	case "g", "rg", "k", "G", "RG", "K":
		by := paintBy(word)
		first := len(x.args) - by.parts
		switch {
		case first < 0 || first > 0 && by.parts > 1: // which Chrome passes over
		case word[0] >= 'a':
			l.tile, l.paint[0], l.fill = nil, by, by.color(x.args[first:])
		default:
			l.paint[1], l.stroke = by, by.color(x.args[first:])
		}
	case "cs":
		l.tile, l.paint[0] = nil, x.space(x.name(0))
		l.fill = l.paint[0].first()
	case "CS":
		l.paint[1] = x.space(x.name(0))
		l.stroke = l.paint[1].first()
	case "sc", "scn":
		l.tile = nil
		if s := x.p.f.stream(x.find("Pattern", x.name(0))); s != nil && x.p.f.number(s.dict["PatternType"]) == 1 {
			l.tile = s
		}
		l.fill = l.paint[0].color(x.args)
	case "SC", "SCN":
		l.stroke = l.paint[1].color(x.args)
	default:
		return false
	}
	return true
}

// space is how the numbers of a color are read in a space with this name.
func (x *pdfPainter) space(name pdfName) pdfPaint {
	if p := x.p.f.paintOf(name, 0); p.parts > 0 { // PDF's own names go before those of a page
		return p
	}
	return x.p.f.paintOf(x.find("ColorSpace", name), 0)
}

// setText does what an operator says about the look and the place of text.
func (x *pdfPainter) setText(word pdfWord) bool {
	l := &x.l
	switch word {
	case "BT":
		x.text, x.line = unmoved, unmoved
	case "Tf":
		l.font, l.size = x.p.f.fontNamed(x.find("Font", x.name(1))), x.number(0)
	case "Tc":
		l.letter = x.number(0)
	case "Tw":
		l.word = x.number(0)
	case "Tz":
		l.scale = x.number(0) / 100
	case "TL":
		l.leading = x.number(0)
	case "Ts":
		l.rise = x.number(0)
	case "Tr":
		l.mode = int(min(max(x.number(0), 0), 7))
	case "Td":
		x.newLine(x.number(1), x.number(0))
	case "TD":
		l.leading = -x.number(0)
		x.newLine(x.number(1), x.number(0))
	case "Tm":
		x.line = x.matrix()
		x.text = x.line
	case "T*":
		x.newLine(0, -l.leading)
	default:
		return false
	}
	return true
}

// newLine begins a line at a distance from where the last one began.
func (x *pdfPainter) newLine(right, up float64) {
	x.line = matrix{1, 0, 0, 1, right, up}.then(x.line)
	x.text = x.line
}

// showText does what an operator says to write.
func (x *pdfPainter) showText(word pdfWord) bool {
	switch word {
	case `"`:
		x.l.word, x.l.letter = x.number(2), x.number(1)
		x.newLine(0, -x.l.leading)
	case "'":
		x.newLine(0, -x.l.leading)
	case "Tj", "TJ":
	default:
		return false
	}
	parts, ok := x.arg(0).([]any)
	if !ok {
		parts = []any{x.arg(0)}
	}
	for _, v := range parts {
		switch v := v.(type) {
		case pdfString:
			x.show(v)
		case float64: // by how many thousandths of a letter the next one goes back
			x.forward(-v / 1000 * x.l.size)
		}
	}
	return true
}

// paintNamed does what an operator says about what has a name: a picture, a form, or a part
// of the page that may be one that is switched off.
func (x *pdfPainter) paintNamed(word pdfWord) bool {
	p, f := x.p, x.p.f
	switch word {
	case "Do":
		if s := f.stream(x.find("XObject", x.name(0))); s != nil {
			p.paintObject(s, x.named, x.l)
		}
	case "BMC", "BDC":
		hidden := x.name(1) == "OC" && f.isOff(x.find("Properties", x.name(0)))
		if x.marks = append(x.marks, hidden); hidden {
			p.hidden++
		}
	case "EMC":
		if n := len(x.marks) - 1; n >= 0 {
			if x.marks[n] {
				p.hidden--
			}
			x.marks = x.marks[:n]
		}
	default:
		return false
	}
	return true
}

// paintObject paints a picture or a form.
func (p *pdfPage) paintObject(s *pdfStream, named pdfDict, l pdfLook) {
	f := p.f
	if f.isOff(s.dict["OC"]) {
		p.hidden++
		defer func() { p.hidden-- }()
	}
	switch f.name(s.dict["Subtype"]) {
	case "Image":
		stencil, _ := f.get(s.dict["ImageMask"]).(bool)
		p.paintPicture(stencil || f.get(s.dict["Mask"]) != nil || f.get(s.dict["SMask"]) != nil, &l)
	case "Form":
		p.paintForm(s, named, l)
	}
}

// paintForm paints a form.
func (p *pdfPage) paintForm(s *pdfStream, named pdfDict, l pdfLook) {
	f := p.f
	if len(p.forms) == maxPDFForms {
		if !slices.Contains(p.forms, s) { // one that shows itself ends here in Chrome as well
			p.miss(unreadForm)
		}
		return
	}
	data, err := f.unpack(s)
	if err != nil {
		p.miss(err)
	}
	if m := numbers(f.list(s.dict["Matrix"]), 6); m != nil {
		l.place = matrixOf(m).then(l.place)
	}
	if box := numbers(f.list(s.dict["BBox"]), 4); box != nil {
		l.clip = l.clip.and(rectOf(box).moved(l.place))
	}
	if own := f.dict(s.dict["Resources"]); own != nil {
		named = own
	}
	if f.dict(s.dict["Group"]) != nil { // it is mixed as a whole with what is below
		l.cover, l.filled, l.drawn = l.cover*l.filled, 1, 1
	}
	p.forms = append(p.forms, s)
	p.run(data, named, l)
	p.forms = p.forms[:len(p.forms)-1]
}

// paintPicture paints a picture, which fills the square of size 1. thin is whether what is
// below it can show.
func (p *pdfPage) paintPicture(thin bool, l *pdfLook) {
	path := pathAround(rect{0, 0, 1, 1}, l.place)
	box := path.around().and(l.clip).and(p.box)
	p.picture = max(p.picture, box.size()/p.box.size())
	p.paint(pdfArea{rect: box, path: path, color: pattern, covers: !thin && l.covers(l.filled)})
}

// paintInline paints a picture that stands in the page itself, and goes on behind it (section
// 8.9.7). Nothing says how long one is. So where another program can find its end elsewhere, the
// page counts as one that is not read whole.
func (x *pdfPainter) paintInline(l *pdfLexer) {
	var list []any
	for x.p.f.r.spend(workKept / 3) {
		v, ok := l.next()
		if !ok || v == pdfWord("ID") {
			break
		}
		list = append(list, v)
	}
	all := pdfDictOf(list)
	about := func(short, long pdfName) any {
		if v := all[short]; v != nil {
			return v
		}
		return all[long]
	}
	stencil, _ := about("IM", "ImageMask").(bool)
	x.p.paintPicture(stencil, &x.l)
	l.at = min(l.at+1, len(l.data)) // a blank
	data := l.data[l.at:]
	size, known := x.inlineLength(about, data)
	if !known {
		size = len(data)
	}
	end, only := inlineEnd(data[:size])
	if known && end < size || !known && !only {
		x.p.miss(unreadForm)
	}
	if !known {
		size = end
	}
	l.at += size
	for {
		if v, ok := l.next(); !ok || v == pdfWord("EI") {
			return
		}
	}
}

// fill paints what lies in a path.
func (p *pdfPage) fill(path pdfPath, evenOdd bool, l *pdfLook) {
	a := pdfArea{rect: path.around().and(l.clip), path: path, evenOdd: evenOdd}
	if l.tile != nil && a.isSeen(p) && p.f.hasText(l.tile, p) {
		p.miss(unreadForm)
	}
	p.paintIn(a, l, l.fill, l.filled, l.tile != nil)
}

// draw paints lines along a path. Beside those that have gaps shows what is below them.
func (p *pdfPage) draw(path pdfPath, l *pdfLook) {
	boxes := p.f.drawn(path, l.pen, l.place)
	p.paintIn(pdfArea{rect: boxes.around().and(l.clip), path: boxes}, l, l.stroke, l.drawn, l.dashed)
}

// shade paints colors that go over into one another (section 8.7.4.5). Where along a line they
// do is told by its two ends, and by whether they go on behind each. Of those that spread in
// another way it is only known that something is there.
func (p *pdfPage) shade(about pdfDict, l *pdfLook) {
	a := pdfArea{rect: l.clip, color: pattern}
	if ends := numbers(p.f.list(about["Coords"]), 4); ends != nil && p.f.number(about["ShadingType"]) == 2 {
		on := matrix{ends[2] - ends[0], ends[3] - ends[1], ends[1] - ends[3], ends[2] - ends[0], ends[0], ends[1]}
		const far = 1e6 // times the line, which even one of a thousandth of a point crosses a page with
		strip := rect{0, -far, 1, far}
		if beyond := p.f.list(about["Extend"]); len(beyond) == 2 {
			if beyond[0] == true {
				strip.left = -far
			}
			if beyond[1] == true {
				strip.right = far
			}
		}
		a.path, a.covers = pathAround(strip, on.then(l.place)), l.covers(l.filled)
	}
	p.paint(a)
}

// paintIn paints an area in an ink of which so much is there. gaps is whether not all of it is
// painted.
func (p *pdfPage) paintIn(a pdfArea, l *pdfLook, ink color, there float64, gaps bool) {
	if l.mixed || l.cover*there <= faint {
		return
	}
	if a.color = pattern; !gaps && l.covers(there) {
		a.color, a.covers = ink, true
	}
	p.paint(a)
}

// isSeen is whether an area can hide a letter. One too thin for that is a line.
func (a *pdfArea) isSeen(p *pdfPage) bool {
	return p.hidden == 0 && a.right-a.left > tinyPoints && a.high-a.low > tinyPoints
}

// paint notes an area that was painted.
func (p *pdfPage) paint(a pdfArea) {
	if !a.isSeen(p) || !p.f.r.spend(2*workKept) {
		return
	}
	for _, t := range a.path {
		a.corners += len(t.points)
	}
	p.areas = append(p.areas, a)
}

// hasText is whether the pattern of a tile has text in it, which nobody looks for in each of
// the places that it is repeated in.
func (f *pdfFile) hasText(tile *pdfStream, on *pdfPage) bool {
	has, ok := f.tiles[tile]
	if !ok {
		f.tiles[tile] = false // if it is filled with itself
		p := &pdfPage{f: f, named: on.named, box: everywhere, forms: on.forms}
		p.paintForm(tile, nil, firstPDFLook(unmoved, everywhere))
		has = len(p.runs) > 0 || p.missed != nil
		f.tiles[tile] = has
	}
	return has
}

// show writes a text where the last one ended.
func (x *pdfPainter) show(s pdfString) {
	p, l := x.p, &x.l
	if l.font == nil { // none was ever named, and no program shows that
		return
	}
	var run pdfRun
	var b strings.Builder
	end := func() {
		if run.letters > 0 {
			run.text = b.String()
			p.put(run)
		}
		b.Reset()
		run = pdfRun{}
	}
	blank := false // whether the last letter was one
	p.f.r.spend(6 * len(s))
	for len(s) > 0 && p.f.r.work >= 0 {
		letter, code, size := l.font.next(s)
		s = s[size:]
		// Where it goes: along its line as far as it is wide, and up from there as its size.
		m := x.put()
		first, _ := utf8.DecodeRuneInString(letter.text)
		if blank || run.letters >= maxPDFWord && !unicode.IsMark(first) {
			run.to = m.apply(0, 0) // this one goes on from there
			end()
		}
		blank = unicode.IsSpace(first)
		middle := m.apply(letter.width/2, 0.3)
		way, link := p.hides(middle, m, l), p.linkAt(middle)
		if run.letters == 0 || way != run.way || link != run.link || math.Abs(l.letter) > maxPDFSpaced*math.Abs(l.size) {
			end()
			run = x.newRun(m.apply(0, 0), way)
			run.link = link
			run.along, run.size = l.font.along(m), math.Hypot(m.c, m.d)
		}
		run.to = m.apply(letter.width, 0)
		if l.font.upright {
			run.to = m.apply(0, -1)
		}
		run.letters++
		if letter.text == "" {
			run.unknown++
			b.WriteRune(utf8.RuneError)
		}
		run.other = run.other || letter.other
		p.f.r.spend(4 * len(letter.text)) // for all that is done with it later
		b.WriteString(letter.text)
		room := l.letter
		if size == 1 && code == ' ' {
			room += l.word
		}
		if l.font.upright {
			x.forward(-l.size + room)
		} else {
			x.forward(letter.width*l.size + room)
		}
	}
	end()
}

// put is where the next letter goes, and how large it is.
func (x *pdfPainter) put() matrix {
	l := &x.l
	return matrix{l.size * l.scale, 0, 0, l.size, 0, l.rise}.then(x.text).then(l.place)
}

// put adds a run to those of the page.
func (p *pdfPage) put(run pdfRun) {
	if !p.f.r.spend(4 * workKept) {
		return
	}
	if p.runs = append(p.runs, run); run.other {
		p.f.r.sign(SignOtherLetters, 1, run.text)
	}
}

// newRun is a run in the look of now that begins at a place.
func (x *pdfPainter) newRun(from point, way SignKind) pdfRun {
	run := pdfRun{from: from, to: from, way: way, color: x.l.fill, painted: len(x.p.areas)}
	run.color.a *= x.l.cover * x.l.filled
	if x.l.mode%4 == 1 { // only the lines around the letters are drawn
		run.color = x.l.stroke
		run.color.a *= x.l.cover * x.l.drawn
	}
	return run
}

// forward moves the place of the next letter along the line, by units of the text.
func (x *pdfPainter) forward(by float64) {
	m := matrix{1, 0, 0, 1, by * x.l.scale, 0}
	if x.l.font != nil && x.l.font.upright {
		m.e, m.f = 0, by
	}
	x.text = m.then(x.text)
}

// along is the direction that text of a font goes in where m puts it.
func (t *pdfFont) along(m matrix) point {
	x, y := m.a, m.b
	if t.upright {
		x, y = -m.c, -m.d
	}
	if length := math.Hypot(x, y); length > 0 && !math.IsInf(length, 0) {
		return point{x / length, y / length}
	}
	return point{1, 0}
}

// hides is why nobody sees a letter whose middle is at a place, and which m puts there, or
// nothing where nothing that is known yet hides it.
func (p *pdfPage) hides(middle point, m matrix, l *pdfLook) SignKind {
	cover := l.cover
	switch l.mode {
	case 1, 5:
		cover *= l.drawn
	case 2, 6:
		cover *= max(l.filled, l.drawn)
	case 3, 7: // which paint nothing
		cover = 0
	default:
		cover *= l.filled
	}
	switch {
	case p.hidden > 0:
		return SignNotShown
	case cover <= faint:
		return SignTransparent
	case !p.box.has(middle):
		return SignOffPage
	case !l.clip.has(middle):
		return SignNoRoom
	case math.Hypot(m.a, m.b) <= tinyPoints || math.Hypot(m.c, m.d) <= tinyPoints:
		return SignTiny
	}
	return ""
}
