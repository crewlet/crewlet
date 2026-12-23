package executorkeep

import (
	"errors"
	"testing"
)

// CLAUDE CODE'S MEMORY INDEX SPLITS INTO ONE ENTRY A MEMORY AND JOINS BACK AS
// IT WAS: each `- [Title](file.md)` line is keyed by the file it names, a hook
// a model wrapped rides with its line, the header before the first is the
// empty key, and Join(Split(c)) is c byte for byte. Mutation: key a line by
// its title, and two memories of one title collide; drop the continuation,
// and a wrapped hook is lost.
func TestClaudesMemoryIndexSplitsByTheFileEachLineNames(t *testing.T) {
	t.Parallel()
	const index = "# Memory\n\n- [Testing](feedback_testing.md) — run make check first\n" +
		"  and never skip a gate\n- [Release](./project_release.md) — Thursdays\n* [Link](https://example.com) x"
	entries, err := ClaudeMemoryIndex.Split(index)
	if err != nil {
		t.Fatalf("split: %v", err)
	}
	var keys []string
	for _, e := range entries {
		keys = append(keys, e.Key)
	}
	if want := []string{"", "feedback_testing.md", "project_release.md"}; !equalStrings(keys, want) {
		t.Errorf("the index splits into %q; want %q", keys, want)
	}
	if got := ClaudeMemoryIndex.Join(entries); got != index {
		t.Errorf("the index joins back as %q; want %q", got, index)
	}
	if target, ok := ClaudeMemoryIndex.Refers("MEMORY.md", entries[1]); !ok || target != "feedback_testing.md" {
		t.Errorf("the testing line refers to %q (%v); want the topic file beside the index", target, ok)
	}
	if _, ok := ClaudeMemoryIndex.Refers("MEMORY.md", entries[0]); ok {
		t.Error("the header refers to a file")
	}
	if _, err = Merge(ClaudeMemoryIndex, ptr("- [a](a.md)\n- [c](c.md)\n- [b](a.md)\n"), nil,
		ptr("- [a](a.md)\n")); !errors.Is(err, ErrUnsplit) {
		t.Errorf("an index naming one file twice merged by entry (%v); want ErrUnsplit", err)
	}
}

// A MEMORY'S DELETE TAKES ITS INDEX LINE, AND TWO TURNS' NEW MEMORIES BOTH
// LAND: the index rule unlinks the line of a topic file that went, and each
// turn's added line merges onto what the other kept, placed after the line it
// followed. Mutation: answer no target from Refers, and the deleted memory's
// line stays behind for the harness to load as a dangling pointer.
func TestAClaudeMemorysDeleteTakesItsIndexLine(t *testing.T) {
	t.Parallel()
	const index = "- [A](a.md) — a\n- [B](b.md) — b\n"
	m, err := Unlink(ClaudeMemoryIndex, "MEMORY.md", index, func(p string) bool { return p == "b.md" })
	if err != nil || shown(m) != "- [A](a.md) — a\n" {
		t.Errorf("the index without b.md is %q (%v)", shown(m), err)
	}
	// A title holding a pair of brackets is a title, never its neighbour's text.
	m, err = Unlink(ClaudeMemoryIndex, "MEMORY.md", "- [A](a.md) — a\n- [arr[0] fix](b.md) — b\n- [x] see [c](c.md)\n",
		func(p string) bool { return p == "a.md" || p == "c.md" })
	if err != nil || shown(m) != "- [arr[0] fix](b.md) — b\n- [x] see [c](c.md)\n" {
		t.Errorf("the index without a.md is %q (%v)", shown(m), err)
	}
	first, err := Merge(ClaudeMemoryIndex, ptr(index), ptr(index), ptr(index+"- [C](c.md) — c\n"))
	if err != nil {
		t.Fatalf("the first turn's merge: %v", err)
	}
	second, err := Merge(ClaudeMemoryIndex, first.Content, ptr(index), ptr("- [A](a.md) — a\n- [D](d.md) — d\n"+
		"- [B](b.md) — b\n"))
	if want := "- [A](a.md) — a\n- [D](d.md) — d\n- [B](b.md) — b\n- [C](c.md) — c\n"; err != nil ||
		shown(second) != want {
		t.Errorf("after both turns the index is %q (%v); want %q", shown(second), err, want)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
