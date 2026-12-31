package mailtext

import (
	"html"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf16"

	"github.com/crewlet/crewlet/internal/unseen"
)

// Shown is what a program answered as a person would read it, or its words, numbers and links
// were not found: without the escapes of JSON, three deep, since one answer often stands in
// another, and without the entities and tags of a page. The links in its tags come back beside
// it.
func Shown(answer string) (text string, linked []Link) {
	for range 3 {
		bare := unescaped(answer)
		if bare == answer {
			break
		}
		answer = bare
	}
	return tag().ReplaceAllStringFunc(html.UnescapeString(answer), func(t string) string {
		linked = append(linked, Links(t)...)
		return " "
	}), linked
}

// escape is a character as JSON writes it. Many a program writes all of them so that are
// not ASCII, a currency sign among them, and some every slash of an address.
var escape = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`\\(?:["\\/bfnrt]|u[0-9a-fA-F]{4}(?:\\u[dD][c-fC-F][0-9a-fA-F]{2})?)`)
})

// tag is a tag of a page, and no address in such brackets, as in "Tom <tom@example.com>".
var tag = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)</?[a-z][a-z0-9:-]*(?:\s[^<>]*)?/?>`)
})

// unescaped is a text with the characters in it that JSON hides.
func unescaped(text string) string {
	if !strings.Contains(text, `\`) {
		return text
	}
	return escape().ReplaceAllStringFunc(text, func(e string) string {
		switch e[1] {
		case 'n', 'r':
			return "\n"
		case 'b', 'f', 't':
			return " "
		case 'u':
			var units []uint16
			for _, hex := range strings.Split(e[2:], `\u`) {
				unit, _ := strconv.ParseUint(hex, 16, 16) // four hex digits, by the pattern
				units = append(units, uint16(unit))
			}
			return string(utf16.Decode(units))
		}
		return e[1:]
	})
}

// MaxSubject is how many bytes of a subject the engine keeps and sends: a quarter of what a header
// line may hold (RFC 5322 section 2.1.1), and more than a mail program shows.
const MaxSubject = 255

// OneLine is text as the engine writes it into a header line: [unseen.WithoutNeedless], and with one
// blank for each line end, control character and run of blanks.
func OneLine(text string) string {
	return strings.Join(strings.FieldsFunc(unseen.WithoutNeedless(text), func(c rune) bool {
		return isBlank(c) || unicode.IsControl(c)
	}), " ")
}

// PlainText is text as the engine sends it below the header lines, WHICH IS THE ONE FORM OF AN AGENT'S
// WORDS. Whoever reads them before they leave reads this, or it would judge another email than the one
// that arrives. It is [unseen.WithoutNeedless], a line ends in an LF and in no blank, each blank is an
// ordinary one, no other control character but a tab is left, and there is nothing blank around the
// whole.
func PlainText(text string) string {
	text = strings.Map(func(c rune) rune {
		switch {
		case c == '\n' || c == '\t':
			return c
		case unicode.IsControl(c):
			return -1
		case isBlank(c):
			return ' '
		}
		return c
	}, lineEnds.Replace(unseen.WithoutNeedless(text)))
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " \t")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// lineEnds makes one sign of all that a program may end a line at.
var lineEnds = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u2028", "\n", "\u2029", "\n")

// isBlank is whether nothing is shown where c stands, but room is left for it. The Braille pattern
// without a dot is a blank too, and none by Unicode's list.
func isBlank(c rune) bool { return unicode.IsSpace(c) || c == '\u2800' }
