package mailread

import (
	"bytes"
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
	unsure bool         // whether its letters may be seen on that in its color, by a hole of its form or a shade of theirs,
	beside bool         // and whether they are, since its form has none of that where they stand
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

// These are the forms of shapes whose letters don't stand on their fill, by where the format has both in each
// (presetShapeDefinitions.xml). Nothing of a line is filled. Of some nothing is where the letters stand, as in a frame. In others
// the letters have a hole or a bend beside them, such as the ring around a number, or two parts, as an equals sign has.
const (
	lineForms = " bentConnector2 bentConnector3 bentConnector4 bentConnector5 curvedConnector2 curvedConnector3 curvedConnector4 " +
		"curvedConnector5 line lineInv straightConnector1 "
	openForms   = " cornerTabs frame plaqueTabs squareTabs "
	hollowForms = " arc bentArrow bentUpArrow blockArc chord circularArrow corner curvedDownArrow curvedLeftArrow curvedRightArrow " +
		"curvedUpArrow diagStripe donut flowChartCollate halfFrame leftCircularArrow leftRightCircularArrow mathEqual mathNotEqual " +
		"noSmoking pie swooshArrow uturnArrow "
)

// formArea is how much of what the letters in a shape stand on is its fill, by the form that the element e says, which was
// begun last. A frame says how wide it is on each side, and leaves no room for them once that is a quarter of it.
func (w *officeText) formArea(e *officeTag) filledArea {
	form := e.attr("prst")
	switch {
	case isAmong(form, lineForms):
		return noArea
	case isAmong(form, hollowForms):
		return someArea
	case !isAmong(form, openForms):
		return wholeArea
	}
	area := aside
	w.x.each(func(*officeTag) {
		w.x.each(func(e *officeTag) {
			if wide, _ := strings.CutPrefix(e.attr("fmla"), "val "); numberOr(wide, 0) > 25_000 {
				area = someArea
			}
		})
	})
	return area
}

// thickLine is what the line around a shape is drawn with, which the element e says that was begun last, or nil where
// none is that letters can stand on.
func (w *officeText) thickLine(e *officeTag) *color {
	if e.number("w", 0) < wideLine {
		return nil
	}
	line := &pattern // where its style says it
	w.x.each(func(e *officeTag) { line = cmp.Or(w.fillOf(e), line) })
	return line
}

// thing reads the one that begins with e. in is how the groups move it that it stands in.
func (w *officeText) thing(e *officeTag, in matrix) *drawnThing {
	w.r.spend(2 * workKept)
	t := &drawnThing{tag: w.x.at, picture: e.name == "pic", place: everywhere, reach: everywhere}
	isBox, asSlide, area := t.picture, e.has("useBgFill"), wholeArea
	t.paints = e.name == "graphicFrame"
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
					area = w.formArea(e)
				case "a:custGeom":
					area = w.drawnArea(e, t.place)
					isBox = area == wholeArea
				case "a:ln":
					t.paints = w.thickLine(e).isPaint()
				case "a:effectLst", "a:effectDag":
					t.lights = w.effects()
				default:
					switch fill := w.fillOf(e); {
					case fill == nil:
					case t.picture && t.fill.isPaint(): // which lies over it
						t.fill.a = max(t.fill.a, fill.a)
					default:
						t.fill, t.style = fill, 0
					}
				}
			})
		}
	})
	if asSlide && t.fill == nil {
		t.fill = &color{a: 1, any: true, name: slideGround}
	}
	switch area {
	case noArea:
		t.fill, t.style = &color{}, 0
	case aside:
		t.beside = true
	case someArea:
		t.unsure = true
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
				w.r.spend(18 * workKept) // nine looks take as many bytes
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
	switch e.name {
	case "a:solidFill":
		return w.filled()
	case "a:noFill":
		return &color{}
	case "a:grpFill":
		return cmp.Or(w.group, &color{})
	case "a:pattFill", "a:gradFill":
		return w.mixed()
	case "a:blipFill", "blipFill":
		shown := &color{}
		w.x.each(func(e *officeTag) {
			if e.name != "a:blip" {
				return
			}
			shown = w.pictureOf(e)
			w.x.each(func(e *officeTag) {
				if e.name != "a:alphaModFix" {
					return
				}
				share := e.share("amt", 100_000, 1)
				if shown.a *= share; share <= faint {
					shown = &color{}
				}
			})
		})
		return shown
	}
	return nil
}

// fillIn is what the element begun last says that fills something, or nil where it says none.
func (w *officeText) fillIn() (fill *color) {
	w.x.each(func(e *officeTag) { fill = cmp.Or(w.fillOf(e), fill) })
	return fill
}

// mixed is a fill of several colors in the element begun last: those that a gradient goes through, or the two of a pattern.
// It is one color where nobody can tell them apart, or else one that nobody knows, and that covers what is behind it as far
// as the clearest of them does.
func (w *officeText) mixed() *color {
	c, count, least := (*color)(nil), 0, 2 // a pattern that leaves one of them to the program is not known
	isOne, all := true, pattern
	take := func(next *color) {
		c, count = cmp.Or(c, next), count+1
		isOne, all.a = isOne && w.o.areOne(c, next), min(all.a, next.a)
	}
	w.x.each(func(e *officeTag) {
		switch _, name, _ := strings.Cut(e.name, ":"); name {
		case "fgClr", "bgClr":
			take(w.filled())
		case "gsLst":
			least = 1
			w.x.each(func(*officeTag) { take(w.filled()) })
		}
	})
	switch {
	case isOne && count >= least:
		return c
	case count == 0:
		all.a = 0
	}
	return &all
}

// pictureOf is what the picture shows that the element e names: no color that anybody knows, which covers what is behind it
// where nobody sees through that. It is a clear one where no picture is there. Of one that stands elsewhere, as a link has
// it, nobody knows that.
func (w *officeText) pictureOf(e *officeTag) *color {
	for _, a := range e.attrs {
		one := w.uses.byID[a.Value]
		if one == nil || one.kind != "image" || prefixOf(a.Name.Space) != "r:" || !isAmong(a.Name.Local, " embed id link href ") {
			continue
		}
		isThere, isOpaque := true, false
		if !one.outside {
			isThere, isOpaque = w.o.picture(one.target)
		}
		c := pattern
		if !isOpaque {
			c.a = 0
		}
		if isThere {
			return &c
		}
	}
	return &color{}
}

// picture is whether a part holds a picture, and whether nobody sees through that. The second is so of a
// JPEG, and of a PNG whose dots have a color and nothing more, which its type says (section 11.2.2 of that
// format). The seal or the signature that somebody lays over a text is none of these. What begins as a text
// is no picture but in three forms. Any other counts as one, since many say nothing of themselves.
func (o *officeFile) picture(part string) (isThere, isOpaque bool) {
	if !o.r.spend(1_000 + len(part)) { // as for a part that is read
		return false, false
	}
	f := o.parts[part]
	if f == nil {
		return false, false
	}
	in, err := f.Open()
	if err != nil {
		return false, false
	}
	defer in.Close()
	head := make([]byte, headForText)
	n, _ := io.ReadFull(in, head)
	head = head[:n]
	isPlain := isText(head) && !bytes.Contains(head, []byte("<svg")) && !bytes.HasPrefix(head, []byte(pdfHead)) && !bytes.HasPrefix(head, []byte("%!PS"))
	isOpaque = bytes.HasPrefix(head, []byte("\xff\xd8")) || n > 25 && bytes.HasPrefix(head, []byte("\x89PNG")) && (head[25] == 0 || head[25] == 2)
	return !isPlain, isOpaque
}
