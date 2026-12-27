package mailread

import (
	"math"
	"strconv"
	"strings"
	"sync"
)

// number reads the number that value begins with, and returns what stands behind it.
func number(value string) (n float64, unit string, ok bool) {
	end := 0
	digits := func() {
		for end < len(value) && '0' <= value[end] && value[end] <= '9' {
			end++
			ok = true
		}
	}
	if strings.HasPrefix(value, "-") || strings.HasPrefix(value, "+") {
		end++
	}
	digits()
	if strings.HasPrefix(value[end:], ".") {
		end++
		digits()
	}
	if whole := end; ok && strings.HasPrefix(value[end:], "e") { // 1e3px, but not 1em
		end++
		if strings.HasPrefix(value[end:], "-") || strings.HasPrefix(value[end:], "+") {
			end++
		}
		if from := end; from == len(value) || value[from] < '0' || value[from] > '9' {
			end = whole
		} else {
			digits()
		}
	}
	n, err := strconv.ParseFloat(value[:end], 64)
	return n, value[end:], ok && err == nil && !math.IsInf(n, 0)
}

// length is a CSS length in pixels, in letters of size em and in a box whose size is
// whole. A number without a unit is one of pixels, as in a page without a doctype.
func length(value string, em, whole float64) (px float64, ok bool) {
	if inner, isSum := strings.CutPrefix(value, "calc("); isSum {
		value = strings.TrimSpace(strings.TrimSuffix(inner, ")"))
	}
	n, unit, ok := number(value)
	if !ok {
		return 0, false
	}
	switch unit {
	case "px", "":
		return n, true
	case "pt":
		return n * 4 / 3, true
	case "pc":
		return n * 16, true
	case "in":
		return n * 96, true
	case "cm":
		return n * 96 / 2.54, true
	case "mm":
		return n * 9.6 / 2.54, true
	case "q":
		return n * 2.4 / 2.54, true
	case "em":
		return n * em, true
	case "ex", "ch":
		return n * em / 2, true
	case "rem":
		return n * 16, true
	case "%":
		return n * whole / 100, true
	case "vw", "vmax":
		return n * screen / 100, true
	case "vh", "vmin":
		return n * screen * 0.7 / 100, true
	}
	return 0, false
}

// fontSize is how large letters are, in pixels, inside ones that are parent large.
func fontSize(value string, parent float64) (px float64, ok bool) {
	switch value {
	case "xx-small":
		return 9, true
	case "x-small":
		return 10, true
	case "small":
		return 13, true
	case "medium":
		return 16, true
	case "large":
		return 18, true
	case "x-large":
		return 24, true
	case "xx-large", "xxx-large":
		return 32, true
	case "smaller":
		return parent / 1.2, true
	case "larger":
		return parent * 1.2, true
	}
	px, ok = length(value, parent, parent)
	return px, ok && px >= 0
}

// fraction is a number from 0 to 1, or a percentage.
func fraction(value string) (float64, bool) {
	n, unit, ok := number(value)
	if unit == "%" {
		n, unit = n/100, ""
	}
	return min(max(n, 0), 1), ok && unit == ""
}

// color is a color by its parts from 0 to 1, a how much of what is behind it it covers.
type color struct{ r, g, b, a float64 }

var white, black = color{1, 1, 1, 1}, color{0, 0, 0, 1}

// over is how c looks on what is behind it.
func (c color) over(behind color) color {
	mix := func(front, back float64) float64 { return front*c.a + back*(1-c.a) }
	return color{mix(c.r, behind.r), mix(c.g, behind.g), mix(c.b, behind.b), 1}
}

// contrast is how much two colors differ, from 1 for one and the same to 21 for black and
// white, by the rule of WCAG 2 for the text of a page.
func contrast(a, b color) float64 {
	light := func(c color) float64 {
		linear := func(v float64) float64 {
			if v <= 0.04045 {
				return v / 12.92
			}
			return math.Pow((v+0.055)/1.055, 2.4)
		}
		return 0.2126*linear(c.r) + 0.7152*linear(c.g) + 0.0722*linear(c.b)
	}
	la, lb := light(a), light(b)
	return (max(la, lb) + 0.05) / (min(la, lb) + 0.05)
}

// colorOf reads a color as CSS writes one, in lower case.
func colorOf(value string) (color, bool) {
	if hex, ok := strings.CutPrefix(value, "#"); ok {
		return hexColor(hex)
	}
	if value == "transparent" {
		return color{}, true
	}
	if hex, ok := namedColors()[value]; ok {
		return hexColor(hex)
	}
	name, inside, ok := strings.Cut(value, "(")
	inside, closed := strings.CutSuffix(inside, ")")
	parts := strings.FieldsFunc(inside, func(c rune) bool { return c == ' ' || c == ',' || c == '/' })
	if !ok || !closed || len(parts) < 3 || len(parts) > 4 {
		return color{}, false
	}
	alpha := 1.0
	if len(parts) == 4 {
		if alpha, ok = fraction(parts[3]); !ok {
			return color{}, false
		}
	}
	var n [3]float64
	for i, p := range parts[:3] {
		v, unit, ok := number(p)
		switch {
		case !ok || unit != "" && unit != "%" && (unit != "deg" || i > 0):
			return color{}, false
		case strings.HasPrefix(name, "hsl"):
			if n[i] = v / 100; i == 0 {
				n[i] = v
			}
		case unit == "%":
			n[i] = v / 100
		default:
			n[i] = v / 255
		}
	}
	switch name {
	case "rgb", "rgba":
	case "hsl", "hsla":
		n = fromHSL(n[0], min(max(n[1], 0), 1), min(max(n[2], 0), 1))
	default:
		return color{}, false
	}
	for i := range n {
		n[i] = min(max(n[i], 0), 1)
	}
	return color{n[0], n[1], n[2], alpha}, true
}

// fromHSL is the red, green and blue of a color given by hue, saturation and lightness
// (CSS Color, section 7.1).
func fromHSL(hue, saturation, light float64) (rgb [3]float64) {
	hue = math.Mod(math.Mod(hue, 360)+360, 360)
	for i, n := range []float64{0, 8, 4} {
		k := math.Mod(n+hue/30, 12)
		rgb[i] = light - saturation*min(light, 1-light)*max(-1, min(k-3, 9-k, 1))
	}
	return rgb
}

// hexColor reads three, four, six or eight hexadecimal digits.
func hexColor(hex string) (color, bool) {
	if len(hex) == 3 || len(hex) == 4 {
		var twice strings.Builder
		for _, c := range hex {
			twice.WriteString(strings.Repeat(string(c), 2))
		}
		hex = twice.String()
	}
	if len(hex) == 6 {
		hex += "ff"
	}
	if len(hex) != 8 {
		return color{}, false
	}
	var parts [4]float64
	for i := range parts {
		b, ok := hexed(hex[2*i], hex[2*i+1])
		if !ok {
			return color{}, false
		}
		parts[i] = float64(b) / 255
	}
	return color{parts[0], parts[1], parts[2], parts[3]}, true
}

// oldColor reads the color of an attribute such as bgcolor, which stands for one whatever
// is written there (HTML, section 2.3.6, the rules for a legacy color value).
func oldColor(value string) (color, bool) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" || value == "transparent" {
		return color{}, false
	}
	if hex, ok := namedColors()[value]; ok {
		return hexColor(hex)
	}
	if len(value) == 4 && value[0] == '#' {
		if c, ok := hexColor(value[1:]); ok {
			return c, true
		}
	}
	digits := []byte(strings.TrimPrefix(value[:min(len(value), 128)], "#"))
	for i, c := range digits {
		if hexDigit(c) < 0 {
			digits[i] = '0'
		}
	}
	for len(digits) == 0 || len(digits)%3 > 0 {
		digits = append(digits, '0')
	}
	size := len(digits) / 3
	from := max(0, size-8) // of each third its last eight digits, from the first that says something
	for size-from > 2 && digits[from] == '0' && digits[size+from] == '0' && digits[2*size+from] == '0' {
		from++
	}
	var hex strings.Builder
	for third := range 3 {
		part := digits[third*size+from : third*size+min(size, from+2)]
		hex.WriteString(strings.Repeat("0", 2-len(part)) + string(part))
	}
	return hexColor(hex.String())
}

// namedColors are the colors that have a name in CSS, those of a window among them, as
// Chromium computes them.
var namedColors = sync.OnceValue(func() map[string]string {
	words := strings.Fields(colorNames)
	names := make(map[string]string, len(words)/2)
	for i := 0; i < len(words); i += 2 {
		names[words[i]] = words[i+1]
	}
	return names
})

const colorNames = "accentcolor 0075ff accentcolortext ffffff activeborder 000000 activecaption ffffff activetext ff0000 " +
	"aliceblue f0f8ff antiquewhite faebd7 appworkspace ffffff aqua 00ffff aquamarine 7fffd4 azure f0ffff " +
	"background ffffff beige f5f5dc bisque ffe4c4 black 000000 blanchedalmond ffebcd blue 0000ff blueviolet 8a2be2 " +
	"brown a52a2a burlywood deb887 buttonborder 000000 buttonface efefef buttonhighlight efefef buttonshadow efefef " +
	"buttontext 000000 cadetblue 5f9ea0 canvas ffffff canvastext 000000 captiontext 000000 chartreuse 7fff00 " +
	"chocolate d2691e coral ff7f50 cornflowerblue 6495ed cornsilk fff8dc crimson dc143c cyan 00ffff darkblue 00008b " +
	"darkcyan 008b8b darkgoldenrod b8860b darkgray a9a9a9 darkgreen 006400 darkgrey a9a9a9 darkkhaki bdb76b " +
	"darkmagenta 8b008b darkolivegreen 556b2f darkorange ff8c00 darkorchid 9932cc darkred 8b0000 darksalmon e9967a " +
	"darkseagreen 8fbc8f darkslateblue 483d8b darkslategray 2f4f4f darkslategrey 2f4f4f darkturquoise 00ced1 " +
	"darkviolet 9400d3 deeppink ff1493 deepskyblue 00bfff dimgray 696969 dimgrey 696969 dodgerblue 1e90ff " +
	"field ffffff fieldtext 000000 firebrick b22222 floralwhite fffaf0 forestgreen 228b22 fuchsia ff00ff " +
	"gainsboro dcdcdc ghostwhite f8f8ff gold ffd700 goldenrod daa520 gray 808080 graytext 808080 green 008000 " +
	"greenyellow adff2f grey 808080 highlight 0041c6 highlighttext ffffff honeydew f0fff0 hotpink ff69b4 " +
	"inactiveborder 000000 inactivecaption ffffff inactivecaptiontext 808080 indianred cd5c5c indigo 4b0082 " +
	"infobackground ffffff infotext 000000 ivory fffff0 khaki f0e68c lavender e6e6fa lavenderblush fff0f5 " +
	"lawngreen 7cfc00 lemonchiffon fffacd lightblue add8e6 lightcoral f08080 lightcyan e0ffff " +
	"lightgoldenrodyellow fafad2 lightgray d3d3d3 lightgreen 90ee90 lightgrey d3d3d3 lightpink ffb6c1 " +
	"lightsalmon ffa07a lightseagreen 20b2aa lightskyblue 87cefa lightslategray 778899 lightslategrey 778899 " +
	"lightsteelblue b0c4de lightyellow ffffe0 lime 00ff00 limegreen 32cd32 linen faf0e6 linktext 0000ee " +
	"magenta ff00ff mark ffff00 marktext 000000 maroon 800000 mediumaquamarine 66cdaa mediumblue 0000cd " +
	"mediumorchid ba55d3 mediumpurple 9370db mediumseagreen 3cb371 mediumslateblue 7b68ee mediumspringgreen 00fa9a " +
	"mediumturquoise 48d1cc mediumvioletred c71585 menu ffffff menutext 000000 midnightblue 191970 mintcream f5fffa " +
	"mistyrose ffe4e1 moccasin ffe4b5 navajowhite ffdead navy 000080 oldlace fdf5e6 olive 808000 olivedrab 6b8e23 " +
	"orange ffa500 orangered ff4500 orchid da70d6 palegoldenrod eee8aa palegreen 98fb98 paleturquoise afeeee " +
	"palevioletred db7093 papayawhip ffefd5 peachpuff ffdab9 peru cd853f pink ffc0cb plum dda0dd powderblue b0e0e6 " +
	"purple 800080 rebeccapurple 663399 red ff0000 rosybrown bc8f8f royalblue 4169e1 saddlebrown 8b4513 " +
	"salmon fa8072 sandybrown f4a460 scrollbar ffffff seagreen 2e8b57 seashell fff5ee selecteditem 1967d2 " +
	"selecteditemtext ffffff sienna a0522d silver c0c0c0 skyblue 87ceeb slateblue 6a5acd slategray 708090 " +
	"slategrey 708090 snow fffafa springgreen 00ff7f steelblue 4682b4 tan d2b48c teal 008080 thistle d8bfd8 " +
	"threeddarkshadow 000000 threedface efefef threedhighlight 000000 threedlightshadow 000000 threedshadow 000000 " +
	"tomato ff6347 turquoise 40e0d0 violet ee82ee visitedtext 551a8b wheat f5deb3 white ffffff whitesmoke f5f5f5 " +
	"window ffffff windowframe 000000 windowtext 000000 yellow ffff00 yellowgreen 9acd32"
