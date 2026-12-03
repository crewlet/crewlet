package assistant

import "strings"

// ONE PLAIN LINE (ADR-0186): a line the model writes under a plan step (a
// run's `said`, a revision's reason) is drawn as text, so Markdown's marks
// would show as written and a paragraph would crowd the step.

// markdownMarks are the emphasis and code marks a plain line drops.
var markdownMarks = strings.NewReplacer("**", "", "__", "", "`", "")

// lineMarks are the marks that open a Markdown heading or bullet, each
// followed by a space at the start of a line.
var lineMarks = []string{"#", "-", "*", "+"}

// plainText is text with its Markdown marks dropped (emphasis and code
// marks, and a heading's or a bullet's marks at the start of a line) and
// every run of whitespace, line breaks included, folded to one space.
func plainText(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = unmarked(strings.TrimSpace(line))
	}
	return oneLine(markdownMarks.Replace(strings.Join(lines, "\n")))
}

// unmarked is line without the heading or bullet marks it opens with.
func unmarked(line string) string {
	for _, mark := range lineMarks {
		rest := strings.TrimLeft(line, mark)
		if rest != line && (rest == "" || rest[0] == ' ') && (mark == "#" || len(line)-len(rest) == 1) {
			return strings.TrimSpace(rest)
		}
	}
	return line
}

// plainLine is text as one plain line ([plainText]) of at most limit runes
// ([clipAtWord]).
func plainLine(text string, limit int) string {
	return clipAtWord(plainText(text), limit)
}

// clipAtWord is line cut to at most limit runes, the ellipsis that marks the
// cut included: at a word where one ends past the middle of what is kept,
// with no trailing punctuation before the ellipsis.
func clipAtWord(line string, limit int) string {
	runes := []rune(line)
	if len(runes) <= limit {
		return line
	}
	cut := string(runes[:limit-1])
	if space := strings.LastIndexByte(cut, ' '); space > len(cut)/2 {
		cut = cut[:space]
	}
	return strings.TrimRight(cut, " ,.;:") + "…"
}
