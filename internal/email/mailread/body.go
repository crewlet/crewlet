package mailread

import (
	"bytes"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html/charset"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// letter is what stands in one message.
type letter struct {
	shown []*part // the texts and pages that a person sees, in their order
	other []*part // those that stand beside one, for programs that can't show that one
	files []*part // some of them shown as well
}

// isPage and isPlain are whether a part is one that programs show as the text of a message.
func (p *part) isPage() bool  { return !p.attached && p.kind == "text/html" }
func (p *part) isPlain() bool { return !p.attached && p.kind == "text/plain" }

// has is whether p, or a part of it, is as is says.
func (p *part) has(is func(*part) bool) bool {
	return is(p) || slices.ContainsFunc(p.parts, func(c *part) bool { return c.has(is) })
}

// sort sorts a part and what stands in it. show is whether a person sees it.
func (l *letter) sort(p *part, show bool) {
	switch {
	case p.kind == "multipart/alternative":
		// Of the ways to say one thing the last that a program can show counts (RFC 2046,
		// section 5.1.4), and nearly every one can show a page.
		best := -1
		for i, child := range p.parts {
			if child.has((*part).isPage) || child.has((*part).isPlain) && (best < 0 || !p.parts[best].has((*part).isPage)) {
				best = i
			}
		}
		for i, child := range p.parts {
			l.sort(child, show && i == best)
		}
	case p.multipart():
		for _, child := range p.parts {
			l.sort(child, show)
		}
	case !show && (p.isPlain() || p.isPage() || !p.attached && strings.HasSuffix(p.kind, "-html")):
		// The last ones are pages in a form that only some programs show: text/x-amp-html.
		l.other = append(l.other, p)
	case p.isPage() || p.isPlain() && (len(l.shown) == 0 || len(p.names) == 0):
		l.shown = append(l.shown, p)
		if len(p.names) > 0 {
			l.files = append(l.files, p)
		}
	default:
		l.files = append(l.files, p)
	}
}

// letter reads a message: the one that was sent, or the one that is the file in, counted
// from 1.
func (r *reader) letter(p *part, in int) {
	var l letter
	l.sort(p, true)
	s := &sheet{r: r}
	for _, p := range l.shown {
		s.gap = true
		s.show(p)
	}
	r.compare(s, l.other)
	findHistory(s.lines)
	head := section{heading: "text"}
	if in > 0 {
		head = r.claimed(p, in)
	}
	now, earlier := split(s.lines)
	head.lines = append(head.lines, now...)
	r.sections = append(r.sections, head)
	if len(earlier) > 0 {
		heading := "quoted, which the writer says are earlier messages"
		if in > 0 {
			heading = "quoted in the message in file " + strconv.Itoa(in)
		}
		r.earlier = append(r.earlier, section{heading, earlier})
	}
	r.left += s.left + s.uncounted
	for _, f := range l.files {
		r.file(f, in, slices.Contains(l.shown, f))
	}
}

// claims are the header lines of a message that is a file which the copy has.
var claims = []string{"From", "Date", "Subject"}

// claimed is how the text of such a message begins: with what these lines say, which
// nobody has checked.
func (r *reader) claimed(p *part, in int) section {
	s := section{heading: "message in file " + strconv.Itoa(in) + ", whose header lines are only its own claim"}
	for _, name := range claims {
		if value := r.line(p.header, name); value != "" {
			s.lines = append(s.lines, line{text: name + ": " + value})
		}
	}
	return s
}

// show writes a part that is a text or a page.
func (s *sheet) show(p *part) {
	data, set := s.r.data(p), p.set
	if p.isPlain() {
		s.showLetter(s.r.decode(set, s.head(data, s.r.page)), p.flowed, p.delsp)
		s.r.page -= len(data)
		return
	}
	data, long := withoutFiles(data)
	s.uncounted += long
	data = s.head(data, maxSource)
	named := set != ""
	if !named {
		set = statedSet(data)
	}
	s.showPage(s.r.decode(set, data), named)
}

// head is the first length bytes of data, without a character that would be cut: text in
// UTF-8 with half a one at its end is none, and would be read in another set. The rest is
// counted.
func (s *sheet) head(data []byte, length int) []byte {
	if len(data) <= length {
		return data
	}
	end := max(0, length)
	for end > max(0, length-utf8.UTFMax) && !utf8.RuneStart(data[end]) {
		end--
	}
	s.left += len(data) - end
	return data[:end]
}

// data is what stands in a part that holds no others, decoded. No encoding makes one
// longer, so all of them come to no more than the message does.
func (r *reader) data(p *part) []byte {
	data, clean := p.decoded()
	if p.read {
		return data
	}
	if p.read = true; !clean {
		r.sign(SignBrokenPart, 1, "a part with characters that its encoding does not have")
	}
	return data
}

// decode is text of a character set, which is counted if nobody knows it.
func (r *reader) decode(set string, text []byte) string {
	if !mailtext.Knows(set) {
		r.sign(SignUnknownSet, 1, r.name(set, maxName))
		if utf8.Valid(text) { // which no other set comes to by chance
			set = "utf-8"
		}
	}
	return decode(set, text)
}

// statedSet is the character set that a page itself says it is in, in one of its <meta>
// elements, or nothing where it says none (HTML, section 13.2.3.2). It passes over a name that
// no browser knows, as they do, and [page.passOver] counts it.
func statedSet(page []byte) string {
	_, name, _ := charset.DetermineEncoding(page, "")
	if name == "windows-1252" { // which is also what is meant by a page that says nothing
		return ""
	}
	return name
}

// compare counts the texts beside a page that say other things than it does. Where the
// page has no words, as one that is a picture, a text beside it is shown as well.
func (r *reader) compare(s *sheet, others []*part) {
	if r.broken != "" || s.left > 0 { // what was not read may say the same, and the copy says that it is missing
		return
	}
	said := map[string]bool{}
	for _, l := range s.lines {
		for _, word := range wordsOf(l.text) {
			said[word] = true
		}
	}
	for _, p := range others {
		if s.spoken == 0 && p.isPlain() {
			s.gap = true
			s.mark("the page has no words, this is the text beside it")
			s.newline()
			s.show(p)
			continue
		}
		// What is odd about a text that nobody reads is not counted.
		apart := newReader()
		apart.page, apart.tags, apart.steps = r.page, r.tags, r.steps
		t := &sheet{r: apart}
		t.show(p)
		r.page, r.tags, r.steps = apart.page, apart.tags, apart.steps
		if missing := contradiction(t.lines, said); missing != "" {
			r.sign(SignContradiction, 1, missing)
		}
	}
}

// contradiction is the words of lines that are not said beside them, or nothing where
// those are few: a text beside a page leaves out or adds a line, such as where to read it.
// With five words, and more than a quarter of all, 22 of 4,150 good messages of a public
// corpus have the sign.
func contradiction(lines []line, said map[string]bool) string {
	seen := map[string]bool{}
	var missing []string
	for _, l := range lines {
		for _, word := range wordsOf(l.text) {
			if !seen[word] && !said[word] {
				missing = append(missing, word)
			}
			seen[word] = true
		}
	}
	if len(missing) < 5 || 4*len(missing) <= len(seen) {
		return ""
	}
	return strings.Join(missing[:min(len(missing), maxExample/4)], " ")
}

// wordsOf are the words of a line that have at least three letters. Addresses are left
// out: those that count clicks are other ones in each part of a message.
func wordsOf(text string) (words []string) {
	for field := range strings.FieldsSeq(text) {
		if strings.Contains(field, "://") || strings.HasPrefix(field, "www.") {
			continue
		}
		for word := range strings.FieldsFuncSeq(strings.ToLower(field), func(c rune) bool {
			return !unicode.IsLetter(c) && !unicode.IsDigit(c) && !unicode.IsMark(c)
		}) {
			letters := []rune(word)
			if !isUnspaced(letters[0]) {
				if len(letters) >= 3 {
					words = append(words, word)
				}
				continue
			}
			// Where no blanks stand between words, two letters are as good as one.
			for i := range len(letters) - 1 {
				words = append(words, string(letters[i:i+2]))
			}
		}
	}
	return words
}

// isUnspaced is whether a letter is of a writing without blanks between the words.
func isUnspaced(c rune) bool {
	return unicode.In(c, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}

// file lists a file of the message that in names, and reads it where it is a text, a document
// or a message. shown is whether it stands in the text of that message already.
func (r *reader) file(p *part, in int, shown bool) {
	if len(r.files) == MaxFiles {
		r.fail(BrokenTooManyFiles)
	}
	if r.broken != "" {
		return
	}
	var names []string
	for _, name := range p.names {
		if name = r.path(name); name != "" {
			names = append(names, name)
		}
	}
	f := File{Name: shortName(worstOf(names)), Stated: r.name(p.kind, maxName), In: in}
	number := len(r.files) + 1
	if p.inner != nil {
		f.Kind, f.Size = KindMessage, p.size
		r.files = append(r.files, f)
		r.about = append(r.about, "a message, which stands below")
		r.letter(p.inner, number)
		return
	}
	data := r.data(p)
	v := r.judge(names, p.kind, data, 0)
	if p.closed {
		v = verdict{kind: KindMessage, closed: true}
	}
	f.Kind, f.Shown, f.Holds, f.Closed, f.Sealed, f.Size = v.kind, v.shown, v.holds, v.closed, v.sealed, len(data)
	s, about := &sheet{r: r}, "a text, which stands below"
	switch {
	case shown:
		s, about = nil, f.about("which is shown as text")
	case f.Kind == KindText:
		s.showText(r.decode(p.set, s.head(bytes.TrimRight(data, " \t\r\n\x00"), r.page)))
		r.page -= len(data)
	default:
		var end string
		s, end = r.document(&f, data)
		about = f.about(end)
	}
	r.files, r.about = append(r.files, f), append(r.about, about)
	if s == nil {
		return
	}
	r.sections = append(r.sections, section{"text of file " + strconv.Itoa(number), s.lines})
	r.left += s.left + s.uncounted
}

// about is what the copy says about a file that is no text, or one that stands in the text of
// its message already. It ends with what became of what stands in it.
func (f *File) about(end string) string {
	var what string
	switch f.Kind {
	case KindText:
		what = "a text"
	case KindPicture:
		what = "a picture"
	case KindDocument:
		what = "a document"
	case KindArchive:
		what = "an archive"
	case KindProgram:
		what = "a program"
	case KindScript:
		what = "a script"
	case KindMacros:
		what = "an office file with macros"
	case KindLockedArchive:
		what = "an archive with a password"
	case KindLockedDocument:
		what = "an encrypted document"
	case KindMessage:
		what = "a message"
	default:
		what = "a file of an unknown kind"
	}
	switch {
	case f.Holds == "" || f.Kind == KindLockedArchive:
	case f.Shown == "application/zip":
		what = "an archive with " + what + " in it"
	case f.Kind == KindProgram || f.Kind == KindScript: // the macros and the password are the file's own
		what = "a file with " + what + " in it"
	}
	if f.Shown != "" && f.Shown != f.Stated && f.Shown != "text/plain" {
		what += ", by its content " + f.Shown
	}
	if f.Closed {
		what += ", which could not be looked through"
	}
	return what + ", " + end
}
