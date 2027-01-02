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
	cssAlign
	cssLetterSpacing
	cssWordSpacing
	cssWhiteSpace
	cssDirection
	cssAdjust
	cssSecret
	cssMarker // the words before an item of a list, in place of a point or a number,
	cssInside // and whether they stand in its first line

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
	cssMinWidth
	cssMinHeight
	cssEmptyWidth // where it is as large as if nothing stood in it
	cssEmptyHeight
	cssBoxSizing
	cssRatio
	cssContain
	cssContainer
	cssOverflowX
	cssOverflowY
	cssPosition
	cssFloat
	cssLeft
	cssRight
	cssTop
	cssBottom
	cssMarginLeft
	cssMarginRight
	cssMarginTop
	cssMarginBottom
	cssPaddingLeft
	cssPaddingRight
	cssPaddingTop
	cssPaddingBottom
	cssTopLine // its borders, each drawn or not,
	cssRightLine
	cssBottomLine
	cssLeftLine
	cssTopLineWidth // and how wide each is where it is drawn
	cssRightLineWidth
	cssBottomLineWidth
	cssLeftLineWidth
	cssItems // the way that those in it go
	cssBasis // and how large one of them is that way,
	cssGrow  // and whether it grows
	cssRows
	cssColumns
	cssMoreRows
	cssMoreColumns
	cssTransform
	cssTranslate
	cssRotate
	cssScale
	cssZoom
	cssDepth    // how far away one sees what is turned in it,
	cssFlat     // and whether that lies flat on it
	cssBackdrop // what becomes of what is behind it
	cssChange   // what the page is going to change of it
	cssAside    // whether what stands in it can begin elsewhere than in its first corner
	cssClip
	cssClipPath
	cssBidi
	cssContent
	cssProperties // how many there are

	firstOwn = cssDisplay
)

// properties are the names that a line of a style can have, and what each sets.
var properties = map[string][]property{
	"align-content":                 {cssAside},
	"align-items":                   {cssAside},
	"align-self":                    {cssAside},
	"backdrop-filter":               {cssBackdrop},
	"background":                    {cssGround, cssPicture, cssGroundClip},
	"background-clip":               {cssGroundClip},
	"background-color":              {cssGround},
	"background-image":              {cssPicture},
	"block-size":                    {cssHeight},
	"aspect-ratio":                  {cssRatio},
	"border":                        {cssTopLine, cssTopLineWidth, cssRightLine, cssRightLineWidth, cssBottomLine, cssBottomLineWidth, cssLeftLine, cssLeftLineWidth},
	"border-block":                  {cssTopLine, cssTopLineWidth, cssBottomLine, cssBottomLineWidth},
	"border-block-end":              {cssBottomLine, cssBottomLineWidth},
	"border-block-end-style":        {cssBottomLine},
	"border-block-end-width":        {cssBottomLineWidth},
	"border-block-start":            {cssTopLine, cssTopLineWidth},
	"border-block-start-style":      {cssTopLine},
	"border-block-start-width":      {cssTopLineWidth},
	"border-block-style":            {cssTopLine, cssBottomLine},
	"border-block-width":            {cssTopLineWidth, cssBottomLineWidth},
	"border-bottom":                 {cssBottomLine, cssBottomLineWidth},
	"border-bottom-style":           {cssBottomLine},
	"border-bottom-width":           {cssBottomLineWidth},
	"border-inline":                 {cssLeftLine, cssLeftLineWidth, cssRightLine, cssRightLineWidth},
	"border-inline-end":             {cssRightLine, cssRightLineWidth},
	"border-inline-end-style":       {cssRightLine},
	"border-inline-end-width":       {cssRightLineWidth},
	"border-inline-start":           {cssLeftLine, cssLeftLineWidth},
	"border-inline-start-style":     {cssLeftLine},
	"border-inline-start-width":     {cssLeftLineWidth},
	"border-inline-style":           {cssLeftLine, cssRightLine},
	"border-inline-width":           {cssLeftLineWidth, cssRightLineWidth},
	"border-left":                   {cssLeftLine, cssLeftLineWidth},
	"border-left-style":             {cssLeftLine},
	"border-left-width":             {cssLeftLineWidth},
	"border-right":                  {cssRightLine, cssRightLineWidth},
	"border-right-style":            {cssRightLine},
	"border-right-width":            {cssRightLineWidth},
	"border-style":                  {cssTopLine, cssRightLine, cssBottomLine, cssLeftLine},
	"border-top":                    {cssTopLine, cssTopLineWidth},
	"border-top-style":              {cssTopLine},
	"border-top-width":              {cssTopLineWidth},
	"border-width":                  {cssTopLineWidth, cssRightLineWidth, cssBottomLineWidth, cssLeftLineWidth},
	"bottom":                        {cssBottom},
	"box-sizing":                    {cssBoxSizing},
	"-webkit-box-align":             {cssAside},
	"-webkit-box-direction":         {cssAside},
	"-webkit-box-ordinal-group":     {cssAside},
	"-webkit-box-orient":            {cssItems},
	"-webkit-box-pack":              {cssAside},
	"clip":                          {cssClip},
	"clip-path":                     {cssClipPath},
	"color":                         {cssColor},
	"column-count":                  {cssAside},
	"column-width":                  {cssAside},
	"columns":                       {cssAside},
	"contain":                       {cssContain},
	"contain-intrinsic-block-size":  {cssEmptyHeight},
	"contain-intrinsic-height":      {cssEmptyHeight},
	"contain-intrinsic-inline-size": {cssEmptyWidth},
	"contain-intrinsic-size":        {cssEmptyWidth, cssEmptyHeight},
	"contain-intrinsic-width":       {cssEmptyWidth},
	"container":                     {cssContainer},
	"container-type":                {cssContainer},
	"content":                       {cssContent},
	"content-visibility":            {cssContents},
	"direction":                     {cssDirection},
	"display":                       {cssDisplay},
	"filter":                        {cssFilter},
	"flex-direction":                {cssItems},
	"flex-flow":                     {cssItems},
	"flex":                          {cssGrow, cssBasis},
	"flex-basis":                    {cssBasis},
	"flex-grow":                     {cssGrow},
	"flex-wrap":                     {cssAside},
	"font-size-adjust":              {cssAdjust},
	"grid":                          {cssRows, cssColumns},
	"grid-auto-columns":             {cssMoreColumns},
	"grid-auto-rows":                {cssMoreRows},
	"grid-template":                 {cssRows, cssColumns},
	"grid-template-columns":         {cssColumns},
	"grid-template-rows":            {cssRows},
	"float":                         {cssFloat},
	"font":                          {cssFontSize, cssLineHeight, cssAdjust},
	"font-size":                     {cssFontSize},
	"height":                        {cssHeight},
	"inline-size":                   {cssWidth},
	"inset":                         {cssTop, cssRight, cssBottom, cssLeft},
	"inset-block":                   {cssTop, cssBottom},
	"inset-block-end":               {cssBottom},
	"inset-block-start":             {cssTop},
	"inset-inline":                  {cssLeft, cssRight},
	"inset-inline-end":              {cssRight},
	"inset-inline-start":            {cssLeft},
	"justify-content":               {cssAside},
	"justify-items":                 {cssAside},
	"justify-self":                  {cssAside},
	"left":                          {cssLeft},
	"letter-spacing":                {cssLetterSpacing},
	"line-height":                   {cssLineHeight},
	"list-style":                    {cssMarker, cssInside},
	"list-style-position":           {cssInside},
	"list-style-type":               {cssMarker},
	"margin":                        {cssMarginTop, cssMarginRight, cssMarginBottom, cssMarginLeft},
	"margin-block":                  {cssMarginTop, cssMarginBottom},
	"margin-block-end":              {cssMarginBottom},
	"margin-block-start":            {cssMarginTop},
	"margin-bottom":                 {cssMarginBottom},
	"margin-inline":                 {cssMarginLeft, cssMarginRight},
	"margin-inline-end":             {cssMarginRight},
	"margin-inline-start":           {cssMarginLeft},
	"margin-left":                   {cssMarginLeft},
	"margin-right":                  {cssMarginRight},
	"margin-top":                    {cssMarginTop},
	"max-block-size":                {cssMaxHeight},
	"max-height":                    {cssMaxHeight},
	"max-inline-size":               {cssMaxWidth},
	"max-width":                     {cssMaxWidth},
	"min-block-size":                {cssMinHeight},
	"min-height":                    {cssMinHeight},
	"min-inline-size":               {cssMinWidth},
	"min-width":                     {cssMinWidth},
	"opacity":                       {cssOpacity},
	"order":                         {cssAside},
	"overflow":                      {cssOverflowX, cssOverflowY},
	"overflow-block":                {cssOverflowY},
	"overflow-inline":               {cssOverflowX},
	"overflow-x":                    {cssOverflowX},
	"overflow-y":                    {cssOverflowY},
	"padding":                       {cssPaddingTop, cssPaddingRight, cssPaddingBottom, cssPaddingLeft},
	"padding-block":                 {cssPaddingTop, cssPaddingBottom},
	"padding-block-end":             {cssPaddingBottom},
	"padding-block-start":           {cssPaddingTop},
	"padding-bottom":                {cssPaddingBottom},
	"padding-inline":                {cssPaddingLeft, cssPaddingRight},
	"padding-inline-end":            {cssPaddingRight},
	"padding-inline-start":          {cssPaddingLeft},
	"padding-left":                  {cssPaddingLeft},
	"padding-right":                 {cssPaddingRight},
	"padding-top":                   {cssPaddingTop},
	"perspective":                   {cssDepth},
	"place-content":                 {cssAside},
	"place-items":                   {cssAside},
	"place-self":                    {cssAside},
	"position":                      {cssPosition},
	"right":                         {cssRight},
	"rotate":                        {cssRotate},
	"scale":                         {cssScale},
	"text-align":                    {cssAlign},
	"text-align-last":               {cssAside},
	"text-indent":                   {cssIndent},
	"top":                           {cssTop},
	"transform":                     {cssTransform},
	"transform-style":               {cssFlat},
	"translate":                     {cssTranslate},
	"unicode-bidi":                  {cssBidi},
	"visibility":                    {cssVisibility},
	"-webkit-text-fill-color":       {cssFill},
	"-webkit-text-security":         {cssSecret},
	"white-space":                   {cssWhiteSpace},
	"width":                         {cssWidth},
	"will-change":                   {cssChange},
	"word-spacing":                  {cssWordSpacing},
	"writing-mode":                  {cssAside},
	"zoom":                          {cssZoom},
}

// oldNames are those that Chromium still takes for others. Before and after are above and below.
var oldNames = map[string]string{
	"-webkit-align-content":       "align-content",
	"-webkit-align-items":         "align-items",
	"-webkit-align-self":          "align-self",
	"-webkit-background-clip":     "background-clip",
	"-webkit-border-after":        "border-block-end",
	"-webkit-border-after-style":  "border-block-end-style",
	"-webkit-border-after-width":  "border-block-end-width",
	"-webkit-border-before":       "border-block-start",
	"-webkit-border-before-style": "border-block-start-style",
	"-webkit-border-before-width": "border-block-start-width",
	"-webkit-border-end":          "border-inline-end",
	"-webkit-border-end-style":    "border-inline-end-style",
	"-webkit-border-end-width":    "border-inline-end-width",
	"-webkit-border-start":        "border-inline-start",
	"-webkit-border-start-style":  "border-inline-start-style",
	"-webkit-border-start-width":  "border-inline-start-width",
	"-webkit-box-sizing":          "box-sizing",
	"-webkit-clip-path":           "clip-path",
	"-webkit-column-count":        "column-count",
	"-webkit-column-width":        "column-width",
	"-webkit-columns":             "columns",
	"-webkit-filter":              "filter",
	"-webkit-flex":                "flex",
	"-webkit-flex-basis":          "flex-basis",
	"-webkit-flex-direction":      "flex-direction",
	"-webkit-flex-flow":           "flex-flow",
	"-webkit-flex-grow":           "flex-grow",
	"-webkit-flex-wrap":           "flex-wrap",
	"-webkit-justify-content":     "justify-content",
	"-webkit-logical-height":      "block-size",
	"-webkit-logical-width":       "inline-size",
	"-webkit-margin-after":        "margin-block-end",
	"-webkit-margin-before":       "margin-block-start",
	"-webkit-margin-end":          "margin-inline-end",
	"-webkit-margin-start":        "margin-inline-start",
	"-webkit-max-logical-height":  "max-block-size",
	"-webkit-max-logical-width":   "max-inline-size",
	"-webkit-min-logical-height":  "min-block-size",
	"-webkit-min-logical-width":   "min-inline-size",
	"-webkit-opacity":             "opacity",
	"-webkit-order":               "order",
	"-webkit-padding-after":       "padding-block-end",
	"-webkit-padding-before":      "padding-block-start",
	"-webkit-padding-end":         "padding-inline-end",
	"-webkit-padding-start":       "padding-inline-start",
	"-webkit-perspective":         "perspective",
	"-webkit-transform":           "transform",
	"-webkit-transform-style":     "transform-style",
	"-webkit-writing-mode":        "writing-mode",
}

// value is what a property is set to, read once: a page may have the element that it is
// set for a hundred thousand times.
type value struct {
	word  string  // a keyword in lower case, or nothing
	x, y  length  // a length, or how far something is moved
	n, m  float64 // a number, or what is left of a width and of a height
	share bool    // whether the length is one of what is around it, as 0% is as well
	turns bool    // whether it is that of another side in a text from right to left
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
// browser can't read sets nothing, or it would undo the one before it.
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
		sets = append(sets, declaration{of: to, value: v})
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
		return set(value{word: word}, isAmong(word, words))
	}
	// size is a length, or one of words. The names of old are those that need no unit.
	bare := s.old && !strings.HasPrefix(name, "inset") && !strings.Contains(name, "inline") && !strings.Contains(name, "block")
	size := func(ts []token, words string) (value, bool) {
		if len(ts) == 1 && ts[0].kind == tokenName {
			one := lowered(ts[0].text)
			return value{word: one}, isAmong(one, words)
		}
		l, ok := lengthOf(ts, bare)
		return value{x: l, share: l.share != 0 || ts[0].text == "%"}, ok
	}
	if len(ts) == 0 || len(of) == 0 {
		return nil
	}
	if isWide(word) {
		return set(value{word: word}, true)
	}
	if slices.ContainsFunc(ts, isVariable) {
		if !isLine(ts, false) {
			return nil
		}
		if filled, ok := s.fill(ts, 0); ok {
			sets = s.declare(name, trimmed(filled))
		}
		if len(sets) == 0 { // a line that comes to nothing undoes the one before it all the same
			return set(value{word: "unset"}, true)
		}
		return sets
	}
	switch name {
	case "all":
		return nil
	case "display":
		how := displayAs(ts)
		return set(value{word: how}, how != "")
	case "visibility":
		return among(" visible hidden collapse ")
	case "content-visibility":
		return among(" visible auto hidden ")
	case "position":
		return among(" static relative absolute fixed sticky ")
	case "float":
		return among(" left right none inline-start inline-end ")
	case "white-space":
		return among(" normal nowrap pre pre-wrap pre-line break-spaces ")
	case "text-align":
		return among(" center end justify left match-parent right start -webkit-auto -webkit-center -webkit-left -webkit-right ")
	case "-webkit-text-security":
		return among(" none circle disc square ")
	case "direction":
		return among(" ltr rtl ")
	case "unicode-bidi":
		return among(" normal embed isolate plaintext bidi-override isolate-override ")
	case "background-clip":
		return among(" border-box padding-box content-box border-area text ")
	case "opacity":
		n, ok := shareOf(ts)
		return set(value{n: n}, ok)
	case "filter", "backdrop-filter":
		return set(filterOf(ts))
	case "perspective":
		l, ok := lengthOf(ts, false)
		return set(value{word: word, x: l}, word == "none" || ok && l.share == 0 && !isBelow(ts))
	case "transform-style":
		return among(" flat preserve-3d ")
	case "will-change":
		words := namesIn(ts)
		return set(value{text: " " + strings.Join(words, " ") + " "}, len(words) > 0)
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
			put(cssAdjust, value{word: "none"})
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
		words := namesIn(ts)
		if len(words) == 0 || len(words) > 2 || slices.ContainsFunc(words, func(w string) bool { return !isOverflow(w) }) {
			return nil
		}
		put(cssOverflowX, value{word: words[0]})
		put(cssOverflowY, value{word: words[len(words)-1]})
		return sets
	case "overflow-x", "overflow-y", "overflow-inline", "overflow-block":
		return set(value{word: word}, isOverflow(word))
	case "width", "height", "max-width", "max-height", "inline-size", "block-size", "max-inline-size", "max-block-size",
		"min-width", "min-height", "min-inline-size", "min-block-size":
		words := " auto min-content max-content fit-content stretch -webkit-fill-available "
		if strings.HasPrefix(name, "max") {
			words = " none min-content max-content fit-content stretch -webkit-fill-available "
		}
		v, ok := size(ts, words)
		return set(v, ok && !isBelow(ts))
	case "contain-intrinsic-width", "contain-intrinsic-height", "contain-intrinsic-inline-size", "contain-intrinsic-block-size", "contain-intrinsic-size":
		return set(emptyOf(ts))
	case "box-sizing":
		return among(" content-box border-box ")
	case "aspect-ratio":
		return set(ratioOf(ts))
	case "contain", "container-type":
		return set(containOf(name, ts))
	case "container":
		_, kind, typed := cutAt(ts, '/')
		if !typed {
			return set(value{}, len(namesIn(ts)) > 0)
		}
		return set(containOf(name, kind))
	case "text-indent":
		var v value
		found := false
		for _, part := range inBlanks(ts) {
			if one, ok := size(part, ""); ok && !found {
				v.x, v.share, found = one.x, one.share, true
			} else if w := wordIn(part); w == "each-line" {
				v.n = 1
			} else if v.m = 1; w != "hanging" {
				return nil
			}
		}
		return set(v, found)
	case "list-style", "list-style-position", "list-style-type":
		words, inside, drawn := value{word: "usual"}, value{word: "outside"}, false
		var places, kinds, pictured, none int
		parts := inBlanks(ts)
		for _, part := range parts {
			switch t, w := part[0], wordIn(part); {
			case w == "none":
				none++
			case (w == "inside" || w == "outside") && of[len(of)-1] == cssInside: // else it is the name of some numbers
				inside.word = w
				places++
			case t.kind == tokenString:
				words = value{word: "text", text: t.text}
				kinds++
			case t.kind == tokenName:
				kinds++
			case t.kind == tokenAddress || t.kind == tokenFunction && isAmong(t.text, pictures): // until it is loaded, the words show
				pictured++
			case t.kind == tokenFunction && isAmong(t.text, gradients):
				drawn = true
				pictured++
			default:
				return nil
			}
		}
		// Each stands there once at most, and "none" for the picture, for the words or for both.
		switch {
		case places > 1 || kinds > 1 || pictured > 1 || kinds+pictured+none > 2, len(of) == 1 && (len(parts) != 1 || pictured > 0),
			len(of) == 1 && (places == 1) != (of[0] == cssInside):
			return nil
		case drawn:
			words = value{word: "usual"}
		}
		for _, p := range of {
			put(p, map[property]value{cssMarker: words, cssInside: inside}[p])
		}
		return sets
	case "letter-spacing", "word-spacing":
		l, ok := lengthOf(ts, false)
		return set(value{word: word, x: l}, ok || word == "normal")
	case "-webkit-box-align", "-webkit-box-direction", "-webkit-box-ordinal-group", "-webkit-box-pack", "align-content", "align-items",
		"align-self", "column-count", "column-width", "columns", "flex-wrap", "justify-content", "justify-items", "justify-self", "order",
		"place-content", "place-items", "place-self", "text-align-last", "writing-mode":
		return set(value{n: 1}, !isAmong(word, " auto balance baseline flex-start horizontal-tb left none normal nowrap start stretch wrap "))
	case "clip":
		gone, ok := clipOf(ts, s.old)
		return set(value{word: word, n: gone}, ok || word == "auto")
	case "clip-path":
		gone, ok := clipPathOf(ts)
		within := ok && ts[0].text == "inset" && !slices.ContainsFunc(ts[1:], func(t token) bool { return t.n < 0 || t.kind == tokenFunction })
		return set(value{n: gone, m: oneIf(within)}, ok)
	case "transform":
		return set(transformOf(ts))
	case "translate", "rotate", "scale", "zoom":
		return set(moveOf(name, ts))
	case "content":
		return set(contentOf(ts))
	case "flex":
		grow, basis, ok := flexOf(ts)
		if ok {
			put(cssGrow, grow)
			put(cssBasis, basis)
		}
		return sets
	case "flex-basis":
		v, ok := size(ts, " auto content min-content max-content fit-content stretch -webkit-fill-available ")
		return set(v, ok && !isBelow(ts))
	case "flex-grow":
		n, ok := numberOf(ts)
		return set(value{n: n}, ok && n >= 0)
	case "font-size-adjust":
		return set(adjustOf(ts))
	case "grid-auto-columns", "grid-auto-rows", "grid-template-columns", "grid-template-rows":
		v, ok := trackOf(ts)
		return set(v, ok)
	case "grid", "grid-template":
		rows, columns, _ := cutAt(ts, '/')
		if slices.ContainsFunc(ts, func(t token) bool { return t.kind == tokenString || t.is("auto-flow") }) {
			return set(value{word: "auto"}, true)
		}
		down, ok := trackOf(rows)
		across, both := trackOf(columns)
		if word == "none" {
			across, both = down, true
		}
		if ok && both {
			put(cssRows, down)
			put(cssColumns, across)
		}
		return sets
	case "flex-direction":
		return among(" row row-reverse column column-reverse ")
	case "flex-flow":
		words, way := namesIn(ts), value{word: "row"}
		for _, w := range words {
			if isAmong(w, " row row-reverse column column-reverse ") {
				way.word = w
			} else if !isAmong(w, " nowrap wrap wrap-reverse balance ") {
				return nil
			}
		}
		return set(way, len(words) > 0)
	case "-webkit-box-orient":
		way := "row"
		if word == "vertical" || word == "block-axis" {
			way = "column"
		}
		return set(value{word: way}, isAmong(word, " horizontal inline-axis vertical block-axis "))
	case "border", "border-block", "border-block-end", "border-block-start", "border-bottom", "border-inline", "border-inline-end",
		"border-inline-start", "border-left", "border-right", "border-top":
		drawn, wide := borderOf(ts, false)
		for i, p := range of {
			v := []value{drawn, wide}[i%2]
			v.turns = strings.Contains(name, "inline")
			put(p, v)
		}
		return sets
	}
	// Lengths for one side or for several: margins, what is inside them, and places.
	padding, border := strings.HasPrefix(name, "padding"), strings.HasPrefix(name, "border")
	sides := inBlanks(ts)
	if len(sides) > len(of) {
		return nil
	}
	values := make([]value, len(sides))
	for i, side := range sides {
		words := " auto "
		if padding {
			words = ""
		}
		ok := true
		if drawn, wide := borderOf(side, bare); !border {
			values[i], ok = size(side, words)
		} else if values[i] = wide; strings.HasSuffix(name, "style") {
			values[i] = drawn
		}
		if !ok || (padding || border) && isBelow(side) {
			return nil
		}
		values[i].turns = strings.Contains(name, "inline")
	}
	for i, p := range of {
		put(p, values[sideOf(i, len(values))])
	}
	return sets
}

// isVariable is whether a token is a function whose place something else takes.
func isVariable(t token) bool { return t.kind == tokenFunction && (t.text == "var" || t.text == "env") }

// isLine is whether a browser takes ts for the value of a line with a variable in it, or for that of a variable, own. It
// judges before it knows what stands in the place of any (CSS Syntax, sections 5.4.6 and 8.2; CSS Variables, section 3).
func isLine(ts []token, own bool) bool {
	type bracket struct {
		end tokenKind
		of  bool // whether it is that of a variable
	}
	var open []bracket
	for i, t := range ts {
		last := len(open) - 1
		switch t.kind {
		case tokenBad:
			return false
		case '!', ';': // which only stand in brackets
			if last < 0 || open[last].of {
				return false
			}
		case '(':
			open = append(open, bracket{end: ')'})
		case '[':
			open = append(open, bracket{end: ']'})
		case '{':
			if last < 0 && !own { // some lines of them are taken, which nobody writes
				return false
			}
			open = append(open, bracket{end: '}'})
		case tokenFunction:
			if isVariable(t) && !hasName(ts[i:]) {
				return false
			}
			open = append(open, bracket{')', isVariable(t)})
		case ')', ']', '}':
			if last < 0 || open[last].end != t.kind {
				return false
			}
			open = open[:last]
		}
	}
	return true
}

// hasName is whether a variable, with which ts begins, has the name of one and then nothing or a comma. One of the
// browser's own can have whole numbers behind it.
func hasName(ts []token) bool {
	own, named := ts[0].text == "var", false
	for _, t := range ts[1:] {
		switch {
		case t.kind == tokenBlank:
		case t.kind == ',' || t.kind == ')':
			return named
		case !named && t.kind == tokenName && (!own || len(t.text) > 2 && strings.HasPrefix(t.text, "--")):
			named = true
		case !named || own || t.kind != tokenNumber || t.text != "" || t.n < 0 || t.n != math.Trunc(t.n):
			return false
		}
	}
	return named
}

// fill is a value with what the page sets its variables to in their place (CSS Variables,
// section 3), or what stands behind the name of one that it sets to nothing. It returns false
// where there is neither, and where the page sets one to several things, by where it stands.
func (s *styles) fill(ts []token, depth int) (out []token, ok bool) {
	for i := 0; i < len(ts); i++ {
		if !isVariable(ts[i]) {
			out = append(out, ts[i])
			continue
		}
		end := blockEnd(ts, i)
		name, value, given := cutAt(ts[i+1:end-1], ',')
		if set, known := s.variables[trimmed(name)[0].text]; known && ts[i].text == "var" {
			value, given = set, set != nil
		}
		if s.filled++; !given || depth == maxBlocks || s.filled > maxRules {
			return nil, false
		}
		if value, ok = s.fill(value, depth+1); !ok || len(out)+len(value) > maxValue {
			return nil, false
		}
		out, i = append(out, value...), end-1
	}
	return out, true
}

// learn reads what a style sets variables to, wherever it does. One that is set to several
// things is nothing. own is whether it is the style of an element, where no brace ends a line.
func (s *styles) learn(css string, own bool) {
	if !strings.Contains(css, "--") {
		return
	}
	c := scanner{css: css}
	for t := c.next(); t.kind != tokenEnd; t = c.next() {
		from := c.at
		if t.kind != tokenName || !strings.HasPrefix(t.text, "--") || c.solid().kind != ':' {
			c.at = from
			continue
		}
		value := []token{}
		for from = c.at; ; from = c.at {
			if end := c.next().kind; end == tokenEnd || end == ';' || end == '}' && !own {
				break
			}
			c.at = from
			value = c.take(value)
		}
		if value, _ = cutImportant(trimmed(value)); !isLine(value, true) {
			continue
		}
		if was, known := s.variables[t.text]; len(value) > maxValue || known && !slices.Equal(was, value) {
			value = nil
		}
		if s.learned += 1 + len(value); s.learned <= maxLearned {
			s.variables[t.text] = value
		}
	}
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

// namesIn are the words of a value, in lower case. Anything else stands there as a question
// mark.
func namesIn(ts []token) (names []string) {
	for _, t := range ts {
		switch t.kind {
		case tokenBlank:
		case tokenName:
			names = append(names, lowered(t.text))
		default:
			names = append(names, "?")
		}
	}
	return names
}

// wordIn is a value that is one word, or a question mark.
func wordIn(ts []token) string {
	if names := namesIn(ts); len(names) == 1 {
		return names[0]
	}
	return "?"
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
	words := namesIn(ts)
	if len(words) == 1 && isAmong(words[0], displays) {
		return words[0]
	}
	outer, inner, item := "", "", false
	for _, word := range words {
		switch {
		case (word == "block" || word == "inline") && outer == "":
			outer = word
		case isAmong(word, " flow flow-root table flex grid ruby math ") && inner == "":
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

// filterOf is how much of an element its filters leave of its color, and by how much they
// blur it. What the others do to a color is not worked out.
func filterOf(ts []token) (v value, ok bool) {
	v.n = 1
	if len(ts) == 1 && ts[0].is("none") {
		v.word = "none"
		return v, true
	}
	for _, part := range inBlanks(ts) {
		t, inside := part[0], []token(nil)
		if t.kind == tokenFunction {
			inside = trimmed(part[1 : len(part)-1])
		}
		switch {
		case t.kind == tokenAddress:
		case t.kind != tokenFunction || !isAmong(t.text, " blur brightness contrast drop-shadow grayscale hue-rotate invert opacity saturate sepia url "):
			return v, false
		case t.text == "opacity" && len(inside) > 0:
			n, ok := shareOf(inside)
			if !ok {
				return v, false
			}
			v.n *= n
		case t.text == "blur" && len(inside) > 0:
			l, ok := lengthOf(inside, false)
			if !ok {
				return v, false
			}
			v.x = v.x.plus(l)
		}
	}
	return v, true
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

// looks are the words before the size in the line for a font, by what they say. Each may be
// said once.
var looks = []string{
	" italic oblique ", " small-caps ", " bold bolder lighter ",
	" ultra-condensed extra-condensed condensed semi-condensed semi-expanded expanded extra-expanded ultra-expanded ",
}

// fontOf reads the size of letters and the height of lines in the line for all of a font:
// up to four words or numbers for how it looks, its size, and the names of its letters.
func fontOf(ts []token) (size length, line value, ok bool) {
	line.word = "normal"
	if isAmong(wordIn(ts), " caption icon menu message-box small-caption status-bar ") {
		return length{px: 13}, line, true
	}
	parts := inBlanks(ts)
	said := map[int]bool{}
	for count := 0; ; count++ {
		if len(parts) == 0 || count > 4 {
			return size, line, false
		}
		word, t := wordIn(parts[0]), parts[0][0]
		of := slices.IndexFunc(looks, func(words string) bool { return isAmong(word, words) })
		if t.kind == tokenNumber && t.text == "" && 1 <= t.n && t.n <= 1000 {
			of = 2
		}
		if of < 0 && word != "normal" {
			break
		}
		if of >= 0 && said[of] {
			return size, line, false
		}
		said[of] = true
		if parts = parts[1:]; word == "oblique" && len(parts) > 0 { // and by how much
			if _, isAngle := angleOf(parts[0]); isAngle {
				parts = parts[1:]
			}
		}
	}
	rest := slices.Concat(parts...)
	end := blockEnd(rest, 0)
	if size, ok = fontSizeOf(rest[:end], false); !ok {
		return size, line, false
	}
	if rest = rest[end:]; len(rest) > 0 && rest[0].kind == '/' {
		if rest = rest[1:]; len(rest) == 0 {
			return size, line, false
		}
		end = blockEnd(rest, 0)
		if line, ok = lineHeightOf(rest[:end]); !ok {
			return size, line, false
		}
		rest = rest[end:]
	}
	for _, family := range inCommas(rest) {
		names := namesIn(family)
		if len(names) == 0 || len(names) == 1 && isWide(names[0]) || slices.Contains(names, "?") && (len(family) > 1 || family[0].kind != tokenString) {
			return size, line, false
		}
	}
	return size, line, true
}

// cutAt cuts a value at the first token of a kind.
func cutAt(ts []token, kind tokenKind) (before, behind []token, found bool) {
	at := slices.IndexFunc(ts, func(t token) bool { return t.kind == kind })
	if at < 0 {
		return ts, nil, false
	}
	return ts[:at], ts[at+1:], true
}

// containOf is whether a line cuts off what stands outside of a box, in n, and in m in how many directions the box is as
// large as if nothing stood in it: 1 for its width alone. The word apart is there where its layout is its own.
func containOf(name string, ts []token) (v value, ok bool) {
	words := namesIn(ts)
	if len(words) == 1 {
		switch words[0] {
		case "none":
			return v, name == "contain"
		case "normal":
			return v, name != "contain"
		case "strict":
			return value{word: "apart", n: 1, m: 2}, name == "contain"
		case "content":
			return value{word: "apart", n: 1}, name == "contain"
		}
	}
	known, seen := " size inline-size scroll-state anchored ", ""
	if name == "contain" {
		known = " size inline-size layout style paint "
	}
	for _, word := range words {
		if !isAmong(word, known) || isAmong(word, seen) || v.m > 0 && strings.HasSuffix(word, "size") {
			return v, false
		}
		switch word {
		case "size":
			v.m = 2
		case "inline-size":
			v.m = 1
		case "layout":
			v.word = "apart"
		case "paint":
			v.word, v.n = "apart", 1
		}
		seen += " " + word + " "
	}
	return v, len(words) > 0
}

// ratioOf is how many times as wide as high a box is, or 0 where that goes by what stands in it.
func ratioOf(ts []token) (v value, ok bool) {
	var sides []float64
	for _, t := range ts {
		switch {
		case t.kind == tokenNumber && t.text == "" && t.n >= 0 && len(sides) < 2:
			sides = append(sides, t.n)
		case t.kind == '/' && len(sides) == 1, t.kind == tokenBlank:
		case t.kind == tokenName && lowered(t.text) == "auto":
			ok = true
		default:
			return v, false
		}
	}
	switch {
	case len(sides) == 1:
		v.n = sides[0]
	case len(sides) == 2 && sides[1] > 0:
		v.n = sides[0] / sides[1]
	}
	return v, ok || len(sides) > 0
}

// emptyOf is how large a box is that is as large as if nothing stood in it.
func emptyOf(ts []token) (v value, ok bool) {
	for _, part := range inBlanks(ts) {
		if isAmong(wordIn(part), " auto none ") {
			ok = true
		} else if l, is := lengthOf(part, false); is && l.share == 0 {
			v.x, ok = l, true // the last of two, which is the height
		} else {
			return v, false
		}
	}
	return v, ok
}

// borderOf is whether a line draws a border, as a number, and how wide that is.
func borderOf(ts []token, bare bool) (drawn, wide value) {
	wide.x.px = 3
	for _, part := range inBlanks(ts) {
		switch word := wordIn(part); {
		case isAmong(word, " dashed dotted double groove inset outset ridge solid "):
			drawn.n = 1
		case word == "thin":
			wide.x.px = 1
		case word == "thick":
			wide.x.px = 5
		default:
			if l, ok := lengthOf(part, bare); ok {
				wide.x = l
			}
		}
	}
	return drawn, wide
}

// flexOf is whether a box grows in a row of them, and how large it is there before.
func flexOf(ts []token) (grow, basis value, ok bool) {
	switch wordIn(ts) {
	case "none", "initial":
		return value{}, value{word: "auto"}, true
	case "auto":
		return value{n: 1}, value{word: "auto"}, true
	}
	grow.n, basis.share = 1, true // 0%
	numbers, sizes := 0, 0
	for _, part := range inBlanks(ts) {
		if n, is := numberOf(part); is && numbers < 2 {
			if numbers++; numbers == 1 {
				grow.n = n
			}
			ok = true
			continue
		}
		l, is := lengthOf(part, false)
		basis = value{x: l, share: l.share != 0 || part[0].text == "%"}
		if word := wordIn(part); isAmong(word, " auto content min-content max-content fit-content ") {
			basis, is = value{word: word}, true
		}
		if sizes++; !is || sizes > 1 || isBelow(part) {
			return grow, basis, false
		}
		ok = true
	}
	return grow, basis, ok && grow.n >= 0
}

// trackOf is how large the first row or column of a grid is, or a word where that goes by what stands in it.
func trackOf(ts []token) (v value, ok bool) {
	for _, part := range inBlanks(ts) {
		t := part[0]
		switch {
		case t.kind == '[': // names of a line
			continue
		case t.kind == tokenFunction && t.text == "repeat":
			if _, tracks, ok := cutAt(part[1:len(part)-1], ','); ok {
				return trackOf(trimmed(tracks))
			}
			return v, false
		case t.kind == tokenFunction && t.text == "minmax":
			if _, most, ok := cutAt(part[1:len(part)-1], ','); ok {
				return trackOf(trimmed(most))
			}
			return v, false
		case t.kind == tokenNumber && lowered(t.text) == "fr":
			if t.n > 0 {
				return value{word: "auto"}, true
			}
			return value{}, t.n == 0
		}
		if l, is := lengthOf(part, false); is {
			return value{x: l, share: l.share != 0 || t.text == "%"}, !isBelow(part)
		}
		word := wordIn(part)
		return value{word: cmp.Or(word, "auto")}, word != "" || t.kind == tokenFunction
	}
	return v, false
}

// adjustOf is how much larger or smaller the letters of a font are made, for those whose small ones have half the height of
// the font, as most have.
func adjustOf(ts []token) (v value, ok bool) {
	parts := inBlanks(ts)
	last := parts[len(parts)-1]
	if n, ok := numberOf(last); ok {
		return value{word: "number", n: n * 2}, n >= 0 && len(parts) <= 2
	}
	return value{word: "none"}, isAmong(wordIn(last), " none from-font ")
}

// contentOf is the text that a style writes. What it writes from elsewhere, such as from an
// attribute, is not known.
func contentOf(ts []token) (v value, ok bool) {
	if word := wordIn(ts); word == "none" || word == "normal" {
		return value{word: word}, true
	}
	v.word = "text"
	var text strings.Builder
	ts, _, _ = cutAt(ts, '/') // behind which stands what is read aloud
	for _, part := range inBlanks(ts) {
		switch t := part[0]; {
		case t.kind == tokenString:
			text.WriteString(t.text)
		case t.kind == tokenAddress || t.kind == tokenFunction || t.kind == tokenName:
			v.n = 1 // something stands there
		default:
			return v, false
		}
	}
	if parts := inBlanks(ts); len(parts) == 1 {
		if _, is := pictureOf(parts[0]); is {
			v.word = "picture"
		}
	}
	v.text = text.String()
	return v, len(ts) > 0
}

// The functions that paint with several colors, and those that are pictures. Of the pictures
// none is loaded.
const (
	gradients = " linear-gradient radial-gradient conic-gradient repeating-linear-gradient repeating-radial-gradient " +
		"repeating-conic-gradient -webkit-linear-gradient -webkit-radial-gradient -webkit-repeating-linear-gradient " +
		"-webkit-repeating-radial-gradient -webkit-gradient "
	pictures = " url src image-set -webkit-image-set cross-fade -webkit-cross-fade paint "
	// mixWords are those that say where the colors of a gradient go, and how they mix.
	mixWords = " to at from in top bottom left right center circle ellipse closest-side farthest-side closest-corner " +
		"farthest-corner contain cover srgb srgb-linear display-p3 lab oklab xyz hsl hwb lch oklch shorter longer increasing " +
		"decreasing hue linear radial ? "
)

// pictureOf reads one picture behind a text, and returns the colors of a gradient.
func pictureOf(part []token) (colors []color, ok bool) {
	t := part[0]
	switch {
	case t.kind == tokenAddress || t.kind == tokenFunction && isAmong(t.text, pictures):
		return nil, true
	case t.kind != tokenFunction || !isAmong(t.text, gradients):
		return nil, false
	}
	colored := false // whether a color stood right before, so that a number may say where it mixes with the next
	for i, stop := range inCommas(part[1 : len(part)-1]) {
		if stop = trimmed(stop); len(stop) == 0 {
			return nil, false
		}
		if t.text == "-webkit-gradient" && stop[0].kind == tokenFunction { // whose colors stand in others: from(red)
			inside := inCommas(stop[1 : len(stop)-1])
			stop = trimmed(inside[len(inside)-1])
		}
		c, isColor := color{}, false
		if len(stop) > 0 {
			c, isColor = colorOf(stop[:blockEnd(stop, 0)], false)
		}
		switch {
		case isColor:
			colors, colored = append(colors, c), true
		case len(colors) == 0 && (i == 0 || t.text == "-webkit-gradient"): // where to
			for _, word := range namesIn(stop) {
				if !isAmong(word, mixWords) {
					return nil, false
				}
			}
		case !colored || len(stop) != 1 || stop[0].kind != tokenNumber:
			return nil, false
		default:
			colored = false
		}
	}
	return colors, colored
}

// picturesOf reads the pictures behind a text, one over the other.
func picturesOf(ts []token) (colors []color, ok bool) {
	for _, part := range inCommas(ts) {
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

// places are the ways to say where a picture stands, by the kinds of the words in them: h
// left and right, v top and bottom, c the center, and l a length (CSS Backgrounds, 2.6).
const places = " h v c l hv vh hc ch vc cv cc hl lv ll lc cl hlv hvl vlh vhl hlc chl vlc cvl hlvl vlhl "

// groundOf reads the line for all that is behind a text: a color and pictures, each nothing
// where it is not named, and whether the text is cut out of them.
func groundOf(ts []token) (ground, picture []color, clip string, ok bool) {
	layers := inCommas(ts)
	ground, clip = []color{{}}, "border-box"
	for i, layer := range layers {
		// How often each kind of thing is named, where the picture stands, and how large it is.
		var painted, colored, repeated, fixed, boxed, sized int
		place, slash := "", false
		parts := inBlanks(layer)
		for _, part := range parts {
			_, isLength := lengthOf(part, false)
			word := wordIn(part)
			colors, isPicture := pictureOf(part)
			c, isColor := colorOf(part, false)
			switch {
			case part[0].kind == '/' && !slash && place != "":
				slash = true
			case slash && sized < 2 && (isLength || isAmong(word, " auto cover contain ")):
				sized++
			case slash && sized == 0:
				return nil, nil, "", false
			case isLength:
				place += "l"
			case isAmong(word, " left right "):
				place += "h"
			case isAmong(word, " top bottom "):
				place += "v"
			case word == "center":
				place += "c"
			case word == "none" || isPicture:
				painted++
				picture = append(picture, colors...)
			case isAmong(word, " repeat repeat-x repeat-y no-repeat space round "):
				repeated++
			case isAmong(word, " scroll fixed local "):
				fixed++
			case isAmong(word, " border-box padding-box content-box text "):
				boxed++
				clip = word
			case isColor:
				colored++
				ground = []color{c}
			default:
				return nil, nil, "", false
			}
		}
		if len(parts) == 0 || painted > 1 || colored > 1 || repeated > 2 || fixed > 1 || boxed > 2 || place != "" && !isAmong(place, places) ||
			slash && sized == 0 || colored > 0 && i < len(layers)-1 {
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
	sides := inCommas(ts[1 : len(ts)-1])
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
		if !isAmong(wordIn(parts[1]), boxes) {
			return 0, false
		}
		parts = parts[:1]
	}
	if len(parts) != 1 {
		return 0, false
	}
	shape := parts[0]
	if shape[0].kind != tokenFunction || shape[len(shape)-1].kind != ')' {
		return 0, shape[0].kind == tokenAddress || isAmong(wordIn(shape), " none"+boxes)
	}
	inside := shape[1 : len(shape)-1]
	switch shape[0].text {
	case "url", "shape":
		return 0, true
	case "path": // which has something in it where it draws a line, and does not just go somewhere
		drawn := trimmed(inside)[max(0, len(trimmed(inside))-1):]
		return oneIf(len(drawn) == 1 && !strings.ContainsAny(drawn[0].text, "LlHhVvCcSsQqTtAa")), len(drawn) == 1 && drawn[0].kind == tokenString
	case "polygon":
		var x, y []float64
		points := inCommas(inside)
		if len(points) > 1 && isAmong(wordIn(points[0]), " nonzero evenodd ") {
			points = points[1:]
		}
		for _, point := range points {
			at, both := lengthsOf(point)
			if !both || len(at) != 2 {
				return 0, false
			}
			x, y = append(x, at[0]), append(y, at[1])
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
			return 0, ok || slices.Contains(namesIn(inside), "auto")
		}
		return oneIf(n[2]-n[0] <= tiny || n[1]-n[3] <= tiny), true
	case "xywh":
		return oneIf(ok && len(n) == 4 && min(n[2], n[3]) <= tiny), ok && len(n) == 4
	case "circle", "ellipse": // which without a size are as large as they can be
		most := map[string]int{"circle": 1, "ellipse": 2}[shape[0].text]
		return oneIf(ok && len(n) > 0 && slices.Min(n) <= tiny/2.0), ok && (len(n) == 0 || len(n) == most) || strings.HasSuffix(strings.Join(namesIn(inside), " "), "-side")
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
		v.word = "none"
		return v, true
	}
	for _, part := range inBlanks(ts) {
		if part[0].kind != tokenFunction || part[len(part)-1].kind != ')' {
			return v, false
		}
		args := inCommas(part[1 : len(part)-1])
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
		if v.n, v.m = v.n*math.Abs(x), v.m*math.Abs(y); x != 1 || y != 1 {
			v.word = "turned"
		}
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
		return of(len(numbers), 3, 3) && scale(numbers[0]*oneIf(numbers[2] != 0), numbers[1])
	case "scalex":
		return of(len(numbers), 1, 1) && scale(numbers[0], 1)
	case "scaley":
		return of(len(numbers), 1, 1) && scale(1, numbers[0])
	case "scalez": // without any depth nothing shows
		return of(len(numbers), 1, 1) && scale(oneIf(numbers[0] != 0), 1)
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
		return scale(wide, high) && scale(1, oneIf(a >= 0 && b == 0 && c == 0 && d >= 0)*2-1)
	case "rotatex", "rotatey", "rotate3d":
		if len(angles) == 0 {
			return false
		}
		v.word = "turned"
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
	case "rotate", "rotatez":
		v.word = "turned"
		return of(len(angles), 1, 1)
	case "skew", "skewx", "skewy":
		v.word = "turned"
		for _, angle := range angles { // one side lies on the other where it goes all the way down
			v.n *= oneIf(math.Abs(math.Cos(angle*math.Pi/180)) >= 0.001)
		}
		return of(len(angles), 1, 1) || name == "skew" && of(len(angles), 2, 2)
	case "perspective":
		return of(len(lengths), 1, 1) || all == 1 && wordIn(args[0]) == "none"
	}
	return false
}

// moveOf reads a property that is one function of a transform by itself.
func moveOf(name string, ts []token) (v value, ok bool) {
	v.n, v.m = 1, 1
	args := inBlanks(ts)
	switch word := wordIn(ts); {
	case word == "none" && name != "zoom":
		v.word = word
		return v, true
	case word == "normal" && name == "zoom":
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
	switch axis := wordIn(args[0]); {
	case args[len(args)-1][0].text == "": // an angle needs a unit here
		return v, false
	case len(args) == 1:
		return v, v.then("rotate", args)
	case len(args) == 2 && (axis == "x" || axis == "y" || axis == "z"):
		return v, v.then("rotate"+axis, args[1:])
	case len(args) == 4:
		return v, v.then("rotate3d", args)
	}
	return v, false
}
