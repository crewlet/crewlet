package executorkeep

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// hermesLoads is what Hermes Agent 0.23.3 loads of a memory file: its pieces
// between delimiters, each stripped, the empty ones dropped and a repeated
// one kept once, first wins (tools/memory_tool_store.py:248,702-704 at v0.23.3,
// read), past a leading byte-order mark (utf-8-sig, :695).
func hermesLoads(raw string) []string {
	var out []string
	for _, piece := range strings.Split(strings.TrimPrefix(raw, "\uFEFF"), "\n§\n") {
		if e := hermesStrip(piece); e != "" && !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	return out
}

// hermesFixture is the measured memory file name under
// testdata/hermes/0.23.3/memory.
func hermesFixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "hermes", "0.23.3", "memory", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// HERMES AGENT'S MEMORY FILE SPLITS INTO ONE ENTRY A MEMORY AND JOINS BACK AS
// IT WAS: each piece Hermes loads is one keyed entry, a blank piece or a bare
// `§` a hand edit left rides with the entry before it (or opens the file
// under the empty key), and Join(Split(c)) is c byte for byte, the measured
// files (a hand-edited MEMORY.md with blank pieces, a one-entry USER.md)
// among them. A piece repeating another's text, which Hermes loads once, is
// a copy no merge keys by entry.
//
// Mutation: split on a bare `§`, or drop the blank pieces, and the joined
// file is not the file, or the keyed entries are not what Hermes loads.
func TestHermesMemorySplitsIntoTheEntriesHermesLoads(t *testing.T) {
	t.Parallel()
	for name, raw := range map[string]string{
		"measured, hand-edited": hermesFixture(t, "MEMORY.hand-edited.md"),
		"measured, one entry":   hermesFixture(t, "USER.md"),
		"tool-written":          "deploys on Thursday\n§\nthe user is a release manager\n§\nstaging is eu-west-1",
		"a bare § inside":       "a § in prose\n§\n§\n§\nnext",
		"empty":                 "",
		"a byte-order mark":     "\uFEFFfirst\n§\nsecond",
	} {
		entries, err := HermesMemoryEntries.Split(raw)
		if err != nil {
			t.Fatalf("%s: split: %v", name, err)
		}
		if got := HermesMemoryEntries.Join(entries); got != raw {
			t.Errorf("%s: joins back as %q, want %q", name, got, raw)
		}
		var keyed []string
		for _, e := range entries {
			if e.Key != "" {
				keyed = append(keyed, hermesStrip(strings.TrimPrefix(strings.Split(e.Text, "\n§\n")[0], "\uFEFF")))
			}
		}
		if want := hermesLoads(raw); !slices.Equal(keyed, want) {
			t.Errorf("%s: keys the entries %q, and Hermes loads %q", name, keyed, want)
		}
	}
	if _, err := Merge(HermesMemoryEntries, ptr("a\n§\nb\n§\na"), nil, ptr("a")); !errors.Is(err, ErrUnsplit) {
		t.Errorf("a file holding an entry twice merged by entry (%v); want ErrUnsplit", err)
	}
}

// A HERMES MEMORY'S DELETE TAKES ONE ENTRY AND LEAVES THE FILE WHOLE: what is
// left loads in Hermes as every other entry, in order, with no entry merged
// into its neighbour, from the measured hand-edited file too.
//
// Mutation: drop the delimiter with the entry's text, or keep it twice, and
// two entries load as one or the file changes shape around the gap.
func TestAHermesMemorysDeleteTakesOneEntry(t *testing.T) {
	t.Parallel()
	for name, raw := range map[string]string{
		"tool-written":          "alpha\n§\nbeta\n§\ngamma",
		"measured, hand-edited": hermesFixture(t, "MEMORY.hand-edited.md") + "\n§\nsecond fact",
	} {
		entries, err := HermesMemoryEntries.Split(raw)
		if err != nil {
			t.Fatalf("%s: split: %v", name, err)
		}
		loads := hermesLoads(raw)
		for i, e := range entries {
			if e.Key == "" {
				continue
			}
			m, ok, err := Without(HermesMemoryEntries, raw, e.Key)
			if err != nil || !ok {
				t.Fatalf("%s: without %s: %v %v", name, e.Key, ok, err)
			}
			gone := hermesStrip(strings.Split(strings.TrimPrefix(e.Text, "\uFEFF"), "\n§\n")[0])
			want := slices.DeleteFunc(slices.Clone(loads), func(s string) bool { return s == gone })
			if got := hermesLoads(shown(m)); !slices.Equal(got, want) {
				t.Errorf("%s: without entry %d the file %q loads %q, want %q", name, i, shown(m), got, want)
			}
		}
	}
}

// A HERMES MEMORY MERGES PER ENTRY: a turn's added entry lands on the kept
// copy, a person's delete during the turn sticks, and an entry the turn
// patched replaces the one it was. Mutation: merge the file whole, and the
// person's delete comes back or the turn's entry is lost.
func TestAHermesMemoryMergesPerEntry(t *testing.T) {
	t.Parallel()
	base := "alpha\n§\nbeta\n§\ngamma"
	stored := "alpha\n§\ngamma"                                // a person deleted beta during the turn
	captured := "alpha\n§\nbeta\n§\ngamma (patched)\n§\ndelta" // the turn patched gamma and added delta
	m, err := Merge(HermesMemoryEntries, ptr(stored), ptr(base), ptr(captured))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := hermesLoads(shown(m)), []string{"alpha", "gamma (patched)", "delta"}; !slices.Equal(got, want) {
		t.Errorf("the merged file %q loads %q, want %q", shown(m), got, want)
	}
}
