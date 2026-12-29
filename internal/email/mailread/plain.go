package mailread

import (
	"iter"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/textcut"
)

// maxQuote is how deep a text may be quoted: a line of nothing but quote signs is one that
// is quoted a million times.
const maxQuote = 20

// showText writes the plain text of a file, line for line as it stands.
func (s *sheet) showText(text string) {
	for line := range linesOf(text) {
		s.plain(line)
		s.lineEnd()
	}
	s.end()
}

// showLetter writes the plain text of a message, in which a line that begins with > is
// quoted. Where it is flowed, one that ends with a space goes on with the next, and a space
// at its beginning only keeps it from being read as something else (RFC 3676, section 4).
// Where delsp is said too, the space that a line ends with is none of the text.
func (s *sheet) showLetter(text string, flowed, delsp bool) {
	open := false // whether the line goes on
	for whole := range linesOf(text) {
		depth, line := quoted(whole)
		if open && depth != s.quote {
			s.lineEnd()
		}
		if min(depth, maxQuote) != s.quote { // what is hidden stands on the side of the quote that it was on
			s.showHidden()
		}
		s.quote, s.old, open = min(depth, maxQuote), depth > 0, false
		if flowed {
			if depth == 0 {
				line = strings.TrimPrefix(line, " ")
			}
			if open = strings.HasSuffix(line, " ") && line != "-- "; open && delsp {
				line = line[:len(line)-1]
			}
		}
		s.plain(line)
		if !open {
			s.lineEnd()
		}
	}
	s.end()
	s.quote, s.old = 0, false
}

// linesOf are the lines of a text, however they end.
func linesOf(text string) iter.Seq[string] {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	return strings.SplitSeq(strings.TrimSuffix(text, "\n"), "\n")
}

// quoted takes the quote signs from the beginning of a line, and says how many they were.
func quoted(line string) (depth int, rest string) {
	for {
		inner, ok := strings.CutPrefix(line, ">")
		if !ok && depth > 0 {
			inner, ok = strings.CutPrefix(line, " >")
		}
		if !ok {
			break
		}
		depth, line = depth+1, inner
	}
	if depth > 0 {
		line = strings.TrimPrefix(line, " ")
	}
	return depth, line
}

// plain writes a line, or a part of one, whose blanks stay as they are.
func (s *sheet) plain(text string) {
	seen, tagged := s.r.clean(strings.ReplaceAll(text, "\t", "    "))
	s.keep(seen)
	s.hide(SignTagLetters, tagged)
}

// findHistory marks the lines of an earlier message that neither a quote sign nor an element
// tells: what stands behind the header lines that a mail program writes, and the line before a
// quote that says who wrote it.
func findHistory(lines []line) {
	for i := range lines {
		if lines[i].old || !isLetterhead(lines[i:]) {
			continue
		}
		begin := i
		for begin > 0 && !lines[begin].gap && !lines[begin-1].old && headLine(lines[begin-1].text) != "" {
			begin--
		}
		if begin > 0 && isRule(lines[begin-1].text) {
			begin--
		}
		for j := begin; j < len(lines); j++ {
			lines[j].old = true
		}
		break
	}
	for i := 1; i < len(lines); i++ {
		if !lines[i].old || lines[i].quote == 0 || lines[i-1].old || !strings.HasSuffix(lines[i-1].text, ":") {
			continue
		}
		// It may have been wrapped, but is a paragraph of its own.
		from := i - 1
		for from > 0 && !lines[from].gap && !lines[from-1].old {
			from--
		}
		if i-from > 3 {
			from = i - 1
		}
		for j := from; j < i; j++ {
			lines[j].old = true
		}
	}
}

// isRule is whether a line is one that is drawn, such as -----Original Message-----.
func isRule(text string) bool {
	text = strings.TrimSpace(text)
	return len(text)-len(strings.Trim(text, "-_ ")) >= 8
}

// isBanner is whether a drawn line has words in it, as the one that mail programs write in every
// language above a message that somebody passes on.
func isBanner(text string) bool { return isRule(text) && strings.Trim(text, "-_ ") != "" }

// headLines are the kinds of those lines by the words.
var headLines = sync.OnceValue(func() map[string]string {
	lines := map[string]string{}
	for kind, words := range headWords {
		for word := range strings.FieldsSeq(words) {
			lines[word] = kind
		}
	}
	return lines
})

// headLine is which of those lines a text is, or nothing.
func headLine(text string) string {
	label, _, ok := strings.Cut(strings.ReplaceAll(textcut.Bytes(text, maxName), "\uff1a", ":"), ":")
	if !ok {
		return ""
	}
	label, _, _ = strings.Cut(strings.Trim(label, "* "), " ")
	return headLines()[strings.ToLower(label)]
}

// maxBannerLines is how far below a banner the line may stand that says who wrote the message:
// some programs write six others above it, and one of many receivers wraps.
const maxBannerLines = 20

// isLetterhead is whether lines begin with what a mail program writes before an earlier message:
// who wrote it, and two of when, to whom and about what. EACH PROGRAM HAS ITS OWN ORDER for them.
// So below a banner the first alone is enough, wherever it stands. Without one it has to come
// before the two, since people list such lines too, to say which message they mean.
func isLetterhead(lines []line) bool {
	if isBanner(lines[0].text) {
		for _, l := range lines[1:min(len(lines), maxBannerLines)] {
			if l.old { // which its quote signs tell
				break
			}
			if saysWho(l.text) {
				return true
			}
		}
	}
	if headLine(lines[0].text) != "from" {
		return false
	}
	found := map[string]bool{}
	for _, l := range lines[1:min(len(lines), 8)] { // Outlook adds lines such as Cc between them
		if kind := headLine(l.text); kind != "" && kind != "from" {
			found[kind] = true
		}
	}
	return len(found) >= 2
}

// saysWho is whether a line below a banner says who wrote the message. Some programs write no
// colon behind the word, and all of them the address.
func saysWho(text string) bool {
	word, _, _ := strings.Cut(strings.TrimLeft(textcut.Bytes(text, maxName), "* "), " ")
	return headLine(text) == "from" || headLines()[strings.ToLower(word)] == "from" && strings.Contains(text, "@")
}
