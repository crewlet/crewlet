package mailread

import (
	"cmp"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
)

// oldPaint is a color as such a drawing says it.
type oldPaint struct {
	own    color   // its own,
	of     int     // or which other one it is the same as, or 0 ([oldLook.hue]),
	change string  // and how that is changed, or nothing,
	by     float64 // with a number of 256 ([color.recolored]);
	covers float64 // and how much of what is behind it nobody sees through it
}

// The colors of such a drawing, and two that are one of these, which depends on what it has.
const (
	oldFill  = iota + 1
	oldFill2 // at the other end of a run
	oldLine
	oldLine2
	oldShadow
	oldPaints
	oldLineOrFill
	oldFillThenLine
)

// oldAttributes are those that say its colors, oldCovers those that say how much each covers, and oldSame
// the words that name one in the place of another.
var (
	oldAttributes = map[string]int{"fillcolor": oldFill, "v:fill color": oldFill, "v:fill color2": oldFill2, "strokecolor": oldLine,
		"v:stroke color": oldLine, "v:stroke color2": oldLine2, "v:shadow color": oldShadow}
	oldCovers = map[string]int{"v:fill opacity": oldFill, "v:fill o:opacity2": oldFill2, "v:stroke opacity": oldLine, "v:shadow opacity": oldShadow}
	oldSame   = map[string]int{"fill": oldFill, "fillback": oldFill2, "line": oldLine, "lineback": oldLine2, "shadow": oldShadow,
		"lineorfill": oldLineOrFill, "fillthenline": oldFillThenLine}
)

// windowNames are the names of before 2010 for the colors of Windows, each before the one in [systemColors], in
// the order in which wincolor(0) counts them (Microsoft's notes on section 20.1.2.3).
const windowNames = "buttonface btnFace windowtext windowText menu menu highlight highlight highlighttext highlightText " +
	"captiontext captionText activecaption activeCaption buttonhighlight btnHighlight buttonshadow btnShadow buttontext btnText " +
	"graytext grayText inactivecaption inactiveCaption inactivecaptiontext inactiveCaptionText infobackground infoBk infotext infoText " +
	"menutext menuText scrollbar scrollBar window window windowframe windowFrame threedlightshadow 3dLight threeddarkshadow 3dDkShadow " +
	"activeborder activeBorder inactiveborder inactiveBorder background background appworkspace appWorkspace " +
	"threedface btnFace threedshadow btnShadow threedhighlight btnHighlight"

// oldColors are the digits of all colors that have a name there. LibreOffice takes the newer names too.
var oldColors = sync.OnceValue(func() map[string]string {
	colors := colorTable("aqua 00ffff black 000000 blue 0000ff fuchsia ff00ff gray 808080 green 008000 lime 00ff00 maroon 800000 " +
		"navy 000080 olive 808000 purple 800080 red ff0000 silver c0c0c0 teal 008080 white ffffff yellow ffff00")()
	names := strings.Fields(windowNames)
	for i := 0; i < len(names); i += 2 {
		digits := systemColors()[names[i+1]]
		for _, name := range []string{names[i], strings.ToLower(names[i+1]), "wincolor(" + strconv.Itoa(i/2) + ")"} {
			colors[name] = digits
		}
	}
	return colors
})

// say takes one of its colors as a file says it (section 20.1.2.3, and Microsoft's notes on it): its name, its
// digits or its numbers, or which of the others it is the same as, and behind a blank how it is changed, or its
// place in a palette. One that is none is the usual one, as in LibreOffice (decodeColor in
// oox/source/vml/vmlformatting.cxx).
func (l *oldLook) say(which int, value string) {
	value = strings.ToLower(value)
	name, change, _ := strings.Cut(value, " ")
	change, by, _ := strings.Cut(change, "(")
	by, _, _ = strings.Cut(by, ")")
	digits, isDigits := strings.CutPrefix(name, "#")
	if !isDigits {
		digits = oldColors()[name]
	}
	if strings.HasPrefix(name, "rgb(") {
		var r, g, b uint8
		if n, _ := fmt.Sscanf(value, "rgb(%d,%d,%d)", &r, &g, &b); n == 3 {
			digits = fmt.Sprintf("%02x%02x%02x", r, g, b)
		}
	}
	p := &l.paints[which]
	p.own, p.of, p.change, p.by = plainOld.paints[which].own, oldSame[name], change, numberOr(by, 0)
	if c, ok := hexColor(digits); ok && len(digits)%3 == 0 {
		p.own = c.recolored(change, p.by)
	}
}

// hue is one of its colors, whatever that covers. l is a copy, in which each that was asked for is its own: two
// could name one another.
func (l oldLook) hue(which int) color {
	p := l.paints[which]
	l.paints[which].of = 0
	switch {
	case p.of == 0:
		return p.own
	case p.of == oldLineOrFill && l.lined, p.of == oldFillThenLine && !l.filled:
		p.of = oldLine
	case p.of > oldPaints:
		p.of = oldFill
	}
	return l.hue(p.of).recolored(p.change, p.by)
}

// paint is one of its colors, with how much it covers.
func (l *oldLook) paint(which int) color {
	c := l.hue(which)
	c.a *= l.paints[which].covers
	return c
}

// recolored is a color after a change of those that Microsoft's notes on section 20.1.2.3 have, or itself after any other.
func (c color) recolored(change string, by float64) color {
	part := func(v float64) float64 {
		switch v *= 255; change {
		case "darken":
			v *= by / 256
		case "lighten":
			v = 255 - (255-v)*by/256
		case "add":
			v += by
		case "subtract":
			v -= by
		case "reversesubtract":
			v = by - v
		case "blackwhite":
			if v < by {
				return 0
			}
			return 1
		case "invert":
			v = 255 - v
		case "invert128":
			v = math.Mod(v+128, 256)
		}
		return max(0, min(v/255, 1))
	}
	if change == "grayscale" {
		return c.changed([]colorStep{{how: "gray"}})
	}
	return color{r: part(c.r), g: part(c.g), b: part(c.b), a: c.a}
}

// oldRun is the color of all stops in a list such as "0 red;.5 #f00", or one that is not known where they differ.
func oldRun(r *reader, list string) (all *color) {
	for stop := range strings.SplitSeq(list, ";") {
		_, said, ok := strings.Cut(strings.TrimSpace(stop), " ")
		if !ok || !r.spend(workKept) {
			continue
		}
		l := plainOld
		l.say(oldFill, said)
		c := l.hue(oldFill)
		if all != nil && c.isSeenOn(*all) {
			return &pattern
		}
		all = cmp.Or(all, &c)
	}
	return all
}

// fractionOf is a number that says how much of a whole something is: as it is, in parts of which the whole has 65,536
// with an f behind them, or in percent (Microsoft's notes on section 19.1.2.5). usual is the one for no number, which
// LibreOffice takes for none of these parts (lclDecodeOpacity in vmlshapecontext.cxx).
func fractionOf(text string, usual float64) float64 {
	if parts, isParts := strings.CutSuffix(text, "f"); isParts {
		return numberOr(parts, 0) / 65_536
	}
	percent, isPercent := strings.CutSuffix(text, "%")
	if isPercent {
		return numberOr(percent, 100*usual) / 100
	}
	return numberOr(text, usual)
}
