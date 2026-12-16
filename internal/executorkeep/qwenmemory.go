package executorkeep

import (
	"regexp"
	"strings"
)

// QwenMemoryIndex is Qwen Code's generated `MEMORY.md` at the top of a
// managed memory root: a `- [name](kind/note.md) — description` line per
// note, written by Qwen 0.28.4 from the notes' frontmatter only after an
// extraction writes one (measured). A note deleted by hand keeps its line
// until that regeneration, and the next session's catalogue still lists it
// (measured), so a carry-side delete must take the line. It joins and refers
// as [ClaudeMemoryIndex] does, a line keyed by the note it names below the
// root, under a name of its own so a reader tells the two apart; it splits by
// Qwen's own grammar ([qwenMemoryTarget]).
var QwenMemoryIndex Format = qwenMemoryIndex{}

type qwenMemoryIndex struct{ claudeMemoryIndex }

func (qwenMemoryIndex) Name() string { return "qwen_memory_index" }

func (qwenMemoryIndex) Split(content string) ([]Entry, error) {
	return splitMemoryIndex(content, qwenMemoryTarget)
}

// qwenMemoryOpen and qwenMemoryClose are what stands either side of a line's
// name and target.
var (
	qwenMemoryOpen  = regexp.MustCompile(`^-\s+\[`)
	qwenMemoryClose = regexp.MustCompile(`^([^()\s]+)\)`)
)

// qwenMemoryTarget is the note an index line names, by the grammar Qwen Code
// writes and reads it by (0.28.4, packages/core/src/memory/index-budget.ts,
// parseIndexEntry): the name runs to the first `](`, which its writer never
// leaves inside one (indexer.ts, sanitizeIndexField), so a name holds any
// bracket; the target holds no space or parenthesis.
func qwenMemoryTarget(line string) (string, bool) {
	open := qwenMemoryOpen.FindString(line)
	name, rest, found := strings.Cut(line[len(open):], "](")
	link := qwenMemoryClose.FindStringSubmatch(rest)
	if open == "" || !found || name == "" || link == nil {
		return "", false
	}
	return memoryTarget(link[1])
}
