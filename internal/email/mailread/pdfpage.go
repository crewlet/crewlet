package mailread

import (
	"bytes"
	"math"
	"strings"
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

// ink is what something is painted in.
type ink struct {
	color
	known bool // or whether it is a pattern, or a color that only a printer knows
}

// pdfLook is how what a page paints next looks (sections 8.4 and 9.3).
type pdfLook struct {
	place  matrix // from its own units to those of the page
	clip   rect   // what shows of it
	fill   ink
	stroke ink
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

// pdfRun is a piece of text in one look on a page.
type pdfRun struct {
	text     string
	from, to point // of its line
	size     float64
	unknown  int      // how many of its letters the file does not say
	letters  int      // and how many it has
	way      SignKind // how it is hidden, or nothing
	ink      ink
	painted  int // how many areas were painted before it
}

// pdfArea is a rectangle that a page paints. Text is behind it, or on it.
type pdfArea struct {
	rect
	ink    ink
	covers bool
}

// pdfPage is what one page of a PDF shows.
type pdfPage struct {
	f       *pdfFile
	box     rect // what shows of it
	runs    []pdfRun
	areas   []pdfArea
	picture float64 // how much of it the largest picture takes
	hidden  int     // how many of the parts around are ones that are not shown
	deep    int     // how many forms stand around what is read
	fonts   map[pdfName]*pdfFont
}

// The bounds of a page.
const (
	// maxPDFForms is how deep forms may stand in one another: pieces of a page that are
	// written once and shown in several places. Writers come to five.
	maxPDFForms = 20
	// maxPDFSaved is how many looks may be kept at a time. Some writers forget to go back.
	maxPDFSaved = 1_000
	// maxPDFAreas is how many rectangles of a page are remembered. A table of a thousand
	// cells has as many.
	maxPDFAreas = 20_000
	// maxOperands is how many values may stand before an operator, those in lists with them.
	maxOperands = 100_000
	// pointSize is how small letters are that nobody reads, in points: tiny in pixels.
	pointSize = tiny * 0.75
)

// firstPDFLook is what a page begins with.
func firstPDFLook(place matrix, clip rect) pdfLook {
	was := ink{black, true}
	return pdfLook{place: place, clip: clip, fill: was, stroke: was, cover: 1, filled: 1, drawn: 1, scale: 1}
}

// run paints what a stream of operators says, which finds its fonts and forms in named.
func (p *pdfPage) run(data []byte, named pdfDict, l pdfLook) {
	f := p.f
	f.r.work -= len(data)
	var saved []pdfLook
	var marks []bool // for each marked part around, whether it is one that is not shown
	var text, line matrix
	var path pdfPath
	clipping := false
	fonts := map[pdfName]*pdfFont{}
	values := maxOperands
	x := &pdfLexer{data: data, values: &values}
	var args []any
	number := func(i int) float64 { // counted from the last one
		if i >= len(args) {
			return 0
		}
		n, _ := args[len(args)-1-i].(float64)
		return n
	}
	name := func(i int) pdfName {
		if i >= len(args) {
			return ""
		}
		n, _ := args[len(args)-1-i].(pdfName)
		return n
	}
	move := func(dx, dy float64) {
		line = matrix{1, 0, 0, 1, dx, dy}.then(line)
		text = line
	}
	for f.r.work >= 0 {
		v, ok := x.next()
		if !ok {
			break
		}
		word, isWord := v.(pdfWord)
		if !isWord {
			args = append(args, v)
			continue
		}
		switch word {
		case "q":
			if len(saved) < maxPDFSaved {
				saved = append(saved, l)
			}
		case "Q":
			if n := len(saved) - 1; n >= 0 {
				l, saved = saved[n], saved[:n]
			}
		case "cm":
			l.place = matrix{number(5), number(4), number(3), number(2), number(1), number(0)}.then(l.place)
		case "gs":
			p.settings(f.dict(f.dict(named["ExtGState"])[name(0)]), &l)

		case "m":
			path.begin(l.place.apply(number(1), number(0)))
		case "l":
			path.line(l.place.apply(number(1), number(0)))
		case "c", "v", "y":
			path.curve(l.place.apply(number(1), number(0)))
		case "h":
		case "re":
			path.box(rect{number(3), number(2), number(3) + number(1), number(2) + number(0)}, l.place)
		case "W", "W*":
			clipping = true
		case "f", "F", "f*", "B", "B*", "b", "b*", "s", "S", "n":
			if word[0] != 's' && word[0] != 'S' && word[0] != 'n' {
				p.fill(&path, &l)
			}
			if clipping {
				l.clip = l.clip.and(path.around())
				clipping = false
			}
			path = pdfPath{}
		case "sh":
			p.area(pdfArea{rect: l.clip})

		case "g", "rg", "k":
			l.paint[0] = pdfPaint{parts: partsOf(word)}
			l.fill = l.paint[0].ink(args)
		case "G", "RG", "K":
			l.paint[1] = pdfPaint{parts: partsOf(word)}
			l.stroke = l.paint[1].ink(args)
		case "cs":
			l.paint[0] = f.paintOf(name(0), named, 0)
			l.fill = l.paint[0].first()
		case "CS":
			l.paint[1] = f.paintOf(name(0), named, 0)
			l.stroke = l.paint[1].first()
		case "sc", "scn":
			l.fill = l.paint[0].ink(args)
		case "SC", "SCN":
			l.stroke = l.paint[1].ink(args)

		case "BT":
			text, line = unmoved, unmoved
		case "Tf":
			l.size = number(0)
			t, ok := fonts[name(1)]
			if !ok && len(fonts) < maxPDFFonts {
				t = f.fontNamed(f.dict(named["Font"])[name(1)])
				fonts[name(1)] = t
			}
			l.font = t
		case "Tc":
			l.letter = number(0)
		case "Tw":
			l.word = number(0)
		case "Tz":
			l.scale = number(0) / 100
		case "TL":
			l.leading = number(0)
		case "Ts":
			l.rise = number(0)
		case "Tr":
			l.mode = int(min(max(number(0), 0), 7))
		case "Td":
			move(number(1), number(0))
		case "TD":
			l.leading = -number(0)
			move(number(1), number(0))
		case "Tm":
			line = matrix{number(5), number(4), number(3), number(2), number(1), number(0)}
			text = line
		case "T*":
			move(0, -l.leading)
		case "'", `"`:
			if word == `"` {
				l.word, l.letter = number(2), number(1)
			}
			move(0, -l.leading)
			fallthrough
		case "Tj":
			if len(args) > 0 {
				s, _ := args[len(args)-1].(pdfString)
				p.show(s, &text, &l)
			}
		case "TJ":
			if len(args) > 0 {
				list, _ := args[len(args)-1].([]any)
				for _, v := range list {
					switch v := v.(type) {
					case pdfString:
						p.show(v, &text, &l)
					case float64:
						p.back(v/1000*l.size, &text, &l)
					}
				}
			}

		case "Do":
			p.object(f.stream(f.dict(named["XObject"])[name(0)]), named, l)
		case "BI":
			x.passPicture()
			p.pictureAt(l.place, true, &l)

		case "BMC", "BDC":
			hidden := false
			if name(1) == "OC" {
				hidden = f.isOff(f.dict(named["Properties"])[name(0)])
			}
			if marks = append(marks, hidden); hidden {
				p.hidden++
			}
		case "EMC":
			if n := len(marks) - 1; n >= 0 {
				if marks[n] {
					p.hidden--
				}
				marks = marks[:n]
			}
		}
		args, values = args[:0], maxOperands
	}
	for _, hidden := range marks {
		if hidden {
			p.hidden--
		}
	}
}

// settings reads a set of settings that a page has a name for (section 8.4.5).
func (p *pdfPage) settings(set pdfDict, l *pdfLook) {
	f := p.f
	if n, ok := f.get(set["ca"]).(float64); ok {
		l.filled = n
	}
	if n, ok := f.get(set["CA"]).(float64); ok {
		l.drawn = n
	}
	if v := f.get(set["BM"]); v != nil {
		if list, ok := v.([]any); ok && len(list) > 0 {
			v = f.get(list[0])
		}
		l.mixed = v != pdfName("Normal") && v != pdfName("Compatible")
	}
	if list, _ := f.get(set["Font"]).([]any); len(list) == 2 {
		l.font, l.size = f.fontNamed(list[0]), f.number(list[1])
	}
}

// partsOf is how many numbers one of the operators takes that name a color and its space.
func partsOf(word pdfWord) int {
	switch word {
	case "g", "G":
		return 1
	case "k", "K":
		return 4
	}
	return 3
}

// object paints a picture or a form that a page has a name for.
func (p *pdfPage) object(s *pdfStream, named pdfDict, l pdfLook) {
	if s == nil {
		return
	}
	f := p.f
	if f.isOff(s.dict["OC"]) {
		p.hidden++
		defer func() { p.hidden-- }()
	}
	switch f.name(s.dict["Subtype"]) {
	case "Image":
		_, masked := f.get(s.dict["Mask"]).([]any)
		masked = masked || f.stream(s.dict["Mask"]) != nil || f.stream(s.dict["SMask"]) != nil
		stencil, _ := f.get(s.dict["ImageMask"]).(bool)
		p.pictureAt(l.place, masked || stencil, &l)
	case "Form":
		p.form(s, named, l)
	}
}

// form paints a form.
func (p *pdfPage) form(s *pdfStream, named pdfDict, l pdfLook) {
	f := p.f
	if p.deep >= maxPDFForms {
		return
	}
	data, err := f.unpack(s)
	if err != nil {
		return
	}
	l.place = matrixOf(numbers(f.list(s.dict["Matrix"]), 6)).then(l.place)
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

// pictureAt paints a picture, which fills the square of size 1. thin is whether what is
// below it can show.
func (p *pdfPage) pictureAt(place matrix, thin bool, l *pdfLook) {
	box := rect{0, 0, 1, 1}.moved(place).and(l.clip)
	p.picture = max(p.picture, box.and(p.box).size()/p.box.size())
	p.area(pdfArea{rect: box, covers: !thin && l.covers()})
}

// covers is whether what is filled in this look hides what is below it.
func (l *pdfLook) covers() bool { return !l.mixed && l.cover*l.filled > 1-faint }

// fill paints a path. Only of a rectangle is it known what it covers.
func (p *pdfPage) fill(path *pdfPath, l *pdfLook) {
	if l.mixed || l.cover*l.filled <= faint {
		return
	}
	boxes, plain := path.boxes()
	for _, box := range boxes {
		a := pdfArea{rect: box.and(l.clip), covers: plain && l.covers() && l.fill.known}
		if plain && l.covers() {
			a.ink = l.fill
		}
		p.area(a)
	}
}

// area notes a rectangle that was painted. One too thin for a letter is a line.
func (p *pdfPage) area(a pdfArea) {
	if p.hidden > 0 || a.right-a.left < pointSize || a.high-a.low < pointSize {
		return
	}
	if len(p.areas) < maxPDFAreas {
		p.areas = append(p.areas, a)
	}
}

// show writes a text at the place where the last one ended.
func (p *pdfPage) show(s pdfString, at *matrix, l *pdfLook) {
	if l.font == nil {
		return
	}
	var run pdfRun
	var b strings.Builder
	flush := func() {
		if run.letters > 0 {
			run.text = b.String()
			p.runs = append(p.runs, run)
		}
		b.Reset()
	}
	p.f.r.work -= 4 * len(s)
	for len(s) > 0 {
		letter, code, size := l.font.next(s)
		s = s[size:]
		// The box of the letter: from its line up to its size, and as wide as it is.
		m := matrix{l.size * l.scale, 0, 0, l.size, 0, l.rise}.then(*at).then(l.place)
		width := letter.width
		from, to := m.apply(0, 0), m.apply(width, 0)
		if l.font.upright {
			from, to = m.apply(0, 0), m.apply(0, -1)
		}
		way := p.hides(m, width, l)
		if run.letters == 0 || way != run.way {
			flush()
			run = pdfRun{
				from: from, size: math.Hypot(m.c, m.d), way: way, ink: l.fill, painted: len(p.areas),
			}
			if l.mode == 1 || l.mode == 5 {
				run.ink = l.stroke
			}
		}
		run.to = to
		run.letters++
		if letter.text == "" {
			run.unknown++
			b.WriteRune('\ufffd')
		} else {
			b.WriteString(letter.text)
		}
		room := l.letter
		if size == 1 && code == ' ' {
			room += l.word
		}
		if l.font.upright {
			*at = matrix{1, 0, 0, 1, 0, -l.size + room}.then(*at)
		} else {
			*at = matrix{1, 0, 0, 1, (width*l.size + room) * l.scale, 0}.then(*at)
		}
	}
	flush()
}

// back moves the place where the next text begins back by a length.
func (p *pdfPage) back(length float64, at *matrix, l *pdfLook) {
	if l.font != nil && l.font.upright {
		*at = matrix{1, 0, 0, 1, 0, -length}.then(*at)
	} else {
		*at = matrix{1, 0, 0, 1, -length * l.scale, 0}.then(*at)
	}
}

// hides is why nobody sees a letter that m puts on the page, or nothing where nothing that
// is known yet hides it.
func (p *pdfPage) hides(m matrix, width float64, l *pdfLook) SignKind {
	middle := m.apply(width/2, 0.3)
	cover := l.cover
	switch l.mode {
	case 1, 5:
		cover *= l.drawn
	case 2, 6:
		cover *= max(l.filled, l.drawn)
	default:
		cover *= l.filled
	}
	switch {
	case p.hidden > 0:
		return SignNotShown
	case l.mode == 3 || l.mode == 7 || cover <= faint:
		return SignTransparent
	case !p.box.has(middle):
		return SignOffPage
	case !l.clip.has(middle):
		return SignNoRoom
	case math.Hypot(m.a, m.b) <= pointSize || math.Hypot(m.c, m.d) <= pointSize:
		return SignTiny
	}
	return ""
}

// passPicture passes over a picture that stands in the page itself, whose bytes no lexer
// reads (section 8.9.7).
func (l *pdfLexer) passPicture() {
	for {
		v, ok := l.next()
		if !ok {
			return
		}
		if v == pdfWord("ID") {
			break
		}
	}
	for {
		n := bytes.Index(l.data[l.at:], []byte("EI"))
		if n < 0 {
			l.at = len(l.data)
			return
		}
		before := l.at + n - 1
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
