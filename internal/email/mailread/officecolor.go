package mailread

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"
)

// colorStep is one change of a color, such as lighter by a fifth. An office file writes them behind
// a color, and each begins with what the one before it gave.
type colorStep struct {
	how string  // one of colorSteps, or nothing for one that nobody knows
	by  float64 // its number: a share of one, or of a hue its degrees
}

// colorSteps are all that there are (ECMA-376, part 1, section 20.1.2.3).
var colorSteps = strings.Fields("alpha alphaOff alphaMod tint shade comp inv gray gamma invGamma hue hueOff hueMod sat satOff satMod " +
	"lum lumOff lumMod red redOff redMod green greenOff greenMod blue blueOff blueMod")

// stepWork is what taking one costs: up to half a microsecond, where a color has to be written in
// other numbers for it.
const stepWork = 50

// stepOf reads a step from an element and the attribute that has its number. Only a color that
// covers what is behind it may leave that out.
func stepOf(how string, e *officeTag, number string) colorStep {
	known := slices.Index(colorSteps, how)
	if known < 0 {
		return colorStep{}
	}
	s := colorStep{colorSteps[known], e.share(number, 100_000, math.NaN())}
	switch {
	case isAmong(how, " comp inv gray gamma invGamma "): // which have none
		s.by = 0
	case how == "hue" || how == "hueOff":
		s.by = e.number(number, math.NaN()) / 60_000
	case e.name == "w14:alpha": // how much is seen of what is behind it: a shadow has 60,000 here and 40,000 there
		s.by = 1 - e.share(number, 100_000, 0)
	case how == "alpha":
		s.by = e.share(number, 100_000, 1)
	}
	return s
}

// changed is c after some steps. The format says what each does, but not with which numbers. That
// was read off the pictures of their first slide that presentations have from PowerPoint (the
// tests have some): a tint and a shade mix the light of a color with white and with black, and the
// lightness and the saturation are those of its digits. What no public file has is as LibreOffice
// does it (oox/source/drawingml/color.cxx): inv by its light, comp by its hue, gray by its digits.
func (c color) changed(by []colorStep) color {
	const digits, light, hues = 0, 1, 2 // what the three numbers are now
	parts, form := [3]float64{c.r, c.g, c.b}, digits
	each := func(do func(v float64) float64) {
		for i, v := range parts {
			parts[i] = do(v)
		}
	}
	as := func(want int) {
		switch {
		case form == want:
			return
		case form == light:
			each(digitOf)
		case form == hues:
			parts = fromHSL(parts[0], parts[1], parts[2])
		}
		switch form = want; want {
		case light:
			each(lightOf)
		case hues:
			parts = toHSL(parts[0], parts[1], parts[2])
		}
	}
	for _, s := range by {
		if math.IsNaN(s.by) || math.Abs(s.by) > math.MaxInt32/60_000 { // the numbers of the format have 32 bits
			s.how = ""
		}
		what, isFactor := strings.CutSuffix(s.how, "Mod")
		what, isMore := strings.CutSuffix(what, "Off")
		set := func(v *float64) {
			switch {
			case isFactor:
				*v *= s.by
			case isMore:
				*v += s.by
			default:
				*v = s.by
			}
		}
		switch what {
		case "alpha":
			set(&c.a)
			c.a = max(0, min(c.a, 1))
		case "red", "green", "blue":
			as(light)
			set(&parts[strings.IndexByte("rgb", what[0])])
		case "hue", "sat", "lum":
			as(hues)
			set(&parts[strings.IndexByte("hsl", what[0])])
		case "comp":
			as(hues)
			parts[0] += 180
		case "gray":
			as(digits)
			gray := 0.22*parts[0] + 0.72*parts[1] + 0.06*parts[2]
			parts = [3]float64{gray, gray, gray}
		case "tint":
			as(light)
			each(func(v float64) float64 { return 1 - s.by*(1-v) })
		case "shade":
			as(light)
			each(func(v float64) float64 { return s.by * v })
		case "inv":
			as(light)
			each(func(v float64) float64 { return 1 - v })
		case "gamma":
			as(light)
			each(digitOf)
		case "invGamma":
			as(light)
			each(lightOf)
		default:
			c.any = true
		}
		hue := onCircle(parts[0])
		each(func(v float64) float64 { return max(0, min(v, 1)) })
		if form == hues {
			parts[0] = hue
		}
	}
	as(digits)
	c.r, c.g, c.b = parts[0], parts[1], parts[2]
	return c
}

// changed is the color c after some steps, and is paid for each time: a layout has a list of them
// once, and the letters of every slide may go through it.
func (o *officeFile) changed(c color, by []colorStep) color {
	if !o.r.spend(stepWork * len(by)) {
		return pattern
	}
	return c.changed(by)
}

// shaded is that too. In a presentation each slide says what a name of a color means, so the steps
// from one that has a name are kept for these ([slideLook.named]).
func (o *officeFile) shaded(c color, by []colorStep) color {
	if o.shades != nil && c.name != 0 && len(by) > 0 {
		c.shade = uint32(len(o.shades))
		o.shades = append(o.shades, by)
	}
	return o.changed(c, by)
}

// readColor reads the color that the element e says, which was begun last, and the steps that
// change it (ECMA-376, part 1, section 20.1.2.3).
func (o *officeFile) readColor(x *officeXML, e *officeTag) (c color, by []colorStep) {
	c = pattern
	digits, name := "", e.attr("val")
	switch e.name {
	case "a:srgbClr", "w14:srgbClr":
		digits = name
	case "a:sysClr": // which a program shows by its name, whatever it was where the file was written
		digits = cmp.Or(systemColors()[name], e.attr("lastClr"))
	case "a:prstClr":
		digits = cmp.Or(namedColors()[strings.ToLower(name)], namedColors()[strings.ToLower(longNames.Replace(name))])
	case "a:schemeClr", "w14:schemeClr":
		c = *o.themed(name)
	case "a:scrgbClr": // by its light, of which black has none
		c = black
		by = []colorStep{stepOf("red", e, "r"), stepOf("green", e, "g"), stepOf("blue", e, "b")}
	case "a:hslClr":
		c = black
		by = []colorStep{stepOf("hue", e, "hue"), stepOf("sat", e, "sat"), stepOf("lum", e, "lum")}
	}
	if digits != "" {
		c = sixDigits(digits)
	}
	x.each(func(e *officeTag) {
		by = append(by, stepOf(strings.TrimPrefix(strings.TrimPrefix(e.name, "a:"), "w14:"), e, "val"))
	})
	return c, by
}

// painted is what the fill of a theme with a number looks like where a shape gives it the color fill, on a slide or, where s
// is nil, on none. It can have a color that it has whichever that is. One that is more than one color is not known.
func (o *officeFile) painted(t *officeTheme, s *slideLook, fill *color, number int) *color {
	own, ok := t.fills[number]
	switch {
	case number == 0:
		return s.named(fill)
	case !ok:
		return &pattern
	case !own.isGiven:
		fill = &own.color
	}
	return new(o.changed(*s.named(fill), own.by))
}

// areOne is whether nobody can tell two colors apart, whatever lies behind them. On a slide each name can turn out to be
// any color.
func (o *officeFile) areOne(a, b *color) bool {
	if o.shades != nil && (a.name != 0 || b.name != 0) {
		return a.name == b.name && slices.Equal(o.shades[a.shade], o.shades[b.shade])
	}
	return !a.on(&white).isSeenOn(*b.on(&white)) && !a.on(&black).isSeenOn(*b.on(&black))
}

// longNames makes the names of colors those that CSS has for the same ones. What Office calls
// transparent is white there (Microsoft's notes on section 20.1.10.48).
var longNames = strings.NewReplacer("dk", "dark", "lt", "light", "med", "medium", "transparent", "white")

// systemColors are the colors of Windows for its own windows, as Windows 10 and 11 have them where
// nobody chose others, by their names in a file (section 20.1.10.58 of the format).
var systemColors = colorTable("3dDkShadow 696969 3dLight e3e3e3 activeBorder b4b4b4 activeCaption 99b4d1 appWorkspace ababab background 000000 " +
	"btnFace f0f0f0 btnHighlight ffffff btnShadow a0a0a0 btnText 000000 captionText 000000 gradientActiveCaption b9d1ea " +
	"gradientInactiveCaption d7e4f2 grayText 6d6d6d highlight 0078d7 highlightText ffffff hotLight 0066cc inactiveBorder f4f7fc " +
	"inactiveCaption bfcddb inactiveCaptionText 000000 infoBk ffffe1 infoText 000000 menu f0f0f0 menuBar f0f0f0 menuHighlight 0078d7 " +
	"menuText 000000 scrollBar c8c8c8 window ffffff windowFrame 646464 windowText 000000")

// themeColors are the names of the colors that a theme has, in the order in which Excel counts them.
var themeColors = strings.Fields("lt1 dk1 lt2 dk2 accent1 accent2 accent3 accent4 accent5 accent6 hlink folHlink")

// themeNames are the names of a theme's colors for the ones that texts use beside them.
var themeNames = map[string]string{
	"background1": "lt1", "bg1": "lt1", "light1": "lt1", "text1": "dk1", "tx1": "dk1", "dark1": "dk1",
	"background2": "lt2", "bg2": "lt2", "light2": "lt2", "text2": "dk2", "tx2": "dk2", "dark2": "dk2",
	"hyperlink": "hlink", "followedHyperlink": "folHlink",
}

// themed is the color of the theme with a name. One that the file does not say is not known.
func (o *officeFile) themed(name string) *color {
	c, ok := o.theme.colors[cmp.Or(o.names[name], themeNames[name], name)]
	if !ok {
		c = pattern
	}
	c.name = colorName(name)
	return &c
}

// sixDigits is the color that an office file says in digits, of which it has six. The three of a page
// say none here.
func sixDigits(digits string) color {
	digits = strings.TrimSpace(digits)
	if c, ok := hexColor(digits); ok && len(digits) == 6 {
		return c
	}
	return pattern
}

// inked is the color that a tag of Word says: by its name in the theme, which can be one of its
// tints or shades, or else in digits (section 17.3.2.6 of the format). Where both are said the
// shade does not count (Microsoft's notes on that section). It is nil where the tag leaves the
// color to the program.
func (o *officeFile) inked(e *officeTag, digits, theme string) *color {
	name := e.attr(theme)
	if name == "" || name == "none" {
		own := e.attr(digits)
		if own == "" || own == "auto" {
			return nil
		}
		return new(sixDigits(own))
	}
	// Beside a themeColor stands a themeTint, and beside a themeFill a themeFillTint.
	tint, shade := e.attr(strings.TrimSuffix(theme, "Color")+"Tint"), e.attr(strings.TrimSuffix(theme, "Color")+"Shade")
	by, kept := 0.0, cmp.Or(tint, shade)
	if kept != "" {
		share, err := strconv.ParseUint(strings.TrimSpace(kept), 16, 8)
		if err != nil {
			return &pattern
		}
		if by = 1 - float64(share)/255; tint == "" {
			by = -by
		}
	}
	return new(o.changed(*o.themed(name), lit(by)))
}

// lit are the steps by which Word and Excel make a color lighter: by so much of what its lightness
// lacks to white. Where by is below 0 it gets darker, by so much of what it has.
func lit(by float64) []colorStep {
	if by == 0 {
		return nil
	}
	return []colorStep{{"lumMod", 1 - math.Abs(by)}, {"lumOff", max(by, 0)}}
}
