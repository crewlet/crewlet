package mailread

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// selector is what a rule asks of an element and of those around it.
type selector struct {
	parts  []compound // from the inside out
	weight uint64
	pseudo string // the part of an element that it is for, such as before, or nothing
	right  bool   // of one in another rule: whether it stands right in the element of that one
}

// compound is a part of a selector without a space in it, such as p.note.
type compound struct {
	tag     string // empty for any
	ids     []string
	classes []string
	link    bool // whether it asks for a link
	parent  bool // whether it is the parent of what is further in, and not just around it
	same    bool // whether it is, by an &, the element of the rule around this one
}

// within are the selectors of a rule that stands in another one, each for every selector of
// that one: what stands in its element, or that element itself where there is an &.
func within(around, list []selector) (all []selector) {
	heaviest := uint64(0) // what an & weighs, whichever of them fits
	for _, one := range around {
		heaviest = max(heaviest, one.weight)
	}
	for _, out := range around {
		for _, one := range list {
			if parts, ok := one.in(out.parts); ok && out.pseudo == "" {
				all = append(all, selector{parts: parts, weight: one.weight + heaviest, pseudo: one.pseudo})
			}
		}
	}
	return all
}

// in is a selector with the parts of another one around it, or in place of its &. It returns
// false where no element can fit, or where it can't be told from the names alone which does.
func (s *selector) in(around []compound) (parts []compound, ok bool) {
	for i, part := range s.parts {
		if !part.same {
			parts = append(parts, part)
			continue
		}
		own := around[0]
		if ok || part.tag != "" && own.tag != "" && part.tag != own.tag || i < len(s.parts)-1 && len(around) > 1 {
			return nil, false
		}
		ok = true
		part.tag = cmp.Or(part.tag, own.tag)
		part.ids, part.classes = slices.Concat(part.ids, own.ids), slices.Concat(part.classes, own.classes)
		part.link, part.same = part.link || own.link, own.same
		parts = append(append(parts, part), around[1:]...)
	}
	if !ok {
		from := len(parts)
		parts = append(parts, around...)
		parts[from].parent = s.right
	}
	return parts, len(parts) <= maxParts && !slices.ContainsFunc(parts, func(c compound) bool { return len(c.ids)+len(c.classes) > maxNames })
}

// selectors reads a list of selectors and the token behind it, which is of the kind end. It
// returns whether a browser can read each of them. Those that ask for more than elements,
// classes and IDs are left out. inner is whether they stand in another rule, and depth how
// many brackets are around them.
func (c *styleReader) selectors(end tokenKind, inner bool, depth int) (list []selector, ok bool) {
	for {
		one, plain, t := c.selector(end, inner, depth)
		if one.parts == nil || t.kind != ',' && t.kind != end && t.kind != tokenEnd {
			return nil, false
		}
		if plain && len(list) <= maxRules {
			list = append(list, one)
		}
		if t.kind != ',' {
			return list, true
		}
	}
}

// selector reads one selector and the token behind it. It has no parts where a browser can't
// read it. plain is whether it asks for elements, classes and IDs alone.
func (c *styleReader) selector(end tokenKind, inner bool, depth int) (s selector, plain bool, t token) {
	plain, t = true, c.solid()
	if inner && (t.kind == '>' || t.kind == '+' || t.kind == '~') {
		plain, s.right = t.kind == '>', true
		t = c.solid()
	}
	for count := 1; ; count++ {
		part, known, ok := c.compound(&t, &s, depth)
		if !ok {
			return selector{}, false, t
		}
		if part.same && !inner { // that of a sheet is the element around all others
			part.same, part.tag, known = false, "html", known && (part.tag == "" || part.tag == "html")
		}
		blank := t.kind == tokenBlank
		if blank {
			t = c.solid()
		}
		more := blank && t.kind != ',' && t.kind != end && t.kind != tokenEnd
		if t.kind == '>' || t.kind == '+' || t.kind == '~' {
			part.parent, known, more = t.kind == '>', known && t.kind == '>', true
			t = c.solid()
		}
		if plain = plain && known && count <= maxParts; count <= maxParts {
			s.parts = append(s.parts, part)
		}
		if !more {
			slices.Reverse(s.parts)
			return s, plain, t
		}
		if s.pseudo != "" { // nothing stands in a part of an element
			return selector{}, false, t
		}
	}
}

// compound reads the part of a selector that begins with t, puts the token behind it in the
// place of t, and adds what the part weighs to s. known is whether it asks for names alone.
// It returns false where a browser can't read it.
func (c *styleReader) compound(t *token, s *selector, depth int) (part compound, known, ok bool) {
	known = true
	switch t.kind {
	case tokenName:
		part.tag, ok = lowered(t.text), true
		s.weight += ofTag
		*t = c.next()
	case '*', '|':
		// An element of any kind, as in *|p, or of none, which no element of a page is.
		if known, ok = t.kind == '*', t.kind == '*'; ok {
			*t = c.next()
		}
		if t.kind == '|' {
			if *t = c.next(); t.kind != tokenName && t.kind != '*' {
				return part, false, false
			}
			if ok = true; t.kind == tokenName {
				part.tag = lowered(t.text)
				s.weight += ofTag
			}
			*t = c.next()
		}
	}
	for {
		switch t.kind {
		case tokenHash:
			part.ids = append(part.ids, c.to.name(t.text))
			s.weight += ofID
			ok = s.pseudo == ""
		case '.':
			*t = c.next()
			part.classes = append(part.classes, c.to.name(t.text))
			s.weight += ofClass
			ok = t.kind == tokenName && s.pseudo == ""
		case '&':
			part.same, ok = true, true
		case '[':
			s.weight += ofClass
			known, ok = false, c.attribute() && s.pseudo == ""
		case ':':
			s.weight += ofClass
			var plain bool
			plain, ok = c.pseudo(&part, s, depth)
			known = known && plain
		default:
			return part, known, ok
		}
		if !ok {
			return part, false, false
		}
		if len(part.ids)+len(part.classes) > maxNames {
			part.ids, part.classes, known = nil, nil, false
		}
		*t = c.next()
	}
}

// attribute reads what a selector asks of an attribute, behind the bracket that begins it.
func (c *styleReader) attribute() bool {
	t := c.solid()
	if t.kind == '*' {
		t = c.next()
		if t.kind != '|' {
			return false
		}
	}
	if t.kind == '|' {
		t = c.next()
	}
	if t.kind != tokenName {
		return false
	}
	if t = c.solid(); t.kind == ']' {
		return true
	}
	if t.kind == '~' || t.kind == '|' || t.kind == '^' || t.kind == '$' || t.kind == '*' {
		t = c.next()
	}
	if t.kind != '=' {
		return false
	}
	if t = c.solid(); t.kind != tokenName && t.kind != tokenString {
		return false
	}
	if t = c.solid(); t.is("i") {
		t = c.solid()
	}
	return t.kind == ']'
}

// The states and the parts of an element that a selector can ask for, as Chromium 160 knows
// them. It drops a rule that asks for another one.
const (
	stateNames = " active active-view-transition any-link autofill buffering checked corner-present current decrement default " +
		"defined disabled double-button empty enabled end first-child first-of-type focus focus-visible focus-within fullscreen " +
		"future horizontal host hover in-range increment indeterminate interest-source interest-target invalid last-child " +
		"last-of-type link modal muted no-button only-child only-of-type open optional out-of-range past paused " +
		"picture-in-picture placeholder-shown playing popover-open read-only read-write required root scope seeking " +
		"single-button stalled start target target-after target-before target-current user-invalid user-valid valid vertical " +
		"visited volume-locked window-inactive xr-overlay -webkit-any-link -webkit-autofill -webkit-drag " +
		"-webkit-full-page-media -webkit-full-screen -webkit-full-screen-ancestor "
	oldPartNames = " after before first-letter first-line " // which one colon is enough for
	partNames    = oldPartNames + "backdrop checkmark column cue details-content file-selector-button grammar-error marker " +
		"permission-icon picker-icon placeholder scroll-marker scroll-marker-group search-text selection spelling-error " +
		"target-text view-transition "
	partFunctions = " cue highlight part picker scroll-button slotted view-transition-group view-transition-group-children " +
		"view-transition-image-pair view-transition-new view-transition-old "
)

// everyNth is what stands in the brackets of nth-child and its like.
var everyNth = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^\s*(even|odd|[+-]?\d*n(\s*[+-]\s*\d+)?|[+-]?\d+)\s*$`)
})

// pseudo reads what a selector asks for behind a colon. known is whether that can be told
// from the names of elements. It returns false where a browser does not know it.
func (c *styleReader) pseudo(part *compound, s *selector, depth int) (known, ok bool) {
	t := c.next()
	twice := t.kind == ':'
	if twice {
		t = c.next()
	}
	name := lowered(t.text)
	among := func(names string) bool { return name != "" && strings.Contains(names, " "+name+" ") }
	was := s.pseudo
	switch {
	case t.kind == tokenName && (among(oldPartNames) || twice && (among(partNames) || strings.HasPrefix(name, "-webkit-"))):
		s.pseudo = cmp.Or(was, name)
		return was == "" && isAmong(name, " after before marker placeholder -webkit-input-placeholder "), true
	case t.kind == tokenFunction && twice && among(partFunctions):
		s.pseudo = cmp.Or(was, name)
		if name != "cue" && name != "slotted" {
			return false, c.names() > 0
		}
	case was == "before" || was == "after" || twice:
		return false, false
	case t.kind == tokenName:
		switch name {
		case "link", "any-link", "-webkit-any-link":
			part.link = true
			return true, true
		case "root", "scope": // the element around all others
			was := part.tag
			part.tag = "html"
			return was == "" || was == "html", true
		}
		return false, among(stateNames) // none of which holds of a message that was just opened, or can be told
	case t.kind != tokenFunction:
		return false, false
	}
	switch name {
	case "is", "where": // which forgive what they can't read
		c.skip(t)
		return false, true
	case "not", "has", "host", "host-context", "-webkit-any", "cue", "slotted":
		if depth == maxBlocks {
			return false, false
		}
		_, ok = c.selectors(')', name == "has", depth+1)
		return false, ok
	case "nth-child", "nth-last-child", "nth-of-type", "nth-last-of-type":
		from := c.at
		c.skip(t)
		which, _, _ := strings.Cut(lowered(c.css[from:max(from, c.at-1)]), " of ")
		return false, everyNth().MatchString(which)
	case "lang", "dir", "state", "active-view-transition-type":
		return false, c.names() == 1
	}
	return false, false
}

// names is how many names stand before the next bracket, or none where something else does.
func (c *styleReader) names() (count int) {
	for t := c.solid(); t.kind != ')'; t = c.solid() {
		if t.kind != tokenName {
			return 0
		}
		count++
	}
	return count
}
