package mailread

import (
	"archive/zip"
	"bufio"
	"bytes"
	"cmp"
	"encoding/xml"
	"errors"
	"io"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/textcut"
)

// officeFile is a file of Word, Excel or PowerPoint of today: a zip with parts in XML, each
// with a list beside it of the other parts that it uses (ECMA-376, part 2).
type officeFile struct {
	r     *reader
	parts map[string]*zip.File
	main  string      // the part that a program begins with
	uses  *officeUses // and what that one uses
	theme *officeTheme
	err   error // why no more of it is read

	names  map[string]string // what a letter calls the colors of its theme, where it says that itself
	shades [][]colorStep     // the steps to the shades that the slides of a presentation have, behind one without any
}

// officeTheme is what the parts of a file can name instead of saying it: colors, and fills.
type officeTheme struct {
	colors map[string]color
	fills  map[int]themeFill // by their numbers, those that are nothing but one color
	texts  bool              // whether it says itself how the letters in shapes look
}

// themeFill is such a fill: a color of its own, or the one that a shape gives it, after some steps.
type themeFill struct {
	color
	isGiven bool
	by      []colorStep
}

// showOffice writes what stands in such a file, and says how much of it that is. Which program
// it is of is said by the part that begins it.
func (s *sheet) showOffice(data []byte) (end string, err error) {
	o, err := s.r.openOffice(data)
	if err != nil {
		return "", err
	}
	var kind, whole string
	o.read(o.main, func(x *officeXML) {
		x.each(func(e *officeTag) { kind, x.err = e.name, io.EOF })
	})
	switch kind {
	case "w:document":
		whole = o.showWord(s)
	case "s:workbook":
		whole = o.showExcel(s)
	case "presentation":
		whole = o.showSlides(s)
	default:
		return "", cmp.Or(o.err, error(unreadForm))
	}
	s.end()
	switch {
	case o.err == nil && !s.isFull():
		return whole, nil
	case o.err == nil || errors.Is(o.err, unreadLong) && s.length > 0:
		return "the beginning of which stands below", nil
	}
	return "", o.err
}

// officeUses is what a part uses, in the order that its list has it in, and by the names that
// the part has for it.
type officeUses struct {
	all  []*officeUse
	byID map[string]*officeUse
}

// officeUse is another part, or an address outside the file.
type officeUse struct {
	kind    string // the last word of its type, such as hyperlink
	target  string
	outside bool
	link    *link // where the address leads, once somebody asked
}

// The bounds of a part. WHAT ONE ELEMENT SAYS IS PAID FOR ONCE, by its length ([officeXML.next]),
// and many others can lead to it in a few bytes each. So it is cut to a length that costs
// nothing, or what comes of it is kept, or each use is paid for as well ([reader.seek]).
const (
	// maxOfficeToken is how long one tag or one text may be. Excel takes 32,767 letters in a
	// cell, and an element of a megabyte would be nothing but attributes.
	maxOfficeToken = 1 << 20
	// maxOfficeDepth is how deep elements may stand in one another. A table in a table in a
	// text box takes some 50.
	maxOfficeDepth = 250
	// maxOfficeStyles is how many styles may go on from one another. Word takes ten.
	maxOfficeStyles = 10
)

// openOffice opens such a file. Programs differ in which of two parts of one name they take,
// so one that has two is broken.
func (r *reader) openOffice(data []byte) (*officeFile, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return nil, unreadBroken
	}
	o := &officeFile{r: r, parts: map[string]*zip.File{}, theme: &officeTheme{}}
	for _, f := range z.File {
		name := partName("", "/"+f.Name)
		if o.parts[name] != nil {
			return nil, unreadBroken
		}
		o.parts[name] = f
	}
	o.main = o.usesOf("").first("officeDocument")
	if o.parts[o.main] == nil {
		return nil, unreadBroken
	}
	o.uses = o.usesOf(o.main)
	o.theme = o.readTheme(o.uses.first("theme"))
	return o, nil
}

// part is the part with this name, or nothing.
func (u *officeUses) part(id string) string {
	if one := u.byID[id]; one != nil {
		return one.target
	}
	return ""
}

// linkOf is where the address with this name leads, or nil where it is none.
func (r *reader) linkOf(u *officeUses, id string) *link {
	one := u.byID[id]
	if one == nil || !one.outside {
		return nil
	}
	if one.link == nil {
		one.link = r.linkTo(targetOf(origin{}, one.target))
	}
	return one.link
}

// first is the first part of a kind, or nothing.
func (u *officeUses) first(kind string) string {
	for _, one := range u.all {
		if one.kind == kind && !one.outside {
			return one.target
		}
	}
	return ""
}

// partName is the part that a target names, seen from a folder. The case of its letters does
// not count, and some programs write the path as Windows does.
func partName(folder, target string) string {
	if target = strings.ReplaceAll(target, `\`, "/"); !strings.HasPrefix(target, "/") {
		target = folder + "/" + target
	}
	return strings.ToLower(strings.TrimPrefix(path.Clean(unescaped(target)), "/"))
}

// usesOf is what a part uses, and for no part what the file as a whole does.
func (o *officeFile) usesOf(part string) *officeUses {
	uses := &officeUses{byID: map[string]*officeUse{}}
	folder, name := path.Split(part)
	o.read(folder+"_rels/"+name+".rels", func(x *officeXML) {
		x.each(func(*officeTag) {
			x.each(func(e *officeTag) {
				u := &officeUse{kind: path.Base(e.attr("Type")), target: e.attr("Target"), outside: e.attr("TargetMode") == "External"}
				if !u.outside {
					u.target = partName(folder, u.target)
				}
				uses.all, uses.byID[e.attr("Id")] = append(uses.all, u), u
			})
		})
	})
	return uses
}

// readTheme reads a theme. One that is not there has white for light and black for dark.
func (o *officeFile) readTheme(part string) *officeTheme {
	t := &officeTheme{colors: map[string]color{"lt1": white, "dk1": black}, fills: map[int]themeFill{}}
	o.read(part, func(x *officeXML) {
		var look func(e *officeTag)
		look = func(e *officeTag) {
			switch e.name {
			case "a:theme", "a:themeElements", "a:fmtScheme":
				x.each(look)
			case "a:clrScheme":
				x.each(func(e *officeTag) {
					c, name := pattern, strings.TrimPrefix(e.name, "a:")
					x.each(func(e *officeTag) {
						if e.name != "a:schemeClr" { // which would name another one of these
							c = o.changed(o.readColor(x, e))
						}
					})
					if slices.Contains(themeColors, name) {
						t.colors[name] = c
					}
				})
			case "a:fillStyleLst", "a:bgFillStyleLst":
				number := 0
				if e.name == "a:bgFillStyleLst" {
					number = 1000 // which is where the format counts on from for a background
				}
				x.each(func(fill *officeTag) {
					number++
					x.each(func(e *officeTag) {
						if fill.name != "a:solidFill" {
							return
						}
						c, by := o.readColor(x, e)
						o.r.spend(workKept)
						t.fills[number] = themeFill{c, e.name == "a:schemeClr" && e.attr("val") == "phClr", by}
					})
				})
			case "a:objectDefaults":
				x.each(func(*officeTag) {
					x.each(func(e *officeTag) {
						if e.name == "a:lstStyle" {
							x.each(func(*officeTag) { t.texts = true })
						}
					})
				})
			}
		}
		x.each(look)
	})
	return t
}

// read reads a part with do. One that isn't there has nothing in it, and behind one that could
// not be read to its end no other is.
func (o *officeFile) read(part string, do func(x *officeXML)) {
	if o.err == nil && !o.r.spend(1_000+len(part)) { // a part is opened in ten microseconds
		o.err = unreadLong
	}
	f := o.parts[part]
	if f == nil || o.err != nil {
		return
	}
	in, err := f.Open()
	if err != nil {
		o.err = unreadBroken
		return
	}
	defer in.Close()
	x := &officeXML{r: o.r, in: bufio.NewReader(in)}
	if head, _ := x.in.Peek(2); string(head) == markLittle || string(head) == markBig {
		text, _ := io.ReadAll(io.LimitReader(x.in, int64(maxUnpacked-o.r.unpacked)))
		o.r.unpacked += len(text) // and once more as it is read
		x.in = bufio.NewReader(strings.NewReader(decode("", text)))
	}
	x.xml = xml.NewDecoder(x)
	x.xml.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil } // the format knows only UTF-8 and UTF-16
	if do(x); !errors.Is(x.err, io.EOF) {
		o.err = x.err
	}
}

// texts are the texts in the elements of a part that have a name, as [sheet.comment] shows them,
// by what one of their attributes says: comments by their number or by their cell.
func (o *officeFile) texts(part, name, key string) map[string]string {
	texts := map[string]string{}
	var b strings.Builder
	o.read(part, func(x *officeXML) {
		var look func(e *officeTag)
		look = func(e *officeTag) {
			switch e.name {
			case name:
				b.Reset()
				x.each(look)
				texts[e.attr(key)] = o.r.name(textcut.Bytes(b.String(), maxLink), maxAlt)
			case "w:t", "a:t", "s:t", "text":
				b.WriteString(x.text())
			case "w:p", "a:p":
				b.WriteByte(' ')
				x.each(look)
			case "a:fld": // the number of a slide
			default:
				x.each(look)
			}
		}
		x.each(look)
	})
	return texts
}

// officeXML goes through a part from one element to the next.
type officeXML struct {
	r     *reader
	in    *bufio.Reader
	xml   *xml.Decoder
	token int // how many bytes of the tag or the text that is read now were taken
	depth int // how many elements are open
	err   error

	at           int64 // how many bytes of the part were taken
	last, before byte  // the last two of them

	pass   string                           // the open element of which nothing more is read, by its name without a prefix,
	passed bool                             // whether that left out an element,
	look   func(e *officeTag) (isMore bool) // and who looks at the tags of these ([officeXML.skim]), or nil

	names   []officeName // the prefixes that the open elements declare, the innermost last
	strange func()       // looks at an element begun last that no program knows, or nil

	kept    []keptToken // what was read ahead ([officeXML.ahead]),
	again   int         // how many of them were read once more since,
	isAhead bool        // and whether more of them are to be kept
}

// keptToken is a tag or a text that was read ahead.
type keptToken struct {
	xml.Token
	at int64 // how many bytes of the part were taken with it
}

// officeName is a prefix that stands for a namespace in an element, and in all that it holds.
type officeName struct {
	prefix string
	known  bool // whether Office knows the namespace
	depth  int  // of the element
}

// ReadByte is how the decoder takes a part. Each byte is unpacked in this moment.
func (x *officeXML) ReadByte() (byte, error) {
	if x.pass != "" {
		return x.passOver()
	}
	x.token++
	x.at++
	x.r.unpacked++
	if x.token > maxOfficeToken || x.r.unpacked > maxUnpacked {
		return 0, unreadLong
	}
	c, err := x.in.ReadByte()
	x.before, x.last = x.last, c
	return c, err
}

// leave passes over all that stands in the element e, which was begun last. No element of its
// name may stand in it.
func (x *officeXML) leave(e *officeTag) {
	if x.before != '/' && x.again == len(x.kept) { // else it has ended in its tag, or its end was read
		x.pass = e.name[strings.IndexByte(e.name, ':')+1:]
	}
}

// skim passes over the element e as leave does, to its end, and gives do each tag in it for as long as that wants more. What
// it gives is the name without a prefix, or nil for a tag that is longer than any that a program writes there.
func (x *officeXML) skim(e *officeTag, do func(e *officeTag) (isMore bool)) {
	if x.again < len(x.kept) { // it was read ahead
		isMore := true
		var look func(e *officeTag)
		look = func(e *officeTag) {
			isMore = isMore && do(&officeTag{name: e.name[strings.IndexByte(e.name, ':')+1:], attrs: e.attrs})
			x.each(look)
		}
		x.each(look)
		return
	}
	if x.leave(e); x.pass != "" {
		x.look = do
	}
	x.next() // which goes on to its end
}

// tag is the one that stands next in the part, behind the sign that begins it, or nil where that is longer than what is
// read of a part at once.
func (x *officeXML) tag() *officeTag {
	for _, size := range []int{100, x.in.Size()} {
		next, _ := x.in.Peek(size)
		x.r.spend(2*workKept + size/10)
		token, _ := xml.NewDecoder(strings.NewReader("<" + string(next))).RawToken()
		if t, ok := token.(xml.StartElement); ok {
			return &officeTag{name: t.Name.Local, attrs: t.Attr}
		}
	}
	return nil
}

// passOver goes on to the end tag of the element that is passed over, and returns the sign that
// begins it. That takes a tenth of the time that the decoder does.
func (x *officeXML) passOver() (byte, error) {
	var err error
	to := func(end string) { // goes on behind end
		for last := ""; err == nil && !strings.HasSuffix(last, end); {
			var part []byte
			if part, err = x.in.ReadSlice(end[len(end)-1]); errors.Is(err, bufio.ErrBufferFull) {
				err = nil
			}
			x.at += int64(len(part))
			if x.r.unpacked += len(part); x.r.unpacked > maxUnpacked || !x.r.spend(10+len(part)) {
				err = unreadLong
			}
			last = last[max(0, len(last)-len(end)):] + string(part[max(0, len(part)-len(end)):])
		}
	}
	for to("<"); err == nil; to("<") {
		next, _ := x.in.Peek(100)
		tag, _, _ := strings.Cut(string(next), ">")
		switch { // what is no element can have in it what looks like the end tag
		case strings.HasPrefix(tag, "!--"):
			to("-->")
		case strings.HasPrefix(tag, "![CDATA["):
			to("]]>")
		case strings.HasPrefix(tag, "?"):
			to("?>")
		case strings.HasPrefix(tag, "/"):
			if name := strings.TrimSpace(tag[1:]); name[strings.IndexByte(name, ':')+1:] == x.pass {
				x.pass, x.look = "", nil
				return '<', nil
			}
		default:
			if x.passed = true; x.look != nil && !x.look(x.tag()) {
				x.look = nil
			}
		}
	}
	return 0, err
}

// Read is only there because the decoder asks for it.
func (x *officeXML) Read(p []byte) (int, error) { return x.in.Read(p) }

// read is the next tag or text, of those that were read ahead or of the part.
func (x *officeXML) read() (xml.Token, error) {
	if x.token = 0; x.again == len(x.kept) {
		if !x.isAhead {
			x.kept, x.again = nil, 0
			return x.xml.Token()
		}
		token, err := x.xml.Token()
		if err != nil {
			return nil, err
		}
		size := 1
		if t, ok := token.(xml.StartElement); ok {
			size += len(t.Attr)
		}
		x.r.spend(size * workKept)
		x.kept = append(x.kept, keptToken{xml.CopyToken(token), x.at})
	}
	token := x.kept[x.again]
	x.again, x.at = x.again+1, token.at
	return token.Token, nil
}

// next is the next tag or text, or nil where none can be read any more.
func (x *officeXML) next() xml.Token {
	if x.err != nil {
		return nil
	}
	token, err := x.read()
	names := 0
	switch t := token.(type) {
	case xml.StartElement:
		x.depth++
		for _, a := range t.Attr {
			if a.Name.Space == "xmlns" {
				_, known := x.space(a.Value)
				x.names = append(x.names, officeName{a.Name.Local, known, x.depth})
				names++
			}
		}
	case xml.EndElement:
		x.depth--
		for len(x.names) > 0 && x.names[len(x.names)-1].depth > x.depth {
			x.names = x.names[:len(x.names)-1]
		}
	}
	switch {
	case err != nil:
		x.err = err
	case x.depth > maxOfficeDepth:
		x.err = unreadBroken
	case !x.r.spend(40 + 6*x.token + names*workKept): // the decoder and who asks it take ten times as many nanoseconds
		x.err = unreadLong
	default:
		return token
	}
	return nil
}

// officeTag is the start of an element, by its name behind the usual prefix of its namespace.
type officeTag struct {
	name  string
	space string // the prefix of its attributes: that of the element in the text of Word, and none everywhere else
	attrs []xml.Attr
}

// each calls do for each element that stands in the one begun last, and passes over what do
// leaves of it. As Office does, it leaves out the elements that no program knows, and of what
// stands there in several versions it has one (ECMA-376, part 3).
func (x *officeXML) each(do func(e *officeTag)) {
	level := x.depth
	for {
		switch t := x.next().(type) {
		case nil:
			return
		case xml.StartElement:
			prefix, known := x.space(t.Name.Space)
			e := &officeTag{name: prefix + t.Name.Local, attrs: t.Attr}
			if prefix == "w:" || prefix == "w14:" {
				e.space = prefix
			}
			switch {
			case !known && x.strange != nil:
				x.strange()
			case !known:
			case e.name == "mc:AlternateContent":
				x.choose(do)
			default:
				do(e)
			}
			for x.depth > level && x.next() != nil {
			}
		case xml.EndElement:
			if x.depth < level {
				return
			}
		}
	}
}

// ahead calls do for each element that stands in the one begun last, and goes back to where it was, so that all
// that stands there is read once more. Some elements say behind their words how these look.
func (x *officeXML) ahead(do func(e *officeTag)) {
	was := *x
	x.isAhead, x.strange = true, nil
	x.each(do)
	x.isAhead, x.strange, x.err = was.isAhead, was.strange, was.err // an error comes again where it stands
	x.depth, x.names, x.again, x.at = was.depth, was.names, was.again, was.at
}

// choose calls do for what stands in the first version that needs nothing Office doesn't know.
// Behind those that need something stands one for all other programs.
func (x *officeXML) choose(do func(e *officeTag)) {
	chosen := false
	x.each(func(e *officeTag) {
		if !chosen && (e.name == "mc:Fallback" || e.name == "mc:Choice" && x.knows(e.attr("Requires"))) {
			chosen = true
			x.each(do)
		}
	})
}

// knows is whether Office knows every namespace of a list, which names them by their prefixes.
func (x *officeXML) knows(prefixes string) (all bool) {
	for prefix := range strings.FieldsSeq(prefixes) {
		at := len(x.names) - 1
		for at >= 0 && x.names[at].prefix != prefix {
			at--
		}
		if !x.r.spend(len(x.names)) || at < 0 || !x.names[at].known {
			return false
		}
		all = true
	}
	return all
}

// text is the text in the element begun last, but for that in an element that stands in it.
func (x *officeXML) text() string {
	var b strings.Builder
	for level := x.depth; x.depth >= level; {
		switch t := x.next().(type) {
		case nil:
			return b.String()
		case xml.CharData:
			if x.depth == level {
				b.Write(t)
			}
		}
	}
	return b.String()
}

// attr is what an attribute says, or nothing.
func (e *officeTag) attr(name string) string {
	value, _ := e.said(e.space, name)
	return value
}

// said is what the attribute says that has a name behind the prefix of its namespace, and whether it is there. One
// of another namespace is another attribute, which programs pass over, whatever its name is.
func (e *officeTag) said(prefix, name string) (value string, isThere bool) {
	for _, a := range e.attrs {
		if a.Name.Local == name && prefixOf(a.Name.Space) == prefix {
			return a.Value, true
		}
	}
	return "", false
}

// used is the name that the element has for a part or an address that its part uses, or nothing. A picture
// has embed for that, and all others id.
func (e *officeTag) used() string {
	for _, a := range e.attrs {
		if (a.Name.Local == "id" || a.Name.Local == "embed") && prefixOf(a.Name.Space) == "r:" {
			return a.Value
		}
	}
	return ""
}

// isOn is whether a value switches something on. One that is left out does, too, where the
// element that has it is there. Blanks around a value say nothing, as in every switch, number and color
// of the format (XML Schema, part 2, section 4.3.6, which has their types).
func isOn(value string) bool {
	value = strings.TrimSpace(value)
	return value != "0" && value != "false" && value != "off"
}

// has is whether an attribute is there that switches something on.
func (e *officeTag) has(name string) bool { return e.attr(name) != "" && isOn(e.attr(name)) }

// number is an attribute as a number, or usual where it is none.
func (e *officeTag) number(name string, usual float64) float64 { return numberOr(e.attr(name), usual) }

// share is an attribute that says how much of a whole something is: in parts, of which the whole
// has so many, or in percent, as the strict form of the format has it.
func (e *officeTag) share(name string, parts, usual float64) float64 {
	text, isPercent := strings.CutSuffix(e.attr(name), "%")
	if isPercent {
		parts = 100
	}
	return numberOr(text, usual*parts) / parts
}

// pointsIn is how many points a unit has in which an office file says how long something is (section
// 22.9.2.15 of the format).
var pointsIn = map[string]float64{"pt": 1, "pc": 12, "pi": 12, "in": 72, "cm": 72 / 2.54, "mm": 7.2 / 2.54}

// length is an attribute that says how long something is, in parts of which a point has so many: as a
// number of these, or with a unit of its own.
func (e *officeTag) length(name string, parts, usual float64) float64 {
	return lengthIn(e.attr(name), parts, usual)
}

// lengthIn is that of a text which says it.
func lengthIn(text string, parts, usual float64) float64 {
	// Most end in a digit, and so have no unit.
	if at := len(text) - 2; at > 0 && text[at+1] > '9' && pointsIn[text[at:]] > 0 {
		parts *= pointsIn[text[at:]]
		return numberOr(text[:at], usual/parts) * parts
	}
	return numberOr(text, usual)
}

// numberOr is a text as a number, or usual where it is none. What Go reads besides, NaN and the
// infinite, no office file has.
func numberOr(text string, usual float64) float64 {
	if text = strings.TrimSpace(text); text == "" {
		return usual
	}
	if n, err := strconv.ParseFloat(text, 64); err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) {
		return n
	}
	return usual
}

// officeLook is how a text looks, as far as that can hide it, and what it is. What is nil, or
// empty, nobody has said.
type officeLook struct {
	way    SignKind // how it is hidden by what stands around it, or nothing
	ink    *color
	boxInk *color   // and the one of letters that say none, by the box that they stand in
	fill   *color   // what Word fills its letters with, whatever their ink is
	line   *color   // of the line around them, by which they are seen as well
	lights lights   // and so they are by these
	says   answers  // and whatever else has a yes or a no
	size   *float64 // in points

	// What it stands on, from the back to the front ([officeLook.ground]). Word can take a shading
	// away again, and then what is behind it shows: such a one is clear.
	under  *color // what is behind the paragraph, or the table, that it stands in
	behind *color // what fills the paragraph, the cell or the shape
	shade  *color // and what lies behind the letters alone: their own shading
	marker *color // and a marker, which covers that (section 17.3.2.15 of the format)
	// table is the table of a letter that it stands in, or nil.
	table *wordTable

	// A letter says a second size, for the writings that Word calls complex, as Arabic is. A guide above
	// other words has one that holds whatever its letters say.
	complexSize, guideSize *float64

	list  string // the number of the list that it is an item of, or 0 for none
	level *int   // on which of its levels, counted from 0

	// These are said of one thing alone, and of nothing in it.
	link *link
	alt  string // what a picture shows
}

// lights are the colors of what letters, or a shape, have around them: a shadow behind them, one
// in them, a glow, and whatever else gives them an edge. One that is nil nobody has said.
type lights [4]*color

const (
	outerShadow = iota
	innerShadow
	glowAround
	otherLight
)

// with are the lights l where next says nothing else.
func (l lights) with(next lights) lights {
	for i, own := range next {
		l[i] = cmp.Or(own, l[i])
	}
	return l
}

// answers are what a letter says of questions that have a yes or a no, a bit for each: which of them somebody
// has answered, and which with yes.
type answers struct{ given, yes uint16 }

const (
	vanished  uint16 = 1 << iota // whether a word is not shown
	ofComplex                    // whether it is of a complex writing, or goes to the left: either gives it the second size
	toLeft
	shadowed // whether it has a shadow, or is in relief, in a color that nobody says
	raised
	sunk
	thin // whether its letters have nearly no width

	// Whether these leave nothing of it to see: how high its lines are, or the frame that it stands in, and where
	// its paragraph or its table stands, or that frame. The side, and the first line, which goes from there, can
	// be said in the widths of letters as well.
	lineHeight
	frameHeight
	leftSide // or the right one of a text that goes to the left
	firstLine
	leftLetters
	firstLetters
	frameSide
	frameTop
)

// say gives an answer to one of them, in the place of any before.
func (a *answers) say(one uint16, isYes bool) {
	a.given |= one
	if a.yes &^= one; isYes {
		a.yes |= one
	}
}

// is is whether one of these was answered with yes.
func (a answers) is(any uint16) bool { return a.yes&any != 0 }

// with are the answers a where next gives no other.
func (a answers) with(next answers) answers {
	return answers{a.given | next.given, a.yes&^next.given | next.yes}
}

// without are the answers a to all but some of them.
func (a answers) without(some uint16) answers { return answers{a.given &^ some, a.yes &^ some} }

// way is how a text is hidden by where it stands and by how much room it has, or nothing.
func (a answers) way() SignKind {
	switch {
	case a.is(leftSide | firstLine | leftLetters | firstLetters | frameSide | frameTop):
		return SignOffPage
	case a.is(lineHeight | frameHeight):
		return SignNoRoom
	}
	return ""
}

// with is the look l where next says nothing else.
func (l officeLook) with(next officeLook) officeLook {
	return officeLook{
		way:         cmp.Or(next.way, l.way),
		ink:         cmp.Or(next.ink, l.ink),
		boxInk:      cmp.Or(next.boxInk, l.boxInk),
		fill:        cmp.Or(next.fill, l.fill),
		line:        cmp.Or(next.line, l.line),
		lights:      l.lights.with(next.lights),
		says:        l.says.with(next.says),
		under:       cmp.Or(next.under, l.under),
		behind:      cmp.Or(next.behind, l.behind),
		shade:       cmp.Or(next.shade, l.shade),
		marker:      cmp.Or(next.marker, l.marker),
		table:       l.table,
		size:        cmp.Or(next.size, l.size),
		complexSize: cmp.Or(next.complexSize, l.complexSize),
		guideSize:   cmp.Or(next.guideSize, l.guideSize),
		list:        cmp.Or(next.list, l.list),
		level:       cmp.Or(next.level, l.level),
		link:        l.link,
		alt:         l.alt,
	}
}

// ground is what a text with this look stands on, or nil where nobody has said it.
func (l *officeLook) ground() *color {
	ground := l.under
	for _, over := range []*color{l.behind, l.shade, l.marker} {
		if over != nil {
			ground = over.on(ground)
		}
	}
	return ground
}

// areApart is whether two grounds can be told apart, or may be: one that is nil nobody has said.
func areApart(one, other *color) bool {
	return cmp.Or(one, &pattern).isSeenOn(*cmp.Or(other, &pattern))
}

// within is what a paragraph or a table gets of the look l of what it stands in: how that is hidden, and
// all that it stands on. The letters of a line say nothing of those in a box on it. Whether that is shown
// comes before where the line stands and how high it is, of which a box that floats has nothing. No source
// says of Word whether the ink that a box has for its paragraphs counts in a table there as well, or whether
// it picks one in a box by what lies behind the letters around that. LibreOffice does neither.
func (l officeLook) within() officeLook {
	if l.table != nil {
		l.says = l.says.with(l.table.moved)
	}
	in := officeLook{way: l.way, under: l.ground()}
	if l.says.is(vanished) {
		in.way = cmp.Or(in.way, SignNotShown)
	}
	in.way = cmp.Or(in.way, l.says.way())
	l.shade, l.marker = nil, nil
	if l.boxInk != nil || areApart(in.under, l.ground()) {
		in.boxInk = &pattern
	}
	return in
}

// automatic is an ink that the file leaves to the program.
var automatic = pattern

// writtenIn is the ink of the letters. One that is left to the program can be read on what is behind them,
// but it doesn't go by a marker: on a black one nobody reads it (section 17.3.2.6 of the format, and
// ApplyAutoColor in LibreOffice's fntcache.cxx). It is black on what is light and white on what is nearly
// black. LibreOffice begins with white at a middle gray, and where Word does no source says, so between
// these it is not known.
func (l *officeLook) writtenIn() *color {
	ink := cmp.Or(l.fill, l.ink)
	if !l.behind.isPaint() && !l.shade.isPaint() { // on a shading the program picks one
		ink = cmp.Or(ink, l.boxInk)
	}
	if ink = cmp.Or(ink, &automatic); ink != &automatic || l.marker == nil {
		return ink
	}
	bare := *l
	bare.marker = nil
	ground := cmp.Or(bare.ground(), &pattern)
	switch light, _ := contrast(*ground, black); {
	case ground.any:
	case light >= 8:
		return &black
	case light <= 1.7:
		return &white
	}
	return &pattern
}

// hides is how a text with this look is hidden, or nothing.
func (l *officeLook) hides() SignKind {
	ink, size, ground := l.writtenIn(), l.size, l.ground()
	if l.says.is(ofComplex | toLeft) {
		size = l.complexSize
	}
	size = cmp.Or(l.guideSize, size)
	isLit := l.says.is(shadowed | raised | sunk)
	isThere := func(c *color) bool { return c != nil && c.a > faint }
	isSeen := func(c *color) bool { return c != nil && c.isSeenOn(*ground) }
	switch way := cmp.Or(l.way, l.says.way()); {
	case way != "":
		return way
	case l.says.is(vanished):
		return SignNotShown
	case !isLit && !isThere(ink) && !isThere(l.line) && !slices.ContainsFunc(l.lights[:], isThere):
		return SignTransparent
	case size != nil && *size <= tinyPoints || l.says.is(thin):
		return SignTiny
	case ground != nil && !isLit && !isSeen(ink) && !isSeen(l.line) && !slices.ContainsFunc(l.lights[:], isSeen):
		return SignSameColor
	}
	return ""
}

// say writes a text as it is seen, or as it is hidden in a way.
func (s *sheet) say(text string, way SignKind) {
	if way != "" {
		s.conceal(way, text)
		return
	}
	seen, tagged := s.r.clean(text)
	s.words(seen)
	s.hide(SignTagLetters, tagged)
}
