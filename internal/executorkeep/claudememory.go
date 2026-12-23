package executorkeep

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

// ClaudeMemoryIndex is Claude Code's memory index (`MEMORY.md` in its memory
// directory): a line per memory, `- [Title](file.md) — hook`, naming the topic
// file that holds it, which the harness loads on demand. An entry is one such
// line, keyed by the file it names, with any lines up to the next as its own
// text (a hook a model wrapped); what comes before the first is the file's
// header, under the empty key. Refers resolves a line's file beside the index,
// so a topic file's delete takes its line and the index never names a file
// that is gone.
//
// A line naming a file twice, or a name past [ValidEntryKey], is a copy the
// format does not key ([ErrUnsplit]), which merges whole rather than lose
// a line two keys cannot tell apart.
var ClaudeMemoryIndex LinedIndex = claudeMemoryIndex{}

type claudeMemoryIndex struct{}

// claudeMemoryLine is an index line naming a file: a list item opening with a
// Markdown link whose target has no space. Its title holds brackets only in
// pairs, as Markdown's do, so a checkbox before a link is no title.
var claudeMemoryLine = regexp.MustCompile(`^\s*[-*+]\s+\[(?:[^\[\]\n]|\[[^\[\]\n]*\])*\]\(([^)\s]+)\)`)

func (claudeMemoryIndex) Name() string { return "claude_memory_index" }

func (claudeMemoryIndex) Split(content string) ([]Entry, error) {
	return splitMemoryIndex(content, claudeMemoryTarget)
}

// splitMemoryIndex is an index's entries, a line opening one where link finds
// the file it names, as its harness writes such a line.
func splitMemoryIndex(content string, link func(line string) (string, bool)) ([]Entry, error) {
	var out []Entry
	seen := map[string]bool{}
	for _, line := range strings.SplitAfter(content, "\n") {
		if line == "" {
			continue
		}
		target, ok := link(line)
		switch {
		case ok && seen[target]:
			return nil, fmt.Errorf("the index names %q twice", target)
		case ok && !ValidEntryKey(target):
			return nil, fmt.Errorf("the index names %q, which is no entry key", target)
		case ok:
			seen[target] = true
			out = append(out, Entry{Key: target, Text: line})
		case len(out) == 0:
			out = append(out, Entry{Text: line})
		default:
			out[len(out)-1].Text += line
		}
	}
	return out, nil
}

// Join is the entries one after another, each opening a line: an entry the
// merge placed after one the file ended on without a newline gets one.
func (claudeMemoryIndex) Join(entries []Entry) string {
	var b strings.Builder
	for i, e := range entries {
		b.WriteString(e.Text)
		if i < len(entries)-1 && !strings.HasSuffix(e.Text, "\n") {
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// LastLineMayBeOpen marks the format [LastLineOpen].
func (claudeMemoryIndex) LastLineMayBeOpen() {}

func (claudeMemoryIndex) Refers(index string, e Entry) (string, bool) {
	if e.Key == "" {
		return "", false
	}
	return path.Join(path.Dir(index), e.Key), true
}

// LackedLines is each line of other, a copy of the index that is index, that names a file
// stands reports and index has no line of, with the indented text it wraps onto, in
// other's order, one a file: what an agent is handed of a copy kept whole. All of it
// would bring back lines older than index's own.
func (claudeMemoryIndex) LackedLines(index, other string, stands func(file string) bool) string {
	has := map[string]bool{}
	for line := range strings.Lines(index) {
		if file, ok := claudeMemoryTarget(line); ok {
			has[file] = true
		}
	}
	var out strings.Builder
	lacked := false
	for line := range strings.Lines(other) {
		if file, names := claudeMemoryTarget(line); names {
			lacked = !has[file] && stands(file)
			has[file] = has[file] || lacked
		} else if strings.TrimLeft(line, " \t") == line {
			lacked = false
		}
		if lacked {
			out.WriteString(strings.TrimSuffix(line, "\n") + "\n")
		}
	}
	return out.String()
}

// claudeMemoryTarget is the file an index line names, relative to the index
// and clean, and false for a line naming none or one outside the directory.
func claudeMemoryTarget(line string) (string, bool) {
	m := claudeMemoryLine.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	return memoryTarget(m[1])
}

// memoryTarget is a link's target, clean, where it names a file beneath its
// index's directory.
func memoryTarget(link string) (string, bool) {
	target := path.Clean(strings.TrimPrefix(link, "./"))
	if strings.Contains(link, "://") || strings.HasPrefix(target, "/") || target == ".." ||
		strings.HasPrefix(target, "../") || target == "." {
		return "", false
	}
	return target, true
}
