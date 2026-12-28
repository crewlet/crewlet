package mailread

import (
	"archive/zip"
	"bufio"
	"bytes"
	"cmp"
	"encoding/xml"
	"errors"
	"io"
	"path"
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
	theme map[string]color
	err   error // why no more of it is read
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
// and many others can name it in a few bytes each. So it is cut to a length that costs nothing,
// or what comes of it is kept.
const (
	// maxOfficeToken is how long one tag or one text may be. Excel takes 32,767 letters in a
	// cell, and an element of a megabyte would be nothing but attributes.
	maxOfficeToken = 1 << 20
	// maxOfficeDepth is how deep elements may stand in one another. A table in a table in a
	// text box takes some 50.
	maxOfficeDepth = 250
	// maxOfficeStyles is how many styles may go on from one another. Word takes ten.
	maxOfficeStyles = 10
	// maxOfficeName is how much is read of the name of a style. Word gives none a longer one.
	maxOfficeName = 253
)

// openOffice opens such a file. Programs differ in which of two parts of one name they take,
// so one that has two is broken.
func (r *reader) openOffice(data []byte) (*officeFile, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return nil, unreadBroken
	}
	o := &officeFile{r: r, parts: map[string]*zip.File{}, theme: map[string]color{"lt1": white, "dk1": black}}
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
	o.readTheme(o.uses.first("theme"))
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

// readTheme reads the colors that a file has names for.
func (o *officeFile) readTheme(part string) {
	name, inside := "", false
	o.read(part, func(x *officeXML) {
		var look func(e *officeTag)
		look = func(e *officeTag) {
			switch {
			case e.name == "a:srgbClr" || e.name == "a:sysClr":
				if c, ok := hexColor(cmp.Or(e.attr("lastClr"), e.attr("val"))); ok && inside {
					o.theme[name] = c
				}
			case e.name == "a:theme" || e.name == "a:themeElements":
				x.each(look)
			case e.name == "a:clrScheme":
				inside = true
				x.each(look)
				inside = false
			case inside:
				name = strings.TrimPrefix(e.name, "a:")
				x.each(look)
			}
		}
		x.each(look)
	})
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

	pass   string // the open element of which nothing more is looked at, by its name without a prefix
	passed bool   // whether that left out an element
}

// ReadByte is how the decoder takes a part. Each byte is unpacked in this moment.
func (x *officeXML) ReadByte() (byte, error) {
	if x.pass != "" {
		return x.passOver()
	}
	x.token++
	x.r.unpacked++
	if x.token > maxOfficeToken || x.r.unpacked > maxUnpacked {
		return 0, unreadLong
	}
	return x.in.ReadByte()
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
				x.pass = ""
				return '<', nil
			}
		default:
			x.passed = true
		}
	}
	return 0, err
}

// Read is only there because the decoder asks for it.
func (x *officeXML) Read(p []byte) (int, error) { return x.in.Read(p) }

// next is the next tag or text, or nil where none can be read any more.
func (x *officeXML) next() xml.Token {
	if x.err != nil {
		return nil
	}
	x.token = 0
	t, err := x.xml.Token()
	switch t.(type) {
	case xml.StartElement:
		x.depth++
	case xml.EndElement:
		x.depth--
	}
	switch {
	case err != nil:
		x.err = err
	case x.depth > maxOfficeDepth:
		x.err = unreadBroken
	case !x.r.spend(40 + 6*x.token): // the decoder and who asks it take ten times as many nanoseconds
		x.err = unreadLong
	default:
		return t
	}
	return nil
}

// officeTag is the start of an element, by its name behind the usual prefix of its namespace.
type officeTag struct {
	name  string
	attrs []xml.Attr
}

// officeSpaces are the usual prefixes of the namespaces, each once as programs write it and
// once as the strict form of the format has it. An element of any other has none.
var officeSpaces = map[string]string{
	"http://schemas.openxmlformats.org/wordprocessingml/2006/main": "w:",
	"http://purl.oclc.org/ooxml/wordprocessingml/main":             "w:",
	"http://schemas.openxmlformats.org/spreadsheetml/2006/main":    "s:",
	"http://purl.oclc.org/ooxml/spreadsheetml/main":                "s:",
	"http://schemas.openxmlformats.org/drawingml/2006/main":        "a:",
	"http://purl.oclc.org/ooxml/drawingml/main":                    "a:",
	"http://schemas.openxmlformats.org/officeDocument/2006/math":   "m:",
	"http://purl.oclc.org/ooxml/officeDocument/math":               "m:",
}

// each calls do for each element that stands in the one begun last, and passes over what do
// leaves of it.
func (x *officeXML) each(do func(e *officeTag)) {
	level := x.depth
	for {
		switch t := x.next().(type) {
		case nil:
			return
		case xml.StartElement:
			name := t.Name.Local
			if space := t.Name.Space; len(space) < 100 { // the longest of them has 65 letters
				name = officeSpaces[space] + name
			}
			do(&officeTag{name, t.Attr})
			for x.depth > level && x.next() != nil {
			}
		case xml.EndElement:
			if x.depth < level {
				return
			}
		}
	}
}

// text is all text in the element begun last.
func (x *officeXML) text() string {
	var b strings.Builder
	for level := x.depth; x.depth >= level; {
		switch t := x.next().(type) {
		case nil:
			return b.String()
		case xml.CharData:
			b.Write(t)
		}
	}
	return b.String()
}

// attr is what an attribute says, or nothing.
func (e *officeTag) attr(name string) string {
	for _, a := range e.attrs {
		if a.Name.Local == name && !strings.HasSuffix(a.Name.Space, "/relationships") {
			return a.Value
		}
	}
	return ""
}

// named is an attribute that names something in the part, as far as names are read.
func (e *officeTag) named(attr string) string { return textcut.Bytes(e.attr(attr), maxOfficeName) }

// used is the name that the element has for something its part uses, or nothing.
func (e *officeTag) used() string {
	for _, a := range e.attrs {
		if strings.HasSuffix(a.Name.Space, "/relationships") {
			return a.Value
		}
	}
	return ""
}

// isOn is whether a value switches something on. One that is left out does, too, where the
// element that has it is there.
func isOn(value string) bool { return value != "0" && value != "false" && value != "off" }

// has is whether an attribute is there that switches something on.
func (e *officeTag) has(name string) bool { return e.attr(name) != "" && isOn(e.attr(name)) }

// number is an attribute as a number, or usual where it is none.
func (e *officeTag) number(name string, usual float64) float64 {
	if n, err := strconv.ParseFloat(e.attr(name), 64); err == nil {
		return n
	}
	return usual
}

// themeNames are the names of a theme's colors for the ones that texts use beside them.
var themeNames = map[string]string{
	"background1": "lt1", "bg1": "lt1", "light1": "lt1", "text1": "dk1", "tx1": "dk1", "dark1": "dk1",
	"background2": "lt2", "bg2": "lt2", "light2": "lt2", "text2": "dk2", "tx2": "dk2", "dark2": "dk2",
	"hyperlink": "hlink", "followedHyperlink": "folHlink",
}

// themed is the color of the theme with a name. One that the file does not say is not known.
func (o *officeFile) themed(name string) *color {
	if own, ok := themeNames[name]; ok {
		name = own
	}
	if c, ok := o.theme[name]; ok {
		return &c
	}
	return &pattern
}

// inked is the color that a tag says: in digits, or by its name in the theme. Where it is a
// shade of that one, the digits are what the program had worked out.
func (o *officeFile) inked(e *officeTag, digits, theme string) *color {
	if name := e.attr(theme); name != "" && name != "none" && e.attr(theme+"Tint")+e.attr(theme+"Shade") == "" {
		return o.themed(name)
	}
	if c, ok := hexColor(e.attr(digits)); ok {
		return &c
	}
	return &pattern // an automatic one is what can be read on what is behind it
}

// officeLook is how a text looks, as far as that can hide it, and what it is. What is nil
// nobody has said.
type officeLook struct {
	way    SignKind // how it is hidden by what stands around it, or nothing
	hidden *bool
	ink    *color
	behind *color
	size   *float64 // in points
	listed *bool    // whether it is an item of a list

	// These are said of one thing alone, and of nothing in it.
	link *link
	alt  string // what a picture shows
}

// with is the look l where next says nothing else.
func (l officeLook) with(next officeLook) officeLook {
	if next.hidden != nil {
		l.hidden = next.hidden
	}
	if next.ink != nil {
		l.ink = next.ink
	}
	if next.behind != nil {
		l.behind = next.behind
	}
	if next.size != nil {
		l.size = next.size
	}
	if next.listed != nil {
		l.listed = next.listed
	}
	if next.way != "" {
		l.way = next.way
	}
	return l
}

// hides is how a text with this look is hidden, or nothing.
func (l *officeLook) hides() SignKind {
	switch {
	case l.way != "":
		return l.way
	case l.hidden != nil && *l.hidden:
		return SignNotShown
	case l.ink != nil && l.ink.a <= faint:
		return SignTransparent
	case l.size != nil && *l.size <= tinyPoints:
		return SignTiny
	case l.ink != nil && l.behind != nil && contrast(l.ink.over(*l.behind), *l.behind) < noContrast:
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
