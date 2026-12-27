package mailread

import (
	"cmp"
	"math"
	"slices"
	"strings"
)

// property is one of the CSS properties that decide what a person sees of a text.
type property uint8

const (
	cssVisibility property = iota // these an element has from the one around it
	cssFontSize
	cssLineHeight
	cssColor
	cssFill
	cssIndent
	cssWhiteSpace
	cssDirection

	cssDisplay // and these only where it says so
	cssContents
	cssOpacity
	cssFilter
	cssGround
	cssGroundClip
	cssPicture // behind the text
	cssWidth
	cssHeight
	cssMaxWidth
	cssMaxHeight
	cssOverflowX
	cssOverflowY
	cssPosition
	cssFloat
	cssLeft
	cssRight
	cssTop
	cssBottom
	cssMarginLeft
	cssMarginTop
	cssMarginBottom
	cssPaddingLeft
	cssPaddingTop
	cssTransform
	cssTranslate
	cssRotate
	cssScale
	cssZoom
	cssClip
	cssClipPath
	cssBidi
	cssContent
	cssProperties // how many there are

	firstOwn = cssDisplay
)

// properties are the names that a line of a style can have, and what each sets.
var properties = map[string][]property{
	"background":              {cssGround, cssPicture, cssGroundClip},
	"background-clip":         {cssGroundClip},
	"-webkit-background-clip": {cssGroundClip},
	"background-color":        {cssGround},
	"background-image":        {cssPicture},
	"block-size":              {cssHeight},
	"bottom":                  {cssBottom},
	"clip":                    {cssClip},
	"clip-path":               {cssClipPath},
	"-webkit-clip-path":       {cssClipPath},
	"color":                   {cssColor},
	"content":                 {cssContent},
	"content-visibility":      {cssContents},
	"direction":               {cssDirection},
	"display":                 {cssDisplay},
	"filter":                  {cssFilter},
	"-webkit-filter":          {cssFilter},
	"float":                   {cssFloat},
	"font":                    {cssFontSize, cssLineHeight},
	"font-size":               {cssFontSize},
	"height":                  {cssHeight},
	"inline-size":             {cssWidth},
	"inset":                   {cssTop, cssRight, cssBottom, cssLeft},
	"inset-block":             {cssTop, cssBottom},
	"inset-block-end":         {cssBottom},
	"inset-block-start":       {cssTop},
	"inset-inline":            {cssLeft, cssRight},
	"inset-inline-end":        {cssRight},
	"inset-inline-start":      {cssLeft},
	"left":                    {cssLeft},
	"line-height":             {cssLineHeight},
	"margin":                  {cssMarginTop, cssProperties, cssMarginBottom, cssMarginLeft},
	"margin-block":            {cssMarginTop, cssMarginBottom},
	"margin-block-end":        {cssMarginBottom},
	"margin-block-start":      {cssMarginTop},
	"margin-bottom":           {cssMarginBottom},
	"margin-inline":           {cssMarginLeft, cssProperties},
	"margin-inline-start":     {cssMarginLeft},
	"margin-left":             {cssMarginLeft},
	"margin-top":              {cssMarginTop},
	"max-block-size":          {cssMaxHeight},
	"max-height":              {cssMaxHeight},
	"max-inline-size":         {cssMaxWidth},
	"max-width":               {cssMaxWidth},
	"opacity":                 {cssOpacity},
	"-webkit-opacity":         {cssOpacity},
	"overflow":                {cssOverflowX, cssOverflowY},
	"overflow-block":          {cssOverflowY},
	"overflow-inline":         {cssOverflowX},
	"overflow-x":              {cssOverflowX},
	"overflow-y":              {cssOverflowY},
	"padding":                 {cssPaddingTop, cssProperties, cssProperties, cssPaddingLeft},
	"padding-block":           {cssPaddingTop, cssProperties},
	"padding-block-start":     {cssPaddingTop},
	"padding-inline":          {cssPaddingLeft, cssProperties},
	"padding-inline-start":    {cssPaddingLeft},
	"padding-left":            {cssPaddingLeft},
	"padding-top":             {cssPaddingTop},
	"position":                {cssPosition},
	"right":                   {cssRight},
	"rotate":                  {cssRotate},
	"scale":                   {cssScale},
	"text-indent":             {cssIndent},
	"top":                     {cssTop},
	"transform":               {cssTransform},
	"-webkit-transform":       {cssTransform},
	"translate":               {cssTranslate},
	"unicode-bidi":            {cssBidi},
	"visibility":              {cssVisibility},
	"-webkit-text-fill-color": {cssFill},
	"white-space":             {cssWhiteSpace},
	"width":                   {cssWidth},
	"zoom":                    {cssZoom},
}

// value is what a property is set to, read once: a page may have the element that it is
// set for a hundred thousand times.
type value struct {
	word  string  // a keyword in lower case, or nothing
	x, y  length  // a length, or how far something is moved
	n, m  float64 // a number, or what is left of a width and of a height
	paint []color // a color, or those of a gradient
	text  string  // what stands in quotes
}

// declaration is one line of a style, which sets a property.
type declaration struct {
	of property
	value
	important bool
}

// declare is what one line of a style sets of the properties that matter here. A line that a
// browser can't read sets nothing, or it would undo the one before it. So does one that this
// package can't work out, such as one with a variable.
func (s *styles) declare(name string, ts []token) (sets []declaration) {
	of := properties[name]
	if name == "all" { // but the direction of the text
		for p := range cssProperties {
			if p != cssDirection && p != cssBidi {
				of = append(of, p)
			}
		}
	}
	word := ""
	if len(ts) == 1 && ts[0].kind == tokenName {
		word = lowered(ts[0].text)
	}
	put := func(to property, v value) {
		if to != cssProperties {
			sets = append(sets, declaration{of: to, value: v})
		}
	}
	set := func(v value, ok bool) []declaration {
		for _, p := range of {
			if ok {
				put(p, v)
			}
		}
		return sets
	}
	among := func(words string) []declaration {
		return set(value{word: word}, word != "" && strings.Contains(" "+words+" ", " "+word+" "))
	}
	// size is a length, or one of words.
	size := func(ts []token, words string) (value, bool) {
		if len(ts) == 1 && ts[0].kind == tokenName {
			word := lowered(ts[0].text)
			return value{word: word}, strings.Contains(" "+words+" ", " "+word+" ")
		}
		l, ok := lengthOf(ts, s.old && !strings.HasPrefix(name, "inset") && name != "translate")
		return value{x: l}, ok
	}
	if len(ts) == 0 || len(of) == 0 {
		return nil
	}
	switch word {
	case "inherit", "initial", "revert", "revert-layer", "unset":
		return set(value{word: word}, true)
	}
	switch name {
	case "all":
		return nil
	case "display":
		how := displayAs(ts)
		return set(value{word: how}, how != "")
	case "visibility":
		return among("visible hidden collapse")
	case "content-visibility":
		return among("visible auto hidden")
	case "position":
		return among("static relative absolute fixed sticky -webkit-sticky")
	case "float":
		return among("left right none inline-start inline-end")
	case "white-space":
		return among("normal nowrap pre pre-wrap pre-line break-spaces")
	case "direction":
		return among("ltr rtl")
	case "unicode-bidi":
		return among("normal embed isolate plaintext bidi-override isolate-override")
	case "background-clip", "-webkit-background-clip":
		return among("border-box padding-box content-box border-area text")
	case "opacity", "-webkit-opacity":
		n, ok := shareOf(ts)
		return set(value{n: n}, ok)
	case "filter", "-webkit-filter":
		n, ok := filterOf(ts)
		return set(value{n: n}, ok)
	case "font-size":
		l, ok := fontSizeOf(ts, s.old)
		return set(value{x: l}, ok)
	case "line-height":
		return set(lineHeightOf(ts))
	case "font":
		size, line, ok := fontOf(ts)
		if ok {
			put(cssFontSize, value{x: size})
			put(cssLineHeight, line)
		}
		return sets
	case "color", "-webkit-text-fill-color", "background-color":
		c, ok := colorOf(ts, s.old && name != "-webkit-text-fill-color")
		return set(value{paint: []color{c}}, ok)
	case "background-image":
		colors, ok := picturesOf(ts)
		return set(value{paint: colors}, ok)
	case "background":
		ground, picture, clip, ok := groundOf(ts)
		if ok {
			put(cssGround, value{paint: ground})
			put(cssPicture, value{paint: picture})
			put(cssGroundClip, value{word: clip})
		}
		return sets
	case "overflow":
		words := strings.Fields(wordsIn(ts))
		if len(words) == 0 || len(words) > 2 || slices.ContainsFunc(words, func(w string) bool { return !isOverflow(w) }) {
			return nil
		}
		put(cssOverflowX, value{word: words[0]})
		put(cssOverflowY, value{word: words[len(words)-1]})
		return sets
	case "overflow-x", "overflow-y", "overflow-inline", "overflow-block":
		return set(value{word: word}, isOverflow(word))
	case "width", "height", "max-width", "max-height", "inline-size", "block-size", "max-inline-size", "max-block-size":
		v, ok := size(ts, "auto none min-content max-content fit-content stretch -webkit-fill-available")
		return set(v, ok && !isBelow(ts))
	case "text-indent":
		end := blockEnd(ts, 0)
		v, ok := size(ts[:end], "")
		return set(v, ok && strings.Trim(wordsIn(ts[end:]), "hanging each-line") == "")
	case "clip":
		gone, ok := clipOf(ts, s.old)
		return set(value{word: word, n: gone}, ok || word == "auto")
	case "clip-path", "-webkit-clip-path":
		gone, ok := clipPathOf(ts)
		return set(value{n: gone}, ok)
	case "transform", "-webkit-transform":
		return set(transformOf(ts))
	case "translate", "rotate", "scale", "zoom":
		return set(moveOf(name, ts))
	case "content":
		return set(contentOf(ts))
	}
	// Lengths for one side or for several: margins, what is inside them, and places.
	padding := strings.HasPrefix(name, "padding")
	sides := inBlanks(ts)
	if len(sides) > len(of) {
		return nil
	}
	values := make([]value, len(sides))
	for i, side := range sides {
		words := "auto"
		if padding {
			words = ""
		}
		var ok bool
		if values[i], ok = size(side, words); !ok || padding && isBelow(side) {
			return nil
		}
	}
	for i, p := range of {
		put(p, values[sideOf(i, len(values))])
	}
	return sets
}

// sideOf is which of one to four values is that of a side, counted from the top clockwise.
// A missing one is as that of the side across, or as the first.
func sideOf(side, values int) int {
	for side >= values {
		side -= 2
	}
	return max(0, side)
}

// inBlanks are the parts of a value between blanks that stand in no brackets.
func inBlanks(ts []token) (parts [][]token) {
	for i := 0; i < len(ts); {
		if ts[i].kind == tokenBlank {
			i++
			continue
		}
		from := i
		i = blockEnd(ts, i)
		parts = append(parts, ts[from:i])
	}
	return parts
}

// wordsIn are the words of a value, in lower case with a blank between them. Anything else
// stands there as a sign that no word has.
func wordsIn(ts []token) string {
	var words []string
	for _, t := range ts {
		switch t.kind {
		case tokenBlank:
		case tokenName:
			words = append(words, lowered(t.text))
		default:
			words = append(words, "?")
		}
	}
	return strings.Join(words, " ")
}

func isOverflow(word string) bool {
	return slices.Contains([]string{"visible", "hidden", "clip", "scroll", "auto", "overlay"}, word)
}

// displays are the values of display that are one word.
const displays = " none block inline inline-block flow-root flex inline-flex grid inline-grid table inline-table table-row " +
	"table-cell table-row-group table-header-group table-footer-group table-column table-column-group table-caption " +
	"list-item contents ruby ruby-text math -webkit-box -webkit-inline-box -webkit-flex -webkit-inline-flex "

// displayAs is how a value of display has an element stand, as one word, or nothing where it
// is none. Two and three words say how it stands among others and what stands in it (CSS
// Display, section 2).
func displayAs(ts []token) string {
	words := strings.Fields(wordsIn(ts))
	if len(words) == 1 && strings.Contains(displays, " "+words[0]+" ") {
		return words[0]
	}
	outer, inner, item := "", "", false
	for _, word := range words {
		switch {
		case (word == "block" || word == "inline") && outer == "":
			outer = word
		case strings.Contains(" flow flow-root table flex grid ruby math ", " "+word+" ") && inner == "":
			inner = word
		case word == "list-item" && !item:
			item = true
		default:
			return ""
		}
	}
	switch outer = cmp.Or(outer, "block"); {
	case len(words) == 0 || item && inner != "" && inner != "flow" && inner != "flow-root":
		return ""
	case inner == "" || inner == "flow" || inner == "ruby" || inner == "math":
		return outer
	case outer == "block":
		return inner
	case inner == "flow-root":
		return "inline-block"
	}
	return "inline-" + inner
}

// filterOf is how much of an element its filters leave, by those that take something of its
// ink away.
func filterOf(ts []token) (left float64, ok bool) {
	left = 1
	if len(ts) == 1 && ts[0].is("none") {
		return left, true
	}
	for _, part := range inBlanks(ts) {
		switch {
		case part[0].kind == tokenAddress:
		case part[0].kind != tokenFunction:
			return 0, false
		case part[0].text == "opacity" && len(part) > 2:
			n, ok := shareOf(trimmed(part[1 : len(part)-1]))
			if !ok {
				return 0, false
			}
			left *= n
		case !strings.Contains(" blur brightness contrast drop-shadow grayscale hue-rotate invert opacity saturate sepia url ", " "+part[0].text+" "):
			return 0, false
		}
	}
	return left, true
}

// lineHeightOf reads how high lines are. A number stays one for the elements further in.
func lineHeightOf(ts []token) (value, bool) {
	if len(ts) == 1 && ts[0].is("normal") {
		return value{word: "normal"}, true
	}
	if n, ok := numberOf(ts); ok {
		return value{word: "number", x: length{em: n}}, n >= 0
	}
	l, ok := lengthOf(ts, false)
	return value{x: length{l.px, l.em + l.share, l.rem, 0}}, ok && !isBelow(ts)
}

// fontOf reads the size of letters and the height of lines in the line for all of a font:
// up to four words or numbers for how it looks, its size, and the names of its letters.
func fontOf(ts []token) (size length, line value, ok bool) {
	line.word = "normal"
	parts := inBlanks(ts)
	if len(parts) == 1 && strings.Contains(" caption icon menu message-box small-caption status-bar ", " "+wordsIn(ts)+" ") {
		return length{px: 13}, line, true
	}
	const looks = " normal italic oblique small-caps bold bolder lighter ultra-condensed extra-condensed condensed " +
		"semi-condensed semi-expanded expanded extra-expanded ultra-expanded "
	at := 0
	for ; at < len(parts) && at < 4; at++ {
		t := parts[at][0]
		if weight := t.kind == tokenNumber && t.text == "" && t.n >= 1; !weight && !strings.Contains(looks, " "+wordsIn(parts[at])+" ") {
			break
		}
	}
	if at == len(parts) {
		return size, line, false
	}
	// The size and the height may stand together, or with blanks around the slash.
	rest := slices.Concat(parts[at:]...)
	if _, behind, slash := cutAt(rest, '/'); slash {
		end := blockEnd(rest, 0)
		if size, ok = fontSizeOf(rest[:end], false); !ok || len(behind) == 0 || rest[end].kind != '/' {
			return size, line, false
		}
		end = blockEnd(behind, 0)
		if line, ok = lineHeightOf(behind[:end]); !ok {
			return size, line, false
		}
		rest = behind[end:]
	} else {
		if size, ok = fontSizeOf(parts[at], false); !ok {
			return size, line, false
		}
		rest = slices.Concat(parts[at+1:]...)
	}
	for _, family := range splitAt(rest, ',') {
		if len(family) == 0 || family[0].kind != tokenString && strings.Contains(wordsIn(family), "?") || family[0].kind == tokenString && len(family) > 1 {
			return size, line, false
		}
	}
	return size, line, true
}

// cutAt cuts a value at the first sign of a kind.
func cutAt(ts []token, sign tokenKind) (before, behind []token, found bool) {
	at := slices.IndexFunc(ts, func(t token) bool { return t.kind == sign })
	if at < 0 {
		return ts, nil, false
	}
	return ts[:at], ts[at+1:], true
}

// contentOf is the text that a style writes. What it writes from elsewhere, such as from an
// attribute, is not known.
func contentOf(ts []token) (v value, ok bool) {
	v.word = "text"
	ts, _, _ = cutAt(ts, '/') // behind which stands what is read aloud
	for _, part := range inBlanks(ts) {
		switch t := part[0]; {
		case t.kind == tokenString:
			v.text += t.text
		case t.kind == tokenAddress || t.kind == tokenFunction || t.kind == tokenName:
		default:
			return v, false
		}
	}
	return v, len(ts) > 0
}

// gradients are the functions that paint with several colors.
const gradients = " linear-gradient radial-gradient conic-gradient repeating-linear-gradient repeating-radial-gradient " +
	"repeating-conic-gradient -webkit-linear-gradient -webkit-radial-gradient -webkit-repeating-linear-gradient " +
	"-webkit-repeating-radial-gradient -webkit-gradient "

// pictures are the functions that are pictures. None is loaded.
const pictures = " url src image image-set -webkit-image-set cross-fade -webkit-cross-fade element paint "

// anyColor stands for one that this package can't work out: letters of every color can be
// seen on one of the two.
var anyColor = []color{black, white}

// pictureOf reads one picture behind a text, and returns the colors of a gradient.
func pictureOf(part []token) (colors []color, ok bool) {
	t := part[0]
	switch {
	case t.kind == tokenAddress || t.kind == tokenFunction && strings.Contains(pictures, " "+t.text+" "):
		return nil, true
	case t.kind != tokenFunction || !strings.Contains(gradients, " "+t.text+" ") || part[len(part)-1].kind != ')':
		return nil, false
	}
	for i, stop := range splitAt(part[1:len(part)-1], ',') {
		if stop = trimmed(stop); len(stop) == 0 {
			return nil, false
		}
		if t.text == "-webkit-gradient" { // whose colors stand in functions: from(red)
			if stop[0].kind != tokenFunction {
				continue
			}
			inside := splitAt(stop[1:len(stop)-1], ',')
			stop = trimmed(inside[len(inside)-1])
		}
		first := stop[:min(len(stop), blockEnd(stop, 0))]
		c, isColor := colorOf(first, false)
		switch {
		case isColor:
			colors = append(colors, c)
		case len(first) > 1 && first[0].text != "calc":
			colors = append(colors, anyColor...)
		case i > 0 && (len(stop) > 1 || stop[0].kind != tokenNumber): // a number says where the colors mix
			return nil, false
		}
	}
	return colors, len(colors) > 0
}

// picturesOf reads the pictures behind a text, one over the other.
func picturesOf(ts []token) (colors []color, ok bool) {
	for _, part := range splitAt(ts, ',') {
		if part = trimmed(part); len(part) == 1 && part[0].is("none") {
			continue
		}
		if len(part) == 0 || blockEnd(part, 0) != len(part) {
			return nil, false
		}
		more, ok := pictureOf(part)
		if !ok {
			return nil, false
		}
		colors = append(colors, more...)
	}
	return colors, true
}

// groundOf reads the line for all that is behind a text: a color and pictures, each nothing
// where it is not named, and whether the text is cut out of them.
func groundOf(ts []token) (ground, picture []color, clip string, ok bool) {
	layers := splitAt(ts, ',')
	ground, clip = []color{{}}, "border-box"
	for i, layer := range layers {
		// How often each kind of a thing may be named, and was.
		var painted, colored, repeated, fixed, boxed, placed, sized int
		slash := false
		parts := inBlanks(layer)
		for _, part := range parts {
			_, isLength := lengthOf(part, false)
			word := wordsIn(part)
			within := func(words string) bool { return word != "?" && strings.Contains(words, " "+word+" ") }
			colors, isPicture := pictureOf(part)
			c, isColor := colorOf(part, false)
			switch {
			case part[0].kind == '/':
				if slash || placed == 0 {
					return nil, nil, "", false
				}
				slash = true
				continue
			case slash && (isLength || within(" auto cover contain ")):
				sized++
			case isLength || within(" left center right top bottom "):
				placed++
			case within(" none ") || isPicture:
				painted++
				picture = append(picture, colors...)
			case within(" repeat repeat-x repeat-y no-repeat space round "):
				repeated++
			case within(" scroll fixed local "):
				fixed++
			case within(" border-box padding-box content-box text "):
				boxed++
				clip = word
			case isColor:
				colored++
				ground = []color{c}
			case part[0].kind == tokenFunction && part[0].text != "var": // a color in a newer notation
				colored++
				picture = append(picture, anyColor...)
			default:
				return nil, nil, "", false
			}
			if slash && sized == 0 {
				return nil, nil, "", false
			}
		}
		if len(parts) == 0 || painted > 1 || colored > 1 || repeated > 2 || fixed > 1 || boxed > 2 || placed > 4 || sized > 2 ||
			colored > 0 && i < len(layers)-1 {
			return nil, nil, "", false
		}
	}
	return ground, picture, clip, true
}

// clipOf is 1 where the old property clip leaves nothing to see of an element.
func clipOf(ts []token, bare bool) (gone float64, ok bool) {
	if ts[0].kind != tokenFunction || ts[0].text != "rect" || blockEnd(ts, 0) != len(ts) {
		return 0, false
	}
	sides := splitAt(ts[1:len(ts)-1], ',')
	if len(sides) == 1 {
		sides = inBlanks(sides[0])
	}
	if len(sides) != 4 {
		return 0, false
	}
	var n [4]float64
	auto := [4]bool{}
	for i, side := range sides {
		side = trimmed(side)
		if auto[i] = len(side) == 1 && side[0].is("auto"); auto[i] {
			continue
		}
		l, ok := lengthOf(side, bare)
		if !ok {
			return 0, false
		}
		n[i] = l.in(fontMedium, screen)
	}
	flat := !auto[0] && !auto[2] && n[2]-n[0] <= tiny || !auto[1] && !auto[3] && n[1]-n[3] <= tiny
	return oneIf(flat), true
}

func oneIf(is bool) float64 {
	if is {
		return 1
	}
	return 0
}

// clipPathOf is 1 where a shape leaves nothing to see of an element (CSS Shapes, section 3).
func clipPathOf(ts []token) (gone float64, ok bool) {
	parts := inBlanks(ts)
	if len(parts) == 2 { // a shape and the box that it is measured in
		if parts[0][0].kind == tokenName {
			parts[0], parts[1] = parts[1], parts[0]
		}
		if !strings.Contains(boxes, " "+wordsIn(parts[1])+" ") {
			return 0, false
		}
		parts = parts[:1]
	}
	if len(parts) != 1 {
		return 0, false
	}
	shape := parts[0]
	if shape[0].kind != tokenFunction || shape[len(shape)-1].kind != ')' {
		return 0, shape[0].kind == tokenAddress || strings.Contains(" none"+boxes, " "+wordsIn(shape)+" ")
	}
	inside := shape[1 : len(shape)-1]
	switch shape[0].text {
	case "url", "path", "shape":
		return 0, true
	case "polygon":
		var x, y []float64
		points := splitAt(inside, ',')
		if len(points) > 1 && strings.Contains(" nonzero evenodd ", " "+wordsIn(points[0])+" ") {
			points = points[1:]
		}
		for _, point := range points {
			n, ok := lengthsOf(point)
			if !ok || len(n) != 2 {
				return 0, false
			}
			x, y = append(x, n[0]), append(y, n[1])
		}
		return oneIf(slices.Max(x)-slices.Min(x) <= tiny || slices.Max(y)-slices.Min(y) <= tiny), true
	}
	// Of the others only their size counts, and not how round they are or where they stand.
	if at := slices.IndexFunc(inside, func(t token) bool { return t.is("round") || t.is("at") }); at >= 0 {
		inside = inside[:at]
	}
	n, ok := lengthsOf(inside)
	side := func(i int) float64 { return n[sideOf(i, len(n))] }
	switch shape[0].text {
	case "inset": // from each side
		if !ok || len(n) == 0 || len(n) > 4 {
			return 0, false
		}
		return oneIf(side(0)+side(2) >= screen-tiny || side(1)+side(3) >= screen-tiny), true
	case "rect": // from the top and the left
		if !ok || len(n) != 4 {
			return 0, ok || strings.Contains(wordsIn(inside), "auto")
		}
		return oneIf(n[2]-n[0] <= tiny || n[1]-n[3] <= tiny), true
	case "xywh":
		return oneIf(ok && len(n) == 4 && min(n[2], n[3]) <= tiny), ok && len(n) == 4
	case "circle", "ellipse": // a missing size is as large as it can be
		return oneIf(ok && len(n) > 0 && slices.Min(n) <= tiny/2.0), ok && len(n) <= 2 || strings.Contains(wordsIn(inside), "-side")
	}
	return 0, false
}

// boxes are the ones of an element that something can be measured in.
const boxes = " border-box padding-box content-box margin-box fill-box stroke-box view-box "

// lengthsOf are the lengths of a value that is nothing else, in letters of the usual size.
func lengthsOf(ts []token) (n []float64, ok bool) {
	for _, part := range inBlanks(ts) {
		l, ok := lengthOf(part, false)
		if !ok {
			return nil, false
		}
		n = append(n, l.in(fontMedium, screen))
	}
	return n, true
}

// transformOf is how far a transform moves an element, and what it leaves of its width and
// its height.
func transformOf(ts []token) (v value, ok bool) {
	v.n, v.m = 1, 1
	if len(ts) == 1 && ts[0].is("none") {
		return v, true
	}
	for _, part := range inBlanks(ts) {
		if part[0].kind != tokenFunction || part[len(part)-1].kind != ')' {
			return v, false
		}
		args := splitAt(part[1:len(part)-1], ',')
		for i := range args {
			args[i] = trimmed(args[i])
		}
		if !v.then(part[0].text, args) {
			return v, false
		}
	}
	return v, len(ts) > 0
}

// then adds what one function of a transform does. It returns false where it is none.
func (v *value) then(name string, args [][]token) bool {
	var lengths []length
	var numbers, angles []float64
	for _, arg := range args {
		if l, ok := lengthOf(arg, false); ok {
			lengths = append(lengths, l)
		}
		n, ok := numberOf(arg)
		if share, isShare := percentOf(arg); isShare && strings.HasPrefix(name, "scale") {
			n, ok = share, true
		}
		if ok {
			numbers = append(numbers, n)
		}
		if a, ok := angleOf(arg); ok {
			angles = append(angles, a)
		}
	}
	all := len(args)
	// of is whether all arguments are of one kind, and as many as this function can have.
	of := func(have, least, most int) bool { return have == all && least <= all && all <= most }
	scale := func(x, y float64) bool {
		v.n, v.m = v.n*math.Abs(x), v.m*math.Abs(y)
		return true
	}
	move := func(x, y length) bool {
		v.x, v.y = v.x.plus(x.times(v.n)), v.y.plus(y.times(v.m))
		return true
	}
	switch name {
	case "translate":
		return of(len(lengths), 1, 2) && move(lengths[0], append(lengths, length{})[1])
	case "translate3d":
		return of(len(lengths), 3, 3) && move(lengths[0], lengths[1])
	case "translatex":
		return of(len(lengths), 1, 1) && move(lengths[0], length{})
	case "translatey":
		return of(len(lengths), 1, 1) && move(length{}, lengths[0])
	case "translatez":
		return of(len(lengths), 1, 1)
	case "scale":
		return of(len(numbers), 1, 2) && scale(numbers[0], numbers[len(numbers)-1])
	case "scale3d":
		return of(len(numbers), 3, 3) && scale(numbers[0], numbers[1])
	case "scalex":
		return of(len(numbers), 1, 1) && scale(numbers[0], 1)
	case "scaley":
		return of(len(numbers), 1, 1) && scale(1, numbers[0])
	case "scalez":
		return of(len(numbers), 1, 1)
	case "matrix", "matrix3d":
		at := []int{0, 1, 2, 3, 4, 5}
		if name == "matrix3d" {
			at = []int{0, 1, 4, 5, 12, 13}
		}
		if count := map[string]int{"matrix": 6, "matrix3d": 16}[name]; !of(len(numbers), count, count) {
			return false
		}
		a, b, c, d := numbers[at[0]], numbers[at[1]], numbers[at[2]], numbers[at[3]]
		move(length{px: numbers[at[4]]}, length{px: numbers[at[5]]})
		wide, high := math.Hypot(a, b), math.Hypot(c, d)
		if flat := math.Abs(a*d - b*c); flat < 0.001*wide*high { // one side lies on the other
			wide = 0
		}
		return scale(wide, high)
	case "rotatex", "rotatey", "rotate3d":
		if len(angles) == 0 {
			return false
		}
		left := math.Abs(math.Cos(angles[len(angles)-1] * math.Pi / 180))
		switch {
		case name == "rotatex" && all == 1:
			v.m *= left
		case name == "rotatey" && all == 1:
			v.n *= left
		case name != "rotate3d" || all != 4 || len(numbers) < 3:
			return false
		case numbers[0] != 0 && numbers[1] == 0 && numbers[2] == 0:
			v.m *= left
		case numbers[0] == 0 && numbers[1] != 0 && numbers[2] == 0:
			v.n *= left
		}
		return true
	case "rotate", "rotatez", "skewx", "skewy":
		return of(len(angles), 1, 1)
	case "skew":
		return of(len(angles), 1, 2)
	case "perspective":
		return of(len(lengths), 1, 1) || all == 1 && wordsIn(args[0]) == "none"
	}
	return false
}

// moveOf reads a property that is one function of a transform by itself.
func moveOf(name string, ts []token) (v value, ok bool) {
	v.n, v.m = 1, 1
	args := inBlanks(ts)
	switch word := wordsIn(ts); {
	case word == "none" && name != "zoom", (word == "normal" || word == "reset") && name == "zoom":
		return v, true
	case name == "zoom":
		n, isNumber := numberOf(ts)
		share, isShare := percentOf(ts)
		if n += share; n == 0 { // which zoom takes for none
			n = 1
		}
		v.n = n
		return v, (isNumber || isShare) && n > 0
	case len(args) == 0 || len(args) > 3 && name != "rotate" || len(args) > 4:
		return v, false
	case name == "translate" || name == "scale":
		if len(args) == 3 {
			name += "3d"
		}
		return v, v.then(name, args)
	}
	// Turned around one of its axes, by a name or by three numbers.
	switch axis := wordsIn(args[0]); {
	case len(args) == 1:
		return v, v.then("rotate", args)
	case len(args) == 2 && (axis == "x" || axis == "y" || axis == "z"):
		return v, v.then("rotate"+axis, args[1:])
	case len(args) == 4:
		return v, v.then("rotate3d", args)
	}
	return v, false
}
