package mailread

import (
	"cmp"
	"slices"
	"strings"
)

// styles are the rules in the <style> elements of a page that set one of the properties.
type styles struct {
	of     rules // those for elements,
	before rules // for the text that they write before what stands in one,
	after  rules // and for the text behind it,
	marker rules // for what stands before an item of a list,
	hint   rules // and for the words in an empty field
	layers layer // what stands in no layer, with all layers in it
	// old is whether the page is read by the rules of old (quirks mode): the case of a class
	// does not count then, and a length needs no unit.
	old bool

	variables map[string][]token // what they are set to, or nil for one with several values

	// What was read so far: selectors, layers that a rule names, the tokens of what variables
	// are set to, and how often one was put in its place.
	count, named, learned, filled int
}

// rules are found by what the last part of their selectors names.
type rules struct{ byTag, byID, byClass map[string][]*rule }

// The work that the styles of one message may take, and what of a sheet is passed over
// because nobody writes it.
const (
	// maxRules is how many selectors are read, how many names of layers, and how many places
	// with a variable. The longest sheets, which a framework writes into every newsletter,
	// have some 2,000 selectors.
	maxRules = 10_000
	// maxLearned is how many tokens the values of all variables may have: ten for as many as
	// there may be selectors.
	maxLearned = 10 * maxRules
	// maxSteps allows 100 comparisons for each of 100,000 elements. Real pages take one.
	maxSteps = 10_000_000
	// maxParts and maxNames are how many parts a selector may have, and names each part. In
	// real sheets both are four at most.
	maxParts, maxNames = 16, 8
	// maxBlocks is how deep blocks may stand in one another: twice as deep as real ones do.
	maxBlocks = 8
	// maxHead is how many bytes may stand before the block of a rule such as @media.
	maxHead = 4 << 10
	// maxValue is how many tokens a value may have. A gradient of thirty colors has 150.
	maxValue = 1_000
)

// rule is a selector, and what it sets for the elements that it fits.
type rule struct {
	parts  []compound // from the inside out
	weight uint64     // how it stands against other rules
	layer  *layer
	sets   []declaration
}

// element is what a rule asks of an element.
type element struct {
	tag, id string
	classes []string // in order
	link    bool
}

func (c *compound) fits(e *element) bool {
	if c.tag != "" && c.tag != e.tag || c.link && !e.link {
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

// layer is a layer of rules (CSS Cascade, section 6.4).
type layer struct {
	parts []*layer // the layers in it, in their order
	names map[string]*layer
	rank  uint64 // where it stands among all layers
}

// part is the layer of a name in l. One without a name is always a new one.
func (l *layer) part(name string) *layer {
	if part := l.names[name]; part != nil && name != "" {
		return part
	}
	if l.names == nil {
		l.names = map[string]*layer{}
	}
	part := &layer{}
	l.parts, l.names[name] = append(l.parts, part), part
	return part
}

// order gives l and its parts their ranks, from the next one on, and returns the one behind
// them. The rules that stand in a layer itself count for more than those of its parts.
func (l *layer) order(next uint64) uint64 {
	for _, part := range l.parts {
		next = part.order(next)
	}
	l.rank = next
	return next + 1
}

// What a rule weighs, as one number: where it stands, the names in its selector by their
// kind, and its layer. Each has room for more than there can be: 8 blocks with 16 parts of
// 8 names come to half of what the names have.
const (
	ofTag     = 1 << 14
	ofClass   = 1 << 25
	ofID      = 1 << 36
	ofLayer   = 1 << 47
	allLayers = 1<<62 - ofLayer
)

func (r *rules) add(one *rule) {
	at, name := &r.byTag, one.parts[0].tag
	if last := &one.parts[0]; len(last.ids) > 0 {
		at, name = &r.byID, last.ids[0]
	} else if len(last.classes) > 0 {
		at, name = &r.byClass, last.classes[0]
	}
	if *at == nil {
		*at = map[string][]*rule{}
	}
	(*at)[name] = append((*at)[name], one)
}

// name is the name of a class or an ID as it is compared.
func (s *styles) name(text string) string {
	if s.old {
		return lowered(text)
	}
	return text
}

// read reads one style sheet.
func (s *styles) read(css string) {
	c := &styleReader{scanner: scanner{css: css}, to: s}
	c.rules(place{layer: &s.layers})
}

// isCut is whether some of the rules were not read, because there are too many.
func (s *styles) isCut() bool {
	return max(s.count, s.named, s.filled) > maxRules || s.learned > maxLearned
}

// end puts the rules into their order, when all sheets are read.
func (s *styles) end() {
	s.layers.order(1)
	for _, all := range []*rules{&s.of, &s.before, &s.after, &s.marker, &s.hint} {
		for _, by := range []map[string][]*rule{all.byTag, all.byID, all.byClass} {
			for _, some := range by {
				for _, r := range some {
					r.weight += r.layer.rank * ofLayer
				}
			}
		}
	}
}

// add adds what a rule sets for each of its selectors.
func (s *styles) add(list []selector, sets []declaration, in *layer) {
	if len(sets) == 0 {
		return
	}
	for _, one := range list {
		if s.count++; s.count > maxRules {
			return
		}
		r := &rule{one.parts, one.weight + uint64(s.count), in, sets}
		switch one.pseudo {
		case "":
			s.of.add(r)
		case "before":
			s.before.add(r)
		case "after":
			s.after.add(r)
		case "marker":
			s.marker.add(r)
		default:
			s.hint.add(r)
		}
	}
}

// layerOf is the layer in another one that a name such as a.b names.
func (s *styles) layerOf(in *layer, name string) *layer {
	part := func(name string) {
		if s.named++; s.named <= maxRules {
			in = in.part(name)
		}
	}
	c, found := scanner{css: name}, false
	for t := c.solid(); t.kind != tokenEnd; t = c.solid() {
		if t.kind == tokenName {
			part(t.text)
			found = true
		}
	}
	if !found {
		part("")
	}
	return in
}

// styleReader reads a style sheet, or the style of one element. It reads the rules that can
// be told without more than the names in them, and drops what a browser drops.
type styleReader struct {
	scanner
	to    *styles
	begun bool // whether it has read a rule, behind which no namespace is declared
	other bool // whether its rules are for elements of another kind than those of a page
}

// place is where a rule stands.
type place struct {
	layer  *layer
	around []selector // those of the rule that it stands in, if it stands in one
	depth  int        // how many blocks are around it
}

// rules reads rules up to the end of the block that they stand in, or of the sheet.
func (c *styleReader) rules(in place) {
	for {
		from := c.at
		switch t := c.next(); {
		case t.kind == tokenEnd || t.kind == '}' && in.depth > 0:
			return
		case t.kind == tokenBlank || in.depth == 0 && (t.kind == tokenOpen || t.kind == tokenShut):
		case t.kind == tokenAt:
			c.atRule(t.text, in)
		default:
			c.at = from
			c.rule(in)
		}
	}
}

// rule reads the selectors of a rule, and the block behind them. A browser that can't read
// one of the selectors drops the rule.
func (c *styleReader) rule(in place) {
	c.begun = true
	from := c.at
	list, ok := c.selectors('{', in.around != nil, 0)
	if !ok {
		c.at = from
		if c.head(in, in.around != nil) == '{' {
			c.skip(token{kind: '{'})
		}
		return
	}
	if in.around != nil {
		// Each of them is a selector for each of those around it.
		if c.to.count += len(in.around) * len(list); c.to.count > maxRules {
			list = nil
		} else {
			list = within(in.around, list)
		}
	}
	if in.depth++; in.depth > maxBlocks || len(list) == 0 {
		c.skip(token{kind: '{'})
		return
	}
	in.around = list
	c.block(in)
}

// head reads on to what ends the beginning of a rule: its block, or the end of the block
// around it, which is left there. ends is whether a semicolon does as well, as it does that
// of an at-rule, and of any that stands in another rule.
func (c *styleReader) head(in place, ends bool) tokenKind {
	stops := "{"
	if in.depth > 0 {
		stops += "}"
	}
	if ends {
		stops += ";"
	}
	end := c.until(stops)
	if end == '}' {
		c.at--
	}
	return end
}

// block reads what stands between the braces of a rule: lines that set something, and
// further rules, which are for what stands in the elements that its selectors fit.
func (c *styleReader) block(in place) {
	var sets []declaration
	flush := func() {
		if !c.other {
			c.to.add(in.around, sets, in.layer)
		}
		sets = nil
	}
	for {
		from := c.at
		t := c.next()
		if t.kind == tokenName {
			var ok bool
			if sets, ok = c.line(t.text, sets, false); ok {
				continue
			}
		}
		switch t.kind {
		case tokenEnd, '}':
			flush()
			return
		case tokenBlank, ';':
		case tokenAt:
			flush()
			c.atRule(t.text, in)
		default:
			flush()
			c.at = from
			c.rule(in)
		}
	}
}

// styleOf is what the style attribute of an element sets.
func (s *styles) styleOf(css string) (sets []declaration) {
	c := &styleReader{scanner: scanner{css: css}, to: s}
	for {
		t := c.next()
		if t.kind == tokenName {
			var ok bool
			if sets, ok = c.line(t.text, sets, true); ok {
				continue
			}
		}
		switch t.kind {
		case tokenEnd:
			return sets
		case tokenBlank, ';':
		default:
			c.skip(t)
			c.until(";")
		}
	}
}

// line reads the rest of a line that sets the property called name, and adds what it sets to
// sets. Of the lines that set one property the last counts, and the last that is important.
// own is whether it stands in the style of an element, where there are no rules. It returns
// false where this is no such line.
func (c *styleReader) line(name string, sets []declaration, own bool) ([]declaration, bool) {
	if t := c.solid(); t.kind != ':' {
		return sets, false
	}
	low := lowered(name)
	low = cmp.Or(oldNames[low], low)
	known := len(properties[low]) > 0 || low == "all"
	var value []token
	for {
		from := c.at
		t := c.next()
		if t.kind == tokenEnd || t.kind == ';' {
			break
		}
		if !own && t.kind == '}' {
			c.at = from
			break
		}
		if !own && t.kind == '{' && !strings.HasPrefix(name, "--") {
			return sets, false // a rule with a colon in its selector
		}
		if !known {
			c.skip(t)
			continue
		}
		c.at = from
		value = c.take(value)
	}
	value = trimmed(value)
	if !known || len(value) > maxValue {
		return sets, true
	}
	value, important := cutImportant(value)
	for _, d := range c.to.declare(low, value) {
		d.important = important
		sets = append(slices.DeleteFunc(sets, func(o declaration) bool {
			return o.of == d.of && o.important == d.important
		}), d)
	}
	return sets, true
}

// cutImportant is a value without the word that has its line count for more than others, and whether
// it has that.
func cutImportant(value []token) ([]token, bool) {
	if n := len(value); n > 1 && value[n-1].is("important") {
		if rest := trimmed(value[:n-1]); rest[len(rest)-1].kind == '!' {
			return trimmed(rest[:len(rest)-1]), true
		}
	}
	return value, false
}

// take adds the next token to value, and where it begins a block all of that. The brackets
// that are missing at the end of a sheet are added. Of a value that is too long the end is
// left out.
func (s *scanner) take(value []token) []token {
	var open []tokenKind // the brackets that have to come, the next one last
	for t := s.next(); ; t = s.next() {
		switch t.kind {
		case '(', tokenFunction:
			open = append(open, ')')
		case '[':
			open = append(open, ']')
		case '{':
			open = append(open, '}')
		case tokenEnd:
			if len(open) == 0 {
				return value
			}
			t.kind = open[len(open)-1]
			open = open[:len(open)-1]
		default:
			if len(open) > 0 && t.kind == open[len(open)-1] {
				open = open[:len(open)-1]
			}
		}
		if len(value) <= maxValue {
			value = append(value, t)
		}
		if len(open) == 0 {
			return value
		}
	}
}

// atRule reads a rule such as @media, behind that word.
func (c *styleReader) atRule(name string, in place) {
	from := c.at
	end := c.head(in, true)
	head := c.css[from:c.at]
	if end == '{' || end == ';' {
		head = head[:len(head)-1]
	}
	known := len(head) <= maxHead
	switch {
	case end != '{' && name == "layer" && known:
		for _, part := range partsOf(head) {
			c.to.layerOf(in.layer, part)
		}
		return
	case end != '{' && name == "namespace" && known && !c.begun:
		// One without a name is that of every element that a rule of the sheet names.
		if s := (scanner{css: head}); s.solid().kind != tokenName {
			c.other = !strings.Contains(head, "http://www.w3.org/1999/xhtml")
		}
		return
	case end != '{':
		return
	}
	c.begun = true
	switch in.depth++; {
	case !known || in.depth > maxBlocks:
		name = ""
	case name == "media" && !forScreen(head), name == "supports" && !c.to.supports(head):
		name = ""
	case name == "layer":
		in.layer = c.to.layerOf(in.layer, head)
	}
	switch {
	case name != "media" && name != "supports" && name != "layer": // such as @font-face
		c.skip(token{kind: '{'})
	case in.around != nil:
		c.block(in)
	default:
		c.rules(in)
	}
}

// solid is the next token that is no blank.
func (s *scanner) solid() token {
	for {
		if t := s.next(); t.kind != tokenBlank {
			return t
		}
	}
}

// until reads on to a token of one of these kinds that stands in no brackets.
func (s *scanner) until(stops string) tokenKind {
	for {
		t := s.next()
		if t.kind == tokenEnd || strings.IndexByte(stops, byte(t.kind)) >= 0 {
			return t.kind
		}
		s.skip(t)
	}
}

// partsOf are the parts of a text between commas that stand in no brackets.
func partsOf(css string) (parts []string) {
	s := scanner{css: css}
	for from := 0; ; from = s.at {
		if s.until(",") == tokenEnd {
			return append(parts, css[from:])
		}
		parts = append(parts, css[from:s.at-1])
	}
}

// is is whether a token is this name.
func (t *token) is(name string) bool { return t.kind == tokenName && lowered(t.text) == name }

// trimmed is a value without the blanks around it.
func trimmed(value []token) []token {
	for len(value) > 0 && value[0].kind == tokenBlank {
		value = value[1:]
	}
	for len(value) > 0 && value[len(value)-1].kind == tokenBlank {
		value = value[:len(value)-1]
	}
	return value
}
