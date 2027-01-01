package mailread

import (
	"cmp"
	"math"
	"slices"
	"sort"
)

// slideDeck is what a presentation says once for many of its slides.
type slideDeck struct {
	*officeText
	size   rect
	usual  []officeLook            // of letters in a shape that is no placeholder, by the level of their paragraph
	parts  map[string]*slidePart   // its layouts and masters, by their names
	themes map[string]*officeTheme // and the themes of those
	theme  string                  // the one of a master that names none
}

// slidePart is a slide, the layout that it follows, or the master that this one follows.
type slidePart struct {
	follows string            // the part that it follows, and for a master its theme
	apart   bool              // whether it brings colors and fills with it that its theme doesn't have
	ground  *color            // what it is filled with, or nil where it doesn't say
	style   int               // the number of the theme's fill that has this color, or 0 for a plain one
	names   map[string]string // what the theme calls the colors that have a name on it, or nil where it doesn't say
	alone   bool              // whether it shows nothing of what lies on those that it follows
	moving  bool              // whether anything comes and goes on it

	// These are all things on a slide, and of a layout and a master the ones that every slide
	// shows. Their placeholders lie on none, but those of a slide take from them.
	things   []*drawnThing
	byNumber map[int]*drawnThing
	byHolder map[string]*drawnThing
	looks    map[string][]officeLook // of the letters in these, by the name of the list that has them
}

// slideLook is what the letters of a slide have behind them, and how they look themselves where
// they don't say it.
type slideLook struct {
	o                   *officeFile
	own, layout, master *slidePart
	theme               *officeTheme
	usual               []officeLook
	ground              *color // of the slide, where nothing lies on it
}

// slideColors are the names that a slide can have for a color, behind the one of a color without
// any. The last four are only the theme's, and of the others the master of the slide says which of
// the theme's each is (section 19.3.1.6 of the format).
var slideColors = []string{
	"", "bg1", "tx1", "bg2", "tx2", "accent1", "accent2", "accent3", "accent4", "accent5", "accent6", "hlink", "folHlink", "lt1", "dk1", "lt2", "dk2",
}

// These stand for such a name: slideGround in a shape that is filled as its slide is, whichever that
// is, and shapeColor in a fill of the theme, for the color that it has where a shape names it.
const slideGround, shapeColor = math.MaxUint8, math.MaxUint8 - 1

// colorName is the number of a name in slideColors, or 0 where it is none of them.
func colorName(name string) uint8 { return uint8(max(0, slices.Index(slideColors, name))) }

// open reads a slide, with what it follows where no other slide did before.
func (d *slideDeck) open(part string) *slideLook {
	s := &slideLook{o: d.o, own: d.part(part, "slideLayout", true), usual: d.usual}
	s.layout = d.shared(s.own.follows, "slideMaster")
	s.master = d.shared(s.layout.follows, "theme")
	theme := cmp.Or(s.master.follows, d.theme)
	d.r.seek(theme)
	if s.theme = d.themes[theme]; s.theme == nil {
		s.theme = d.o.readTheme(theme)
		d.themes[theme] = s.theme
	}
	s.ground = s.background()
	for _, t := range s.own.things {
		s.complete(t)
	}
	d.hide(s.own)
	return s
}

// shared is a layout or a master, which many slides follow.
func (d *slideDeck) shared(part, follows string) *slidePart {
	d.r.seek(part)
	p := d.parts[part]
	if p == nil {
		p = d.part(part, follows, false)
		d.parts[part] = p
	}
	return p
}

// part reads a part of a presentation. follows is the kind of the one that it follows.
func (d *slideDeck) part(name, follows string, isSlide bool) *slidePart {
	p := &slidePart{byNumber: map[int]*drawnThing{}, byHolder: map[string]*drawnThing{}, looks: map[string][]officeLook{}}
	if name == "" {
		return p
	}
	d.uses = d.o.usesOf(name)
	p.follows, p.apart = d.uses.first(follows), d.uses.first("themeOverride") != ""
	d.o.read(name, func(x *officeXML) {
		d.x = x
		in, askew := unmoved, false
		var look func(e *officeTag)
		look = func(e *officeTag) {
			switch e.name {
			case "sld", "sldLayout", "sldMaster":
				p.alone = e.attr("showMasterSp") != "" && !e.has("showMasterSp")
				x.each(look)
			case "bgPr":
				p.ground = &pattern
				x.each(func(e *officeTag) { p.ground = cmp.Or(d.fillOf(e), p.ground) })
			case "bgRef":
				p.ground, p.style = d.styled(e)
			case "clrMap", "a:overrideClrMapping":
				p.names = map[string]string{}
				for _, name := range slideColors {
					if own := colorName(e.attr(name)); own != 0 {
						d.r.spend(workKept / 2)
						p.names[name] = slideColors[own]
					}
				}
			case "titleStyle", "bodyStyle", "otherStyle":
				p.looks[e.name] = d.levels()
			case "sp", "pic", "graphicFrame", "cxnSp":
				t := d.thing(e, in)
				if askew {
					t.reach = everywhere
				}
				switch {
				case isSlide:
					p.things = append(p.things, t)
				case t.holder != "":
					p.byNumber[t.number], p.byHolder[t.holder] = cmp.Or(p.byNumber[t.number], t), cmp.Or(p.byHolder[t.holder], t)
				case t.paints:
					p.things = append(p.things, t)
				}
			case "grpSp":
				around, was := in, askew
				x.each(func(e *officeTag) {
					if e.name != "grpSpPr" {
						look(e)
						return
					}
					x.each(func(e *officeTag) {
						if e.name == "a:xfrm" {
							askew = askew || e.number("rot", 0) != 0 || e.has("flipH") || e.has("flipV")
							_, group := d.placed()
							in = group.then(around)
						}
					})
				})
				in, askew = around, was
			case "spTgt": // of an animation
				p.moving = true
			default:
				x.each(look)
			}
		}
		x.each(look)
	})
	return p
}

// hide finds the things on a slide that nobody sees where they lie: those beside the slide, and
// the texts behind a picture or a box. A later thing lies over those before it, for as long as
// nothing comes and goes there.
func (d *slideDeck) hide(p *slidePart) {
	const point = 12_700
	for i, t := range p.things {
		if at := t.place; at.left >= d.size.right || at.low >= d.size.high || at.left < 0 && at.right <= 0 || at.low < 0 && at.high <= 0 {
			t.way = SignOffPage
		}
		if !t.covers || p.moving {
			continue
		}
		if !d.r.spend(i) {
			break
		}
		cover := rect{t.place.left - point, t.place.low - point, t.place.right + point, t.place.high + point}
		for _, below := range p.things[:i] {
			if seen := below.place.and(d.size); !below.picture && below.way == "" && cover.and(seen) == seen {
				below.way = SignCovered
			}
		}
	}
}

// themeName is what the theme calls the color that the slide has under a name, and whether that
// is the same on its layout and its master.
func (s *slideLook) themeName(name string) (theme string, isSame bool) {
	theme, isSame = cmp.Or(s.master.names[name], themeNames[name], name), true
	for _, p := range []*slidePart{s.layout, s.own} {
		if own := p.names[name]; own != "" {
			theme, isSame = own, isSame && own == theme
		}
	}
	return theme, isSame
}

// named is a color as the slide has it, which it can say by a name. The format does not say what
// the names of a layout mean for its slides, so where these change one the color is not known.
func (s *slideLook) named(c *color) *color {
	switch {
	case s == nil || c == nil || c.name == 0:
		return c
	case c.name == slideGround:
		return s.ground
	}
	theme, isSame := s.themeName(slideColors[c.name])
	found, ok := s.theme.colors[theme]
	if !ok || s.isApart() || !isSame && s.own.names == nil {
		return &pattern
	}
	return new(s.o.changed(found, s.o.shades[c.shade]))
}

// isApart is whether the slide has a theme of its own, which is not read, or its layout has.
func (s *slideLook) isApart() bool { return s.own.apart || s.layout.apart }

// painted is what a fill looks like on the slide. One of the theme can have steps of its own from
// the color that it is given, a color that it has whichever that is, or a picture.
func (s *slideLook) painted(fill *color, style int) *color {
	if fill == nil || style == 0 {
		return s.named(fill)
	}
	own, ok := s.theme.fills[style]
	switch {
	case !ok || s.isApart():
		return &pattern
	case own.name == shapeColor:
		return new(s.o.changed(*s.named(fill), s.o.shades[own.shade]))
	}
	return s.named(&own)
}

// background is what the slide is filled with: what it says itself, or else its layout, or else
// its master. Where none does, that is the light color of the theme.
func (s *slideLook) background() *color {
	for _, p := range []*slidePart{s.own, s.layout, s.master} {
		if p.ground == nil {
			continue
		}
		ground := s.painted(p.ground, p.style)
		if _, isSame := s.themeName(slideColors[p.ground.name]); ground.a <= 1-faint || p != s.own && !isSame {
			return &pattern
		}
		return ground
	}
	light, own := s.named(&color{a: 1, name: colorName("lt1")}), s.named(&color{a: 1, name: colorName("bg1")})
	if *own != *light {
		return &pattern
	}
	return light
}

// takes are the placeholders that one on the slide takes from what it does not say: the one of
// the layout with its number, and the one of the master for the same (Microsoft's notes on section
// 19.3.1.36 of the format). Without the first nobody can say what it does.
func (s *slideLook) takes(t *drawnThing) (layout, master *drawnThing) {
	if layout = s.layout.byNumber[t.number]; layout == nil || layout.holder != t.holder {
		return nil, nil
	}
	return layout, s.master.byHolder[t.holder]
}

// complete gives a placeholder on the slide what it takes from the others.
func (s *slideLook) complete(t *drawnThing) {
	if t.holder == "" {
		return
	}
	layout, master := s.takes(t)
	if layout == nil && t.fill == nil {
		t.fill = &pattern
	}
	for _, from := range []*drawnThing{layout, master} {
		if from == nil {
			continue
		}
		if t.fill == nil {
			t.fill, t.style = from.fill, from.style
		}
		if t.reach == everywhere {
			t.reach, t.tight = from.reach, from.tight
		}
		t.lights, t.unsure = from.lights.with(t.lights), t.unsure || from.unsure
	}
	t.paints = t.paints || !t.hidden && t.fill.isPaint()
}

// thing is the one on the slide whose tag ends so far in its part, or nil.
func (s *slideLook) thing(tag int64) *drawnThing {
	if s == nil {
		return nil
	}
	things := s.own.things
	i := sort.Search(len(things), func(i int) bool { return things[i].tag >= tag })
	if i == len(things) || things[i].tag != tag {
		return nil
	}
	return things[i]
}

// groundOf is what the letters in a shape have behind them: what fills it, or what fills the slide
// where that shows through. It is not known where anything else may lie between the two, or comes
// and goes, and neither is it where a light of the shape is seen on it, which its letters have too.
func (s *slideLook) groundOf(r *reader, t *drawnThing) *color {
	fill := s.painted(t.fill, t.style)
	switch {
	case t.unsure && fill.isPaint():
		return &pattern
	case fill != nil && fill.a > 1-faint && !t.tight:
		return fill
	}
	ground := s.ground
	isSeen := func(light *color) bool { return light != nil && s.named(light).isSeenOn(*ground) }
	if s.own.moving || s.isPaintedBehind(r, t) || slices.ContainsFunc(t.lights[:], isSeen) {
		ground = &pattern
	}
	if fill == nil {
		return ground
	}
	inside := fill.over(*ground)
	if t.tight && inside.isSeenOn(*ground) { // they stand on both
		return &pattern
	}
	return &inside
}

// isPaintedBehind is whether anything lies between a shape and the ground of the slide, or beside
// the shape by no more than a line of a title is high, half an inch: letters that have no room in
// their shape stand there.
func (s *slideLook) isPaintedBehind(r *reader, t *drawnThing) bool {
	const line = 36 * 12_700
	near := rect{t.reach.left - line, t.reach.low - line, t.reach.right + line, t.reach.high + line}
	isBehind := func(things []*drawnThing) bool {
		return !r.spend(1+len(things)/4) || slices.ContainsFunc(things, func(o *drawnThing) bool { return o.paints && o.reach.meets(near) })
	}
	before := s.own.things
	before = before[:sort.Search(len(before), func(i int) bool { return before[i].tag >= t.tag })]
	return isBehind(before) || !s.own.alone && (isBehind(s.layout.things) || !s.layout.alone && isBehind(s.master.things))
}

// look is how the letters of a paragraph on a level look, where they don't say so themselves.
func (s *slideLook) look(t *drawnThing, level int) (l officeLook) {
	if s == nil || t == nil {
		return l
	}
	at := func(levels []officeLook) officeLook {
		if level < len(levels) {
			return levels[level]
		}
		return officeLook{}
	}
	if t.holder == "" {
		// Beside what the presentation says of these its master has a list for all other texts. The
		// format does not say which of the two counts, or whether the theme's does.
		l = at(s.usual)
		own, other := s.named(l.ink), s.named(at(s.master.looks["otherStyle"]).ink)
		if s.theme.texts || other != nil && (own == nil || *own != *other) {
			l.ink = &pattern
		}
		l.ink = cmp.Or(t.ink, l.ink)
	} else {
		layout, master := s.takes(t)
		list := map[string]string{"title": "titleStyle", "body": "bodyStyle"}[t.holder]
		l = at(s.master.looks[cmp.Or(list, "otherStyle")])
		isStyled := t.ink != nil // whether a style has a color too, of which nobody says if it counts for the letters
		for _, from := range []*drawnThing{master, layout} {
			if from != nil {
				l, isStyled = l.with(at(from.levels)), isStyled || from.ink != nil
			}
		}
		if layout == nil || isStyled {
			l.ink = &pattern
		}
	}
	l = l.with(at(t.levels))
	l.ink, l.line, l.behind = s.named(l.ink), s.named(l.line), s.named(l.behind)
	for i, light := range l.lights {
		l.lights[i] = s.named(light)
	}
	return l
}
