package mailread

import (
	"bytes"
	"crypto/sha256"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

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
	return is(p) || slices.ContainsFunc(p.parts, func(c *part) bool { return !p.nested() && c.has(is) })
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
	case p.kind == "multipart/related":
		root := max(0, slices.IndexFunc(p.parts, func(c *part) bool { return p.start != "" && c.id == p.start }))
		for i, child := range p.parts {
			if i == root || child.multipart() {
				l.sort(child, show)
			} else {
				l.files = append(l.files, child) // what the page shows from within the message
			}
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
	r.left += s.left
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
	data, words := withoutFiles(data)
	s.left += words
	data = s.head(data, maxSource)
	if set == "" {
		set = statedSet(data)
	}
	s.showPage(s.r.decode(set, data))
}

// head is the first length bytes of data, without a character that would be cut. The rest
// is counted.
func (s *sheet) head(data []byte, length int) []byte {
	if len(data) <= length {
		return data
	}
	end := max(0, length)
	for end > max(0, length-utf8.UTFMax) && data[end-1] >= utf8.RuneSelf {
		end--
	}
	s.left += len(data) - end
	return data[:end]
}

// data is what stands in a part that holds no others, decoded.
func (r *reader) data(p *part) []byte {
	data, clean := p.decoded()
	if p.read {
		return data
	}
	if p.read = true; !clean {
		r.sign(SignBrokenPart, 1, "a part with signs that its encoding does not have")
	}
	if r.decoded += len(data); r.decoded > MaxMessage {
		r.fail(BrokenTooLong)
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

// statedSet is the character set that a page itself says it is in, as browsers look for it
// (HTML, section 13.2.3.2).
func statedSet(page []byte) string {
	head := strings.ToLower(string(page[:min(len(page), 1024)]))
	_, name, _ := strings.Cut(head, "charset=")
	name = strings.TrimLeft(name, "\"' ")
	name = name[:strings.IndexAny(name+">", "\"'>;/ \r\n")]
	if strings.HasPrefix(name, "utf-16") {
		return "" // in which it could not have been read
	}
	return name
}

// compare counts the texts beside a page that say other things than it does. Where the
// page has no words, as one that is a picture, a text beside it is shown as well.
func (r *reader) compare(s *sheet, others []*part) {
	if r.broken != "" || s.left > 0 {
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

// file lists a file of the message that in names, and reads it where it is a text or a
// message. shown is whether it stands in the text of that message already.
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
	f := File{Stated: r.name(p.kind, maxName), In: in}
	for i, name := range names { // the one that says the worst of it
		if i == 0 || rank(byEnding(ending(name))) > rank(byEnding(ending(f.Name))) {
			f.Name = shortName(name)
		}
	}
	number := len(r.files) + 1
	if p.nested() {
		f.Kind, f.Size = KindMessage, p.size
		r.files = append(r.files, f)
		r.about = append(r.about, "a message, which stands below")
		r.letter(p.parts[0], number)
		return
	}
	data := r.data(p)
	v := r.judge(names, p.kind, data, 0)
	f.Kind, f.Shown, f.Holds, f.Closed, f.Size = v.kind, v.shown, v.holds, v.closed, len(data)
	r.files = append(r.files, f)
	if f.Kind != KindText || shown {
		r.about = append(r.about, f.about(shown))
		return
	}
	// An invitation has the same calendar twice, for two kinds of program.
	sum := sha256.Sum256(data)
	if first := r.texts[sum]; first > 0 {
		r.about = append(r.about, "a text, the same as file "+strconv.Itoa(first))
		return
	}
	r.texts[sum] = number
	r.about = append(r.about, "a text, which stands below")
	s := &sheet{r: r}
	s.showText(r.decode(p.set, s.head(bytes.TrimRight(data, " \t\r\n\x00"), r.page)))
	r.page -= len(data)
	r.sections = append(r.sections, section{"text of file " + strconv.Itoa(number), s.lines})
	r.left += s.left
}

// about is what the copy says about a file whose text does not stand below. shown is
// whether it is part of the text of its message.
func (f *File) about(shown bool) string {
	what := ""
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
	if f.Holds != "" {
		what = "an archive with " + what + " in it"
	}
	if f.Shown != "" && f.Shown != f.Stated && f.Shown != "text/plain" {
		what += ", by its content " + f.Shown
	}
	if f.Closed {
		what += ", which could not be looked through"
	}
	if shown {
		return what + ", which is shown as text"
	}
	return what + ", not read"
}
