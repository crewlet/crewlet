package executorkeep

// QwenMemoryIndex is Qwen Code's generated `MEMORY.md` at the top of a
// managed memory root: a `- [name](kind/note.md) — description` line per
// note, written by Qwen 0.28.4 from the notes' frontmatter only after an
// extraction writes one (measured). A note deleted by hand keeps its line
// until that regeneration, and the next session's catalogue still lists it
// (measured), so a carry-side delete must take the line. It splits, joins
// and refers as [ClaudeMemoryIndex] does, a line keyed by the note it names
// below the root, under a name of its own so a reader tells the two apart.
var QwenMemoryIndex Format = qwenMemoryIndex{}

type qwenMemoryIndex struct{ claudeMemoryIndex }

func (qwenMemoryIndex) Name() string { return "qwen_memory_index" }
