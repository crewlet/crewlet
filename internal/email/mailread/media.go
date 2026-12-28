package mailread

import (
	"slices"
	"strings"
)

// The window that a page is read in: a mail program's on a computer. What a newsletter shows
// on a phone alone is hidden there.
const (
	screen     = 1000 // pixels wide,
	screenHigh = 700  // and high
)

// answer is what is known of a condition.
type answer int8

const (
	no answer = iota - 1
	unknown
	yes
)

func answerOf(is bool) answer {
	if is {
		return yes
	}
	return no
}

// condition reads a condition that is made of others with not and with the words in joints,
// all of them the same one (Media Queries, section 3, and CSS Conditional Rules, section 5).
// one says what holds of a single one: of a function called name, or without a name of what
// stands in brackets. ok is whether it is written as one.
func condition(css, joints string, depth int, one func(name, inside string) answer) (holds answer, ok bool) {
	s := scanner{css: css}
	operand := func(t token) (answer, bool) {
		if t.kind != '(' && t.kind != tokenFunction || depth == maxBlocks {
			return no, false
		}
		from := s.at
		s.skip(t)
		inside := strings.TrimSuffix(css[from:s.at], ")")
		if t.kind == '(' {
			if all, isOne := condition(inside, " and or ", depth+1, one); isOne {
				return all, true
			}
		}
		return one(t.text, inside), true
	}
	t := s.solid()
	if t.is("not") {
		holds, ok = operand(s.solid())
		return -holds, ok && s.solid().kind == tokenEnd
	}
	holds, ok = operand(t)
	joint := ""
	for t = s.solid(); ok && t.kind != tokenEnd; t = s.solid() {
		if joint == "" && strings.Contains(joints, " "+lowered(t.text)+" ") {
			joint = lowered(t.text)
		}
		if joint == "" || !t.is(joint) {
			return no, false
		}
		var more answer
		if more, ok = operand(s.solid()); joint == "and" {
			holds = min(holds, more)
		} else {
			holds = max(holds, more)
		}
	}
	return holds, ok
}

// supports is whether what stands behind @supports holds. What this package does not know is
// taken for something that a browser does not know either.
func (s *styles) supports(head string) bool {
	holds, ok := condition(head, " and or ", 0, func(name, inside string) answer {
		c := &styleReader{scanner: scanner{css: inside}, to: s}
		if name == "selector" {
			one, _, t := c.selector(tokenEnd, false, 0)
			return answerOf(one.parts != nil && t.kind == tokenEnd)
		}
		t := c.solid()
		if name != "" || t.kind != tokenName {
			return no
		}
		if strings.HasPrefix(t.text, "--") {
			return answerOf(c.solid().kind == ':')
		}
		sets, _ := c.line(t.text, nil, true)
		return answerOf(len(sets) > 0 && c.at == len(inside) && !strings.HasSuffix(inside, ";"))
	})
	return ok && holds == yes
}

// forScreen is whether styles for media count in that window. What it does not know of one
// does not hold.
func forScreen(media string) bool {
	if len(media) > maxHead {
		return false
	}
	s := scanner{css: media}
	return s.solid().kind == tokenEnd || slices.ContainsFunc(partsOf(media), isScreen)
}

// isScreen is whether one query of a list holds, such as screen and (min-width: 600px).
func isScreen(query string) bool {
	s := scanner{css: query}
	t := s.solid()
	not := t.is("not")
	if not || t.is("only") {
		t = s.solid()
	}
	if t.kind != tokenName { // it names no kind of device
		holds, ok := condition(query, " and or ", 0, feature)
		return ok && holds == yes
	}
	kind := lowered(t.text)
	holds := answerOf(kind == "all" || kind == "screen")
	if t = s.solid(); t.kind != tokenEnd {
		more, ok := condition(query[s.at:], " and ", 0, feature)
		if !ok || !t.is("and") {
			return false
		}
		holds = min(holds, more)
	}
	if not {
		holds = -holds
	}
	return holds == yes && !slices.Contains([]string{"and", "layer", "not", "only", "or"}, kind)
}

// screenWords are what the window says of itself in words, and the other words that there
// are for it.
var screenWords = map[string]string{
	"any-hover": "hover none", "any-pointer": "fine coarse none", "color-gamut": "srgb p3 rec2020", "device-posture": "continuous folded",
	"display-mode": "browser standalone minimal-ui fullscreen", "dynamic-range": "standard high", "forced-colors": "none active",
	"hover": "hover none", "orientation": "landscape portrait", "overflow-block": "scroll none paged",
	"overflow-inline": "scroll none", "pointer": "fine coarse none", "prefers-color-scheme": "light dark",
	"prefers-contrast": "no-preference more less custom", "prefers-reduced-motion": "no-preference reduce",
	"prefers-reduced-transparency": "no-preference reduce", "scripting": "none initial-only enabled", "update": "fast slow none",
}

// screenNumbers are what it says in numbers, each with what it is counted in: px, a share
// of two numbers, dots for each pixel, or nothing.
var screenNumbers = map[string]struct {
	n  float64
	in string
}{
	"aspect-ratio": {screen / float64(screenHigh), "/"}, "device-aspect-ratio": {screen / float64(screenHigh), "/"},
	"width": {screen, "px"}, "device-width": {screen, "px"}, "height": {screenHigh, "px"}, "device-height": {screenHigh, "px"},
	"color": {8, ""}, "color-index": {0, ""}, "monochrome": {0, ""}, "grid": {0, ""}, "-webkit-transform-3d": {1, ""},
	"horizontal-viewport-segments": {1, ""}, "vertical-viewport-segments": {1, ""},
	"-webkit-device-pixel-ratio": {1, ""}, "resolution": {1, "dppx"},
}

// feature is whether the window has a feature such as min-width: 600px. A function is none.
func feature(function, css string) answer {
	var ts []token
	s := scanner{css: css}
	for t := s.next(); t.kind != tokenEnd; t = s.next() {
		ts = append(ts, t)
	}
	if ts = trimmed(ts); len(ts) == 0 || function != "" {
		return unknown
	}
	name := lowered(ts[0].text)
	behind := trimmed(ts[1:])
	bare, own := strings.CutPrefix(name, "-webkit-")
	bare, least := strings.CutPrefix(bare, "min-")
	bare, most := strings.CutPrefix(bare, "max-")
	if own {
		bare = "-webkit-" + bare
	}
	words, inWords := screenWords[name]
	ours, _, _ := strings.Cut(words, " ")
	have, inNumbers := screenNumbers[bare]
	switch {
	case ts[0].kind != tokenName || len(behind) > 0 && behind[0].kind != ':':
		return ranged(ts)
	case len(behind) == 0 && inWords:
		return answerOf(ours != "none" && ours != "no-preference")
	case len(behind) == 0 && inNumbers && !least && !most:
		return answerOf(have.n != 0)
	case len(behind) == 0 || !inWords && !inNumbers || least && most:
		return unknown
	}
	value := trimmed(behind[1:])
	if inWords {
		if word := wordIn(value); isAmong(word, " "+words+" ") {
			return answerOf(word == ours)
		}
		return unknown
	}
	n, ok := inUnit(value, have.in)
	switch {
	case !ok:
		return unknown
	case least:
		return answerOf(have.n >= n)
	case most:
		return answerOf(have.n <= n)
	}
	return answerOf(have.n == n)
}

// ranged is whether the window has a feature that is written as a comparison, with one bound
// or with two: 400px <= width < 2000px.
func ranged(ts []token) answer {
	var sides [][]token
	var ways []string // how each side compares with the next
	from := 0
	for i := 0; i < len(ts); i++ {
		if t := ts[i]; t.kind == '<' || t.kind == '>' || t.kind == '=' {
			sides, ways = append(sides, ts[from:i]), append(ways, string(rune(t.kind)))
			if t.kind != '=' && i+1 < len(ts) && ts[i+1].kind == '=' {
				i++
				ways[len(ways)-1] += "="
			}
			from = i + 1
		}
	}
	sides = append(sides, ts[from:])
	for i := range sides {
		sides[i] = trimmed(sides[i])
	}
	named := slices.IndexFunc(sides, func(side []token) bool { return len(side) == 1 && side[0].kind == tokenName })
	if named < 0 || len(sides) < 2 || len(sides) > 3 || len(sides) == 3 && (named != 1 || ways[0][0] != ways[1][0] || ways[0] == "=") {
		return unknown
	}
	have, ok := screenNumbers[lowered(sides[named][0].text)]
	holds := yes
	for i, way := range ways {
		at := i + 1 // the side with the bound, which stands behind the name or before it
		if at == named {
			at = i
			way = strings.NewReplacer("<", ">", ">", "<").Replace(way)
		}
		n, isIn := inUnit(sides[at], have.in)
		if !ok || !isIn {
			return unknown
		}
		var is bool
		switch way {
		case "<":
			is = have.n < n
		case "<=":
			is = have.n <= n
		case ">":
			is = have.n > n
		case ">=":
			is = have.n >= n
		default:
			is = have.n == n
		}
		holds = min(holds, answerOf(is))
	}
	return holds
}

// inUnit is the number that a value comes to in a unit.
func inUnit(value []token, unit string) (n float64, ok bool) {
	if unit == "px" {
		var size length
		size, ok = lengthOf(value, false)
		return size.in(fontMedium, screen), ok
	}
	over, under, both := cutAt(value, '/')
	if unit == "/" && both {
		if under = trimmed(under); len(under) != 1 || under[0].kind != tokenNumber || under[0].text != "" || under[0].n == 0 {
			return 0, false
		}
		n, ok = inUnit(trimmed(over), unit)
		return n / under[0].n, ok
	}
	if len(value) == 0 || value[0].kind != tokenNumber {
		return 0, false
	}
	n = value[0].n
	switch {
	case len(value) != 1:
		return 0, false
	case unit == "dppx":
		per := map[string]float64{"dppx": 1, "x": 1, "dpi": 1.0 / 96, "dpcm": 2.54 / 96}[value[0].text]
		return n * per, per != 0
	}
	return n, value[0].text == ""
}
