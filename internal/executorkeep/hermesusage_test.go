package executorkeep

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// hermesUsageWritten is a .usage.json as Hermes 0.23.3 writes one: Python's
// json.dumps(data, indent=2, sort_keys=True, ensure_ascii=False), its output
// copied here, a record holding text past ASCII, an escaped quote and a
// newline, and an empty record on one line.
const hermesUsageWritten = "{\n  \"apple-notes\": {\n    \"created_by\": null,\n    \"description\": " +
	"\"Notizen für Äpfel, \\\"quoted\\\"\\nline\",\n    \"use_count\": 0\n  },\n  \"deploy-notes\": {\n    " +
	"\"archived_at\": null,\n    \"created_at\": \"2026-12-01T09:00:00+00:00\",\n    \"created_by\": \"agent\",\n    " +
	"\"last_used_at\": \"2026-12-17T10:00:00+00:00\",\n    \"pinned\": false,\n    \"state\": \"active\",\n    " +
	"\"use_count\": 4\n  },\n  \"zed\": {}\n}"

// hermesUsageOf is a usage file of records, in Hermes's layout, each record
// a use count alone.
func hermesUsageOf(t *testing.T, records map[string]int) string {
	t.Helper()
	var entries []Entry
	for _, name := range slices.Sorted(maps.Keys(records)) {
		entries = append(entries, Entry{Key: name, Text: "  \"" + name + "\": {\n    \"use_count\": " +
			strconv.Itoa(records[name]) + "\n  }"})
	}
	return HermesSkillUsage.Join(entries)
}

// A HERMES SKILL RECORD IS ONE ENTRY: the file Hermes writes splits into a
// member per skill, keyed by the skill's name, and joins back to the same
// bytes; an empty record set is `{}`, as json.dumps writes it.
//
// Mutation: key a member by anything but its name, or leave a separator in
// an entry, and a case goes red.
func TestAHermesSkillRecordIsOneEntry(t *testing.T) {
	t.Parallel()
	entries, err := HermesSkillUsage.Split(hermesUsageWritten)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, e := range entries {
		keys = append(keys, e.Key)
		if strings.HasSuffix(e.Text, ",") {
			t.Errorf("entry %s keeps its separator: %q", e.Key, e.Text)
		}
	}
	if want := []string{"apple-notes", "deploy-notes", "zed"}; !slices.Equal(keys, want) {
		t.Errorf("the file splits into %q, want %q", keys, want)
	}
	if got := HermesSkillUsage.Join(entries); got != hermesUsageWritten {
		t.Errorf("the file joins back as\n%s\nwant\n%s", got, hermesUsageWritten)
	}
	if entries, err := HermesSkillUsage.Split("{}"); err != nil || len(entries) != 0 ||
		HermesSkillUsage.Join(entries) != "{}" {
		t.Errorf("{} splits into %v (%v) and joins as %q", entries, err, HermesSkillUsage.Join(entries))
	}
}

// TWO RUNS OF ONE SEAT KEEP EACH OTHER'S SKILL RECORDS: what one run landed
// while the other worked (a skill it made, a use it counted) stays beside
// the other's own, and a skill a person removed meanwhile stays gone. The
// case is of different skills: of one skill's record, the later merge wins
// whole. Every
// merged file is one JSON object Hermes can read: Hermes reads a file it
// cannot parse as no records at all, which would hand every skill back to
// nobody.
//
// Mutation: register the file as a whole file, or join entries without
// writing the separators, and a case goes red.
func TestTwoRunsOfOneSeatKeepEachOthersSkillRecords(t *testing.T) {
	t.Parallel()
	base := hermesUsageOf(t, map[string]int{"apple": 1, "beta": 1, "gamma": 1})
	// Meanwhile the other run made "alpha" and counted a use of beta, and a
	// person removed gamma.
	stored := hermesUsageOf(t, map[string]int{"alpha": 1, "apple": 1, "beta": 2})
	// This run made "zulu" and counted a use of apple.
	captured := hermesUsageOf(t, map[string]int{"apple": 2, "beta": 1, "gamma": 1, "zulu": 1})
	m, err := Merge(BuiltinFormats()[HermesSkillUsage.Name()], &stored, &base, &captured)
	if err != nil {
		t.Fatal(err)
	}
	if m.Content == nil {
		t.Fatal("the merge removed the file")
	}
	var got map[string]struct {
		Uses json.Number `json:"use_count"`
	}
	if err := json.Unmarshal([]byte(*m.Content), &got); err != nil {
		t.Fatalf("the merged file is no JSON object Hermes reads: %v\n%s", err, *m.Content)
	}
	want := map[string]string{"alpha": "1", "apple": "2", "beta": "2", "zulu": "1"}
	if len(got) != len(want) {
		t.Errorf("the merged file holds %d records, want %v:\n%s", len(got), want, *m.Content)
	}
	for name, uses := range want {
		if got[name].Uses.String() != uses {
			t.Errorf("%s's record merged to use_count %q, want %q:\n%s", name, got[name].Uses, uses, *m.Content)
		}
	}
}

// A USAGE FILE NOT IN HERMES'S OWN LAYOUT IS NOT KEYED, so it merges whole
// rather than be rebuilt into something other than it was: compact JSON, a
// trailing newline, a repeated name, an array, a line before the first member,
// a nested line at a member's indent, or a skill's name no entry key spells.
//
// Mutation: accept any JSON object's members, or drop the member-count or the
// key check, and a case goes red.
func TestAUsageFileNotInHermessLayoutIsNotKeyed(t *testing.T) {
	t.Parallel()
	for name, raw := range map[string]string{
		"compact":          `{"a":{}}`,
		"trailing newline": "{\n  \"a\": {}\n}\n",
		"repeated name":    "{\n  \"a\": 1,\n  \"a\": 2\n}",
		"array":            "[\n  1\n]",
		"no separator":     "{\n  \"a\": 1\n  \"b\": 2\n}",
		"four spaces":      "{\n    \"a\": 1\n}",
		"not json":         "{\n  \"a\": \n}",
		"nested at indent": "{\n  \"a\": [1,\n  \"b\"],\n  \"c\": 2\n}",
		"spaced name":      "{\n  \"two words\": {}\n}",
	} {
		if entries, err := HermesSkillUsage.Split(raw); err == nil {
			t.Errorf("%s: %q split into %v", name, raw, entries)
		}
	}
}
