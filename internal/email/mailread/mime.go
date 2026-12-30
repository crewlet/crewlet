package mailread

import (
	"bytes"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// part is one part of a message: what its header lines say of it, and what stands in it.
type part struct {
	header   mailtext.Header
	kind     string   // its type, such as text/html, in lower case
	set      string   // its character set, as it is written
	flowed   bool     // whether its lines are to be joined again (RFC 3676)
	delsp    bool     // and the space at their ends is to go
	bound    string   // of a multipart: what stands on the lines between its parts,
	others   []string // and what another program takes for that
	attached bool     // whether it says that it is a file, and not to be shown
	names    []string
	encoding string

	raw    []byte  // as it was sent, where it holds no other parts
	read   bool    // whether what is odd about its encoding was counted
	parts  []*part // of a multipart
	inner  *part   // the message in it, where it is one
	size   int     // how many bytes that one has
	closed bool    // or whether it is one that can't be read
}

func (p *part) multipart() bool { return strings.HasPrefix(p.kind, "multipart/") }

// isMessage is whether the part says that it is a message.
func (p *part) isMessage() bool { return p.kind == "message/rfc822" || p.kind == "message/global" }

// starts is whether a computer goes by the name of the part to run it, whatever it is said to
// be: the header lines of a message can be the first lines of a script.
func (p *part) starts() bool { return byEnding(ending(worstOf(p.names))) != "" }

// stream is a run of lines with parts in it: a message, or one that was sent encoded in
// another. It is read once from its beginning to its end, whatever stands in it.
type stream struct {
	r    *reader
	text []byte
	at   int     // how far it is read
	end  int     // where the part that was read last ends, before the line end behind it
	open []*part // the multiparts that are open, the outermost first
	// others is how many of them have a boundary for programs that read theirs in another way
	// than this package.
	others map[string]int
}

var crlf = []byte("\r\n")

// message reads text as a message that stands levels deep in others.
func (r *reader) message(text []byte, levels int) *part {
	if len(text) > MaxMessage {
		r.fail(BrokenTooLong)
		return &part{}
	}
	// A line ends in CRLF. What is around a lone one of the two is one line to one
	// program and two to the next, and a boundary is what stands at a line's beginning.
	if n := bytes.Count(text, crlf); bytes.Count(text, crlf[:1]) != n || bytes.Count(text, crlf[1:]) != n {
		r.fail(BrokenAmbiguous)
		return &part{}
	}
	p, _, _ := (&stream{r: r, text: text, others: map[string]int{}}).part(levels, "text/plain")
	return p
}

// part reads the part that begins here, levels deep in others. kind is what it is where it
// does not say. It returns which line ended it, as the place in open of the multipart
// that the line belongs to, or -1 at the end of the text, and whether it is its last one.
func (s *stream) part(levels int, kind string) (p *part, level int, last bool) {
	p = &part{}
	if levels > MaxLevels {
		s.r.fail(BrokenTooDeep)
	}
	if s.r.parts++; s.r.parts > MaxParts {
		s.r.fail(BrokenTooManyParts)
	}
	if s.r.broken != "" || !s.header(p, levels) || !s.r.describe(p, kind) {
		return p, -1, false
	}
	if levels > 0 { // a part can have thirty thousand lines, and a message a thousand parts
		p.header = slices.DeleteFunc(p.header, func(f mailtext.Field) bool {
			return !slices.ContainsFunc(claims, func(name string) bool { return strings.EqualFold(name, f.Name) })
		})
		p.header = slices.Clone(p.header)
	}
	switch from := s.at; {
	case p.multipart():
		level, last = s.multipart(p, levels)
	case p.isMessage() && !p.encoded() && !p.starts():
		p.inner, level, last = s.part(levels+1, "text/plain")
		p.size = max(0, s.end-from) // the line end before its end is also the one behind its beginning
	default:
		p.raw, level, last = s.next()
		if (p.isMessage() || isNamed(p.names, "eml")) && !p.starts() {
			s.r.unpackMessage(p, levels)
		}
	}
	return p, level, last
}

// multipart reads the parts of p. It returns what [stream.part] does.
func (s *stream) multipart(p *part, levels int) (level int, last bool) {
	ends := func(a, b string) bool { // whether the line that ends a part for b does so for a
		rest, ok := strings.CutPrefix(a, b)
		return ok && (rest == "" || rest == "--")
	}
	if slices.ContainsFunc(s.open, func(o *part) bool { return ends(o.bound, p.bound) || ends(p.bound, o.bound) }) {
		s.r.fail(BrokenAmbiguous) // one line would end two parts
		return -1, false
	}
	here, inner := len(s.open), "text/plain"
	if p.kind == "multipart/digest" {
		inner = "message/rfc822"
	}
	s.open = append(s.open, p)
	for _, other := range p.others {
		s.others[other]++
	}
	before, level, last := s.next() // which is for programs that know no parts
	for level == here && !last && s.r.broken == "" {
		var child *part
		child, level, last = s.part(levels+1, inner)
		p.parts = append(p.parts, child)
	}
	if len(p.parts) == 0 {
		p.kind, p.raw = "text/plain", before
	}
	if level != here || len(p.parts) == 0 {
		s.r.sign(SignBrokenPart, 1, "a multipart whose boundaries are missing")
	}
	// What stands behind its end is for nobody, unless it is one more part. Some programs
	// read that one, and others have stopped.
	for level == here && s.r.broken == "" {
		if _, level, last = s.next(); level == here && !last {
			s.r.fail(BrokenAmbiguous)
		}
	}
	s.open = s.open[:here]
	for _, other := range p.others {
		s.others[other]--
	}
	return level, last
}

// header reads the header lines of the part that begins here. They end with an empty line,
// or where the next part begins.
func (s *stream) header(p *part, levels int) (ok bool) {
	from, end := s.at, len(s.text)
	for at := from; ; {
		n := bytes.Index(s.text[at:min(end, from+mailtext.MaxHeader)], crlf)
		if n <= 0 {
			break
		}
		if _, _, ok := s.bound(s.text[at : at+n]); ok {
			end = at
			break
		}
		at += n + 2
	}
	h, n, err := mailtext.ReadHeader(s.text[from:end])
	if err != nil && levels > 0 {
		// Some scripts forget the empty line before a text without header lines. There
		// is one way to read that. Lines that are half a header have several.
		first, _, _ := bytes.Cut(s.text[from:end], crlf)
		if _, _, none := mailtext.ReadHeader(slices.Concat(first, crlf)); none != nil {
			s.r.sign(SignBrokenPart, 1, "a part without an empty line before its text")
			return true
		}
	}
	if err != nil {
		s.r.fail(BrokenHeader)
		return false
	}
	p.header, s.at = h, from+n
	return true
}

// next reads on to the line that ends the part, and returns what stands before it. The
// line end before that line belongs to it. The rest is what [stream.part] returns.
func (s *stream) next() (content []byte, level int, last bool) {
	from := s.at
	for at := from; ; {
		if bytes.HasPrefix(s.text[at:], []byte("--")) {
			line, _, _ := bytes.Cut(s.text[at:], crlf)
			if l, end, ok := s.bound(line); ok {
				s.end, s.at = at-2, min(at+len(line)+2, len(s.text))
				return s.text[from:max(from, s.end)], l, end
			}
		}
		n := bytes.Index(s.text[at:], []byte("\r\n--"))
		if n < 0 || s.r.broken != "" {
			s.end, s.at = len(s.text), len(s.text)
			return s.text[from:], -1, false
		}
		at += n + 2
	}
}

// bound says which of the open multiparts a line belongs to, and whether it is its last.
//
// A line that begins with a boundary and goes on is one by RFC 2046, section 5.1.1, and to
// Dovecot, and none to most programs. So it breaks the message, unless it is the line of a
// multipart further in, which all of them ask first: "b" may stand around "b1". So does the
// line that ends a part only for a program that reads another boundary than this package.
func (s *stream) bound(line []byte) (level int, last, ok bool) {
	line, found := bytes.CutPrefix(line, []byte("--"))
	if !found {
		return 0, false, false
	}
	bare := bytes.TrimRight(line, " \t")
	if s.others[string(bare)] > 0 || s.others[string(bytes.TrimSuffix(bare, []byte("--")))] > 0 {
		s.r.fail(BrokenAmbiguous)
		return 0, false, false
	}
	for i := len(s.open) - 1; i >= 0; i-- {
		rest, found := bytes.CutPrefix(line, []byte(s.open[i].bound))
		if !found {
			continue
		}
		switch string(bytes.TrimRight(rest, " \t")) {
		case "":
			return i, false, true
		case "--":
			return i, true, true
		}
		s.r.fail(BrokenAmbiguous)
		break
	}
	return 0, false, false
}

// maxUnwrapped is what the messages may come to that were sent encoded in the message and
// in one another. One of 18 MB, the longest that fits in base64, can hold a second of 13.
const maxUnwrapped = 2 * MaxMessage

// inCRLF is text with every line's end as SMTP has it. What was sent encoded has them as whoever wrote
// it did.
func inCRLF(text []byte) []byte {
	if bytes.Count(text, crlf[1:]) == bytes.Count(text, crlf) {
		return text
	}
	return bytes.ReplaceAll(bytes.ReplaceAll(text, crlf, crlf[1:]), crlf[1:], crlf)
}

// unpackMessage reads the message that p holds encoded, or as a file whose name says that
// it is one. Where it has no header lines it is none, and p stays the file that it is.
func (r *reader) unpackMessage(p *part, levels int) {
	text, _ := p.decoded()
	size := len(text)
	if r.unwrapped += size; r.unwrapped > maxUnwrapped {
		r.fail(BrokenTooLong)
		return
	}
	text = inCRLF(text)
	if h, _, err := mailtext.ReadHeader(text); err != nil || len(h) == 0 {
		return
	}
	p.inner, p.size = r.message(text, levels+1), size
	if r.broken == BrokenHeader || r.broken == BrokenAmbiguous {
		// It came encoded, so how it is read changes nothing about the message around it.
		r.broken, p.inner, p.closed = "", nil, true
	}
}

// describe reads what the header lines of p say of it. A line that is there twice and says
// two things makes it two parts.
func (r *reader) describe(p *part, kind string) bool {
	line := func(name string) (first string, ps params) {
		for i, l := range p.header.All(name) {
			if again, more := parameters(l); i == 0 {
				first, ps = again, more
			} else if again != first || !slices.EqualFunc(more, ps, func(a, b param) bool { return a.name == b.name && a.value == b.value }) {
				r.fail(BrokenAmbiguous)
			}
		}
		return first, ps
	}
	stated, params := line("Content-Type")
	p.kind = stated
	p.encoding, _ = line("Content-Transfer-Encoding")
	if major, minor, ok := strings.Cut(stated, "/"); !ok || major == "" || minor == "" {
		p.kind = "text/plain" // RFC 2045, section 5.2
		if stated == "" {
			p.kind = kind
		}
	}
	sets := params.all("charset")
	for i, set := range sets {
		sets[i], _, _ = strings.Cut(strings.ToLower(set), " ") // a comment may follow
	}
	if sets = slices.Compact(sets); len(sets) == 1 {
		p.set = sets[0]
	} else if len(sets) > 1 {
		r.fail(BrokenAmbiguous)
	}
	p.flowed = strings.EqualFold(params.first("format"), "flowed")
	p.delsp = strings.EqualFold(params.first("delsp"), "yes")
	// Some programs write this line twice, to say first that a file is in the message and
	// then what it is called. All of its names count, whichever another program goes by.
	for _, l := range p.header.All("Content-Disposition") {
		how, more := parameters(l)
		p.attached = p.attached || how != "" && how != "inline" // RFC 2183, section 2.8
		p.names = append(p.names, more.names("filename")...)
	}
	p.names = append(p.names, params.names("name")...)
	if p.multipart() {
		// Not every program reads a boundary that is written in pieces, as RFC 2231
		// has it, and where there is none each looks for the parts in a way of its own.
		bounds := params.all("boundary")
		if len(bounds) != 1 || params.pieces("boundary") || strings.TrimRight(bounds[0], " \t") == "" {
			r.fail(BrokenAmbiguous)
			return false
		}
		p.bound = strings.TrimRight(bounds[0], " \t")
		at := slices.IndexFunc(params, func(p param) bool { return p.name == "boundary" })
		p.others = slices.DeleteFunc(params[at].others(), func(o string) bool { return o == p.bound })
		if p.encoded() { // which every program passes over, since RFC 2045 forbids it
			r.sign(SignBrokenPart, 1, "a multipart that says it is encoded")
		}
	}
	return r.broken == ""
}
