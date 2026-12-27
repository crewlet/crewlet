package mailread

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/kept"
)

// Marks tells a model how to read [Message.Text]. It belongs before the text, among the
// words that are not a stranger's.
const Marks = "The signs " + markOpen + " and " + markShut + " stand around the remarks of the program that took this " +
	"message apart. Nobody else can write them: what looks like a remark in other brackets is the writer's own. In a " +
	"remark the writer's words stand only behind a colon.\n" +
	"- " + markOpen + "hidden, not shown: ..." + markShut + " is text that a person who opens the message does not see, " +
	"with how it was hidden. Pictures were not loaded, also not one behind a text.\n" +
	"- " + markOpen + "link 1: ..." + markShut + " stands behind the words of a link and is the address that it really " +
	"opens. " + markOpen + "link 1" + markShut + " alone is the same address again.\n" +
	"- " + markOpen + "picture: ..." + markShut + " is what the writer says that a picture shows. Nobody looked at the " +
	"picture itself.\n" +
	"- " + markOpen + "file 1, ..." + markShut + " is a file, with its name behind the remark. The text of a file is here " +
	"only where the remark says so.\n" +
	"- What stands below " + markOpen + "quoted, ..." + markShut + ", or behind a > in the text, is what the writer says " +
	"are earlier messages. Nobody checked that they were ever sent.\n" +
	"- " + markOpen + "cut, ..." + markShut + " says how much of the message is missing."

// The addresses of links in the copy.
const (
	// linkMark begins the remark about a link in a line of a text, which holds the place
	// of its address. The copy counts them in the order that it has them in.
	linkMark = markOpen + "link "
	// maxLink is how long one may be: the most that Internet Explorer opened, which whoever
	// makes links still goes by. In a real page the longest have some 400 signs.
	maxLink = 2_048
	// maxLinks is how much of the copy the addresses take, a hundred of the usual ones.
	// Behind them a link is named by its host.
	maxLinks = 40 << 10
	// maxStart holds the longest host there is, with what begins an address and a port. The
	// end of a host says whose it is, so that is never what is cut.
	maxStart = len("https://") + maxHost + len(":65535/")
)

// section is a run of lines under a heading.
type section struct {
	heading string
	lines   []line
}

// split parts the lines of a message in the new ones and those of earlier messages before
// and behind them. What is quoted between new lines stays there: it is what they answer.
func split(lines []line) (now, earlier []line) {
	from, to := 0, len(lines)
	for from < to && lines[from].old {
		from++
	}
	for to > from && lines[to-1].old {
		to--
	}
	return lines[from:to], slices.Concat(lines[:from], lines[to:])
}

// writer writes the copy, as much as it holds. What does not fit is counted.
type writer struct {
	r      *reader
	out    strings.Builder
	weight int            // in JSON
	links  map[string]int // the number of each address, by its place
	linked int            // how much the addresses take
	full   bool
	left   int
}

// maxLast is how much of the copy is kept for the line that says how much is missing.
const maxLast = 100

// copy is the reading copy.
func (r *reader) copy(subjects []string) string {
	w := &writer{r: r, links: map[string]int{}, left: r.left}
	for i, subject := range subjects {
		heading := "subject"
		if i > 0 {
			heading = "another subject, which some programs show"
		}
		if subject == "" {
			heading += ", which is empty"
		}
		w.write(strings.TrimSpace(remark(heading) + " " + subject))
	}
	for i, f := range r.files {
		about := fmt.Sprintf("file %d, %s, %s", i+1, size(f.Size), r.about[i])
		if f.In > 0 {
			about += fmt.Sprintf(", in the message in file %d", f.In)
		}
		text := remark(about) + " " + f.Name
		if f.Name == "" {
			text += "without a name"
		}
		text += " (" + f.Stated + ")"
		if f.Holds != "" {
			text += ", in it " + f.Holds
		}
		w.write(text)
	}
	// What is quoted between the new lines of a long message goes behind them too, so
	// that it is what is cut.
	room := MaxText - maxLast
	for _, s := range r.sections {
		room -= s.length()
	}
	sections := r.sections
	if room < 0 && len(sections) > 0 {
		first := sections[0]
		now := section{heading: first.heading}
		quoted := section{heading: "quoted between the lines above"}
		for _, l := range first.lines {
			if l.old {
				quoted.lines = append(quoted.lines, l)
			} else {
				now.lines = append(now.lines, l)
			}
		}
		sections = slices.Concat([]section{now}, sections[1:])
		if len(quoted.lines) > 0 {
			r.earlier = slices.Insert(r.earlier, 0, quoted)
		}
	}
	for _, s := range slices.Concat(sections, r.earlier) {
		w.section(s)
	}
	if w.left > 0 {
		w.out.WriteString("\n" + remark("cut, about "+size(w.left)+" more") + "\n")
	}
	return strings.TrimSuffix(w.out.String(), "\n")
}

func remark(text string) string { return markOpen + text + markShut }

// length is about how much of the copy a section takes.
func (s *section) length() int {
	n := len(s.heading)
	for _, l := range s.lines {
		n += len(l.text) + 2*l.quote + 1
	}
	return n
}

func (w *writer) section(s section) {
	if len(s.lines) == 0 {
		s.heading += ", which is empty"
	}
	w.write("")
	w.write(remark(s.heading))
	for i, l := range s.lines {
		if l.gap && i > 0 {
			w.write(strings.TrimRight(strings.Repeat("> ", min(l.quote, s.lines[i-1].quote)), " "))
		}
		w.write(strings.Repeat("> ", l.quote) + l.text)
	}
}

// write writes a line, as far as it fits. No mark is cut in two.
func (w *writer) write(text string) {
	if w.full {
		w.left += len(text)
		return
	}
	text = w.number(text)
	room, weight := MaxText-maxLast-w.out.Len()-1, maxTextJSON-2*maxLast-w.weight
	if len(text) > room || kept.Len(text) > weight {
		w.full = true
		fits := atMost(text, max(0, room))
		for kept.Len(fits) > weight { // which takes up to six times what a text does
			fits = atMost(fits, len(fits)*3/4)
		}
		if open := strings.LastIndex(fits, markOpen); open >= 0 && !strings.Contains(fits[open:], markShut) {
			fits = fits[:open]
		}
		w.left += len(text) - len(fits)
		text = fits
	}
	w.weight += kept.Len(text) + len(`\n`)
	w.out.WriteString(text)
	w.out.WriteByte('\n')
}

// number gives each address in a line its number, and writes it out only once.
func (w *writer) number(text string) string {
	var b strings.Builder
	for {
		before, rest, ok := strings.Cut(text, linkMark)
		b.WriteString(before)
		if !ok {
			return b.String()
		}
		var place string
		place, text, _ = strings.Cut(rest, markShut)
		number, known := w.links[place]
		if !known {
			number = len(w.links) + 1
			w.links[place] = number
		}
		about := "link " + strconv.Itoa(number)
		if at, err := strconv.Atoi(place); !known && err == nil {
			address := w.r.addresses[at]
			short := atMost(address, maxLink)
			if w.linked += len(short); w.linked > maxLinks {
				if scheme, rest, ok := strings.Cut(address, "://"); ok {
					short = atMost(scheme+"://"+rest[:strings.IndexAny(rest+"/", "/?#")]+"/", maxStart)
				}
			}
			if about += ": " + short; short != address {
				about += "\u2026"
			}
		}
		b.WriteString(remark(about))
	}
}

// size is a number of bytes as a person writes it.
func size(n int) string {
	switch {
	case n < 1<<10:
		return strconv.Itoa(n) + " bytes"
	case n < 10<<20:
		return strconv.Itoa((n+1<<9)>>10) + " KB"
	default:
		return strconv.Itoa((n+1<<19)>>20) + " MB"
	}
}

// isMarked is whether the marks in a text are ones that a copy has: each one that opens is
// shut before the next, and nothing is shut that was not opened.
func isMarked(text string) bool {
	open := false
	for _, c := range text {
		switch string(c) {
		case markOpen:
			if open {
				return false
			}
			open = true
		case markShut:
			if !open {
				return false
			}
			open = false
		}
	}
	return !open
}
