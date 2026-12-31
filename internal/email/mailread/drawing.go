package mailread

import (
	"cmp"
	"io"
	"strings"
)

// drawnThing is a shape, a picture or a table that lies on a slide or over the cells of a book.
type drawnThing struct {
	tag     int64 // how far in its part its tag ends
	picture bool
	place   rect // or everywhere, where it doesn't say one
	covers  bool // whether nobody sees what lies behind it
}

// hollowForms are the forms of shapes that have their letters in a hole or beside a bend, such
// as the ring around a number.
const hollowForms = " arc bentArrow bentUpArrow blockArc chord circularArrow corner curvedDownArrow curvedLeftArrow curvedRightArrow " +
	"curvedUpArrow diagStripe donut frame halfFrame leftCircularArrow leftRightCircularArrow line lineInv noSmoking pie swooshArrow uturnArrow "

// isHollow is whether the element of a form says one of these, or one that is drawn point by
// point, of which nobody knows it.
func isHollow(e *officeTag) bool {
	return e.name == "a:custGeom" || isAmong(e.attr("prst"), hollowForms)
}

// thing reads the one that begins with e. in is how the groups move it that it stands in.
func (w *officeText) thing(e *officeTag, in matrix) drawnThing {
	w.r.spend(workKept)
	t := drawnThing{tag: w.x.at, picture: e.name == "pic", place: everywhere}
	isBox, hidden := t.picture, false
	var fill *color
	w.x.each(func(e *officeTag) {
		switch e.name {
		case "nvSpPr", "nvPicPr":
			w.x.each(func(e *officeTag) { hidden = hidden || e.has("hidden") })
		case "txBody": // its words
			w.x.leave(e)
		case "xfrm": // of a table
			t.place, _ = w.placed()
		case "blipFill": // of a picture, which lies over what fills its shape
			fill = w.fillOf(e)
		case "style":
			w.x.each(func(e *officeTag) {
				if e.name == "a:fillRef" && e.attr("idx") != "0" {
					fill = cmp.Or(fill, &pattern)
				}
			})
		case "spPr":
			w.x.each(func(e *officeTag) {
				switch e.name {
				case "a:xfrm":
					t.place, _ = w.placed()
				case "a:prstGeom":
					isBox = strings.HasSuffix(strings.ToLower(e.attr("prst")), "rect") // some have round corners
				case "a:custGeom":
					isBox = false
					w.x.leave(e) // it can have a million points
				default:
					if !t.picture {
						fill = cmp.Or(w.fillOf(e), fill)
					}
				}
			})
		}
	})
	if t.place != everywhere {
		t.place = t.place.moved(in)
		t.covers = isBox && !hidden && fill != nil && fill.a > 1-faint
	}
	return t
}

// isPaint is whether a fill can be seen.
func (c *color) isPaint() bool { return c != nil && (c.any || c.a > faint) }

// placed reads from the element begun last where a thing lies, and if it is a group how that
// moves what it holds.
func (w *officeText) placed() (place rect, group matrix) {
	at := map[string]point{}
	w.x.each(func(e *officeTag) {
		at[e.name] = point{e.number("x", e.number("cx", 0)), e.number("y", e.number("cy", 0))}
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
					c.a *= e.number("amt", 100_000) / 100_000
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
