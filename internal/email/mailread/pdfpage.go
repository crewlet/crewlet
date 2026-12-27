package mailread

import (
	"bytes"
	"math"
	"strings"
	"unicode/utf8"
)

// matrix moves, turns and stretches: a point (x, y) goes to (ax+cy+e, bx+dy+f).
type matrix struct{ a, b, c, d, e, f float64 }

var unmoved = matrix{a: 1, d: 1}

// then is m, and what next does behind it.
func (m matrix) then(next matrix) matrix {
	return matrix{
		m.a*next.a + m.b*next.c, m.a*next.b + m.b*next.d, m.c*next.a + m.d*next.c, m.c*next.b + m.d*next.d,
		m.e*next.a + m.f*next.c + next.e, m.e*next.b + m.f*next.d + next.f,
	}
}

func (m matrix) apply(x, y float64) point { return point{m.a*x + m.c*y + m.e, m.b*x + m.d*y + m.f} }

func matrixOf(n []float64) matrix {
	if len(n) < 6 {
		return unmoved
	}
	return matrix{n[0], n[1], n[2], n[3], n[4], n[5]}
}

type point struct{ x, y float64 }

// rect is an upright rectangle.
type rect struct{ left, low, right, high float64 }

// everywhere is a rectangle that holds every other, and nowhere one that holds nothing.
var (
	everywhere = rect{math.Inf(-1), math.Inf(-1), math.Inf(1), math.Inf(1)}
	nowhere    = rect{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
)

func rectOf(n []float64) rect {
	if len(n) < 4 {
		return everywhere
	}
	return nowhere.with(point{n[0], n[1]}).with(point{n[2], n[3]})
}

func (r rect) with(p point) rect {
	return rect{min(r.left, p.x), min(r.low, p.y), max(r.right, p.x), max(r.high, p.y)}
}

func (r rect) and(o rect) rect {
	return rect{max(r.left, o.left), max(r.low, o.low), min(r.right, o.right), min(r.high, o.high)}
}

func (r rect) has(p point) bool {
	return r.left <= p.x && p.x <= r.right && r.low <= p.y && p.y <= r.high
}

func (r rect) isEmpty() bool { return r.left >= r.right || r.low >= r.high }

// size is how much of the page the rectangle takes.
func (r rect) size() float64 {
	if r.isEmpty() {
		return 0
	}
	return (r.right - r.left) * (r.high - r.low)
}

// moved is the rectangle around r as m moves it.
func (r rect) moved(m matrix) rect {
	return nowhere.with(m.apply(r.left, r.low)).with(m.apply(r.right, r.low)).
		with(m.apply(r.left, r.high)).with(m.apply(r.right, r.high))
}

// pdfLook is how what a page paints next looks (sections 8.4 and 9.3).
type pdfLook struct {
	place  matrix // from its own units to those of the page
	clip   rect   // what shows of it
	fill   color
	stroke color
	paint  [2]pdfPaint // how the numbers of a color are read, for filling and for stroking
	cover  float64     // how much of the ink is there: of what is around it,
	filled float64     // of what is filled,
	drawn  float64     // and of what is drawn
	mixed  bool        // whether it is mixed with what is below, as a marker does, and doesn't cover it

	font              *pdfFont
	size, scale, rise float64
	letter, word      float64 // the room that is added behind each letter, and behind a blank
	leading           float64
	mode              int
}

// firstPDFLook is what a page begins with.
func firstPDFLook(place matrix, clip rect) pdfLook {
	return pdfLook{place: place, clip: clip, fill: black, stroke: black, cover: 1, filled: 1, drawn: 1, scale: 1}
}

// covers is whether what is filled in this look hides what is below it.
func (l *pdfLook) covers() bool { return !l.mixed && l.cover*l.filled > 1-faint }

// pdfPage is what one page of a PDF shows.
type pdfPage struct {
	f       *pdfFile
	box     rect // what shows of it
	runs    []pdfRun
	long    bool // whether it has more of them than are read
	areas   []pdfArea
	links   []pdfLink
	remarks []string // what people wrote beside its text
	picture float64  // how much of it the largest picture takes
	hidden  int      // how many of the parts around are ones that are not shown
	deep    int      // how many forms stand around what is read
}

// pdfRun is a piece of text in one look on a page.
type pdfRun struct {
	text     string
	from, to point // of its line
	along    point // the direction it goes in, of length 1
	size     float64
	letters  int      // how many it has,
	unknown  int      // and of how many the file does not say what they are
	way      SignKind // how it is hidden, or nothing
	color    color
	painted  int // how many areas were painted before it
	link     int // which link it is of, counted from 1, or 0
}

// pdfArea is a rectangle that a page paints.
type pdfArea struct {
	rect
	color  color
	covers bool // whether nothing shows of what is below it
}

// The bounds of a page.
const (
	// maxPDFForms is how deep forms may stand in one another: pieces of a page that are
	// written once and shown in several places. Writers come to five.
	maxPDFForms = 20
	// maxPDFSaved is how many looks may be kept at a time. Some writers forget to go back.
	maxPDFSaved = 1_000
	// maxPDFRuns is how many pieces of text a page may have. A plan as large as a door whose
	// writer placed each letter by itself has some 50,000.
	maxPDFRuns = 100_000
	// maxPDFAreas is how many rectangles of a page are remembered. A table of a thousand
	// cells has as many.
	maxPDFAreas = 20_000
	// maxOperands is how many values may stand before an operator, those in lists with them.
	maxOperands = 100_000
	// tinyPoints is how small letters are that nobody reads: tiny in points.
	tinyPoints = tiny * 0.75
)

// pdfPainter goes through what a page, or a form on it, says to paint.
type pdfPainter struct {
	p     *pdfPage
	named pdfDict // where it finds what it names: fonts, forms, colors
	l     pdfLook
	saved []pdfLook
	args  []any // what stands before the operator

	text, line matrix // where the next letter goes, and where its line began
	path       pdfPath
	clipping   bool   // whether the path is one that cuts what comes behind it
	marks      []bool // for each marked part around, whether it is one that is not shown
}

// run paints what data says.
func (p *pdfPage) run(data []byte, named pdfDict, l pdfLook) {
	x := &pdfPainter{p: p, named: named, l: l, text: unmoved, line: unmoved}
	values := maxOperands
	lexer := &pdfLexer{data: data, values: &values}
	for from := 0; !p.long; {
		v, ok := lexer.next()
		if !ok || !p.f.r.spend(4*(lexer.at-from)) { // an operator takes 40 nanoseconds for a byte
			break
		}
		from = lexer.at
		word, isWord := v.(pdfWord)
		if !isWord {
			x.args = append(x.args, v)
			continue
		}
		if word == "BI" { // a picture that stands in the page itself
			lexer.passPicture()
			p.paintPicture(x.l.place, true, &x.l)
		}
		_ = x.setLook(word) || x.paintPath(word) || x.setColor(word) || x.setText(word) || x.showText(word) || x.paintNamed(word)
		x.args, values = x.args[:0], maxOperands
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

// matrix is the last six numbers before the operator.
func (x *pdfPainter) matrix() matrix {
	return matrix{x.number(5), x.number(4), x.number(3), x.number(2), x.number(1), x.number(0)}
}

// setLook does what an operator says about the look as a whole, if it is one that does.
func (x *pdfPainter) setLook(word pdfWord) bool {
	switch word {
	case "q":
		if len(x.saved) < maxPDFSaved {
			x.saved = append(x.saved, x.l)
		}
	case "Q":
		if n := len(x.saved) - 1; n >= 0 {
			x.l, x.saved = x.saved[n], x.saved[:n]
		}
	case "cm":
		x.l.place = x.matrix().then(x.l.place)
	case "gs":
		x.useSettings(x.p.f.dict(x.p.f.dict(x.named["ExtGState"])[x.name(0)]))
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
	if v := f.get(set["BM"]); v != nil {
		if list := f.list(v); len(list) > 0 { // the first that a viewer knows
			v = list[0]
		}
		l.mixed = v != pdfName("Normal") && v != pdfName("Compatible")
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
		path.begin(l.place.apply(x.number(1), x.number(0)))
	case "l":
		path.line(l.place.apply(x.number(1), x.number(0)))
	case "c", "v", "y":
		path.curve(l.place.apply(x.number(1), x.number(0)))
	case "re":
		path.box(rect{x.number(3), x.number(2), x.number(3) + x.number(1), x.number(2) + x.number(0)}, l.place)
	case "h":
	case "W", "W*":
		x.clipping = true
	case "f", "F", "f*", "B", "B*", "b", "b*":
		x.p.fill(path, l)
		x.endPath()
	case "s", "S", "n":
		x.endPath()
	case "sh": // colors that go over into one another, on all that shows
		x.p.paint(pdfArea{rect: l.clip, color: pattern})
	default:
		return false
	}
	return true
}

func (x *pdfPainter) endPath() {
	if x.clipping {
		x.l.clip = x.l.clip.and(x.path.around())
	}
	x.clipping, x.path = false, pdfPath{}
}

// setColor does what an operator says about colors.
func (x *pdfPainter) setColor(word pdfWord) bool {
	l, f := &x.l, x.p.f
	switch word {
	case "g", "rg", "k":
		l.paint[0] = paintBy(word)
		l.fill = l.paint[0].color(x.args)
	case "G", "RG", "K":
		l.paint[1] = paintBy(word)
		l.stroke = l.paint[1].color(x.args)
	case "cs":
		l.paint[0] = f.paintOf(x.name(0), x.named, 0)
		l.fill = l.paint[0].first()
	case "CS":
		l.paint[1] = f.paintOf(x.name(0), x.named, 0)
		l.stroke = l.paint[1].first()
	case "sc", "scn":
		l.fill = l.paint[0].color(x.args)
	case "SC", "SCN":
		l.stroke = l.paint[1].color(x.args)
	default:
		return false
	}
	return true
}

// setText does what an operator says about the look and the place of text.
func (x *pdfPainter) setText(word pdfWord) bool {
	l := &x.l
	switch word {
	case "BT":
		x.text, x.line = unmoved, unmoved
	case "Tf":
		l.font, l.size = x.p.f.fontNamed(x.p.f.dict(x.named["Font"])[x.name(1)]), x.number(0)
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
		if s := f.stream(f.dict(x.named["XObject"])[x.name(0)]); s != nil {
			p.paintObject(s, x.named, x.l)
		}
	case "BMC", "BDC":
		hidden := x.name(1) == "OC" && f.isOff(f.dict(x.named["Properties"])[x.name(0)])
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
		p.paintPicture(l.place, stencil || f.get(s.dict["Mask"]) != nil || f.get(s.dict["SMask"]) != nil, &l)
	case "Form":
		p.paintForm(s, named, l)
	}
}

// paintForm paints a form.
func (p *pdfPage) paintForm(s *pdfStream, named pdfDict, l pdfLook) {
	f := p.f
	if p.deep == maxPDFForms {
		return
	}
	data, err := f.unpack(s)
	if err != nil {
		return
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
	p.deep++
	p.run(data, named, l)
	p.deep--
}

// paintPicture paints a picture, which fills the square of size 1. thin is whether what is
// below it can show.
func (p *pdfPage) paintPicture(place matrix, thin bool, l *pdfLook) {
	box := rect{0, 0, 1, 1}.moved(place).and(l.clip).and(p.box)
	p.picture = max(p.picture, box.size()/p.box.size())
	p.paint(pdfArea{rect: box, color: pattern, covers: !thin && l.covers()})
}

// fill paints a path. Only of rectangles is it known what they cover.
func (p *pdfPage) fill(path *pdfPath, l *pdfLook) {
	if l.mixed || l.cover*l.filled <= faint {
		return
	}
	boxes, plain := path.boxes()
	for _, box := range boxes {
		a := pdfArea{rect: box.and(l.clip), color: pattern}
		if plain && l.covers() {
			a.color, a.covers = l.fill, !l.fill.any
		}
		p.paint(a)
	}
}

// paint notes a rectangle that was painted. One too thin for a letter is a line.
func (p *pdfPage) paint(a pdfArea) {
	if p.hidden == 0 && a.right-a.left > tinyPoints && a.high-a.low > tinyPoints && len(p.areas) < maxPDFAreas {
		p.areas = append(p.areas, a)
	}
}

// show writes a text where the last one ended.
func (x *pdfPainter) show(s pdfString) {
	p, l := x.p, &x.l
	if l.font == nil {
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
	}
	p.f.r.spend(6 * len(s))
	for len(s) > 0 && !p.long && p.f.r.work >= 0 {
		letter, code, size := l.font.next(s)
		s = s[size:]
		// Where it goes: along its line as far as it is wide, and up from there as its size.
		m := matrix{l.size * l.scale, 0, 0, l.size, 0, l.rise}.then(x.text).then(l.place)
		middle := m.apply(letter.width/2, 0.3)
		way, link := p.hides(middle, m, l), p.linkAt(middle)
		if run.letters == 0 || way != run.way || link != run.link || math.Abs(l.letter) > 0.3*math.Abs(l.size) {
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

// put adds a run to those of the page, unless it has too many.
func (p *pdfPage) put(run pdfRun) {
	if p.long = len(p.runs) == maxPDFRuns; !p.long {
		p.runs = append(p.runs, run)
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

// judge finds what is hidden by what a page painted, over a text or below it in its own
// color.
func (p *pdfPage) judge() {
	for i := range p.runs {
		if run := &p.runs[i]; run.way == "" && p.f.r.work >= 0 {
			run.way = p.ground(run)
		}
	}
}

func (p *pdfPage) ground(run *pdfRun) SignKind {
	// A third of a letter above the line, near both ends and in the middle.
	at := func(part float64) point {
		return point{
			run.from.x + part*(run.to.x-run.from.x) - run.along.y*run.size/3,
			run.from.y + part*(run.to.y-run.from.y) + run.along.x*run.size/3,
		}
	}
	first, middle, last := at(0.1), at(0.5), at(0.9)
	below := white
	for i := len(p.areas) - 1; i >= 0 && p.f.r.spend(1); i-- {
		a := &p.areas[i]
		if i >= run.painted {
			if a.covers && a.has(first) && a.has(last) {
				return SignCovered
			}
		} else if a.has(middle) {
			below = a.color
			break
		}
	}
	if contrast(run.color.over(below), below) < noContrast {
		return SignSameColor
	}
	return ""
}

// passPicture passes over a picture that stands in the page itself, whose bytes no lexer
// reads (section 8.9.7).
func (l *pdfLexer) passPicture() {
	for {
		if v, ok := l.next(); !ok || v == pdfWord("ID") {
			break
		}
	}
	for {
		n := bytes.Index(l.data[l.at:], []byte("EI"))
		if n < 0 {
			l.at = len(l.data)
			return
		}
		before := max(0, l.at+n-1)
		l.at += n + 2
		// Behind it goes on the page, of plain words and numbers.
		next := l.data[l.at:min(len(l.data), l.at+16)]
		if isPDFBlank(l.data[before]) && (len(next) == 0 || isPDFBlank(next[0])) && isText(next) {
			return
		}
	}
}

// pdfPath is a path as far as it matters what it covers.
type pdfPath struct {
	parts []pdfPart
}

// pdfPart is one of the closed lines of a path.
type pdfPart struct {
	rect
	points [5]point
	count  int
	curved bool
}

func (p *pdfPath) begin(at point) {
	if len(p.parts) < maxPDFAreas {
		p.parts = append(p.parts, pdfPart{rect: nowhere.with(at), points: [5]point{at}, count: 1})
	}
}

func (p *pdfPath) line(to point) {
	if len(p.parts) == 0 {
		return
	}
	part := &p.parts[len(p.parts)-1]
	part.rect = part.with(to)
	if part.count < len(part.points) {
		part.points[part.count] = to
	}
	part.count++
}

func (p *pdfPath) curve(to point) {
	if p.line(to); len(p.parts) > 0 {
		p.parts[len(p.parts)-1].curved = true
	}
}

func (p *pdfPath) box(r rect, place matrix) {
	p.begin(place.apply(r.left, r.low))
	p.line(place.apply(r.right, r.low))
	p.line(place.apply(r.right, r.high))
	p.line(place.apply(r.left, r.high))
}

// around is the rectangle around all of the path.
func (p *pdfPath) around() rect {
	all := nowhere
	for _, part := range p.parts {
		all = all.with(point{part.left, part.low}).with(point{part.right, part.high})
	}
	return all
}

// boxes are the rectangles that the path is made of, and whether it covers all of each. Of
// other shapes, and of some that hold one another and leave a hole, that isn't known.
func (p *pdfPath) boxes() (boxes []rect, plain bool) {
	plain = true
	for i := range p.parts {
		part := &p.parts[i]
		boxes = append(boxes, part.rect)
		plain = plain && part.isUpright()
	}
	if len(boxes) > 50 {
		return boxes, false
	}
	for i, a := range boxes {
		for _, b := range boxes[:i] {
			plain = plain && a.and(b).isEmpty()
		}
	}
	return boxes, plain
}

// isUpright is whether the line goes along the four sides of the rectangle around it.
func (p *pdfPart) isUpright() bool {
	if p.curved || p.count < 4 || p.count > 5 {
		return false
	}
	near := func(a, b float64) bool { return math.Abs(a-b) < 0.1 }
	for _, at := range p.points[:p.count] {
		if !near(at.x, p.left) && !near(at.x, p.right) || !near(at.y, p.low) && !near(at.y, p.high) {
			return false
		}
	}
	return true
}
