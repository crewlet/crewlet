package executorkeep

import (
	"slices"
	"testing"
)

// A LATE CAPTURE BRINGS BACK NO ENTRY DELETED SINCE ITS BASE, though its turn
// rewrote it, in every format whose key a rewrite keeps: the turn is over, so a
// person may have deleted the entry knowing what it wrote. One another turn
// changed takes the late text, the later of the two, and one the turn added
// lands. In order, the rewrite comes back, as the turn's own write after the
// delete.
//
// Mutations, each red: write an entry stored lacks; skip one stored changed;
// skip one the base never held; hold a turn in order to the late rule.
func TestALateCaptureBringsBackNoEntryDeletedSince(t *testing.T) {
	t.Parallel()
	line := func(key, said string) string { return "- [" + key + "](" + key + ".md) — " + said + "\n" }
	for _, f := range []Format{ClaudeMemoryIndex, MuseMemoryIndex, QwenMemoryIndex} {
		t.Run(f.Name(), func(t *testing.T) {
			t.Parallel()
			heldTheLateRule(t, f, line("a", "given")+line("b", "given"), line("b", "theirs"),
				line("a", "mine")+line("b", "mine")+line("c", "mine"), line("b", "mine")+line("c", "mine"))
		})
	}
	t.Run(HermesSkillUsage.Name(), func(t *testing.T) {
		t.Parallel()
		heldTheLateRule(t, HermesSkillUsage, hermesUsageOf(t, map[string]int{"a": 1, "b": 1}),
			hermesUsageOf(t, map[string]int{"b": 2}), hermesUsageOf(t, map[string]int{"a": 3, "b": 3, "c": 3}),
			hermesUsageOf(t, map[string]int{"b": 3, "c": 3}))
	})
}

// heldTheLateRule merges captured, given base, onto stored in f, and fails t
// unless late it reads as late says and in order as the turn left it.
func heldTheLateRule(t *testing.T, f Format, base, stored, captured, late string) {
	t.Helper()
	given := BaseOf(f, base)
	if given.Unsplit || len(given.Entries) != 2 {
		t.Fatalf("the base reads as %+v, want its two entries", given)
	}
	for waited, want := range map[bool]string{true: late, false: captured} {
		m, err := MergeStanding(f, &stored, &given, &captured, nil, waited)
		if err != nil || shown(m) != want {
			t.Errorf("late %v, the file merged as %q, %v; want %q", waited, shown(m), err, want)
		}
	}
}

// A FORMAT THAT DECIDES EACH ENTRY ITSELF DECIDES A LATE ONE TOO: Qwen's
// metadata is facts written in groups, so a late turn's newer dream stands whole
// though stored no longer holds the members, each named as that turn's, exactly
// as in order.
//
// Mutation: hold a Resolver to the late rule, and what the turn wrote names no
// writer.
func TestAFormatDecidingItsOwnEntriesDecidesALateOne(t *testing.T) {
	t.Parallel()
	given := qwenMeta(t, "version", 1, "lastDreamAt", "2026-12-18T08:00:00.000Z", "lastDreamStatus", "updated")
	stored := qwenMeta(t, "version", 1)
	left := qwenMeta(t, "version", 1, "lastDreamAt", "2026-12-20T08:00:00.000Z", "lastDreamStatus", "noop")
	base := BaseOf(QwenMemoryMeta, given)
	inOrder, err := MergeStanding(QwenMemoryMeta, &stored, &base, &left, nil, false)
	if err != nil || shown(inOrder) != left {
		t.Fatalf("the premise: in order the metadata merged as %q, %v; want the newer dream's %q", shown(inOrder), err,
			left)
	}
	if late, lateErr := MergeStanding(QwenMemoryMeta, &stored, &base, &left, nil, true); lateErr != nil ||
		shown(late) != shown(inOrder) || !slices.Equal(late.Entries, inOrder.Entries) {
		t.Errorf("late it merged as %q, its entries %+v, %v; want as in order, %q, %+v", shown(late), late.Entries,
			lateErr, shown(inOrder), inOrder.Entries)
	}
}
