package mailread

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"sync"
)

// length is how long something is, worked out as far as that can be without knowing where
// it stands: a sum of pixels, of the size of the letters around it and of those of the
// page, and of a share of the box that it stands in.
type length struct{ px, em, rem, share float64 }

// in is a length in pixels, in letters of size em and in a box whose size is whole. The
// letters of the page are taken to have the size that nothing says otherwise.
func (l length) in(em, whole float64) float64 {
	return l.px + l.em*em + l.rem*fontMedium + l.share*whole
}

func (l length) plus(o length) length {
	return length{l.px + o.px, l.em + o.em, l.rem + o.rem, l.share + o.share}
}

func (l length) times(n float64) length { return length{l.px * n, l.em * n, l.rem * n, l.share * n} }

// ofUnit is a number with a unit. Those of the window are ones of its size, which is known.
func ofUnit(n float64, unit string) (length, bool) {
	switch unit {
	case "px":
		return length{px: n}, true
	case "pt":
		return length{px: n * 4 / 3}, true
	case "pc":
		return length{px: n * 16}, true
	case "in":
		return length{px: n * 96}, true
	case "cm":
		return length{px: n * 96 / 2.54}, true
	case "mm":
		return length{px: n * 9.6 / 2.54}, true
	case "q":
		return length{px: n * 2.4 / 2.54}, true
	case "em", "ic":
		return length{em: n}, true
	case "ex", "ch", "cap": // about half of one
		return length{em: n / 2}, true
	case "lh": // and about a fifth more than one
		return length{em: n * 1.2}, true
	case "rem", "ric":
		return length{rem: n}, true
	case "rex", "rch", "rcap":
		return length{rem: n / 2}, true
	case "rlh":
		return length{rem: n * 1.2}, true
	case "%":
		return length{share: n / 100}, true
	}
	// Those of the window, which on a phone has several sizes, and of a box that is asked
	// for its own, which is at most as large.
	switch strings.TrimPrefix(strings.TrimPrefix(unit, "cq"), string(unit[0])) {
	case "vw", "vi", "vmax", "w", "i", "max":
		return length{px: n * screen / 100}, true
	case "vh", "vb", "vmin", "h", "b", "min":
		return length{px: n * screenHigh / 100}, true
	}
	return length{}, false
}

// lengthOf reads a value that is a length, or a share. bare is whether a number needs no
// unit, as in a page of old.
func lengthOf(value []token, bare bool) (length, bool) {
	if len(value) == 1 && value[0].kind == tokenNumber {
		if n := value[0].n; value[0].text == "" {
			return length{px: n}, bare || n == 0
		}
		return ofUnit(value[0].n, value[0].text)
	}
	s := sums{value: value}
	a, ok := s.operand(0)
	return a.length, ok && !a.plain && s.at == len(value) && value[0].kind == tokenFunction
}

// amount is what a part of a calc() comes to: a length, or a number, which stands in px.
type amount struct {
	length
	plain bool
}

// sums works out what stands in a function such as calc() (CSS Values, section 10).
type sums struct {
	value []token
	at    int
}

// next is the next token, and whether a blank stands before it.
func (s *sums) next() (t token, blank bool) {
	for s.at < len(s.value) && s.value[s.at].kind == tokenBlank {
		s.at, blank = s.at+1, true
	}
	if s.at < len(s.value) {
		t = s.value[s.at]
		s.at++
	}
	return t, blank
}

// sum reads a sum up to the bracket or the comma behind it, which it returns.
func (s *sums) sum(depth int) (total amount, end tokenKind, ok bool) {
	total, t, blank, ok := s.product(depth)
	for ok && blank && (t.kind == '+' || t.kind == '-') && s.at < len(s.value) && s.value[s.at].kind == tokenBlank {
		var more amount
		how := t.kind
		if more, t, blank, ok = s.product(depth); more.plain != total.plain {
			return total, t.kind, false
		}
		if how == '-' {
			more.length = more.times(-1)
		}
		total.length = total.plus(more.length)
	}
	return total, t.kind, ok
}

// product reads what is multiplied and divided, and returns the token behind it.
func (s *sums) product(depth int) (total amount, t token, blank, ok bool) {
	total, ok = s.operand(depth)
	for t, blank = s.next(); ok && (t.kind == '*' || t.kind == '/'); t, blank = s.next() {
		var more amount
		how := t.kind
		more, ok = s.operand(depth)
		switch {
		case how == '/' && more.plain && more.px != 0:
			total.length = total.times(1 / more.px)
		case how == '*' && more.plain:
			total.length = total.times(more.px)
		case how == '*' && total.plain:
			total = amount{more.times(total.px), false}
		default:
			return total, t, blank, false
		}
	}
	return total, t, blank, ok
}

// operand reads a number, a length, a sum in brackets, or a function.
func (s *sums) operand(depth int) (amount, bool) {
	t, _ := s.next()
	switch {
	case t.kind == tokenNumber && t.text == "":
		return amount{length{px: t.n}, true}, true
	case t.kind == tokenNumber:
		l, ok := ofUnit(t.n, t.text)
		return amount{l, false}, ok
	case t.is("infinity"): // as far as a screen is concerned
		return amount{length{px: math.MaxInt32}, true}, true
	case t.is("-infinity"):
		return amount{length{px: math.MinInt32}, true}, true
	case t.kind != '(' && t.kind != tokenFunction || depth == maxBlocks:
		return amount{}, false
	}
	var parts []amount
	for {
		part, end, ok := s.sum(depth + 1)
		if !ok || end != ',' && end != ')' && end != tokenEnd || len(parts) > 0 && part.plain != parts[0].plain {
			return amount{}, false
		}
		if parts = append(parts, part); end != ',' {
			break
		}
	}
	// Which of several is the largest is told in letters of the usual size.
	size := func(a, b amount) int {
		return int(math.Copysign(1, a.in(fontMedium, screen)-b.in(fontMedium, screen)))
	}
	switch {
	case len(parts) == 1 && (t.kind == '(' || t.text == "calc" || t.text == "-webkit-calc"):
		return parts[0], true
	case t.text == "min":
		return slices.MinFunc(parts, size), true
	case t.text == "max":
		return slices.MaxFunc(parts, size), true
	case t.text == "clamp" && len(parts) == 3:
		return slices.MaxFunc([]amount{parts[0], slices.MinFunc(parts[1:], size)}, size), true
	}
	return amount{}, false
}

// numberOf reads a value that is a number without a unit.
func numberOf(value []token) (float64, bool) {
	s := sums{value: value}
	a, ok := s.operand(0)
	return a.px, ok && a.plain && s.at == len(value) && value[0].kind != '('
}

// percentOf reads a value that is a percentage, as a share of one.
func percentOf(value []token) (float64, bool) {
	l, ok := lengthOf(value, false)
	return l.share, ok && (l.share != 0 && l == length{share: l.share} || len(value) == 1 && value[0].text == "%")
}

// shareOf reads a number from 0 to 1, or a percentage. One beyond is taken for the nearest.
func shareOf(value []token) (float64, bool) {
	n, ok := numberOf(value)
	if !ok {
		n, ok = percentOf(value)
	}
	return min(max(n, 0), 1), ok
}

// fontMedium is how large the letters are, in pixels, of which nothing says how large.
const fontMedium = 16

// fontSizes are the sizes of letters that have a name.
var fontSizes = map[string]length{
	"xx-small": {px: 9}, "x-small": {px: 10}, "small": {px: 13}, "medium": {px: fontMedium}, "large": {px: 18}, "x-large": {px: 24},
	"xx-large": {px: 32}, "xxx-large": {px: 48}, "smaller": {em: 1 / 1.2}, "larger": {em: 1.2}, "math": {em: 1},
}

// fontSizeOf reads how large letters are. A share is one of the size around them.
func fontSizeOf(value []token, bare bool) (length, bool) {
	if len(value) == 1 && value[0].kind == tokenName {
		l, ok := fontSizes[lowered(value[0].text)]
		return l, ok
	}
	l, ok := lengthOf(value, bare)
	return length{l.px, l.em + l.share, l.rem, 0}, ok && !isBelow(value)
}

// isBelow is whether a value is written as less than nothing, which no size is. One that is
// worked out to be so counts as nothing.
func isBelow(value []token) bool {
	return len(value) == 1 && value[0].kind == tokenNumber && value[0].n < 0
}

// color is a color by its parts from 0 to 1, a how much of what is behind it it covers.
type color struct {
	r, g, b, a float64
	ink        bool   // whether it is that of the letters, whichever they have
	any        bool   // whether it is one that this package can't work out
	name       uint8  // which of [slideColors] an office file calls it, or 0. A string would make each color of a page larger
	shade      uint32 // and which of the shades of that, by its place in [officeFile], or 0 for the color itself
}

var white, black = color{r: 1, g: 1, b: 1, a: 1}, color{a: 1}

// over is how c looks on what is behind it.
func (c color) over(behind color) color {
	mix := func(front, back float64) float64 { return front*c.a + back*(1-c.a) }
	return color{r: mix(c.r, behind.r), g: mix(c.g, behind.g), b: mix(c.b, behind.b), a: 1, any: c.any || behind.any && c.a < 1}
}

// on is what a fill looks like on what is behind it, which is not known where nobody has said it.
func (c *color) on(behind *color) *color {
	if c.a > 1-faint {
		return c
	}
	return new(c.over(*cmp.Or(behind, &pattern)))
}

// contrast is how much two colors differ, from 1 for one and the same. light goes by how light they
// are, up to 21 for black and white (WCAG 2, for the text of a page), and red by their red against
// their green, by which everybody reads red words in a blue box that is as light as they are. Where
// two differ in their blue alone, as yellow does from white, people see that there is a letter but
// hardly which.
func contrast(a, b color) (light, red float64) {
	// What the eye gets of a color, all in all and as red against green: by its cells for long
	// waves and for middle ones, in the numbers of Hunt, Pointer and Estevez. To each comes some
	// light of the room, and twice as much where red is asked: nobody tells a dark red from black.
	seen := func(c color) (light, red float64) {
		r, g, b := lightOf(c.r), lightOf(c.g), lightOf(c.b)
		return 0.2126*r + 0.7152*g + 0.0722*b + 0.05, (0.3140*r + 0.6395*g + 0.0465*b + 0.1) / (0.1554*r + 0.7579*g + 0.0867*b + 0.1)
	}
	lightA, redA := seen(a)
	lightB, redB := seen(b)
	return max(lightA/lightB, lightB/lightA), max(redA/redB, redB/redA)
}

// isSeenOn is whether letters in the color c can be told from what is behind them. A color that is
// not known differs from every other.
func (c color) isSeenOn(behind color) bool {
	c = c.over(behind)
	light, red := contrast(c, behind)
	return c.any || behind.any || light >= noContrast || red >= noRedness
}

// lightOf is how much light a part of a color gives, from what its digits say, which they do by a
// curve (sRGB, IEC 61966-2-1). digitOf is the reverse.
func lightOf(digit float64) float64 {
	if digit <= 0.04045 {
		return digit / 12.92
	}
	return math.Pow((digit+0.055)/1.055, 2.4)
}

func digitOf(light float64) float64 {
	if light <= 0.0031308 {
		return light * 12.92
	}
	return 1.055*math.Pow(light, 1/2.4) - 0.055
}

// newColors are the functions that give a color in another way than by red, green and blue
// or by its hue.
const newColors = " color color-mix contrast-color hwb lab lch light-dark oklab oklch "

// colorOf reads a color. bare is whether the six digits of one need no # before them, as in
// a page of old.
func colorOf(value []token, bare bool) (color, bool) {
	if len(value) == 0 {
		return color{}, false
	}
	t := value[0]
	switch {
	case t.kind == tokenFunction && blockEnd(value, 0) == len(value):
		if inside := trimmed(value[1 : len(value)-1]); isAmong(t.text, newColors) || len(inside) > 0 && inside[0].is("from") {
			return color{a: 1, any: true}, len(inside) > 0
		}
		return colorIn(t.text, value[1:len(value)-1])
	case len(value) != 1:
		return color{}, false
	case t.kind == tokenHash || t.kind == tokenDigits:
		return hexColor(t.text)
	case t.is("transparent"):
		return color{}, true
	case t.is("currentcolor"):
		return color{a: 1, ink: true}, true
	case t.kind == tokenName:
		if hex, ok := namedColors()[lowered(t.text)]; ok {
			return hexColor(hex)
		}
	}
	digits := t.text
	if t.kind == tokenNumber { // 00ff00 is one with a unit, and 1e3 none that stands for digits
		if digits = t.raw; strings.Trim(t.raw[:len(t.raw)-len(t.text)], "0123456789") != "" {
			return color{}, false
		}
	}
	if bare && (t.kind == tokenName || t.kind == tokenNumber) && (len(digits) == 3 || len(digits) == 6) {
		return hexColor(digits)
	}
	return color{}, false
}

// isAmong is whether a word is one of words, which have a blank around each. One with a blank in it is none.
func isAmong(word, words string) bool {
	return word != "" && !strings.Contains(word, " ") && strings.Contains(words, " "+word+" ")
}

// colorIn reads what stands in the brackets of a function that is a color: rgb or hsl, in
// the notation with commas, in which all parts are of one kind, or in the one without (CSS
// Color, sections 5 and 7).
func colorIn(function string, value []token) (color, bool) {
	hue := function == "hsl" || function == "hsla"
	if !hue && function != "rgb" && function != "rgba" {
		return color{}, false
	}
	parts := inCommas(value)
	old := len(parts) > 1
	if !old {
		var ok bool
		if parts, ok = inTurn(value); !ok {
			return color{}, false
		}
	}
	if len(parts) != 3 && len(parts) != 4 {
		return color{}, false
	}
	var n [4]float64
	n[3] = 1
	shares := 0
	for i, part := range parts {
		part = trimmed(part)
		if !old && len(part) == 1 && part[0].is("none") {
			n[i] = 0
			continue
		}
		if i == 3 {
			var ok bool
			if n[3], ok = shareOf(part); !ok {
				return color{}, false
			}
			continue
		}
		number, isNumber := numberOf(part)
		share, isShare := percentOf(part)
		switch {
		case hue && i == 0:
			if !isNumber {
				number, isNumber = angleOf(part)
			}
			if !isNumber {
				return color{}, false
			}
			n[0] = number
		case isShare:
			n[i] = share
			shares++
		case !isNumber || hue && old:
			return color{}, false
		case hue:
			n[i] = number / 100
		default:
			n[i] = number / 255
		}
	}
	if old && !hue && shares != 0 && shares != 3 {
		return color{}, false
	}
	if hue {
		rgb := fromHSL(n[0], min(max(n[1], 0), 1), min(max(n[2], 0), 1))
		copy(n[:], rgb[:])
	}
	for i := range n {
		n[i] = min(max(n[i], 0), 1)
	}
	return color{r: n[0], g: n[1], b: n[2], a: n[3]}, true
}

// inTurn are the parts of a color that is written without commas: three, and behind a slash
// how much it covers.
func inTurn(value []token) (parts [][]token, ok bool) {
	for i := 0; i < len(value); {
		switch from := i; value[i].kind {
		case tokenBlank:
			i++
		case '/':
			if len(parts) != 3 {
				return nil, false
			}
			parts, ok = append(parts, value[i+1:]), true
			return parts, ok
		default:
			i = blockEnd(value, i)
			parts = append(parts, value[from:i])
		}
	}
	return parts, len(parts) == 3
}

// blockEnd is where the block ends that begins at a place, or the token there.
func blockEnd(value []token, at int) int {
	for depth := 0; at < len(value); {
		switch value[at].kind {
		case '(', '[', '{', tokenFunction:
			depth++
		case ')', ']', '}':
			depth--
		}
		if at++; depth <= 0 {
			break
		}
	}
	return at
}

// inCommas are the parts of a value between commas that stand in no brackets.
func inCommas(value []token) (parts [][]token) {
	from := 0
	for i := 0; i < len(value); {
		if value[i].kind == ',' {
			parts, from = append(parts, value[from:i]), i+1
			i++
			continue
		}
		i = blockEnd(value, i)
	}
	return append(parts, value[from:])
}

// angleOf reads an angle, in degrees. The functions of a transform take a 0 without a unit
// for one as well.
func angleOf(value []token) (float64, bool) {
	if len(value) != 1 || value[0].kind != tokenNumber {
		return 0, false
	}
	n := value[0].n
	switch value[0].text {
	case "deg":
		return n, true
	case "grad":
		return n * 0.9, true
	case "rad":
		return n * 180 / math.Pi, true
	case "turn":
		return n * 360, true
	}
	return 0, n == 0 && value[0].text == ""
}

// isWide is whether a word is one that every property can be set to, and that nothing can be
// called by.
func isWide(word string) bool { return isAmong(word, " inherit initial revert revert-layer unset ") }

// fromHSL is the red, green and blue of a color given by hue, saturation and lightness
// (CSS Color, section 7.1).
func fromHSL(hue, saturation, light float64) (rgb [3]float64) {
	hue = onCircle(hue)
	for i, n := range []float64{0, 8, 4} {
		k := math.Mod(n+hue/30, 12)
		rgb[i] = light - saturation*min(light, 1-light)*max(-1, min(k-3, 9-k, 1))
	}
	return rgb
}

// onCircle is an angle in degrees as one from 0 to 360.
func onCircle(angle float64) float64 { return math.Mod(math.Mod(angle, 360)+360, 360) }

// toHSL is the reverse of fromHSL. A gray has no hue, and 0 stands for that.
func toHSL(r, g, b float64) (hsl [3]float64) {
	most, least := max(r, g, b), min(r, g, b)
	light, wide := (most+least)/2, most-least
	if wide == 0 {
		return [3]float64{0, 0, light}
	}
	hue := 0.0
	switch most {
	case r:
		hue = (g - b) / wide
	case g:
		hue = (b-r)/wide + 2
	case b:
		hue = (r-g)/wide + 4
	}
	return [3]float64{onCircle(hue * 60), min(1, wide/(1-math.Abs(2*light-1))), light}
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
	return color{r: parts[0], g: parts[1], b: parts[2], a: parts[3]}, true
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
var namedColors = colorTable(colorNames)

// colorTable reads a list of names, with the digits of its color behind each, when it is first
// asked for.
func colorTable(list string) func() map[string]string {
	return sync.OnceValue(func() map[string]string {
		words := strings.Fields(list)
		names := make(map[string]string, len(words)/2)
		for i := 0; i < len(words); i += 2 {
			names[words[i]] = words[i+1]
		}
		return names
	})
}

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
