package yamledit

import (
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// text is a document's own text, and where what it holds stands in it.
type text struct {
	// src is the text less the byte order mark it may start with, which the parser counts nowhere,
	// and with an end to its last line. marked and open say where it came otherwise.
	src          string
	marked, open bool
	// lines is where each line starts, and nl what ends one.
	lines []int
	nl    string
}

const byteOrderMark = "\ufeff"

func newText(src []byte) text {
	t := text{lines: []int{0}, nl: "\n"}
	t.src, t.marked = strings.CutPrefix(string(src), byteOrderMark)
	if first := strings.IndexByte(t.src, '\n'); first > 0 && t.src[first-1] == '\r' {
		t.nl = "\r\n"
	}
	if t.open = t.src != "" && !strings.HasSuffix(t.src, "\n"); t.open {
		t.src += t.nl
	}
	for i := range len(t.src) {
		if t.src[i] == '\n' {
			t.lines = append(t.lines, i+1)
		}
	}
	return t
}

// countable is nil where the parser counts characters and lines as [text.at] does.
func (t *text) countable() error {
	switch {
	case !utf8.ValidString(t.src):
		return byHand("it isn't written in UTF-8")
	case strings.Contains(strings.ReplaceAll(t.src, "\r\n", ""), "\r"),
		strings.ContainsAny(t.src, "\u0085\u2028\u2029"):
		return byHand("it ends a line with something other than a line feed")
	}
	return nil
}

// at is where n starts.
func (t *text) at(n *yaml.Node) int {
	at := t.lines[n.Line-1]
	for range n.Column - 1 { // It counts characters.
		_, wide := utf8.DecodeRuneInString(t.src[at:])
		at += wide
	}
	return at
}

// lineStart is where the line that at is on starts.
func (t *text) lineStart(at int) int { return strings.LastIndexByte(t.src[:at], '\n') + 1 }

// lineEnd is where the line after it starts.
func (t *text) lineEnd(at int) int {
	if end := strings.IndexByte(t.src[at:], '\n'); end >= 0 {
		return at + end + 1
	}
	return len(t.src)
}

// rest is what stands on the line that at is on, from at on.
func (t *text) rest(at int) string { return strings.TrimRight(t.src[at:t.lineEnd(at)], "\r\n") }

// indent is how far the line that at is on is set in.
func (t *text) indent(at int) int {
	line := t.rest(t.lineStart(at))
	return len(line) - len(strings.TrimLeft(line, " "))
}

// blank is what stands between two things on one line.
const blank = " \t"

// comment is where the comment starts that is the next thing on the line from at on, -1 for none.
// After a value in quotes or brackets the parser takes a # for one with nothing between the two.
func (t *text) comment(at int) int {
	rest := t.rest(at)
	next := len(rest) - len(strings.TrimLeft(rest, blank))
	if !strings.HasPrefix(rest[next:], "#") {
		return -1
	}
	return at + next
}

// end is where the text of n ends. A value nobody wrote ends where it starts, at its colon.
func (t *text) end(n *yaml.Node) int {
	at := t.at(n)
	switch {
	case n.Kind == yaml.ScalarNode:
		return t.scalarEnd(n, at)
	case flows(n):
		return t.flowEnd(n, at)
	}
	return t.end(n.Content[len(n.Content)-1])
}

// flows reports whether n is a mapping or a list in brackets.
func flows(n *yaml.Node) bool { return n.Style&yaml.FlowStyle != 0 }

// scalarEnd is where the scalar n, which starts at at, ends.
func (t *text) scalarEnd(n *yaml.Node, at int) int {
	switch {
	case n.Style&yaml.DoubleQuotedStyle != 0:
		for at++; at < len(t.src) && t.src[at] != '"'; at++ {
			if t.src[at] == '\\' {
				at++
			}
		}
		return min(at+1, len(t.src))
	case n.Style&yaml.SingleQuotedStyle != 0:
		for at++; at < len(t.src) && (t.src[at] != '\'' || strings.HasPrefix(t.src[at:], "''")); at++ {
			if t.src[at] == '\'' {
				at++ // Two of them are one that stands in the text.
			}
		}
		return min(at+1, len(t.src))
	case n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0:
		return t.blockEnd(at)
	}
	// A plain one is its own words, over however many lines they were folded from.
	for word := range strings.FieldsSeq(n.Value) {
		at += len(t.src[at:]) - len(strings.TrimLeft(t.src[at:], " \t\r\n"))
		at = min(at+len(word), len(t.src))
	}
	return at
}

// blockEnd is where the last line ends that says something of the text written under its key after
// `|` or `>`, which stands at at.
func (t *text) blockEnd(at int) int {
	end, deep := at+len(t.rest(at)), 0
	for next := t.lineEnd(at); next < len(t.src); next = t.lineEnd(next) {
		line, indent := t.rest(next), t.indent(next)
		switch {
		case strings.Trim(line, " ") == "":
			continue
		case deep == 0 && indent > t.indent(at):
			deep = indent
		case deep == 0, indent < deep:
			return end
		}
		end = next + len(line)
	}
	return end
}

// flowEnd is where a mapping or a list in brackets, n, which starts at at, ends.
func (t *text) flowEnd(n *yaml.Node, at int) int {
	last := at + 1
	if len(n.Content) > 0 {
		last = t.end(n.Content[len(n.Content)-1])
	}
	if at < len(t.src) && t.src[at] != '{' && t.src[at] != '[' {
		return last // The one entry of `[a: b]`, which has no brackets of its own.
	}
	return min(t.closing(last)+1, len(t.src))
}

// closing is where the bracket stands that ends what holds the value that ends at at.
func (t *text) closing(at int) int {
	for at < len(t.src) {
		switch t.src[at] {
		case ' ', '\t', '\r', '\n', ',':
			at++
		case '#':
			at = t.lineEnd(at)
		default:
			return at
		}
	}
	return at
}

// span is where an entry of a mapping stands, from its key to the end of its value, or an item of a
// list.
type span struct{ start, end int }

// spans is where each entry or item of n stands.
func (t *text) spans(n *yaml.Node) []span {
	var out []span
	if n.Kind == yaml.SequenceNode {
		for _, item := range n.Content {
			out = append(out, span{t.at(item), t.end(item)})
		}
		return out
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, value := n.Content[i], n.Content[i+1]
		out = append(out, span{t.at(key), max(t.end(key), t.end(value))})
	}
	return out
}
