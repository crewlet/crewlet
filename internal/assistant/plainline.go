package assistant

import (
	"regexp"
	"strings"
)

// ONE PLAIN LINE (ADR-0186): a line the model writes under a plan step (a
// run's `said`, a revision's reason) is drawn as text, so Markdown's marks
// would show as written and a paragraph would crowd the step. Only marks
// that read as Markdown go: `2**10`, `APP__DB__HOST` and `__init__` stay.

// markdownMarks are the patterns of the marks a plain line drops.
type markdownMarks struct{ lead, link, strong, em, strongU, emU *regexp.Regexp }

// marks compiles [markdownMarks] for one line. A line is written once per
// step's end or revision, so a package-level holder would cost every start
// of the binary (each push's hook among them) more than these calls do.
func marks() markdownMarks {
	return markdownMarks{
		// A heading's, a bullet's or a numbered item's mark opening a line.
		lead: regexp.MustCompile(`^(?:#{1,6}|[-*+]|\d{1,3}[.)])\s+`),
		// A link, drawn as its text.
		link: regexp.MustCompile(`\[([^\]\n]+)\]\([^)\s]*\)`),
		// Emphasis by asterisks, opened where a word starts and closed where
		// one ends, so a product's or a power's asterisks stay.
		strong: regexp.MustCompile(`(^|[^\w*])\*\*([^\s*](?:[^*]*[^\s*])?)\*\*($|[^\w*])`),
		em:     regexp.MustCompile(`(^|[^\w*])\*([^\s*](?:[^*]*[^\s*])?)\*($|[^\w*])`),
		// Emphasis by underscores only across words: one underscored word
		// reads as a name.
		strongU: regexp.MustCompile(`(^|[^\w_])__([^\s_][^_]*\s[^_]*[^\s_])__($|[^\w_])`),
		emU:     regexp.MustCompile(`(^|[^\w_])_([^\s_][^_]*\s[^_]*[^\s_])_($|[^\w_])`),
	}
}

// plainText is text with its Markdown marks dropped (a line's heading, bullet
// or number mark, a link's address, emphasis around words, code marks) and
// every run of whitespace, line breaks included, folded to one space.
func plainText(text string) string {
	m := marks()
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = m.lead.ReplaceAllString(strings.TrimSpace(line), "")
	}
	out := m.link.ReplaceAllString(strings.Join(lines, "\n"), "$1")
	// UNTIL NOTHING MOVES: two marks side by side share the space between
	// them, which one pass takes for the first.
	for range len(out) {
		was := out
		for _, re := range []*regexp.Regexp{m.strong, m.em, m.strongU, m.emU} {
			out = re.ReplaceAllString(out, "$1$2$3")
		}
		if out == was {
			break
		}
	}
	return oneLine(strings.ReplaceAll(out, "`", ""))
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
