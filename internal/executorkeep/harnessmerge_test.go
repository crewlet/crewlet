package executorkeep

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// lineIndex is a format of one entry per line, keyed by the path the line
// names: an index of files, as a harness's memory index is.
type lineIndex struct{}

func (lineIndex) Name() string { return "line_index" }

func (lineIndex) Split(content string) ([]Entry, error) {
	var out []Entry
	for line := range strings.SplitSeq(content, "\n") {
		if line == "" {
			continue
		}
		path, _, _ := strings.Cut(strings.TrimPrefix(line, "- "), " ")
		out = append(out, Entry{Key: path, Text: line})
	}
	return out, nil
}

func (lineIndex) Join(entries []Entry) string {
	lines := make([]string, len(entries))
	for i, e := range entries {
		lines[i] = e.Text
	}
	return strings.Join(lines, "\n") + "\n"
}

func (lineIndex) Refers(_ string, e Entry) (string, bool) { return e.Key, true }

// ptr is a copy that exists.
func ptr(s string) *string { return &s }

// shown is a merged file's content, "<none>" for one that goes.
func shown(m Merged) string {
	if m.Content == nil {
		return "<none>"
	}
	return *m.Content
}

// A DELETE BETWEEN A TURN'S RESTORE AND ITS CAPTURE STICKS, UNLESS THE TURN
// WROTE WHAT WAS DELETED: a person who deleted an entry (or a whole file) while
// the turn ran is not undone by the turn merely still holding its copy, and a
// turn that added or changed it brings it back, since that is the turn's own
// write landing after the delete. Mutation: write every captured entry rather
// than those the turn changed from base, and the delete is undone; skip what
// stored lacks, and the rewrite is lost.
func TestADeleteDuringTheTurnSticksUnlessTheTurnRewroteIt(t *testing.T) {
	t.Parallel()
	const base = "- a.md about a\n- b.md about b\n"
	for _, c := range []struct {
		name                   string
		f                      Format
		stored, base, captured *string
		want                   string
		changed                bool
		wrote                  []string
	}{
		{"an entry deleted, the turn not touching it", lineIndex{}, ptr("- a.md about a\n"), ptr(base),
			ptr(base), "- a.md about a\n", false, nil},
		{"an entry deleted, the turn rewriting it", lineIndex{}, ptr("- a.md about a\n"), ptr(base),
			ptr("- a.md about a\n- b.md about b, and more\n"), "- a.md about a\n- b.md about b, and more\n",
			true, []string{"b.md"}},
		{"an entry deleted, the turn removing another", lineIndex{}, ptr("- a.md about a\n"), ptr(base),
			ptr("- b.md about b\n"), "<none>", true, nil},
		{"a whole file deleted, the turn not touching it", WholeFile, nil, ptr("x"), ptr("x"), "<none>", false, nil},
		{"a whole file deleted, the turn rewriting it", WholeFile, nil, ptr("x"), ptr("y"), "y", true,
			[]string{""}},
		{"a file the turn made, deleted by nobody", WholeFile, nil, nil, ptr("new"), "new", true, []string{""}},
		{"a file the turn deleted, rewritten by a person meanwhile", WholeFile, ptr("theirs"), ptr("x"), nil,
			"<none>", true, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m, err := Merge(c.f, c.stored, c.base, c.captured)
			if err != nil {
				t.Fatalf("merge: %v", err)
			}
			if shown(m) != c.want || m.Changed != c.changed {
				t.Errorf("merged %q (changed %v); want %q (changed %v)", shown(m), m.Changed, c.want, c.changed)
			}
			var wrote []string
			for _, e := range m.Entries {
				if e.Wrote {
					wrote = append(wrote, e.Key)
				}
			}
			if !slices.Equal(wrote, c.wrote) {
				t.Errorf("the turn wrote %q; want %q", wrote, c.wrote)
			}
		})
	}
}

// TWO TURNS' CHANGES TO ONE FILE BOTH LAND: each merges its own diff onto what
// the other kept, so a run that added one entry and a run that added another
// leave both, each new entry placed after the one its own copy held before it
// and past those the other added there. Mutation: write captured whole, and
// the first run's entry is lost; place a new entry right after its anchor, and
// it lands ahead of the other's.
func TestEachTurnsDiffMergesOntoWhatTheOtherKept(t *testing.T) {
	t.Parallel()
	base := ptr("- a.md about a\n- z.md about z\n")
	first, err := Merge(lineIndex{}, base, base, ptr("- a.md about a\n- b.md about b\n- z.md about z\n"))
	if err != nil {
		t.Fatalf("the first run's merge: %v", err)
	}
	second, err := Merge(lineIndex{}, first.Content, base, ptr("- a.md about a\n- z.md about z\n- y.md about y\n"))
	if err != nil {
		t.Fatalf("the second run's merge: %v", err)
	}
	if want := "- a.md about a\n- b.md about b\n- z.md about z\n- y.md about y\n"; shown(second) != want {
		t.Errorf("after both runs the index is %q; want %q", shown(second), want)
	}
	// AN ENTRY THE TURN ADDED WHERE ANOTHER WRITE ADDED ONE lands after it.
	third, err := Merge(lineIndex{}, first.Content, base, ptr("- a.md about a\n- c.md about c\n- z.md about z\n"))
	if err != nil {
		t.Fatalf("the third run's merge: %v", err)
	}
	if want := "- a.md about a\n- b.md about b\n- c.md about c\n- z.md about z\n"; shown(third) != want {
		t.Errorf("an entry added beside another write's is placed %q; want %q", shown(third), want)
	}
}

// AN INDEX LOSES THE ENTRY OF A FILE THAT WENT, AND GOES WHEN EMPTIED: what
// the change removed or left out, no index entry still names, and a format
// naming no file is no index, so no change reads its files to unlink. Mutation:
// keep an entry whose target is gone, and it stays.
func TestAnIndexLosesTheEntriesOfFilesThatWent(t *testing.T) {
	t.Parallel()
	index := "- a.md about a\n- b.md about b\n"
	m, err := Unlink(lineIndex{}, "MEMORY.md", index, func(p string) bool { return p == "b.md" })
	if err != nil {
		t.Fatalf("unlink: %v", err)
	}
	if shown(m) != "- a.md about a\n" || !m.Changed {
		t.Errorf("the index without b.md is %q (changed %v)", shown(m), m.Changed)
	}
	m, err = Unlink(lineIndex{}, "MEMORY.md", index, func(string) bool { return true })
	if err != nil {
		t.Fatalf("unlink all: %v", err)
	}
	if m.Content != nil || !m.Changed {
		t.Errorf("an index naming only gone files is %q (changed %v); want it gone", shown(m), m.Changed)
	}
	for _, f := range BuiltinFormats() {
		if _, refers := f.(Index); refers != slices.Contains([]Format{ClaudeMemoryIndex, MuseMemoryIndex,
			QwenMemoryIndex}, f) {
			t.Errorf("format %s is an index %v; only a format naming its set's files is one", f.Name(), refers)
		}
	}
}

// A PERSON'S DELETE OF ONE ENTRY TAKES IT ALONE, and one the file does not
// hold says so. Mutation: answer found for a missing key, and a delete of
// nothing reads as done.
func TestAnEntryIsDeletedAlone(t *testing.T) {
	t.Parallel()
	m, found, err := Without(lineIndex{}, "- a.md about a\n- b.md about b\n", "a.md")
	if err != nil || !found || shown(m) != "- b.md about b\n" {
		t.Errorf("without a.md: %q, found %v, %v", shown(m), found, err)
	}
	if _, found, err = Without(lineIndex{}, "- a.md about a\n", "c.md"); err != nil || found {
		t.Errorf("without a key the file lacks: found %v, %v", found, err)
	}
}

// dupes splits every copy into two entries of one key.
type dupes struct{ lineIndex }

func (dupes) Split(string) ([]Entry, error) { return []Entry{{Key: "k"}, {Key: "k"}}, nil }

// broken refuses every copy.
type broken struct{ lineIndex }

func (broken) Split(string) ([]Entry, error) { return nil, fmt.Errorf("not a list") }

// A COPY ITS FORMAT CANNOT KEY IS REFUSED ErrUnsplit, so the caller merges it
// whole instead of losing entries two keys cannot tell apart. Mutation: drop
// the duplicate-key check, and two entries merge into one.
func TestACopyItsFormatCannotKeyIsUnsplit(t *testing.T) {
	t.Parallel()
	for _, f := range []Format{dupes{}, broken{}} {
		if _, err := Merge(f, ptr("x"), ptr("x"), ptr("y")); !errors.Is(err, ErrUnsplit) {
			t.Errorf("%T: merge answered %v; want ErrUnsplit", f, err)
		}
	}
}

// A FILE'S EXECUTABLE BIT MERGES AS AN ENTRY DOES: the turn's where it changed
// the bit, was given no such file or none is kept now; what is kept otherwise.
// Mutations, each red: always take the turn's; always keep the stored; compare
// the turn's to the stored rather than to its base.
func TestAnExecutableBitMergesAsAnEntryDoes(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	was := func(executable bool) *FileBase { return &FileBase{Executable: executable} }
	for name, tc := range map[string]struct {
		stored   *bool
		base     *FileBase
		captured bool
		want     bool
	}{
		"a new script":                         {nil, nil, true, true},
		"a new plain file":                     {nil, nil, false, false},
		"two runs wrote one path":              {&no, nil, true, true},
		"the turn set it":                      {&no, was(false), true, true},
		"the turn cleared it":                  {&yes, was(true), false, false},
		"another run set it meanwhile":         {&yes, was(false), false, true},
		"another run cleared it meanwhile":     {&no, was(true), true, false},
		"deleted meanwhile and written anew":   {nil, was(true), true, true},
		"left as given and kept as it was so":  {&yes, was(true), true, true},
		"deleted, given without and left so":   {nil, was(false), false, false},
		"both set it from a file without":      {&yes, was(false), true, true},
		"both cleared it from a file that had": {&no, was(true), false, false},
	} {
		if got := MergeExecutable(tc.stored, tc.base, tc.captured); got != tc.want {
			t.Errorf("%s: kept executable %v, want %v", name, got, tc.want)
		}
	}
	if b := (FileBase{Digest: FileDigest("x"), Executable: true}); !b.Whole().Executable {
		t.Error("a base keyed whole lost its executable bit")
	}
}

// A BASE NAMED BY DIGESTS ALONE MERGES AS ITS BYTES WOULD, AND A PERSON'S
// DELETE MADE DURING THE TURN STICKS WHERE THE STORED COPY NO LONGER HOLDS
// WHAT THE BASE NAMES: an entry (or a whole file) the base's digests name and
// the turn left as given stays gone; one the turn changed comes back. The
// base never carries its bytes, which the stored copy held or a person
// deleted. Mutation: treat an entry the base names as one the turn added, and
// the delete is undone; compare digests to texts, and every entry is written.
func TestADeleteSticksAgainstABaseNamedByDigests(t *testing.T) {
	t.Parallel()
	index := "- a.md about a\n- b.md about b\n"
	base := BaseOf(lineIndex{}, index)
	if base.Unsplit || len(base.Entries) != 2 || base.Digest != FileDigest(index) || !base.Within() {
		t.Fatalf("the index's base is %+v; want two entries and the file's digest", base)
	}
	for _, c := range []struct {
		name             string
		f                Format
		stored, captured *string
		base             FileBase
		want             string
		changed          bool
	}{
		{"an entry deleted, the turn leaving it as given", lineIndex{}, ptr("- a.md about a\n"), ptr(index), base,
			"- a.md about a\n", false},
		{"an entry deleted, the turn changing it", lineIndex{}, ptr("- a.md about a\n"),
			ptr("- a.md about a\n- b.md about b, again\n"), base, "- a.md about a\n- b.md about b, again\n", true},
		{"a whole file deleted, the turn leaving it as given", WholeFile, nil, ptr("x"), BaseOf(WholeFile, "x"),
			"<none>", false},
		{"a whole file deleted, the turn changing it", WholeFile, nil, ptr("y"), BaseOf(WholeFile, "x"), "y", true},
		{"an unsplit base merged whole", WholeFile, nil, ptr("x"), BaseOf(dupes{}, "x").Whole(), "<none>", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m, err := MergeOn(c.f, c.stored, &c.base, c.captured)
			if err != nil {
				t.Fatalf("merge: %v", err)
			}
			if shown(m) != c.want || m.Changed != c.changed {
				t.Errorf("merged %q (changed %v); want %q (changed %v)", shown(m), m.Changed, c.want, c.changed)
			}
		})
	}
	if _, err := MergeOn(lineIndex{}, ptr(index), &FileBase{Digest: base.Digest, Unsplit: true},
		ptr(index)); !errors.Is(err, ErrUnsplit) {
		t.Errorf("a base its format could not key merged by entry (%v); want ErrUnsplit", err)
	}
}
