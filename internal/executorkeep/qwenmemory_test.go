package executorkeep

import (
	"os"
	"path/filepath"
	"testing"
)

// A QWEN NOTE'S DELETE TAKES ITS LINE FROM THE GENERATED MEMORY.MD, WHICH
// QWEN DOES ONLY AT ITS NEXT EXTRACTION WRITE: the measured index (Qwen
// 0.28.4's own regeneration) splits into its note's line, keyed by the note
// under its kind's directory, and joins back byte for byte with no final
// newline; the note's delete leaves an index naming nothing that is gone,
// and a line naming another note stays. Two turns' new notes both land.
//
// Mutation: answer no target from Refers, and the deleted note's line stays
// in the catalogue Qwen sends with every request; end a name at its first
// bracket, and that note's line is taken as its neighbour's text.
func TestAQwenNotesDeleteTakesItsIndexLine(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "qwen", "0.28.4", "memory", "MEMORY.measured"))
	if err != nil {
		t.Fatal(err)
	}
	measured := string(raw)
	entries, err := QwenMemoryIndex.Split(measured)
	if err != nil || len(entries) != 1 || entries[0].Key != "project/release-owner.md" {
		t.Fatalf("the measured index splits into %+v (%v), want one line keyed project/release-owner.md", entries, err)
	}
	if got := QwenMemoryIndex.Join(entries); got != measured {
		t.Errorf("the measured index joins back as %q, want %q", got, measured)
	}
	if _, err := os.Stat(filepath.Join("testdata", "qwen", "0.28.4", "memory", entries[0].Key)); err != nil {
		t.Errorf("the measured line's note is not where Refers puts it: %v", err)
	}
	index := measured + "\n- [role](user/role.md) — the user is a release manager"
	m, err := Unlink(QwenMemoryIndex, "MEMORY.md", index, func(p string) bool { return p == "project/release-owner.md" })
	if err != nil || shown(m) != "- [role](user/role.md) — the user is a release manager" {
		t.Errorf("the index without project/release-owner.md is %q (%v)", shown(m), err)
	}
	first, err := Merge(QwenMemoryIndex, ptr(index), ptr(index), ptr(index+"\n- [a](project/a.md) — a"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := Merge(QwenMemoryIndex, first.Content, ptr(index), ptr(index+"\n- [b](feedback/b.md) — b"))
	if err != nil {
		t.Fatal(err)
	}
	if want := index + "\n- [a](project/a.md) — a\n- [b](feedback/b.md) — b"; shown(second) != want {
		t.Errorf("two turns' notes merged into %q, want %q", shown(second), want)
	}
	// A NAME HOLDS ANY BRACKET, as Qwen writes it from the note's own words.
	for _, name := range []string{"plan] b", "a [draft", "[x] done", "arr[0] (old)"} {
		line := "- [" + name + "](project/n.md) — odd\n"
		around := "- [a](project/a.md) — a\n" + line + "- [b](user/b.md) — b"
		m, err := Unlink(QwenMemoryIndex, "MEMORY.md", around, func(p string) bool { return p == "project/n.md" })
		if err != nil || shown(m) != "- [a](project/a.md) — a\n- [b](user/b.md) — b" {
			t.Errorf("the index without the note named %q is %q (%v)", name, shown(m), err)
		}
		m, err = Unlink(QwenMemoryIndex, "MEMORY.md", around, func(p string) bool { return p == "project/a.md" })
		if err != nil || shown(m) != line+"- [b](user/b.md) — b" {
			t.Errorf("the index without the note before the one named %q is %q (%v)", name, shown(m), err)
		}
	}
	if QwenMemoryIndex.Name() == ClaudeMemoryIndex.Name() {
		t.Error("Qwen's index shares Claude Code's format name, so no reader tells their files apart")
	}
}
