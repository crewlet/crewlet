package mailread

import (
	"cmp"
	"io"
	"math"
	"strings"
)

// drawnThing is a shape, a line, a picture or a table that lies on a slide or over the cells of
// a book.
type drawnThing struct {
	tag     int64 // how far in its part its tag ends
	picture bool
	hidden  bool
	covers  bool     // whether nobody sees what lies behind it
	place   rect     // or everywhere, where it doesn't say one
	way     SignKind // how nobody sees it where it lies on its slide, or nothing

	// This says what is behind the letters of a slide, and how they look ([slideLook]).
	reach  rect         // its place, turned as it is
	paints bool         // whether there is anything of it to see but letters and thin lines
	lights lights       // which its letters have too if nothing fills it
	fill   *color       // what fills it, or nil where it doesn't say
	style  int          // the number of the theme's fill that has this color, or 0 for a plain one
	unsure bool         // whether its letters may be seen on that in its color, by a hole of its form or a shade of theirs
	tight  bool         // whether it has no room for them, so that they stand beside it too
	ink    *color       // of its letters, by its style
	levels []officeLook // of its letters, by the level of their paragraph
	holder string       // the placeholder of a master that it takes from, or nothing for a shape of its own
	number int          // and the number of the one of a layout
}

// holders are what a master has placeholders for, by the types that take from each. All others
// take from the one for the body.
var holders = map[string]string{"title": "title", "ctrTitle": "title", "dt": "dt", "ftr": "ftr", "sldNum": "sldNum"}

// The least that letters can stand on, in parts of which a point has 12,700.
const (
	// wideLine is the width of a line that has room for some: letters of six points are the
	// smallest in use.
	wideLine = 6 * 12_700
	// lineRoom is the room in a shape that has some: letters of ten points are small for a slide.
	lineRoom = 10 * 12_700
)

// hollowForms are the forms of shapes that have their letters in a hole or beside a bend, such
// as the ring around a number, or between two parts, as an equals sign has them.
const hollowForms = " arc bentArrow bentUpArrow blockArc chord circularArrow corner cornerTabs curvedDownArrow curvedLeftArrow curvedRightArrow " +
	"curvedUpArrow diagStripe donut flowChartCollate frame halfFrame leftCircularArrow leftRightCircularArrow line lineInv mathEqual mathNotEqual " +
	"noSmoking pie plaqueTabs squareTabs swooshArrow uturnArrow "

// isHollow is whether the element of a form says one of these, or one that is drawn point by
// point, of which nobody knows it.
func isHollow(e *officeTag) bool {
	return e.name == "a:custGeom" || isAmong(e.attr("prst"), hollowForms)
}

// thing reads the one that begins with e. in is how the groups move it that it stands in.
func (w *officeText) thing(e *officeTag, in matrix) *drawnThing {
	w.r.spend(2 * workKept)
	t := &drawnThing{tag: w.x.at, picture: e.name == "pic", place: everywhere, reach: everywhere}
	isBox, asSlide := t.picture, e.has("useBgFill")
	t.paints = t.picture || e.name == "graphicFrame"
	const side, edge = 91_440, 45_720 // which a shape leaves free around its letters where it doesn't say it
	free := point{2 * side, 2 * edge}
	w.x.each(func(e *officeTag) {
		switch e.name {
		case "nvSpPr", "nvPicPr":
			w.x.each(func(e *officeTag) {
				t.hidden = t.hidden || e.has("hidden")
				if e.name != "nvPr" {
					return
				}
				w.x.each(func(e *officeTag) {
					if e.name == "ph" {
						t.holder, t.number = cmp.Or(holders[e.attr("type")], "body"), int(e.number("idx", 0))
					}
				})
			})
		case "txBody":
			w.x.each(func(e *officeTag) {
				switch e.name {
				case "a:bodyPr":
					inset := func(at string, usual float64) float64 { return e.length(at, 12_700, usual) }
					free = point{inset("lIns", side) + inset("rIns", side), inset("tIns", edge) + inset("bIns", edge)}
					w.x.each(func(e *officeTag) {
						if e.name == "a:sp3d" && w.isBody(e) {
							t.unsure, t.lights[otherLight] = true, &pattern
						}
					})
				case "a:lstStyle":
					t.levels = w.levels()
				case "a:p": // its words
					w.x.leave(e)
				}
			})
		case "xfrm": // of a table
			t.place, _ = w.placed()
			t.reach = turned(t.place, e)
		case "blipFill": // of a picture, which lies over what fills its shape
			t.fill = w.fillOf(e)
		case "style":
			w.x.each(func(e *officeTag) {
				switch e.name {
				case "a:fillRef":
					if fill, number := w.styled(e); t.fill == nil {
						t.fill, t.style = fill, number
					}
				case "a:effectRef": // those of the theme are not read
					if e.attr("idx") != "0" {
						t.lights = lights{otherLight: &pattern}.with(t.lights)
					}
				case "a:fontRef":
					if t.ink = w.filled(); e.attr("idx") == "none" {
						t.ink = &pattern
					}
				}
			})
		case "spPr":
			w.x.each(func(e *officeTag) {
				switch e.name {
				case "a:xfrm":
					t.place, _ = w.placed()
					t.reach = turned(t.place, e)
				case "a:prstGeom":
					isBox = strings.HasSuffix(strings.ToLower(e.attr("prst")), "rect") // some have round corners
					t.unsure = t.unsure || isHollow(e)
				case "a:custGeom":
					isBox, t.unsure = false, true
					w.x.leave(e) // it can have a million points
				case "a:ln":
					isWide := e.number("w", 0) >= wideLine
					w.x.each(func(e *officeTag) { isWide = isWide && e.name != "a:noFill" })
					t.paints = t.paints || isWide
				case "a:effectLst", "a:effectDag":
					t.lights = w.effects()
				default:
					if fill := w.fillOf(e); fill != nil && !t.picture {
						t.fill, t.style = fill, 0
					}
				}
			})
		}
	})
	if asSlide && t.fill == nil {
		t.fill = &color{a: 1, any: true, name: slideGround}
	}
	t.paints = !t.hidden && (t.paints || t.fill.isPaint())
	if t.place != everywhere {
		t.place, t.reach = t.place.moved(in), t.reach.moved(in)
		t.covers = isBox && !t.hidden && t.fill != nil && t.fill.a > 1-faint
		t.tight = min(t.place.right-t.place.left-free.x, t.place.high-t.place.low-free.y) < lineRoom
	}
	return t
}

// isPaint is whether a fill can be seen.
func (c *color) isPaint() bool { return c != nil && (c.any || c.a > faint) }

// turned is the rectangle around place where the tag of its element turns it, which is around
// its middle and in parts of which a degree has 60,000.
func turned(place rect, e *officeTag) rect {
	turn := e.number("rot", 0)
	if turn == 0 || place == everywhere {
		return place
	}
	x, y := (place.left+place.right)/2, (place.low+place.high)/2
	sin, cos := math.Sincos(turn / 60_000 * math.Pi / 180)
	return place.moved(matrix{1, 0, 0, 1, -x, -y}).moved(matrix{cos, sin, -sin, cos, x, y})
}

// levels reads the looks that a list has for letters, by the level of their paragraph, or nil
// where it has none. What it says of all levels at once Office leaves out (its notes on section
// 21.1.2.2.2 of the format), and so is it here.
func (w *officeText) levels() (all []officeLook) {
	w.x.each(func(e *officeTag) {
		if len(e.name) != len("a:lvl1pPr") || !strings.HasPrefix(e.name, "a:lvl") {
			return
		}
		level := int(e.name[len("a:lvl")]) - '1'
		if level < 0 || level >= wordLevels {
			return
		}
		w.x.each(func(e *officeTag) {
			if e.name != "a:defRPr" {
				return
			}
			if all == nil {
				w.r.spend(15 * workKept) // nine looks take as many bytes
				all = make([]officeLook, wordLevels)
			}
			w.drawnLook(e, &all[level])
		})
	})
	return all
}

// styled is the fill of the theme that e names: the color that it gets, and its number there.
func (w *officeText) styled(e *officeTag) (fill *color, number int) {
	fill = w.filled()
	if number = int(e.number("idx", -1)); number == 0 || number == 1000 { // which are none
		return &color{}, 0
	}
	return fill, number
}

// placed reads from the element begun last where a thing lies, and if it is a group how that
// moves what it holds.
func (w *officeText) placed() (place rect, group matrix) {
	at := map[string]point{}
	w.x.each(func(e *officeTag) {
		at[e.name] = point{e.length("x", 12_700, e.number("cx", 0)), e.length("y", 12_700, e.number("cy", 0))}
	})
	place, group = everywhere, unmoved
	off, isPlaced := at["a:off"]
	size, isSized := at["a:ext"]
	if isPlaced && isSized {
		place = rect{off.x, off.y, off.x + size.x, off.y + size.y}
	}
	if from, all := at["a:chOff"], at["a:chExt"]; all.x > 0 && all.y > 0 {
		group = matrix{a: size.x / all.x, d: size.y / all.y}
		group.e, group.f = off.x-from.x*group.a, off.y-from.y*group.d
	}
	return place, group
}

// fillOf is what the element e fills a shape with, or nil where it is none that does.
func (w *officeText) fillOf(e *officeTag) *color {
	c := pattern
	switch e.name {
	case "a:solidFill":
		return w.filled()
	case "a:noFill":
		return &color{}
	case "a:pattFill":
	case "a:grpFill": // that of its group, which is not looked for
		c.a = 0
	case "a:gradFill":
		w.x.each(func(*officeTag) { // the list of its colors
			w.x.each(func(*officeTag) { c.a = min(c.a, w.filled().a) })
		})
	case "a:blipFill", "blipFill":
		c.a = 0
		w.x.each(func(e *officeTag) {
			if e.name != "a:blip" {
				return
			}
			if w.o.isOpaque(w.uses.part(e.used())) {
				c.a = 1
			}
			w.x.each(func(e *officeTag) {
				if e.name == "a:alphaModFix" {
					c.a *= e.share("amt", 100_000, 1)
				}
			})
		})
	default:
		return nil
	}
	return &c
}

// isOpaque is whether nobody sees through a picture. That is so of a JPEG, and of a PNG whose
// dots have a color and nothing more, which its type says (section 11.2.2 of that format). The
// seal or the signature that somebody lays over a text is none of these.
func (o *officeFile) isOpaque(part string) bool {
	if !o.r.spend(1_000 + len(part)) { // as for a part that is read
		return false
	}
	f := o.parts[part]
	if f == nil {
		return false
	}
	in, err := f.Open()
	if err != nil {
		return false
	}
	defer in.Close()
	var head [26]byte
	if _, err := io.ReadFull(in, head[:]); err != nil {
		return false
	}
	return string(head[:2]) == "\xff\xd8" || string(head[:4]) == "\x89PNG" && (head[25] == 0 || head[25] == 2)
}
