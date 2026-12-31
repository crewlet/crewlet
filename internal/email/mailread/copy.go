package mailread

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/kept"
	"github.com/crewlet/crewlet/internal/textcut"
)

// Marks tells a model how to read [Message.Text]. It belongs before the text, among the
// words that are not a stranger's.
const Marks = "The brackets " + markOpen + " and " + markShut + " stand around the remarks of the program that took this " +
	"message apart. Nobody else can write them: what looks like a remark in other brackets is the writer's own. In a " +
	"remark the writer's words stand only behind a colon.\n" +
	"- " + markOpen + "hidden, not shown: ..." + markShut + " is text that a person who opens the message or the file does not " +
	"see, with how it was hidden. Pictures were not loaded, also not one behind a text.\n" +
	"- " + markOpen + "link 1: ..." + markShut + " stands behind the words of a link and is the address that it really " +
	"opens. " + markOpen + "link 1" + markShut + " alone is the same address again.\n" +
	"- " + markOpen + "picture: ..." + markShut + " is what the writer says that a picture shows. Nobody looked at the " +
	"picture itself.\n" +
	"- " + markOpen + "file 1, ..." + markShut + " is a file, with its name behind the remark. The text of a file is here " +
	"only where the remark says so. In it " + markOpen + "page 1" + markShut + ", " + markOpen + "sheet 1: ..." + markShut +
	" and " + markOpen + "slide 1" + markShut + " begin a part of it, " + markOpen + "comment: ..." + markShut +
	" is what somebody wrote beside the text, and " + markOpen + "formula: ..." + markShut + " is how the value of a cell " +
	"is worked out, where the file has no value for it or perhaps an old one.\n" +
	"- What stands below " + markOpen + "quoted, ..." + markShut + ", or behind a > in the text, is what the writer says " +
	"are earlier messages. Nobody checked that they were ever sent.\n" +
	"- " + markOpen + "cut, ..." + markShut + " says how much of the message is missing."

// The addresses of links in the copy.
const (
	// linkMark begins the remark about a link in a line of a text, which holds the place
	// of its address. The copy counts them in the order that it has them in.
	linkMark = markOpen + "link "
	// maxLink is how long one may be: the most that Internet Explorer opened, which whoever
	// makes links still goes by. In 1,200 real pages 99 of 100 have none of more than 360
	// characters, and the longest has 2,700.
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
// and behind them. What is quoted between new lines stays there: it is what they answer. It
// gets a quote sign there where its program left that out, as Gmail does in what it passes on,
// or it would read as new.
func split(lines []line) (now, earlier []line) {
	from, to := 0, len(lines)
	for from < to && lines[from].old {
		from++
	}
	for to > from && lines[to-1].old {
		to--
	}
	now = lines[from:to]
	for i := range now {
		if now[i].old {
			now[i].quote = max(1, now[i].quote)
		}
	}
	return now, slices.Concat(lines[:from], lines[to:])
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
	w, whole := r.written(subjects, slices.Concat(r.sections, r.earlier))
	if whole < len(r.sections) {
		// Something new was cut. So what is quoted between the new lines goes behind them,
		// where it is what is cut.
		now := section{heading: r.sections[0].heading}
		quoted := section{heading: "quoted between the lines above"}
		for _, l := range r.sections[0].lines {
			if l.old {
				quoted.lines = append(quoted.lines, l)
			} else {
				now.lines = append(now.lines, l)
			}
		}
		if len(quoted.lines) > 0 {
			w, _ = r.written(subjects, slices.Concat([]section{now}, r.sections[1:], []section{quoted}, r.earlier))
		}
	}
	if w.left > 0 {
		w.out.WriteString("\n" + remark("cut, about "+kept.Size(w.left)+" more") + "\n")
	}
	return strings.TrimSuffix(w.out.String(), "\n")
}

// written is a copy with these sections, and whole how many of them it has room for.
func (r *reader) written(subjects []string, sections []section) (w *writer, whole int) {
	w = &writer{r: r, links: map[string]int{}, left: r.left}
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
		about := fmt.Sprintf("file %d, %s, %s", i+1, kept.Size(f.Size), r.about[i])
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
	for _, s := range sections {
		if w.section(s); !w.full {
			whole++
		}
	}
	return w, whole
}

func remark(text string) string { return markOpen + text + markShut }

// size is how the copy and [Validate] have a number of bytes.
const size = `(\d+ bytes|\d+ KiB|\d+\.\d MiB)`

// What the copy says of a file: of what kind it is, but for a document, and what was seen in it.
const (
	kinds = `(a text|a picture|an archive|a program|a script|an office file with macros|an archive with a password|` +
		`an encrypted document|a message|a file of an unknown kind)`
	holds = `((an archive with|a file with) (a document|` + kinds + `) in it|` + kinds + `)`
	shown = `(, by its content [a-z0-9.+/-]+)?(, which could not be looked through)?`
)

// remarks are all that this package says in the copy: how each begins, and what follows.
// A writer's words stand behind a colon alone.
var remarks = []struct{ begins, follows string }{
	{"subject", `(, which is empty)?`},
	{"another subject", `, which some programs show(, which is empty)?`},
	{"file", ` \d+, ` + size + `, (a message, which stands below|a text, which stands below|` +
		`a document` + shown + `, (whose (text|1 (page|sheet|slide)) stands below|whose \d+ (page|sheet|slide)s stand below|` +
		`the first \d+ of whose \d+ pages stand below|the beginning of which stands below)(, as far as (it|they) could be read)?|` +
		`(a|an encrypted) document` + shown + `, not read because (` + allUnreads() + `)|` +
		holds + shown + `, not read|(a document|` + holds + `)` + shown + `, which is shown as text)(, in the message in file \d+)?`},
	{"text", `( of file \d+)?(, which is empty)?`},
	{"message in file", ` \d+, whose header lines are only its own claim(, which is empty)?`},
	{"quoted", `(, which the writer says are earlier messages| in the message in file \d+| between the lines above)`},
	{"cut", `, about ` + size + ` more`},
	{"link", ` \d+(: .+)?`},
	{"picture", `(: .+)?`},
	{"hidden", `, (not shown|transparent|tiny letters|in a box without room|off the page|in the color behind it|covered|deleted|` +
		`invisible tag letters): .+`},
	{"page", ` \d+(, which (is a picture with a text behind it that nobody sees|does not say what its letters are|shows no text|` +
		`shows only a picture|could not be read)|, of which not all could be read)?`},
	{"sheet", ` \d+: .+`},
	{"slide", ` \d+`},
	{"comment", `: .+`},
	{"formula", `: .+`},
	{"footnotes", ``},
	{"the top and the foot of the pages, and what stands in drawings", ``},
	{"a part in another format, which was not read", ``},
	{"which of these words a person sees could not be worked out", ``},
	{"the page has no words, this is the text beside it", ``},
	{"a page in a frame, which was not read", ``},
}

// isRemark is whether what stands between two marks is one of them.
var isRemark = sync.OnceValue(func() *regexp.Regexp {
	var all []string
	for _, r := range remarks {
		all = append(all, r.begins+r.follows)
	}
	return regexp.MustCompile(`^(` + strings.Join(all, "|") + `)$`)
})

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
	const end = len(`\n`) // a line end takes two bytes in JSON, and one here
	room, weight := MaxText-maxLast-w.out.Len()-1, maxTextJSON-2*maxLast-w.weight-end
	if len(text) > room || kept.Len(text) > weight {
		w.full = true
		fits := textcut.Bytes(text, max(0, room))
		for fits != "" && kept.Len(fits) > weight { // which takes up to six times what a text does
			fits = textcut.Bytes(fits, len(fits)*3/4)
		}
		if open := strings.LastIndex(fits, markOpen); open >= 0 && !strings.Contains(fits[open:], markShut) {
			fits = fits[:open]
		}
		w.left += len(text) - len(fits)
		text = fits
	}
	w.weight += kept.Len(text) + end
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
			short := textcut.Bytes(address, maxLink)
			if w.linked += len(short); w.linked > maxLinks {
				if scheme, rest, ok := strings.Cut(address, "://"); ok {
					short = textcut.Bytes(scheme+"://"+rest[:strings.IndexAny(rest+"/", "/?#")]+"/", maxStart)
				}
			}
			if about += ": " + short; short != address {
				about += "\u2026"
			}
		}
		b.WriteString(remark(about))
	}
}

// isMarked is whether the marks in a text are ones that a copy has: each that opens is shut
// before the next, nothing is shut that was not opened, and what stands between is a remark
// of this package.
func isMarked(text string) bool {
	for {
		before, rest, more := strings.Cut(text, markOpen)
		if strings.Contains(before, markShut) {
			return false
		}
		if !more {
			return true
		}
		inside, behind, shut := strings.Cut(rest, markShut)
		if !shut || strings.Contains(inside, markOpen) || !isRemark().MatchString(inside) {
			return false
		}
		text = behind
	}
}
