package executorkeep

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
)

// curatorWritten is a skill-curator.json as Qwen Code 0.35.1 writes one (measured): a skill it archived
// and one a run used since.
const curatorWritten = `{
  "version": 1,
  "skills": {
    "auto-skill-old": {
      "skillName": "auto-skill-old",
      "firstSeenAt": "2026-09-22T20:18:49.000Z",
      "lastActivityAt": "2026-09-22T20:18:49.000Z",
      "useCount": 1,
      "state": "archived",
      "pinned": false,
      "archivedAt": "2026-12-31T20:19:02.478Z"
    },
    "auto-skill-steps": {
      "skillName": "probe steps",
      "firstSeenAt": "2026-12-20T09:00:00.000Z",
      "lastActivityAt": "2026-12-30T09:00:00.000Z",
      "useCount": 4,
      "state": "active",
      "pinned": false,
      "lastUsedAt": "2026-12-30T09:00:00.000Z"
    }
  },
  "lastRunAt": "2026-12-31T20:19:02.478Z"
}`

// curatorOf is a curator's file of skills, each a record of its uses alone.
func curatorOf(t *testing.T, lastRun string, uses map[string]int) string {
	t.Helper()
	records := map[string]any{}
	for name, n := range uses {
		records[name] = map[string]any{"useCount": n}
	}
	raw, err := json.MarshalIndent(map[string]any{"version": 1, "skills": records, "lastRunAt": lastRun}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// A CURATOR'S RECORD OF A SKILL IS ONE ENTRY, and a file Qwen Code wrote joins back to the same bytes,
// one of no skill too: without the object of the records its curator would read none and stop.
//
// Mutations, each red: key every record as one; let Join leave the object out, or put it last.
func TestAQwenCuratorsRecordOfASkillIsOneEntry(t *testing.T) {
	t.Parallel()
	long := "auto-skill-" + strings.Repeat("a-long-name-", 8)
	for name, tc := range map[string]struct {
		content string
		keys    []string
	}{
		"as written":       {curatorWritten, []string{"version", "skills.auto-skill-old", "skills.auto-skill-steps", "lastRunAt"}},
		"no skill":         {"{\n  \"version\": 1,\n  \"skills\": {},\n  \"lastRunAt\": \"2026-12-31T20:19:02.478Z\"\n}", []string{"version", "lastRunAt"}},
		"the object alone": {"{\n  \"skills\": {}\n}", nil},
		"a name no key spells": {"{\n  \"version\": 1,\n  \"skills\": {\n    \"" + long + "\": {}\n  }\n}",
			[]string{"version", "skills.~" + FileDigest(long)[:settingsDigestLen]}},
	} {
		entries, err := QwenSkillCurator.Split(tc.content)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var keys []string
		for _, e := range entries {
			keys = append(keys, e.Key)
			if !ValidEntryKey(e.Key) {
				t.Errorf("%s: %q is no entry's key", name, e.Key)
			}
		}
		if !slices.Equal(keys, tc.keys) {
			t.Errorf("%s: the file splits into %q, want %q", name, keys, tc.keys)
		}
		if got := QwenSkillCurator.Join(entries); got != tc.content {
			t.Errorf("%s: the file joins back as\n%s\nwant\n%s", name, got, tc.content)
		}
	}
}

// TWO RUNS OF ONE SEAT KEEP EACH OTHER'S USES: the skills one used while the other worked stay used, so
// no curator archives one that a run needed yesterday, and a record a curator dropped stays gone.
//
// Mutation: register the file as a whole file, and the later run's stands alone.
func TestTwoRunsOfOneSeatKeepEachOthersSkillUses(t *testing.T) {
	t.Parallel()
	base := curatorOf(t, "a", map[string]int{"gone": 1, "mine": 1, "theirs": 1})
	stored := curatorOf(t, "b", map[string]int{"mine": 1, "new": 1, "theirs": 2})
	captured := curatorOf(t, "a", map[string]int{"gone": 1, "mine": 2, "theirs": 1})
	m, err := Merge(BuiltinFormats()[QwenSkillCurator.Name()], &stored, &base, &captured)
	if err != nil || m.Content == nil {
		t.Fatalf("the two merge into %v (%v)", m.Content, err)
	}
	var got struct {
		Version   int    `json:"version"`
		LastRunAt string `json:"lastRunAt"`
		Skills    map[string]struct {
			Uses int `json:"useCount"`
		} `json:"skills"`
	}
	if err = json.Unmarshal([]byte(*m.Content), &got); err != nil {
		t.Fatalf("the merged file does not read: %v\n%s", err, *m.Content)
	}
	uses := map[string]int{}
	for name, record := range got.Skills {
		uses[name] = record.Uses
	}
	if want := map[string]int{"mine": 2, "new": 1, "theirs": 2}; got.Version != 1 || got.LastRunAt != "b" || !maps.Equal(uses, want) {
		t.Errorf("the two merge into\n%s\nwant each run's own uses, %v, and the later look", *m.Content, want)
	}
}

// A FILE WITH NO OBJECT OF RECORDS IS NOT THE CURATOR'S, and merges whole rather than be made into one.
//
// Mutation: split one without the records, and it is given an empty object of them.
func TestAFileThatIsNoCuratorsMergesWhole(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{"no json": "{", "a list": "[]", "a word": `"skills"`, "no records": `{"version": 1}`,
		"records in a list": `{"version": 1, "skills": []}`, "two values": `{"version": 1, "skills": {}} {}`} {
		if entries, err := QwenSkillCurator.Split(content); err == nil {
			t.Errorf("%s: %q splits into %v", name, content, entries)
		}
	}
}
