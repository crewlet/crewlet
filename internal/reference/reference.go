// Package reference is the registry of the reference pages this build
// generates, and the marker that places each in the page under docs/ it
// belongs to.
//
// # Why a page holds a marker instead of its table
//
// A table of every metric, committed, is a sorted file that every change adding
// a metric rewrites, so two such changes conflict on it. The page therefore
// commits its prose and, where the table goes, one paragraph:
//
//	<!-- crewlet reference alarms -->
//	The table is generated from the engine's catalogue: see … or run
//	`crewlet reference alarms`.
//
// Adding a metric or an alarm then touches only Go. Whoever serves the page
// whole replaces the paragraph with [Render]'s text for the same build: the docs
// site's build runs that version's own image (`crewlet reference <page>`), and
// the dashboard assistant's docs search is handed [Expand] by the process that
// wires it, since this package links what the figures are computed from: another
// domain's writer among it, which nothing under internal/assistant may reach.
//
// # The marker is a contract with the docs site's build
//
// A marker is a line that is exactly [Marker]'s, outside fenced code, one to a
// page, starting its own paragraph; a line that only resembles one is an error,
// since left alone it would publish the sentence for GitHub readers where the
// table belongs. The lines after it, up to the blank one, are plain sentences:
// they are replaced with it, so a heading or a list begun there would vanish.
// [Find] and [Expand] state that rule here, and internal/docsgate holds the tree
// to it, so a page the site would refuse fails before it merges.
//
// # What a generated text may hold
//
// Nobody reads it between the build and the reader, so the site takes plain
// Markdown alone, UTF-8, not empty and at most a mebibyte. It refuses a control
// character but tab and newline, raw HTML (a literal `<name>` goes in
// backticks), an image, a line opening a directive (`::name`), a code fence left
// open or naming a language but `text`, and a link that is not relative, http,
// https or mailto. This package's suite holds every page to that, and refuses two
// things its parser reads otherwise than the site's: a footnote's definition and a
// table row wider than its header. An entry that breaks a rule is reworded in its
// catalogue.
//
// The site runs the command with no network, a read-only root and an
// unprivileged user, so a page is rendered from the build alone: no store, no
// config, no HOME, no temporary file.
package reference

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"

	"github.com/crewlet/crewlet/internal/nodebudget/nodeshape"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// generators is every page and what renders its generated part. A page's name is
// its file's under docs/reference/, in lowercase letters and hyphens.
var generators = map[string]func() string{
	"alarms":  statelog.AlarmReference,
	"memory":  nodeshape.MemoryReference,
	"metrics": metrics.Reference,
}

// ErrUnknownPage is a page this build does not generate; the refusal names the
// ones it does.
var ErrUnknownPage = errors.New("reference: no such generated page")

// Pages is every page this build generates, in order.
func Pages() []string { return slices.Sorted(maps.Keys(generators)) }

// Render is the generated part of page, which stands where its marker does.
func Render(page string) (string, error) {
	generate, ok := generators[page]
	if !ok {
		return "", fmt.Errorf("%w: %q; the pages are %s", ErrUnknownPage, page,
			strings.Join(Pages(), ", "))
	}
	return generate(), nil
}

const (
	markerOpens  = "<!-- crewlet reference "
	markerCloses = " -->"
)

// Marker is the line that places page.
func Marker(page string) string { return markerOpens + page + markerCloses }

// Placed is a marker found in a page: the reference page it names and its
// paragraph's lines, counted from 0, End being the first line after it.
type Placed struct {
	Page       string
	Start, End int
}

// Find is body's marker, and false where it holds none. A line that resembles a
// marker without being one, a second marker, one that does not start its
// paragraph and one whose paragraph another block interrupts are errors naming
// the line, counted from 1.
func Find(body string) (Placed, bool, error) {
	lines := strings.Split(body, "\n")
	var found Placed
	ok := false
	fence := ""
	for i, line := range lines {
		inside := fence != ""
		if fence = fenceAfter(fence, line); inside || fence != "" {
			continue
		}
		page, exact := markerPage(line)
		switch {
		case !exact && resemblesMarker(line):
			return Placed{}, false, fmt.Errorf("line %d resembles a reference marker and is "+
				"not one: write exactly %q, the page in lowercase letters and hyphens",
				i+1, Marker("<page>"))
		case !exact:
			continue
		case ok:
			return Placed{}, false, fmt.Errorf("line %d is a second reference marker, after "+
				"line %d's: a page holds one", i+1, found.Start+1)
		case i > 0 && !blank(lines[i-1]):
			return Placed{}, false, fmt.Errorf("line %d's reference marker does not start its "+
				"paragraph: put a blank line above it", i+1)
		}
		end := i + 1
		for end < len(lines) && !blank(lines[end]) {
			end++
		}
		if at := blockAfter(lines[i+1 : end]); at >= 0 {
			return Placed{}, false, fmt.Errorf("line %d starts a block in the reference marker's "+
				"paragraph, all of which the generated part replaces: put a blank line above it, "+
				"or rewrap the sentence", i+2+at)
		}
		found, ok = Placed{Page: page, Start: i, End: end}, true
	}
	return found, ok, nil
}

// Expand is body with its marker's paragraph replaced by the page the marker
// names, as the docs site serves it, and body itself where it holds none.
func Expand(body string) (string, error) {
	at, ok, err := Find(body)
	if err != nil || !ok {
		return body, err
	}
	generated, err := Render(at.Page)
	if err != nil {
		return "", fmt.Errorf("line %d: %w", at.Start+1, err)
	}
	lines := strings.Split(body, "\n")
	return strings.Join(slices.Concat(lines[:at.Start],
		[]string{strings.TrimRight(generated, " \t\n")}, lines[at.End:]), "\n"), nil
}

// markerPage is the page line names, and false where line is not exactly a marker.
func markerPage(line string) (string, bool) {
	page, opens := strings.CutPrefix(line, markerOpens)
	page, closes := strings.CutSuffix(page, markerCloses)
	return page, opens && closes && page != "" &&
		strings.Trim(page, "abcdefghijklmnopqrstuvwxyz-") == ""
}

// resemblesMarker reports whether line opens a comment that begins with the
// marker's words, in any case and spacing. Only a line that opens with the
// comment: prose may quote a marker.
func resemblesMarker(line string) bool {
	comment, ok := strings.CutPrefix(strings.TrimFunc(line, isSpace), "<!--")
	if !ok {
		return false
	}
	words := strings.FieldsFunc(strings.ToLower(comment), isSpace)
	return len(words) > 1 && words[0] == "crewlet" && strings.HasPrefix(words[1], "reference")
}

// blank reports whether line holds nothing but space.
func blank(line string) bool { return strings.TrimFunc(line, isSpace) == "" }

// isSpace is what the site's build counts as space, JavaScript's: a byte order
// mark is, and U+0085 is not, where [unicode.IsSpace] says the reverse of each.
func isSpace(r rune) bool { return r == '\ufeff' || r != '\u0085' && unicode.IsSpace(r) }

// fenceAfter is the run of backticks or tildes that opened the code fence still
// open after line, or "": open is the one open before it. A closing fence is the
// opening one's character, at least as long, with nothing after it but spaces or
// tabs (and a CRLF file's carriage return), and a backtick fence's info string holds no backtick.
func fenceAfter(open, line string) string {
	run, info := fenceRun(line)
	switch {
	case open != "":
		if run != "" && run[0] == open[0] && len(run) >= len(open) && strings.Trim(info, " \t\r") == "" {
			return ""
		}
		return open
	case run != "" && run[0] == '`' && strings.Contains(info, "`"):
		return ""
	}
	return run
}

// fenceRun is the run of three or more backticks or tildes line opens with, and
// what follows it.
func fenceRun(line string) (run, info string) {
	lead := strings.TrimLeft(line, " ")
	if len(line)-len(lead) > 3 {
		return "", ""
	}
	for _, mark := range []string{"`", "~"} {
		if info := strings.TrimLeft(lead, mark); len(lead)-len(info) >= 3 {
			return lead[:len(lead)-len(info)], info
		}
	}
	return "", ""
}

// markdown parses a page as the docs site does, bare URLs aside: they are left
// as text, so every autolink in the tree is a written `<…>`.
var markdown = sync.OnceValue(func() parser.Parser {
	return goldmark.New(goldmark.WithExtensions(
		extension.Table, extension.Strikethrough, extension.TaskList)).Parser()
})

// blockAfter is the first of lines, a marker's paragraph without the marker,
// that starts a block of its own, or -1 where they are one paragraph.
func blockAfter(lines []string) int {
	if i := slices.IndexFunc(lines, func(line string) bool {
		return opensDirective(line) || opensFootnote(line)
	}); i >= 0 {
		return i
	}
	page := markdown().Parse(text.NewReader([]byte(strings.Join(lines, "\n"))))
	// Counted from the paragraph's own lines: the parser places a table at the
	// paragraph it was split from.
	at := 0
	for block := page.FirstChild(); block != nil; block = block.NextSibling() {
		if block.Kind() != ast.KindParagraph {
			return at
		}
		at += block.Lines().Len()
	}
	return -1
}

// opensDirective reports whether line opens a directive, which the site turns
// into a component: `:::name` or `::name`. A colon inside a line is text.
func opensDirective(line string) bool {
	return strings.HasPrefix(strings.TrimLeft(line, " \t"), "::")
}

var footnote = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^ {0,3}\[\^[^\]\s]+\]:`)
})

// opensFootnote reports whether line opens a footnote's definition, `[^1]: …`,
// which the site's parser knows and [markdown]'s does not.
func opensFootnote(line string) bool { return footnote().MatchString(line) }
