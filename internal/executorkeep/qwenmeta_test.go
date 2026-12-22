package executorkeep

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// qwenMeta is a metadata file of members in Qwen's layout,
// JSON.stringify(value, null, 2) and a newline: name, value, name, value.
func qwenMeta(t *testing.T, members ...any) string {
	t.Helper()
	var entries []Entry
	for i := 0; i < len(members); i += 2 {
		v, err := json.MarshalIndent(members[i+1], "  ", "  ")
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, Entry{Key: members[i].(string), Text: `  "` + members[i].(string) + `": ` + string(v)})
	}
	return QwenMemoryMeta.Join(entries)
}

// qwenMerged is the merge of the turn's captured onto stored against base in
// [QwenMemoryMeta], as one object.
func qwenMerged(t *testing.T, stored, base, captured string) map[string]any {
	t.Helper()
	m, err := Merge(QwenMemoryMeta, ptr(stored), ptr(base), ptr(captured))
	if err != nil || m.Content == nil {
		t.Fatalf("merge = %q, %v", shown(m), err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(*m.Content), &out); err != nil {
		t.Fatalf("the merged file is no object: %v\n%s", err, *m.Content)
	}
	if again, err := QwenMemoryMeta.Split(*m.Content); err != nil || QwenMemoryMeta.Join(again) != *m.Content {
		t.Errorf("the merged file is not in Qwen's layout (%v):\n%s", err, *m.Content)
	}
	return out
}

// A QWEN METADATA FILE IS ONE ENTRY PER MEMBER: the file as Qwen writes it,
// a nested object and array among its members, splits by member name and joins
// back to the same bytes; `{}` and its newline is no member; a copy in another
// layout (compact, no newline, a member's line indented as a nested one's) is
// not keyed, and merges whole ([ErrUnsplit]).
//
// Mutation: drop the newline from Join, or split a nested member's lines off,
// and a case goes red.
func TestAQwenMetadataFileIsOneEntryPerMember(t *testing.T) {
	t.Parallel()
	written := "{\n  \"version\": 1,\n  \"lastDreamAt\": \"2026-12-20T09:00:00.000Z\",\n  \"lastCapacityDream\": {\n" +
		"    \"fingerprint\": \"f\",\n    \"pending\": {\n      \"startedAt\": \"2026-12-21T09:00:00.000Z\",\n" +
		"      \"inputHashes\": [\n        \"h\"\n      ]\n    }\n  },\n  \"recentSessionIdsSinceDream\": []\n}\n"
	entries, err := QwenMemoryMeta.Split(written)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, e := range entries {
		keys = append(keys, e.Key)
	}
	if strings.Join(keys, " ") != "version lastDreamAt lastCapacityDream recentSessionIdsSinceDream" {
		t.Errorf("the file splits into %q", keys)
	}
	if got := QwenMemoryMeta.Join(entries); got != written {
		t.Errorf("the file joins back as\n%s\nwant\n%s", got, written)
	}
	if entries, err := QwenMemoryMeta.Split("{}\n"); err != nil || len(entries) != 0 || QwenMemoryMeta.Join(nil) != "{}\n" {
		t.Errorf("an empty object splits into %v, %v", entries, err)
	}
	for _, other := range []string{`{"version":1}`, strings.TrimSuffix(written, "\n"), "[]\n",
		"{\n    \"version\": 1\n}\n", "{\n  \"a b\": 1\n}\n"} {
		if _, err := QwenMemoryMeta.Split(other); err == nil {
			t.Errorf("%q splits, though Qwen does not write it so", other)
		}
		if _, err := Merge(QwenMemoryMeta, ptr(written), ptr(written), ptr(other)); !errors.Is(err, ErrUnsplit) {
			t.Errorf("a turn's %q merges as %v, want ErrUnsplit, the whole file", other, err)
		}
	}
}

// TWO BOXES' TAKES OF ONE meta.json KEEP EACH ONE'S NEWER FACTS: a member one
// side changed is that side's; where both changed a group, the group goes whole
// to the side whose own time is later, whichever side's updatedAt is: the dream
// to the box that dreamt, the extraction to the later one, the capacity dream
// to the later completed, else started, else (a fingerprint alone) dreamt;
// updatedAt is the later, and a member of no group the later updatedAt's side's.
//
// Mutations, each red: merge whole (the later take's file); decide a group by
// updatedAt; decide a group member by member; keep the earlier updatedAt; time
// a pending capacity batch, or a fingerprint alone, by nothing;
// time a side holding no capacity dream by its lastDreamAt.
func TestTwoTakesOfQwensMetaKeepEachOnesNewerFacts(t *testing.T) {
	t.Parallel()
	base := qwenMeta(t, "version", 1, "updatedAt", "2026-12-20T08:00:00.000Z",
		"lastDreamAt", "2026-12-19T08:00:00.000Z", "lastDreamSessionId", "s0", "recentSessionIdsSinceDream", []string{"s0"},
		"lastExtractionAt", "2026-12-20T08:00:00.000Z", "lastExtractionSessionId", "s0",
		"legacyMemoryImport", "none")
	// The kept copy: a box that dreamt, then extracted, its updatedAt earlier.
	stored := qwenMeta(t, "version", 1, "updatedAt", "2026-12-21T09:05:00.000Z",
		"lastDreamAt", "2026-12-21T09:00:00.000Z", "lastDreamSessionId", "sa", "recentSessionIdsSinceDream", []string{},
		"lastExtractionAt", "2026-12-21T09:05:00.000Z", "lastExtractionSessionId", "sa",
		"legacyMemoryImport", "stored", "lastCapacityDream", map[string]any{"fingerprint": "c", "completedAt": "2026-12-21T09:01:00.000Z"})
	// The turn's: a box that only extracted, later, and saw a session since the
	// old dream; its capacity batch started before the other box's completed.
	captured := qwenMeta(t, "version", 1, "updatedAt", "2026-12-21T10:00:00.000Z",
		"lastDreamAt", "2026-12-19T08:00:00.000Z", "lastDreamSessionId", "s0", "recentSessionIdsSinceDream", []string{"s0", "sb"},
		"lastExtractionAt", "2026-12-21T10:00:00.000Z", "lastExtractionSessionId", "sb",
		"legacyMemoryImport", "captured", "lastCapacityDream", map[string]any{"fingerprint": "d",
			"pending": map[string]any{"startedAt": "2026-12-21T08:50:00.000Z", "inputHashes": []string{"h"}}})
	got := qwenMerged(t, stored, base, captured)
	want := map[string]any{
		"lastDreamAt": "2026-12-21T09:00:00.000Z", "lastDreamSessionId": "sa", // the box that dreamt
		"lastExtractionAt": "2026-12-21T10:00:00.000Z", "lastExtractionSessionId": "sb", // the later extraction
		"updatedAt": "2026-12-21T10:00:00.000Z", "legacyMemoryImport": "captured", // the later updatedAt
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s merged as %v, want %v", k, got[k], v)
		}
	}
	if ids, _ := got["recentSessionIdsSinceDream"].([]any); len(ids) != 0 {
		t.Errorf("the dream's group split: recentSessionIdsSinceDream merged as %v, want the dreaming box's []", ids)
	}
	if c, _ := got["lastCapacityDream"].(map[string]any); c["fingerprint"] != "c" {
		t.Errorf("lastCapacityDream merged as %v, want the one completed after the other started", got["lastCapacityDream"])
	}

	// Two pending capacity batches: the later started stands.
	pending := func(fingerprint, started string) string {
		return qwenMeta(t, "version", 1, "lastCapacityDream", map[string]any{"fingerprint": fingerprint,
			"pending": map[string]any{"startedAt": started}})
	}
	if c, _ := qwenMerged(t, pending("late", "2026-12-21T09:30:00.000Z"), qwenMeta(t, "version", 1),
		pending("early", "2026-12-21T09:00:00.000Z"))["lastCapacityDream"].(map[string]any); c["fingerprint"] != "late" {
		t.Errorf("of two pending capacity batches the merge kept %v, want the later started", c)
	}

	// A dream writes a capacity fingerprint alone (0.30.9), which its side's
	// lastDreamAt bounds from above: it stands over a capacity dream completed
	// before that, and not over one completed after, whichever side holds it.
	dreamt := qwenMeta(t, "version", 1, "lastDreamAt", "2026-12-21T09:30:00.000Z",
		"lastCapacityDream", map[string]any{"fingerprint": "dream"})
	for at, want := range map[string]string{"2026-12-21T09:00:00.000Z": "dream", "2026-12-21T10:00:00.000Z": "capacity"} {
		capacity := qwenMeta(t, "version", 1, "lastCapacityDream", map[string]any{"fingerprint": "capacity", "completedAt": at})
		for _, sides := range [][2]string{{dreamt, capacity}, {capacity, dreamt}} {
			if c, _ := qwenMerged(t, sides[0], qwenMeta(t, "version", 1), sides[1])["lastCapacityDream"].(map[string]any); c["fingerprint"] != want {
				t.Errorf("a dream at 09:30 and a capacity dream completed at %s merged as %v, want the %s's", at, c, want)
			}
		}
	}

	// THE ACCEPTED CASE: a fingerprint written at 09:00 and left by a dream at
	// 10:00 reads as one that dream wrote, so it stands over a capacity dream
	// completed between them, at the cost of at most one run again.
	t.Run("accepted: a stale fingerprint under a later dream stands", func(t *testing.T) {
		stale := qwenMeta(t, "version", 1, "lastDreamAt", "2026-12-21T10:00:00.000Z",
			"lastCapacityDream", map[string]any{"fingerprint": "of 09:00"})
		completed := qwenMeta(t, "version", 1, "lastCapacityDream", map[string]any{"fingerprint": "of 09:30",
			"completedAt": "2026-12-21T09:30:00.000Z"})
		for _, sides := range [][2]string{{stale, completed}, {completed, stale}} {
			if c, _ := qwenMerged(t, sides[0], qwenMeta(t, "version", 1), sides[1])["lastCapacityDream"].(map[string]any); c["fingerprint"] != "of 09:00" {
				t.Errorf("the capacity dream merged as %v, want the fingerprint the later dream bounds", c)
			}
		}
	})

	// A side holding no capacity dream is timed by nothing, its own dream
	// neither: it takes back none the other side completed.
	if c, _ := qwenMerged(t, qwenMeta(t, "version", 1, "lastCapacityDream", map[string]any{"fingerprint": "capacity",
		"completedAt": "2026-12-21T09:00:00.000Z"}), qwenMeta(t, "version", 1, "lastCapacityDream", map[string]any{"fingerprint": "was"}),
		qwenMeta(t, "version", 1, "lastDreamAt", "2026-12-21T09:30:00.000Z"))["lastCapacityDream"].(map[string]any); c["fingerprint"] != "capacity" {
		t.Errorf("a side without a capacity dream merged the other's completed one as %v", c)
	}

	// One side alone: the kept copy changed nothing the turn did not, so the turn's stands.
	if got := qwenMerged(t, base, base, stored); got["lastDreamAt"] != "2026-12-21T09:00:00.000Z" ||
		got["updatedAt"] != "2026-12-21T09:05:00.000Z" {
		t.Errorf("a turn alone changing the file merged as %v", got)
	}
	if got := qwenMerged(t, captured, base, base); got["lastExtractionAt"] != "2026-12-21T10:00:00.000Z" {
		t.Errorf("a turn that changed nothing took back the kept copy's extraction: %v", got)
	}
	// The kept copy's updatedAt later: a member of no group is its.
	if got := qwenMerged(t, captured, base, stored); got["legacyMemoryImport"] != "captured" ||
		got["updatedAt"] != "2026-12-21T10:00:00.000Z" || got["lastDreamAt"] != "2026-12-21T09:00:00.000Z" {
		t.Errorf("the takes in the other order merged as %v", got)
	}
}

// THE USER FILE'S COUNT KEEPS EVERY NOTE NO DREAM REVIEWED: both sides' counts
// less the base's, the one it kept whole ([BaseValuer]), or 0 where it kept none.
// A dream takes what it reviewed off its own side's count, so the rule stands
// with one, partial (0.30.9) or not; where both dreamt each took the base's
// notes off, so it comes off no more, even where a side ended on the base's own
// number. Never below 0, which Qwen reads as a broken file and starts afresh.
//
// Mutations, each red: drop a side's increment; ignore the base's count; take
// two equal counts as one; keep a dreaming side's count alone; take the base's
// off where both dreamt; decide a count one side left at the base's before
// asking who dreamt; let it go below 0.
func TestQwensUserCountKeepsEveryNoteNoDreamReviewed(t *testing.T) {
	t.Parallel()
	user := func(count int, dreamt, updated string) string {
		return qwenMeta(t, "version", 1, "updatedAt", updated, "dirtyMutations", count, "status", "pending",
			"lastDreamAt", dreamt)
	}
	const d0, d1, d2 = "2026-12-19T08:00:00.000Z", "2026-12-21T09:00:00.000Z", "2026-12-21T09:30:00.000Z"
	base := user(2, d0, "2026-12-20T08:00:00.000Z")
	count := func(stored, base, captured string) float64 {
		t.Helper()
		n, _ := qwenMerged(t, stored, base, captured)["dirtyMutations"].(float64)
		return n
	}
	for _, c := range []struct {
		name                 string
		stored, base, turned string
		want                 float64
	}{
		{"neither dreamt", user(5, d0, "2026-12-21T10:00:00.000Z"), base, user(4, d0, "2026-12-21T09:00:00.000Z"), 7},
		{"no base count", user(5, d0, "2026-12-21T10:00:00.000Z"), qwenMeta(t, "version", 1, "lastDreamAt", d0),
			user(4, d0, "2026-12-21T09:00:00.000Z"), 9},
		{"both thousands of notes past the base", user(5000, d0, "2026-12-21T10:00:00.000Z"), base,
			user(4000, d0, "2026-12-21T09:00:00.000Z"), 8998},
		{"both as many notes", user(4, d0, "2026-12-21T10:00:00.000Z"), base, user(4, d0, "2026-12-21T09:00:00.000Z"), 6},
		{"the kept copy dreamt", user(0, d1, "2026-12-21T09:00:00.000Z"), base, user(4, d0, "2026-12-21T10:00:00.000Z"), 2},
		{"the turn dreamt", user(5, d0, "2026-12-21T10:00:00.000Z"), base, user(1, d1, "2026-12-21T09:00:00.000Z"), 4},
		{"the turn's dream reviewed a part", user(5, d0, "2026-12-21T10:00:00.000Z"), base,
			user(7, d1, "2026-12-21T09:00:00.000Z"), 10},
		{"both dreamt", user(3, d2, "2026-12-21T09:40:00.000Z"), base, user(1, d1, "2026-12-21T10:00:00.000Z"), 4},
		{"both dreamt, the kept copy back at the base's count", user(2, d2, "2026-12-21T09:40:00.000Z"), base,
			user(0, d1, "2026-12-21T10:00:00.000Z"), 2},
		{"both dreamt, the turn back at the base's count", user(0, d2, "2026-12-21T09:40:00.000Z"), base,
			user(2, d1, "2026-12-21T10:00:00.000Z"), 2},
		{"both counts edited below the base's", user(1, d0, "2026-12-21T10:00:00.000Z"), user(5, d0, "2026-12-20T08:00:00.000Z"),
			user(2, d0, "2026-12-21T09:00:00.000Z"), 0},
	} {
		if got := count(c.stored, c.base, c.turned); got != c.want {
			t.Errorf("%s: the count merged as %v, want %v", c.name, got, c.want)
		}
	}
}

// A COUNT QWEN STARTED AFRESH LOSES NO NOTE THE OTHER SIDE HOLDS: a file that
// was missing or broken starts at 0 with a createdAt of its own and none of the
// base's notes, so the base's count comes off neither, whether the other side
// dreamt or not, was started afresh too, or never saw a dream in its base; even
// where the fresh count reached the base's own number.
//
// Mutations, each red: take the base's off with a fresh side; look at one side's
// createdAt alone; know a fresh side by its lost lastDreamAt; decide a count at
// the base's number before asking which side is fresh.
func TestACountQwenStartedAfreshLosesNoNoteTheOtherSideHolds(t *testing.T) {
	t.Parallel()
	const d0, d1 = "2026-12-19T08:00:00.000Z", "2026-12-21T09:00:00.000Z"
	user := func(created string, count int, dreamt string) string {
		members := []any{"version", 1, "createdAt", created, "updatedAt", "2026-12-21T10:00:00.000Z",
			"dirtyMutations", count, "status", "idle"}
		if dreamt != "" {
			members = append(members, "lastDreamAt", dreamt)
		}
		return qwenMeta(t, members...)
	}
	const was, fresh, fresher = "2026-12-01T08:00:00.000Z", "2026-12-21T08:00:00.000Z", "2026-12-21T08:30:00.000Z"
	base, undreamt := user(was, 2, d0), user(was, 2, "")
	for _, c := range []struct {
		name               string
		one, base, another string
		want               float64
	}{
		{"never dreamt", user(was, 5, d0), base, user(fresh, 3, ""), 8},
		{"never dreamt, the fresh count at the base's number", user(was, 5, d0), base, user(fresh, 2, ""), 7},
		{"never dreamt, the fresh side dreamt since", user(was, 5, d0), base, user(fresh, 1, d1), 6},
		{"dreamt", user(was, 1, d1), base, user(fresh, 3, ""), 4},
		{"started afresh too", user(fresher, 4, ""), base, user(fresh, 3, ""), 7},
		{"a base without a dream", user(was, 5, ""), undreamt, user(fresh, 3, ""), 8},
		{"a base without a dream, neither fresh", user(was, 5, ""), undreamt, user(was, 4, ""), 7},
	} {
		for _, sides := range [][2]string{{c.one, c.another}, {c.another, c.one}} {
			if got := qwenMerged(t, sides[0], c.base, sides[1])["dirtyMutations"]; got != c.want {
				t.Errorf("%s: the count merged as %v, want %v, onto\n%s", c.name, got, c.want, sides[0])
			}
		}
	}
}

// A BASE OF DIGESTS ALONE COUNTS FROM 0: one kept no text of its count, so
// nothing comes off the sides' sum.
//
// Mutation: refuse a base without its count's text, and the sum is gone.
func TestABaseOfDigestsAloneCountsFromZero(t *testing.T) {
	t.Parallel()
	const d0 = "2026-12-19T08:00:00.000Z"
	user := func(count int) string {
		return qwenMeta(t, "version", 1, "dirtyMutations", count, "lastDreamAt", d0)
	}
	digests := BaseOf(QwenMemoryMeta, user(2))
	for i := range digests.Entries {
		digests.Entries[i].Text = ""
	}
	m, err := MergeOn(QwenMemoryMeta, ptr(user(5)), &digests, ptr(user(4)))
	var got struct{ DirtyMutations int }
	if err != nil || m.Content == nil || json.Unmarshal([]byte(*m.Content), &got) != nil || got.DirtyMutations != 9 {
		t.Errorf("over a base of digests alone the count merged as %q, %v; want 9, counted from 0", shown(m), err)
	}
}

// A BASE KEEPS THE TEXT ONLY OF WHAT ITS FORMAT READS, AND A WRITER TRUSTS IT
// ONLY AS ITS DIGEST AND ITS CAP SAY: BaseOf keeps the count's member whole and
// every other entry by its digest alone; a base whose kept text is not its
// digest's, or past [BaseValueMaxBytes], is one no writer takes as its box's.
//
// Mutations, each red: keep every entry's text; leave Within's text
// unchecked; drop its cap.
func TestABaseKeepsOnlyTheTextItsFormatReadsAndAWriterHoldsItToItsDigest(t *testing.T) {
	t.Parallel()
	content := qwenMeta(t, "version", 1, "dirtyMutations", 3, "lastDreamAt", "2026-12-19T08:00:00.000Z")
	base := BaseOf(QwenMemoryMeta, content)
	for _, e := range base.Entries {
		if want := map[bool]string{true: `  "dirtyMutations": 3`}[e.Key == "dirtyMutations"]; e.Text != want {
			t.Errorf("the base keeps %s's text %q, want %q", e.Key, e.Text, want)
		}
	}
	if !base.Within() {
		t.Errorf("the base %+v is not one a writer takes", base)
	}
	long := `  "dirtyMutations": ` + strings.Repeat("1", BaseValueMaxBytes)
	for name, e := range map[string]EntryDigest{
		"another count's text": {Key: "dirtyMutations", Digest: FileDigest(`  "dirtyMutations": 3`),
			Text: `  "dirtyMutations": 0`},
		"text past the cap": {Key: "dirtyMutations", Digest: FileDigest(long), Text: long},
	} {
		forged := FileBase{Digest: base.Digest, Entries: []EntryDigest{e}}
		if forged.Within() {
			t.Errorf("a base keeping %s is one a writer takes", name)
		}
	}
}

// A FORMAT THAT DECIDES EACH ENTRY ITSELF IS NEVER ASKED WHAT STANDS: Qwen's
// metadata is facts written in groups, so a member its dream took out goes with
// the group's newer time though the turn's removals are held. Mutation: ask it,
// and an older dream's status stands beside a newer dream's time.
func TestAFormatDecidingItsOwnEntriesHoldsNone(t *testing.T) {
	t.Parallel()
	was := qwenMeta(t, "version", 1, "lastDreamAt", "2026-12-19T08:00:00.000Z", "lastDreamStatus", "updated")
	left := qwenMeta(t, "version", 1, "lastDreamAt", "2026-12-20T08:00:00.000Z")
	base := BaseOf(QwenMemoryMeta, was)
	m, err := MergeStanding(QwenMemoryMeta, &was, &base, &left, func(Entry, bool) bool { return true }, false)
	if err != nil || m.Content == nil || *m.Content != left {
		t.Errorf("the metadata merged as %q, %v; want it as the turn left it, %q", shown(m), err, left)
	}
}
