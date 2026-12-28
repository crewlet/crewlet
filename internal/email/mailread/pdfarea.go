package mailread

import "math"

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

// meets is whether the two have a point in common.
func (r rect) meets(o rect) bool {
	return r.left <= o.right && o.left <= r.right && r.low <= o.high && o.low <= r.high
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
func (r rect) moved(m matrix) rect { return pathAround(r, m).around() }

// pdfPath is what a page has drawn: lines from point to point.
type pdfPath []pdfTrace

// pdfTrace is a line through points.
type pdfTrace struct {
	points []point
	closed bool // whether it goes back to the first one
}

// pathAround is the path around a rectangle that m moves.
func pathAround(r rect, m matrix) pdfPath {
	return pdfPath{{closed: true, points: []point{
		m.apply(r.left, r.low), m.apply(r.right, r.low), m.apply(r.right, r.high), m.apply(r.left, r.high),
	}}}
}

func (p *pdfPath) begin(at point) { *p = append(*p, pdfTrace{points: []point{at}}) }

// to goes on to each of these points.
func (p *pdfPath) to(points ...point) {
	if len(*p) == 0 {
		return
	}
	t := &(*p)[len(*p)-1]
	if t.closed { // it goes on from where that one began
		p.begin(t.points[0])
		t = &(*p)[len(*p)-1]
	}
	t.points = append(t.points, points...)
}

// curve goes on to a point, bent towards two others. The point in its middle stands for all of
// the curve, which for a round corner is near enough.
func (p *pdfPath) curve(first, second, to point) {
	from := p.end()
	p.to(point{(from.x + 3*first.x + 3*second.x + to.x) / 8, (from.y + 3*first.y + 3*second.y + to.y) / 8}, to)
}

func (p *pdfPath) close() {
	if len(*p) > 0 {
		(*p)[len(*p)-1].closed = true
	}
}

// end is where the path ends.
func (p *pdfPath) end() point {
	if len(*p) == 0 {
		return point{}
	}
	points := (*p)[len(*p)-1].points
	return points[len(points)-1]
}

// around is the rectangle around all of the path.
func (p pdfPath) around() rect {
	all := nowhere
	for _, t := range p {
		for _, at := range t.points {
			all = all.with(at)
		}
	}
	return all
}

// pen is what lines are drawn with.
type pen struct {
	width float64 // in the units that m makes those of the page of
	long  bool    // whether it paints on past the ends of a line, half as far as it is wide
}

// drawn is the path around what a pen paints on its way along another: a box for each line, all
// of them written the same way round. One too thin to hide a letter is left out.
func (f *pdfFile) drawn(path pdfPath, with pen, m matrix) (boxes pdfPath) {
	turn := m.a*m.d - m.b*m.c
	if turn == 0 {
		return nil
	}
	for _, t := range path {
		for i, from := range t.points {
			to := t.points[(i+1)%len(t.points)]
			if i+1 == len(t.points) && !t.closed {
				if i > 0 || !with.long {
					break
				}
				to = from // a dot
			}
			// The pen is as wide as it is before m, which may stretch one direction more.
			x, y := (m.d*(to.x-from.x)-m.c*(to.y-from.y))/turn, (m.a*(to.y-from.y)-m.b*(to.x-from.x))/turn
			if length := math.Hypot(x, y); length > 0 {
				x, y = x/length*with.width/2, y/length*with.width/2
			} else {
				x, y = with.width/2, 0
			}
			side := point{m.c*x - m.a*y, m.d*x - m.b*y}
			if 2*math.Hypot(side.x, side.y) <= tinyPoints || !f.r.spend(workKept) {
				continue
			}
			// Where two lines meet, the corner is filled as if each went on.
			ahead := point{m.a*x + m.c*y, m.b*x + m.d*y}
			if with.long || t.closed || i > 0 {
				from = point{from.x - ahead.x, from.y - ahead.y}
			}
			if with.long || t.closed || i+2 < len(t.points) {
				to = point{to.x + ahead.x, to.y + ahead.y}
			}
			boxes = append(boxes, pdfTrace{points: []point{
				{from.x + side.x, from.y + side.y}, {to.x + side.x, to.y + side.y}, {to.x - side.x, to.y - side.y}, {from.x - side.x, from.y - side.y},
			}})
		}
	}
	return boxes
}

// pdfArea is what a page paints in one color.
type pdfArea struct {
	rect            // around it, as far as it shows
	path    pdfPath // which it lies in, or nil where it is all of the rectangle,
	corners int     // how many points that has,
	evenOdd bool    // and by which of the two rules it does (section 8.5.3.3)
	color   color
	covers  bool // whether nothing shows of what is below it
}

// has is whether the area has a point: one that a line from it to the right finds its way out of
// by crossing the path more often in one direction than in the other, or just an odd number of times.
func (a *pdfArea) has(at point) bool {
	if !a.rect.has(at) {
		return false
	}
	up, down := 0, 0
	for _, t := range a.path {
		from := t.points[len(t.points)-1]
		for _, to := range t.points {
			if (from.y <= at.y) != (to.y <= at.y) && from.x+(at.y-from.y)/(to.y-from.y)*(to.x-from.x) > at.x {
				if from.y < to.y {
					up++
				} else {
					down++
				}
			}
			from = to
		}
	}
	return a.path == nil || a.evenOdd && (up+down)%2 == 1 || !a.evenOdd && up != down
}

// judge finds what is hidden by what a page painted, over a text or below it in its own color. A
// piece of text has at most a word in it, so three places say enough: near its ends, and in the
// middle.
func (p *pdfPage) judge() {
	for i := range p.runs {
		if run := &p.runs[i]; run.way == "" && p.f.r.work >= 0 {
			run.way = p.ground(run)
		}
	}
}

// ground is how a piece of text is hidden by what was painted, or nothing.
func (p *pdfPage) ground(run *pdfRun) SignKind {
	at := func(along, up float64) point { // in parts of its length, and of how large its letters are
		return point{
			run.from.x + along*(run.to.x-run.from.x) - up*run.size*run.along.y,
			run.from.y + along*(run.to.y-run.from.y) + up*run.size*run.along.x,
		}
	}
	// At each place a letter is covered where its foot is and its head, and not by a line through it.
	type spot struct{ foot, head bool }
	var spots [3]spot
	place := func(i int) (foot, head point) {
		along := 0.1 + 0.4*float64(i)
		return at(along, 0.1), at(along, 0.45)
	}
	box := nowhere
	for i := range spots {
		foot, head := place(i)
		box = box.with(foot).with(head)
	}
	work := 0 // in steps of two or three nanoseconds
	defer func() { p.f.r.spend(1 + work/4) }()
	i := len(p.areas) - 1
	for ; i >= run.painted; i-- {
		a := &p.areas[i]
		if work++; !a.covers || !a.meets(box) {
			continue
		}
		covered := 0
		for n := range spots {
			foot, head := place(n)
			s := &spots[n]
			s.foot, s.head = s.foot || a.has(foot), s.head || a.has(head)
			if s.foot && s.head {
				covered++
			}
			work += 2 * a.corners
		}
		if covered >= 2 {
			return SignCovered
		}
	}
	below, middle := white, at(0.5, 1.0/3)
	for ; i >= 0; i-- {
		a := &p.areas[i]
		if work++; a.meets(box) {
			if work += a.corners; a.has(middle) {
				below = a.color
				break
			}
		}
	}
	if contrast(run.color.over(below), below) < noContrast {
		return SignSameColor
	}
	return ""
}
