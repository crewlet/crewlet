package executorkeep

// MuseMemoryIndex is Muse Code's `MEMORY.md` in a memory scope's directory:
// the brief its prompt asks the model to keep, linking to longer notes beside
// it, whose `- [name](note.md): hook` lines Muse 1.4.25 writes and reads back
// as written (measured: its tools' writes and its memory snapshot). Muse never
// rewrites it: a note deleted by hand keeps its line in the next snapshot
// (measured), so a carry-side delete must take the line. It splits, joins and
// refers as [ClaudeMemoryIndex] does, a line per note keyed by the note it
// names, under a name of its own so a reader tells Muse's files apart.
var MuseMemoryIndex Format = museMemoryIndex{}

type museMemoryIndex struct{ claudeMemoryIndex }

func (museMemoryIndex) Name() string { return "muse_memory_index" }
