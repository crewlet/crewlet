package executorkeep

import (
	"slices"
	"strings"
	"testing"
)

// changedSince is [Since] of a file changed since the filing, each entry too, where
// late says the turn waited, and none for one in order.
func changedSince(late bool) Since {
	if !late {
		return nil
	}
	return func(string) bool { return true }
}

// A LATE CHANGE NEVER UNDOES WHAT WAS DONE SINCE ITS BASE, entry by entry, in
// every format whose key a rewrite keeps: the turn is over, so an entry deleted
// or rewritten since stands so, though the turn rewrote or removed it, and the
// merge says so. An entry only the turn changed, added or removed is as the turn
// left it, and one only another changed is theirs. In order the turn's own word
// stands for each, as written after, and so does a late one's on an entry the
// other changed before the filing.
//
// Mutations, each red: ask since of no entry; write an entry stored lacks; write or remove one another
// rewrote; hold back one the turn added, or one nobody else changed; hold a turn
// in order to the late rule; say nothing of what was held back.
func TestALateChangeNeverUndoesWhatWasDoneSince(t *testing.T) {
	t.Parallel()
	lines := func(said ...string) string {
		var out string
		for _, s := range said {
			out += "- [" + s[:1] + "](" + s[:1] + ".md) — " + s[1:] + "\n"
		}
		return out
	}
	records := func(said ...string) string {
		of := map[string]int{}
		for _, s := range said {
			of[s[:1]] = map[string]int{"given": 1, "theirs": 2, "mine": 3}[s[1:]]
		}
		return hermesUsageOf(t, of)
	}
	for f, of := range map[Format]func(...string) string{ClaudeMemoryIndex: lines, MuseMemoryIndex: lines,
		QwenMemoryIndex: lines, HermesSkillUsage: records} {
		t.Run(f.Name(), func(t *testing.T) {
			t.Parallel()
			given := BaseOf(f, of("agiven", "bgiven", "cgiven", "dgiven", "fgiven", "ggiven"))
			stored := of("btheirs", "ctheirs", "dgiven", "ftheirs", "ggiven")
			captured := of("amine", "bmine", "dmine", "emine", "fgiven")
			for late, want := range map[bool]string{true: of("btheirs", "ctheirs", "dmine", "emine", "ftheirs"),
				false: of("amine", "bmine", "dmine", "emine", "ftheirs")} {
				m, err := MergeStanding(f, &stored, &given, &captured, nil, changedSince(late))
				if err != nil || shown(m) != want || m.Overtaken != late || m.OvertakenText != late {
					t.Errorf("late %v, the file merged as %q, overtaken %v, its text %v, %v; want %q, %v", late, shown(m),
						m.Overtaken, m.OvertakenText, err, want, late)
				}
			}
			ahead := BaseOf(f, of("bgiven")).Entries
			before := ahead[len(ahead)-1].Key
			if m, err := MergeStanding(f, &stored, &given, &captured, nil, func(key string) bool { return key != before }); err !=
				nil || shown(m) != of("bmine", "ctheirs", "dmine", "emine", "ftheirs") || !m.Overtaken {
				t.Errorf("with one entry changed before the filing the file merged as %q, overtaken %v, %v; want the turn's "+
					"word on that one alone", shown(m), m.Overtaken, err)
			}
			removed := of("bgiven")
			base := BaseOf(f, of("bgiven", "cgiven"))
			m, err := MergeStanding(f, &stored, &base, &removed, nil, changedSince(true))
			if err != nil || shown(m) != stored || !m.Overtaken || m.OvertakenText {
				t.Errorf("a late removal of what another rewrote merged as %q, overtaken %v, its text %v, %v; want "+
					"what is stored, overtaken, and no text lost", shown(m), m.Overtaken, m.OvertakenText, err)
			}
		})
	}
}

// AN ENTRY WITH NO NAME BUT ITS TEXT IS KNOWN BY ITS PLACE: late, where the turn
// put a new entry in the gap of one that was deleted or reworded since, the gap
// stands as stored, since the new one may be that entry reworded. An entry added
// or removed anywhere else, and a rewrite of what is still there, land, and what
// was already stored is no loss. An entry the turn only removed that was reworded
// since stands so, and the file is named.
//
// Mutations, each red: say nothing of a removed entry reworded since; judge the entries by key alone; write the ambiguous gap's
// added entries, or make its removals; cut at the entries both hold though their
// order moved; hold back an addition in a gap that removed nothing; name a file
// whose added entry is stored already.
func TestALateRewriteOfAnEntryKeyedByItsTextIsKnownByItsPlace(t *testing.T) {
	t.Parallel()
	file := func(entries string) *string {
		if entries == "" {
			return nil
		}
		joined := strings.ReplaceAll(entries, " ", hermesEntryDelimiter)
		return &joined
	}
	for name, c := range map[string]struct {
		base, stored, captured, want string
		overtaken, text              bool
	}{
		"reworded, and deleted since":            {"X B", "B", "X1 B", "B", true, true},
		"reworded, and reworded since":           {"X B", "X2 B", "X1 B", "X2 B", true, true},
		"removed, and reworded since":            {"X B", "X2 B", "B", "X2 B", true, false},
		"removed, and deleted since":             {"X B", "B", "B", "B", false, false},
		"an addition beside a deletion":          {"X B", "B", "X B N", "B N", false, false},
		"a rewrite beside a deletion":            {"X M Y", "M Y", "X M Y1", "M Y1", false, false},
		"a rewrite of what is all still there":   {"X Y B", "X Y B T", "X1 B", "X1 B T", false, false},
		"two reworded, one deleted since":        {"X Y B", "Y B", "X1 Y1 B", "Y B", true, true},
		"one reworded, one added, one deleted":   {"X B", "B", "X1 N B", "B", true, true},
		"one of two removed, the other reworded": {"X Y B", "Y B", "Y1 B", "Y B", true, true},
		"the shared entries' order moved":        {"X B C", "B C", "C X1 B", "B C", true, true},
		"the rewording stored already":           {"X B", "X1 B", "X1 B", "X1 B", false, false},
		"every entry deleted since":              {"X", "", "X1", "", true, true},
		// WHAT PLACE CANNOT TELL (ADR-0211): a removal and its rewording at the end.
		"removed, and reworded at the end": {"X B", "B", "B X1", "B X1", false, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base, want := BaseOf(HermesMemoryEntries, *file(c.base)), ""
			if c.want != "" {
				want = *file(c.want)
			}
			m, err := MergeStanding(HermesMemoryEntries, file(c.stored), &base, file(c.captured), nil,
				changedSince(true))
			got := ""
			if m.Content != nil {
				got = *m.Content
			}
			if err != nil || got != want || m.Overtaken != c.overtaken || m.OvertakenText != c.text {
				t.Errorf("it merged as %q, overtaken %v, its text %v, %v; want %q, %v, %v", got, m.Overtaken,
					m.OvertakenText, err, want, c.overtaken, c.text)
			}
		})
	}
	base, given, left := BaseOf(HermesMemoryEntries, *file("X B")), file("B"), file("X1 B")
	if m, err := MergeOn(HermesMemoryEntries, given, &base, left); err != nil || shown(m) != *left || m.Overtaken {
		t.Errorf("in order the rewrite merged as %q, overtaken %v, %v; want %q as the turn wrote it", shown(m),
			m.Overtaken, err, *left)
	}
}

// A LAST LINE GAINS NO CHANGE FROM THE NEWLINE A LINE BELOW IT NEEDS: a turn that
// only appended below one wrote its own line alone, so the last line stays gone
// where a person deleted it since, and a late turn meets nobody there. A base
// digested with the newline or without matches either copy, and a line whose
// words the turn changed is still its change.
//
// Mutations, each red: compare the texts as they stand; match one spelling of the
// base alone; compare no last line.
func TestALineAppendedBelowAnOpenLastLineChangesOnlyItself(t *testing.T) {
	t.Parallel()
	const a, b, bOpen, c = "- [a](a.md) — a\n", "- [b](b.md) — b\n", "- [b](b.md) — b", "- [c](c.md) — c\n"
	for _, f := range []Format{ClaudeMemoryIndex, MuseMemoryIndex, QwenMemoryIndex} {
		for name, given := range map[string]string{"open": a + bOpen, "closed": a + b} {
			base, deleted := BaseOf(f, given), a
			for _, turn := range []struct {
				left, want string
				entries    []MergedEntry
			}{
				{a + b + c, a + c, []MergedEntry{{Key: "a.md"}, {Key: "c.md", Wrote: true}}},
				{a + bOpen, a, []MergedEntry{{Key: "a.md"}}},
			} {
				for _, late := range []bool{true, false} {
					m, err := MergeStanding(f, &deleted, &base, &turn.left, nil, changedSince(late))
					if err != nil || shown(m) != turn.want || m.Overtaken || !slices.Equal(m.Entries, turn.entries) {
						t.Errorf("%s, the base's last line %s, late %v: %q merged as %q, %+v, overtaken %v, %v; want %q "+
							"and nothing overtaken", f.Name(), name, late, turn.left, shown(m), m.Entries, m.Overtaken, err,
							turn.want)
					}
				}
			}
			changed := a + "- [b](b.md) — mine"
			if m, err := MergeStanding(f, &given, &base, &changed, nil, nil); err != nil || shown(m) != changed {
				t.Errorf("%s, the base's last line %s: a line the turn reworded merged as %q, %v; want %q", f.Name(), name,
					shown(m), err, changed)
			}
		}
	}
	base, kept, left := BaseOf(WholeFile, "a"), "a", "a\n"
	if m, err := MergeOn(WholeFile, &kept, &base, &left); err != nil || shown(m) != left {
		t.Errorf("a whole file given a last newline merged as %q, %v; want the turn's bytes", shown(m), err)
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
	inOrder, err := MergeStanding(QwenMemoryMeta, &stored, &base, &left, nil, nil)
	if err != nil || shown(inOrder) != left {
		t.Fatalf("the premise: in order the metadata merged as %q, %v; want the newer dream's %q", shown(inOrder), err,
			left)
	}
	if late, lateErr := MergeStanding(QwenMemoryMeta, &stored, &base, &left, nil, changedSince(true)); lateErr != nil ||
		shown(late) != shown(inOrder) || !slices.Equal(late.Entries, inOrder.Entries) {
		t.Errorf("late it merged as %q, its entries %+v, %v; want as in order, %q, %+v", shown(late), late.Entries,
			lateErr, shown(inOrder), inOrder.Entries)
	}
}
