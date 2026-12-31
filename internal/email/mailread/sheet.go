package mailread

import (
	"bytes"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/kept"
	"github.com/crewlet/crewlet/internal/textcut"
)

// How much of what nobody sees stands in the copy. The rest is counted: a page that hides
// fifty thousand words would otherwise push out the ones that a person reads. The line that
// newsletters hide for the preview has some 200 letters.
const (
	maxPassage = 2_000
	maxHidden  = 20 << 10
)

// maxBlanks is how long a run of blanks in a plain text stays: enough for the columns of a
// table, and too few to move a text out of sight.
const maxBlanks = 40

// sheet is a text as it is gathered from a part of the message.
type sheet struct {
	r      *reader
	lines  []line
	length int // of the texts of all lines

	now    []byte    // the line that is being written
	judged int       // how much of it has no link that a bracket could still be added to ([sheet.touches])
	blank  bool      // whether a blank is due before what comes next on it
	gap    bool      // whether an empty line is due before the next line
	item   string    // the bullet or the number of an item, due at the beginning of the next line
	quote  int       // how deep the lines are quoted that come next
	old    bool      // whether they are of an earlier message
	hidden []passage // what nobody sees of it, due behind the line
	seen   int       // how many words and marks were written so far,
	spoken int       // and how many of them were words
	said   []byte    // what was written since the last link began, as far as a line goes
	left   int       // how many bytes of the text were not read
	// uncounted is how many bytes more the copy lacks that are not missing in a comparison
	// with another text: hidden words for which it has no room, and words too long for one.
	uncounted int
}

// line is one line of a text.
type line struct {
	text  string
	quote int  // how deep it is quoted
	old   bool // whether it is of an earlier message
	gap   bool // whether an empty line stands before it
	aside bool // whether a person sees nothing of it
}

// passage is text that nobody sees, all of it hidden in one way.
type passage struct {
	way  SignKind
	text []byte
	left int // how many bytes of it are only counted
}

// words writes text that wraps as it likes, on one line. It begins with a blank or ends
// with one where a word does not go on.
func (s *sheet) words(text string) {
	s.checkHosts(text)
	if strings.HasPrefix(text, " ") {
		s.blank = true
	}
	for word := range strings.FieldsSeq(text) {
		s.put(word)
		s.spoken++
		s.blank = true
	}
	if text != "" && !strings.HasSuffix(text, " ") {
		s.blank = false
	}
}

// mark writes what this package has to say.
func (s *sheet) mark(text string) {
	s.blank = true
	s.put(remark(text))
	s.blank = true
}

// put writes a word behind what stands on the line.
func (s *sheet) put(word string) {
	if s.begin(); s.blank || s.touches(word) {
		s.write(" ")
	}
	s.write(word)
	s.seen++
}

// keep writes text whose blanks are to stay.
func (s *sheet) keep(text string) {
	if text == "" {
		return
	}
	s.checkHosts(text)
	if s.begin(); s.touches(text) {
		s.write(" ")
	}
	run := 0
	s.write(strings.Map(func(c rune) rune {
		if c != ' ' {
			run = 0
		} else if run++; run > maxBlanks {
			return -1
		}
		return c
	}, text))
	s.seen++
	s.spoken++
}

// touches is whether text begins with a bracket that would pass for a part of the link which the line ends in: a
// page ends the link before it, and [cleaned] knows one text at a time.
func (s *sheet) touches(text string) bool {
	if !strings.HasPrefix(text, "[") {
		return false
	}
	before := string(s.now[s.judged:])
	s.judged = len(s.now)
	return mailtext.GoesOver(before, '[')
}

// begin begins a line, if none was begun.
func (s *sheet) begin() {
	if len(s.now) > 0 {
		return
	}
	s.showHidden()
	s.now = append(s.now, s.item...)
	s.item, s.blank = "", false
	s.said = append(s.said, ' ') // the words of a link may stand on several lines
}

func (s *sheet) write(text string) {
	s.now = append(s.now, text...)
	s.said = append(s.said, textcut.Bytes(text, max(0, maxLine-len(s.said)))...)
}

// hide writes text that nobody sees, because of way.
func (s *sheet) hide(way SignKind, text string) {
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return
	}
	at := slices.IndexFunc(s.hidden, func(p passage) bool { return p.way == way })
	if at < 0 {
		at = len(s.hidden)
		s.hidden = append(s.hidden, passage{way: way})
		s.r.hidden += len(way.how()) + len(remark("hidden, : "))
	}
	p := &s.hidden[at]
	if len(p.text) > 0 {
		text = " " + text
	}
	fits := textcut.Bytes(text, max(0, min(maxPassage-len(p.text), maxHidden-s.r.hidden)))
	p.text = append(p.text, fits...)
	p.left += len(text) - len(fits)
	s.r.hidden += len(fits)
}

// newline ends the line, if one was begun. What was hidden in it stands at its end, so
// that a word with hidden letters in it reads as a person sees it.
func (s *sheet) newline() {
	if s.now = bytes.TrimRight(s.now, " "); len(s.now) == 0 {
		return
	}
	if marks := s.takeHidden(); marks != "" {
		s.now = append(append(s.now, ' '), marks...)
	}
	s.add(line{text: string(s.now)})
	s.now, s.judged = s.now[:0], 0
}

// add adds a line behind the others.
func (s *sheet) add(l line) {
	l.quote, l.old, l.gap = min(s.quote, maxQuote), s.old, s.gap
	s.lines, s.gap = append(s.lines, l), false
	s.length += len(l.text)
}

// lineEnd is a line end that the writer wrote. On an empty line it leaves one empty.
func (s *sheet) lineEnd() {
	if len(bytes.TrimRight(s.now, " ")) == 0 {
		s.gap = true
	}
	s.newline()
}

// end ends the line, and all that was hidden since the last one.
func (s *sheet) end() {
	s.newline()
	s.showHidden()
}

// showHidden writes what was hidden since the last line on one of its own.
func (s *sheet) showHidden() {
	if marks := s.takeHidden(); marks != "" {
		s.add(line{text: marks, aside: true})
	}
}

func (s *sheet) takeHidden() string {
	var marks []string
	for _, p := range s.hidden {
		text := string(p.text)
		if p.way != SignTagLetters { // these were counted one by one
			s.r.sign(p.way, 1, text)
		}
		if text == "" { // the copy has as much hidden text as it holds
			s.uncounted += p.left
			continue
		}
		if p.left > 0 {
			text += "\u2026 and " + kept.Size(p.left) + " more"
		}
		marks = append(marks, remark("hidden, "+p.way.how()+": "+text))
	}
	s.hidden = s.hidden[:0]
	return strings.Join(marks, " ")
}

// how is how a text is hidden, for a mark in the copy.
func (k SignKind) how() string {
	switch k {
	case SignTransparent:
		return "transparent"
	case SignTiny:
		return "tiny letters"
	case SignNoRoom:
		return "in a box without room"
	case SignOffPage:
		return "off the page"
	case SignSameColor:
		return "in the color behind it"
	case SignCovered:
		return "covered"
	case SignDeleted:
		return "deleted"
	case SignTagLetters:
		return "invisible tag letters"
	default:
		return "not shown"
	}
}

// join puts the cells of a row on one line, where a person sees at most one line of each.
// from is the first line of the row, and ends where the lines of each cell end. gap is
// whether an empty line was due before it.
func (s *sheet) join(from int, ends []int, gap bool) {
	var asides []line
	var cells []string
	begin, full := from, 0
	for _, end := range ends {
		cell := ""
		for _, l := range s.lines[begin:end] {
			switch {
			case l.aside:
				asides = append(asides, l)
			case cell != "" || l.quote != s.quote:
				return
			default:
				cell = l.text
				full++
			}
		}
		cells = append(cells, cell)
		begin = end
	}
	if full < 2 {
		return
	}
	for cells[len(cells)-1] == "" {
		cells = cells[:len(cells)-1]
	}
	was := s.gap
	s.lines, s.gap = s.lines[:from], gap
	for _, l := range asides {
		s.add(l)
	}
	s.add(line{text: strings.Join(cells, " | ")})
	s.gap = was
}
