package executorkeep

import (
	"os"
	"path/filepath"
	"testing"
)

// A MUSE NOTE'S DELETE TAKES ITS LINE FROM MEMORY.MD, WHICH MUSE NEVER DOES:
// the measured index (Muse 1.4.25's own write) splits into its note's line,
// keyed by the note, and joins back byte for byte; the note's delete leaves
// an index naming nothing that is gone, and a line naming another note stays.
// Two turns' new notes both land on the kept index.
//
// Mutation: answer no target from Refers, and the deleted note's line stays
// for Muse to inline in its next snapshot.
func TestAMuseNotesDeleteTakesItsIndexLine(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "muse", "1.4.25", "memory", "MEMORY.measured"))
	if err != nil {
		t.Fatal(err)
	}
	measured := string(raw)
	entries, err := MuseMemoryIndex.Split(measured)
	if err != nil || len(entries) != 1 || entries[0].Key != "deploys.md" {
		t.Fatalf("the measured index splits into %+v (%v), want one line keyed deploys.md", entries, err)
	}
	if got := MuseMemoryIndex.Join(entries); got != measured {
		t.Errorf("the measured index joins back as %q, want %q", got, measured)
	}
	index := measured + "\n- [owners](owners.md): who owns releases\n"
	m, err := Unlink(MuseMemoryIndex, "MEMORY.md", index, func(p string) bool { return p == "deploys.md" })
	if err != nil || shown(m) != "- [owners](owners.md): who owns releases\n" {
		t.Errorf("the index without deploys.md is %q (%v)", shown(m), err)
	}
	first, err := Merge(MuseMemoryIndex, ptr(index), ptr(index), ptr(index+"- [a](a.md): a\n"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := Merge(MuseMemoryIndex, first.Content, ptr(index), ptr(index+"- [b](b.md): b\n"))
	if err != nil {
		t.Fatal(err)
	}
	if want := index + "- [a](a.md): a\n- [b](b.md): b\n"; shown(second) != want {
		t.Errorf("two turns' notes merged into %q, want %q", shown(second), want)
	}
	if MuseMemoryIndex.Name() == ClaudeMemoryIndex.Name() {
		t.Error("Muse's index shares Claude Code's format name, so no reader tells their files apart")
	}
}
