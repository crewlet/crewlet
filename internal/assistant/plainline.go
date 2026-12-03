package assistant

import (
	"regexp"
	"strings"
	"sync"
)

// ONE PLAIN LINE (ADR-0186): a line the model writes under a plan step (a
// run's `said`, a revision's reason) is drawn as text, so Markdown's marks
// would show as written and a paragraph would crowd the step. Only marks
// that read as Markdown go: `2**10`, `APP__DB__HOST` and `__init__` stay.

// markdown are the marks a plain line drops, compiled at first use.
var markdown = sync.OnceValue(func() (m struct{ lead, link, strong, em, strongU, emU *regexp.Regexp }) {
	// A heading's, a bullet's or a numbered item's mark opening a line.
	m.lead = regexp.MustCompile(`^(?:#{1,6}|[-*+]|\d{1,3}[.)])\s+`)
	// A link, drawn as its text.
	m.link = regexp.MustCompile(`\[([^\]\n]+)\]\([^)\s]*\)`)
	// Emphasis by asterisks, opened where a word starts and closed where one
	// ends, so a product's or a pointer's asterisks stay.
	m.strong = regexp.MustCompile(`(^|[^\w*])\*\*([^\s*](?:[^*]*[^\s*])?)\*\*($|[^\w*])`)
	m.em = regexp.MustCompile(`(^|[^\w*])\*([^\s*](?:[^*]*[^\s*])?)\*($|[^\w*])`)
	// Emphasis by underscores only across words: one underscored word reads
	// as a name.
	m.strongU = regexp.MustCompile(`(^|[^\w_])__([^\s_][^_]*\s[^_]*[^\s_])__($|[^\w_])`)
	m.emU = regexp.MustCompile(`(^|[^\w_])_([^\s_][^_]*\s[^_]*[^\s_])_($|[^\w_])`)
	return m
})

// plainText is text with its Markdown marks dropped (a line's heading, bullet
// or number mark, a link's address, emphasis around words, code marks) and
// every run of whitespace, line breaks included, folded to one space.
func plainText(text string) string {
	m := markdown()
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
