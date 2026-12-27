package mailread

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// property is one of the CSS properties that decide whether a person sees a text.
type property uint8

const (
	cssVisibility property = iota // these an element has from the one around it
	cssFontSize
	cssColor
	cssFillColor
	cssIndent
	cssWhiteSpace
	cssDirection

	cssDisplay // and these only where it says so
	cssOpacity
	cssGround
	cssGroundClip
	cssPicture // behind the text
	cssWidth
	cssHeight
	cssMaxWidth
	cssMaxHeight
	cssOverflow
	cssPosition
	cssFloat
	cssLeft
	cssRight
	cssTop
	cssMarginLeft
	cssMarginTop
	cssMarginBottom
	cssTransform
	cssClip
	cssClipPath
	cssBidi
	cssProperties // how many there are

	firstOwn = cssDisplay
)

// declaration is one line of a style, which sets a property.
type declaration struct {
	of        property
	value     string // in lower case
	important bool
}

// styles are the rules in the <style> elements of a page that set one of the properties.
type styles struct {
	byTag, byID, byClass map[string][]*rule // by what the last part of the selector names
	count                int
}

// The work that the styles of one message may take.
const (
	// maxRules is how many selectors are read. The longest sheets, which a framework
	// writes into every newsletter, have some 2,000.
	maxRules = 10_000
	// maxSteps allows 100 comparisons for each of 100,000 elements. Real pages take one.
	maxSteps = 10_000_000
)

// rule is a selector, and what it sets for the elements that it fits.
type rule struct {
	last   compound
	around []compound // what stands before the last one, from the inside out
	weight uint64     // how it stands against other rules, before the order they stand in
	sets   []declaration
}

// compound is a part of a selector without a space in it, such as p.note.
type compound struct {
	tag     string // empty for any
	ids     []string
	classes []string
	parent  bool // whether it is the parent of what follows, and not just around it
}

// element is what a rule asks of an element.
type element struct {
	tag, id string
	classes []string // in order
}

func (c *compound) fits(e *element) bool {
	if c.tag != "" && c.tag != e.tag {
		return false
	}
	for _, id := range c.ids {
		if id != e.id {
			return false
		}
	}
	for _, class := range c.classes {
		if _, ok := slices.BinarySearch(e.classes, class); !ok {
			return false
		}
	}
	return true
}

// read reads one style sheet. It returns whether it read all of it.
func (s *styles) read(css string) bool {
	if s.byTag == nil {
		s.byTag, s.byID, s.byClass = map[string][]*rule{}, map[string][]*rule{}, map[string][]*rule{}
	}
	for css = withoutComments(css); css != ""; {
		css = s.rules(css, true, 0)
	}
	return s.count <= maxRules
}

// withoutComments is css with a space for each comment. One without an end goes to the end.
func withoutComments(css string) string {
	var b strings.Builder
	for {
		before, rest, more := strings.Cut(css, "/*")
		b.WriteString(before)
		if !more {
			return b.String()
		}
		b.WriteByte(' ')
		_, css, _ = strings.Cut(rest, "*/")
	}
}

// rules reads rules up to the brace that ends them, and returns what stands behind it.
func (s *styles) rules(css string, apply bool, depth int) (rest string) {
	for {
		css = strings.TrimLeft(css, " \t\r\n\f;")
		if after, ok := strings.CutPrefix(css, "<!--"); ok {
			css = after
			continue
		}
		if after, ok := strings.CutPrefix(css, "-->"); ok {
			css = after
			continue
		}
		if css == "" {
			return ""
		}
		end := until(css, "{};")
		head := strings.TrimSpace(css[:end])
		switch {
		case end == len(css):
			return ""
		case css[end] == '}':
			return css[end+1:]
		case css[end] == ';': // such as @import, which no mail program loads
			css = css[end+1:]
			continue
		}
		css = css[end+1:]
		if !strings.HasPrefix(head, "@") {
			var body string
			body, css = block(css)
			if apply {
				s.add(head, declarations(body))
			}
			continue
		}
		at := strings.IndexAny(head+" ", " \t\r\n\f(")
		name, query := strings.ToLower(head[:at]), head[at:]
		switch {
		case depth >= 16: // nobody writes one, and each level takes a place on the stack
			_, css = block(css)
		case name == "@media":
			css = s.rules(css, apply && forScreen(query), depth+1)
		case name == "@supports" || name == "@layer":
			css = s.rules(css, apply, depth+1)
		default: // such as @font-face
			_, css = block(css)
		}
	}
}

// until is where the first of stops stands in css, outside of strings and brackets, or its
// length.
func until(css, stops string) int {
	inside := 0
	for i := 0; i < len(css); i++ {
		switch c := css[i]; c {
		case '\\':
			i++
		case '"', '\'':
			for i++; i < len(css) && css[i] != c && css[i] != '\n'; i++ {
				if css[i] == '\\' {
					i++
				}
			}
		case '(', '[':
			inside++
		case ')', ']':
			inside = max(0, inside-1)
		default:
			if inside == 0 && strings.IndexByte(stops, c) >= 0 {
				return i
			}
		}
	}
	return len(css)
}

// block is what stands in css before the brace that ends it, and what stands behind.
func block(css string) (body, rest string) {
	inside := 0
	for at := 0; ; at++ {
		at += until(css[at:], "{}")
		switch {
		case at >= len(css):
			return css, ""
		case css[at] == '{':
			inside++
		case inside == 0:
			return css[:at], css[at+1:]
		default:
			inside--
		}
	}
}

// add adds what a rule sets for each of its selectors that can be read. The others name
// elements by more than their names, classes and IDs, and are passed over.
func (s *styles) add(selectors string, sets []declaration) {
	for selectors != "" && len(sets) > 0 {
		end := until(selectors, ",")
		one := strings.TrimSpace(selectors[:end])
		selectors = selectors[min(len(selectors), end+1):]
		r, ok := selector(one)
		if !ok {
			continue
		}
		if s.count++; s.count > maxRules {
			return
		}
		r.sets, r.weight = sets, r.weight|uint64(s.count)
		switch {
		case len(r.last.ids) > 0:
			s.byID[r.last.ids[0]] = append(s.byID[r.last.ids[0]], r)
		case len(r.last.classes) > 0:
			s.byClass[r.last.classes[0]] = append(s.byClass[r.last.classes[0]], r)
		default:
			s.byTag[r.last.tag] = append(s.byTag[r.last.tag], r)
		}
	}
}

// selector reads one selector of elements, classes and IDs, such as td.note > p.
func selector(text string) (*rule, bool) {
	r := &rule{}
	for text != "" {
		c, rest, ok := r.compound(text)
		if !ok {
			return nil, false
		}
		behind := strings.TrimLeft(rest, " \t\r\n\f")
		if len(behind) == len(rest) && rest != "" && rest[0] != '>' {
			return nil, false // a sign that asks for more than a name
		}
		if inner, ok := strings.CutPrefix(behind, ">"); ok {
			if c.parent, behind = true, strings.TrimLeft(inner, " \t\r\n\f"); behind == "" {
				return nil, false
			}
		}
		r.around, text = append(r.around, c), behind
	}
	if len(r.around) == 0 || len(r.around) > 16 {
		return nil, false
	}
	slices.Reverse(r.around)
	r.last, r.around = r.around[0], r.around[1:]
	return r, true
}

// What a name in a selector weighs, by its kind. The most there can be in one of a lighter
// kind, 128, weigh less than one of the next, and all of them less than [byElement].
const (
	ofTag   = 1 << 32 // more than the order of the rules
	ofClass = 1 << 42
	ofID    = 1 << 52
)

// compound reads the part that a selector begins with, and counts what it weighs.
func (r *rule) compound(text string) (c compound, rest string, ok bool) {
	for text != "" {
		sign := text[0]
		if sign == '*' {
			text, ok = text[1:], true
			continue
		}
		if sign == '.' || sign == '#' || sign == ':' {
			text = text[1:]
		}
		name, after := identifier(text)
		switch {
		case name == "" && len(after) == len(text) && sign != '.' && sign != '#' && sign != ':':
			return c, text, ok
		case name == "":
			return c, "", false
		case sign == '.':
			c.classes = append(c.classes, name)
			r.weight += ofClass
		case sign == '#':
			c.ids = append(c.ids, name)
			r.weight += ofID
		case sign != ':':
			c.tag = name
			r.weight += ofTag
		case name != "link": // that one is a link nobody has opened, as every one is here
			return c, "", false
		}
		// Nobody writes more of them, and each is compared with each class of an element.
		if text, ok = after, true; len(c.classes)+len(c.ids) > 8 {
			return c, "", false
		}
	}
	return c, "", ok
}

// nameSign is whether c may stand in a name as it is.
func nameSign(c byte) bool {
	return 'a' <= c|0x20 && c|0x20 <= 'z' || '0' <= c && c <= '9' || c == '-' || c == '_' || c >= utf8.RuneSelf
}

// identifier is the name that css begins with, in lower case and its escapes read, and
// what follows it. Case tells no class from another in a page without a doctype.
func identifier(css string) (name, rest string) {
	var b strings.Builder
	for css != "" {
		c := css[0]
		if c == '\\' {
			var sign rune
			sign, css = escaped(css[1:])
			b.WriteRune(sign)
			continue
		}
		if !nameSign(c) {
			break
		}
		b.WriteByte(c)
		css = css[1:]
	}
	return strings.ToLower(b.String()), css
}

// escaped is the sign that css begins with, written as a number or as it stands, behind a
// backslash (CSS Syntax, section 4.3.7).
func escaped(css string) (rune, string) {
	digits := 0
	for digits < min(6, len(css)) && hexDigit(css[digits]) >= 0 {
		digits++
	}
	if digits == 0 {
		sign, size := utf8.DecodeRuneInString(css)
		return sign, css[size:]
	}
	n, _ := strconv.ParseUint(css[:digits], 16, 32)
	css = css[digits:]
	if css != "" && strings.IndexByte(" \t\r\n\f", css[0]) >= 0 {
		css = css[1:]
	}
	if n == 0 || n > utf8.MaxRune {
		return utf8.RuneError, css
	}
	return rune(n), css
}

// unescapedCSS is css with its escapes read.
func unescapedCSS(css string) string {
	if !strings.Contains(css, `\`) {
		return css
	}
	var b strings.Builder
	for css != "" {
		if css[0] != '\\' {
			b.WriteByte(css[0])
			css = css[1:]
			continue
		}
		var sign rune
		sign, css = escaped(css[1:])
		b.WriteRune(sign)
	}
	return b.String()
}

// declarations reads what stands between the braces of a rule or in a style attribute: of
// the lines that set one property the last, and the last that is important. A value that is
// none is left out, as a browser does, or it would undo the one before it.
func declarations(css string) (sets []declaration) {
	for css != "" {
		end := until(css, ";{")
		one := css[:end]
		css = css[end:]
		if strings.HasPrefix(css, "{") { // a rule inside the rule
			_, css = block(css[1:])
			continue
		}
		css = strings.TrimPrefix(css, ";")
		name, value, ok := strings.Cut(one, ":")
		if !ok {
			continue
		}
		name = strings.ToLower(strings.TrimSpace(unescapedCSS(name)))
		value = strings.ToLower(strings.TrimSpace(unescapedCSS(value)))
		important := false
		if at := strings.LastIndexByte(value, '!'); at >= 0 && strings.TrimSpace(value[at+1:]) == "important" {
			value, important = strings.TrimSpace(value[:at]), true
		}
		for _, d := range declare(name, value) {
			d.important = important
			sets = append(slices.DeleteFunc(sets, func(o declaration) bool {
				return o.of == d.of && o.important == d.important
			}), d)
		}
	}
	return sets
}

// declare is what one line of a style sets of the properties that matter here.
func declare(name, value string) []declaration {
	one := func(of property, valid bool) []declaration {
		if !valid && value != "inherit" && value != "initial" && value != "unset" && value != "revert" {
			return nil
		}
		return []declaration{{of: of, value: value}}
	}
	isLength := func(value string) bool {
		_, ok := length(value, 16, 0)
		return ok || value == "auto" || value == "none"
	}
	isSize := func(value string) bool { return isLength(value) && !strings.HasPrefix(value, "-") }
	isOne := func(words ...string) bool { return slices.Contains(words, value) }
	switch name {
	case "display":
		return one(cssDisplay, isDisplay(value))
	case "content-visibility":
		if value == "hidden" {
			return []declaration{{of: cssVisibility, value: value}}
		}
	case "visibility":
		return one(cssVisibility, isOne("visible", "hidden", "collapse"))
	case "opacity":
		_, ok := fraction(value)
		return one(cssOpacity, ok)
	case "filter":
		if _, rest, ok := strings.Cut(value, "opacity("); ok {
			value, _, _ = strings.Cut(rest, ")")
			_, ok = fraction(strings.TrimSpace(value))
			return one(cssOpacity, ok)
		}
	case "font-size":
		_, ok := fontSize(value, 16)
		return one(cssFontSize, ok)
	case "font":
		for word := range strings.FieldsSeq(value) {
			word, _, _ = strings.Cut(word, "/") // the height of its lines
			// Of the numbers without a unit only 0 is a size. The others are weights.
			if _, ok := fontSize(word, 16); ok && (word == "0" || strings.TrimRight(word, "0123456789") == word) {
				return []declaration{{of: cssFontSize, value: word}}
			}
		}
	case "color":
		_, ok := colorOf(value)
		return one(cssColor, ok)
	case "-webkit-text-fill-color":
		_, ok := colorOf(value)
		return one(cssFillColor, ok)
	case "background-color":
		_, ok := colorOf(value)
		return one(cssGround, ok || value == "currentcolor")
	case "background-image":
		return one(cssPicture, value != "")
	case "background-clip", "-webkit-background-clip":
		return one(cssGroundClip, value != "")
	case "background":
		return background(value)
	case "width", "inline-size":
		return one(cssWidth, isSize(value))
	case "height", "block-size":
		return one(cssHeight, isSize(value))
	case "max-width", "max-inline-size":
		return one(cssMaxWidth, isSize(value))
	case "max-height", "max-block-size":
		return one(cssMaxHeight, isSize(value))
	case "overflow":
		return one(cssOverflow, isOverflow(value))
	case "overflow-x", "overflow-y":
		// What one of them clips, the other one doesn't show either.
		if value != "visible" {
			return one(cssOverflow, isOverflow(value))
		}
	case "position":
		return one(cssPosition, isOne("static", "relative", "absolute", "fixed", "sticky"))
	case "float":
		return one(cssFloat, isOne("left", "right", "none", "inline-start", "inline-end"))
	case "left", "inset-inline-start":
		return one(cssLeft, isLength(value))
	case "right", "inset-inline-end":
		return one(cssRight, isLength(value))
	case "top", "inset-block-start":
		return one(cssTop, isLength(value))
	case "inset":
		return sides(value, cssTop, cssProperties, cssLeft)
	case "margin":
		return sides(value, cssMarginTop, cssMarginBottom, cssMarginLeft)
	case "margin-left", "margin-inline-start":
		return one(cssMarginLeft, isLength(value))
	case "margin-top", "margin-block-start":
		return one(cssMarginTop, isLength(value))
	case "margin-bottom", "margin-block-end":
		return one(cssMarginBottom, isLength(value))
	case "text-indent":
		return one(cssIndent, isLength(value))
	case "transform", "-webkit-transform", "-ms-transform":
		return one(cssTransform, strings.HasSuffix(value, ")") || value == "none")
	case "clip":
		return one(cssClip, strings.HasPrefix(value, "rect(") || value == "auto")
	case "clip-path", "-webkit-clip-path":
		return one(cssClipPath, strings.HasSuffix(value, ")") || value == "none")
	case "white-space":
		return one(cssWhiteSpace, isOne("normal", "nowrap", "pre", "pre-wrap", "pre-line", "break-spaces"))
	case "direction":
		return one(cssDirection, isOne("ltr", "rtl"))
	case "unicode-bidi":
		return one(cssBidi, isOne("normal", "embed", "isolate", "plaintext", "bidi-override", "isolate-override"))
	}
	return nil
}

// displays are the values of display that browsers and Word know.
const displays = " none block inline inline-block flow-root flex inline-flex grid inline-grid table inline-table table-row " +
	"table-cell table-row-group table-header-group table-footer-group table-column table-column-group table-caption " +
	"list-item contents run-in ruby -webkit-box -webkit-inline-box -webkit-flex -webkit-inline-flex -ms-flexbox "

func isDisplay(value string) bool { return value != "" && strings.Contains(displays, " "+value+" ") }

func isOverflow(value string) bool {
	words := strings.Fields(value)
	return len(words) > 0 && !slices.ContainsFunc(words, func(w string) bool {
		return !slices.Contains([]string{"visible", "hidden", "scroll", "auto", "clip", "overlay"}, w)
	})
}

// sides sets what one to four lengths say of the sides of a box, the right one left out.
// Where below is no property the lower one is as well.
func sides(value string, above, below, before property) (sets []declaration) {
	words := strings.Fields(value)
	if len(words) == 0 || len(words) > 4 {
		return nil
	}
	for _, w := range words {
		if _, ok := length(w, 16, 0); !ok && w != "auto" {
			return nil
		}
	}
	side := func(n int) string { return words[sideOf(n, len(words))] }
	sets = append(sets, declaration{of: above, value: side(0)}, declaration{of: before, value: side(3)})
	if below != cssProperties {
		sets = append(sets, declaration{of: below, value: side(2)})
	}
	return sets
}

// background is what the line for all of a background sets: a color and a gradient, each
// none where it is not named.
func background(value string) []declaration {
	ground, picture := "transparent", "none"
	for rest := value; rest != ""; {
		end := until(rest, " ,/")
		word := rest[:end]
		rest = strings.TrimLeft(rest[end:], " ,/")
		if _, ok := colorOf(word); ok || word == "currentcolor" {
			ground = word
		} else if strings.Contains(word, "gradient(") {
			picture = word
		}
	}
	return []declaration{{of: cssGround, value: ground}, {of: cssPicture, value: picture}}
}

// screen is how many pixels wide the page is taken to be: a mail program's window on a
// computer. What a newsletter shows on a phone alone is hidden there.
const screen = 1000

// forScreen is whether styles for media apply on such a screen, in its light colors.
// What it does not know does not apply.
func forScreen(media string) bool {
	media = strings.Join(strings.Fields(strings.ToLower(media)), " ")
	if media == "" {
		return true
	}
	for query := range strings.SplitSeq(media, ",") {
		what, not := strings.CutPrefix(strings.TrimSpace(query), "not ")
		fits := true
		for part := range strings.SplitSeq(what, " and ") {
			fits = fits && fitsScreen(strings.TrimSpace(part))
		}
		if fits != not {
			return true
		}
	}
	return false
}

func fitsScreen(part string) bool {
	part = strings.TrimPrefix(part, "only ")
	if part == "all" || part == "screen" {
		return true
	}
	name, value, _ := strings.Cut(strings.Trim(part, "() "), ":")
	value = strings.TrimSpace(value)
	px, ok := length(value, 16, 0)
	switch strings.TrimSpace(name) {
	case "min-width", "min-device-width":
		return ok && px <= screen
	case "max-width", "max-device-width":
		return ok && px >= screen
	case "prefers-color-scheme":
		return value == "light"
	}
	return false
}
