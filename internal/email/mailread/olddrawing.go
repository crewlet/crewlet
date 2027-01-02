package mailread

import (
	"cmp"
	"strings"
)

// oldFill is what a drawing in the form of before 2010 (VML, in part 4 of ECMA-376) says of what fills
// it, in the words of the file. What it doesn't say it has from the form that it names, one by one.
type oldFill struct {
	on, allowed string // whether it is filled, and whether its outline lets it be
	color, kind string // and with what: a color, or a run of some, a pattern or a picture
	opacity     string
	form        string // the number of its form, or 0 for an outline of its own
}

// with is the fill f for a drawing of which an element says something else.
func (f oldFill) with(e *officeTag) oldFill {
	switch e.name {
	case "v:fill":
		f.on, f.color, f.kind = cmp.Or(e.attr("on"), f.on), cmp.Or(e.attr("color"), f.color), cmp.Or(e.attr("type"), f.kind)
		f.opacity = cmp.Or(e.attr("opacity"), f.opacity)
	case "v:path":
		f.allowed = cmp.Or(e.attr("fillok"), f.allowed)
	case "v:shape", "v:shapetype", "v:rect", "v:roundrect", "v:oval", "v:background":
		f.on, f.color = cmp.Or(e.attr("filled"), f.on), cmp.Or(e.attr("fillcolor"), f.color)
		number, _ := e.said("o:", "spt")
		if f.form = cmp.Or(number, f.form); e.attr("path") != "" && number == "" {
			f.form = "0"
		}
	default: // a line has nothing to fill, and a group shows none (Microsoft's notes on section 19.1.2.7)
		f.form = "0"
	}
	return f
}

// oldHollow are the forms of hollowForms by their numbers of before 2010 ([MS-ODRAW], section 2.4.24), and
// 0 and 100 for one that is drawn point by point.
const oldHollow = " 0 19 20 23 57 90 91 95 99 100 101 102 103 104 105 125 "

// oldColors are the colors that have a name there (section 20.1.2.3).
var oldColors = colorTable("aqua 00ffff black 000000 blue 0000ff fuchsia ff00ff gray 808080 green 008000 lime 00ff00 maroon 800000 " +
	"navy 000080 olive 808000 purple 800080 red ff0000 silver c0c0c0 teal 008080 white ffffff yellow ffff00")

// over is what the fill looks like on what is behind the drawing. One is filled, in a plain white that
// covers all, where it says nothing else (sections 19.1.2.5 and 19.1.2.19). What is no plain color is not known.
func (f oldFill) over(behind *color) *color {
	if isAmong(f.on, " f false ") || isAmong(f.allowed, " f false ") {
		return behind
	}
	name, _, _ := strings.Cut(cmp.Or(f.color, "white"), " [") // before its number in a palette
	digits, isDigits := strings.CutPrefix(name, "#")
	if !isDigits {
		digits = oldColors()[strings.ToLower(name)]
	}
	c, ok := hexColor(digits)
	opacity, isParts := strings.CutSuffix(cmp.Or(f.opacity, "1"), "f") // of which a whole has 65,536
	if c.a = numberOr(opacity, -1); isParts {
		c.a /= 65_536
	}
	if !ok || len(digits)%3 != 0 || c.a < 0 || cmp.Or(f.kind, "solid") != "solid" || isAmong(f.form, oldHollow) {
		return &pattern
	}
	return c.on(behind)
}

// oldShape writes what stands in a drawing in the form of before 2010.
func (w *officeText) oldShape(e *officeTag, l *officeLook) {
	inGroup := l.behind != nil // and so it stands where that does
	for said := range strings.SplitSeq(e.attr("style"), ";") {
		name, value, _ := strings.Cut(said, ":")
		switch strings.TrimSpace(name) + ":" + strings.TrimSpace(value) {
		case "position:absolute":
			if !inGroup {
				w.afloat(l)
			}
		case "visibility:hidden":
			l.way = SignNotShown
		}
	}
	form := strings.TrimPrefix(e.attr("type"), "#")
	w.r.seek(form)
	was, fill := l.ground(), w.forms[form].with(e)
	l.behind = fill.over(was)
	if e.name == "v:shapetype" { // a form for others, which is not shown itself
		l.way = SignNotShown
	}
	w.x.each(func(e *officeTag) {
		if e.name == "v:fill" || e.name == "v:path" {
			fill = fill.with(e)
			l.behind = fill.over(was)
			return
		}
		w.element(e, l)
	})
	if id := e.attr("id"); e.name == "v:shapetype" && id != "" {
		w.r.spend(2 * workKept)
		if w.forms == nil {
			w.forms = map[string]oldFill{}
		}
		w.forms[id] = fill
	}
}
