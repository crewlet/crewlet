package executorkeep

import (
	"slices"
	"strings"
)

// THE LATE RULE (ADR-0211): a capture that waited lands as if it had landed when
// it was filed to wait. What another turn or a person did to an entry after that stands,
// since it was done to a set that held none of the capture; what was done before,
// or by a capture filed before it, is judged in order. One rule an entry,
// [ChangedMeanwhile] as a file kept whole has it; a format keyed by its text
// needs its entries' places too ([TextKeyed]).

// Since reports whether what is stored of the entry key names, its absence
// included, was done after a late turn's capture was filed. NOT ASKED OF A
// [TextKeyed] FORMAT, whose rewritten entry has another key: there the caller
// answers for the file, by merging it in order or not.
type Since func(key string) bool

// TextKeyed is a format whose entries have no name but their text, so an entry
// rewritten is one key gone and another come ([HermesMemoryEntries]). Which new
// entry rewrote which old one is told by their place: a harness rewrites an
// entry where it stands and appends one it adds (Hermes Agent 0.23.4, read).
type TextKeyed interface {
	Format
	KeyedByText()
}

// lateGap is what lies between two entries a base and a capture both hold: the
// base's entries the capture lacks, and the capture's the base lacks.
type lateGap struct{ removed, added []string }

// overtaken is the key of each entry a late turn changed, added or removed that
// stands as stored holds it, absent where stored has none, changed there since.
//
// In a format keyed by its text, a gap that both removed and added is a rewrite.
// Where stored lacks an entry it removed, an added one may be that entry
// reworded, and nothing says which: the gap stands whole. An entry the turn only
// removed, reworded since by the same reading of stored's gaps, is overtaken too.
func overtaken(f Format, base *FileBase, stored, captured []Entry, since Since) map[string]bool {
	var given []EntryDigest
	if base != nil {
		given = base.Entries
	}
	was := make(map[string]string, len(given))
	for _, e := range given {
		was[e.Key] = e.Digest
	}
	kept, left := digestsByKey(f, stored, was), digestsByKey(f, captured, was)
	_, byText := f.(TextKeyed)
	out := map[string]bool{}
	judge := func(key string) {
		if !byText && !since(key) {
			return
		}
		// The empty key is what a file opens with, which keeps it whatever it says.
		moved := byText && key != "" && (was[key] == "" || left[key] == "")
		if !moved && ChangedMeanwhile(kept[key], was[key], left[key]) {
			out[key] = true
		}
	}
	for key := range was {
		judge(key)
	}
	for key := range left {
		judge(key)
	}
	if !byText {
		return out
	}
	unstored := func(key string) bool { return kept[key] == "" }
	reworded := map[string]bool{}
	for _, g := range lateGaps(given, stored) {
		for _, key := range g.removed {
			reworded[key] = len(g.added) > 0
		}
	}
	for _, g := range lateGaps(given, captured) {
		if !slices.ContainsFunc(g.removed, unstored) {
			continue // an addition, a removal, or a rewrite of what is all still there
		}
		for _, key := range g.added {
			if unstored(key) {
				out[key] = true
			}
		}
		for _, key := range g.removed {
			if len(g.added) > 0 && !unstored(key) || len(g.added) == 0 && reworded[key] {
				out[key] = true
			}
		}
	}
	return out
}

// lateGaps cuts base and captured at the entries both hold, in file order: one
// gap before each and one after the last, or a single gap of all the rest where
// the entries both hold changed their order.
func lateGaps(base []EntryDigest, captured []Entry) []lateGap {
	before, after := make([]string, 0, len(base)), make([]string, 0, len(captured))
	inBase, inCaptured := map[string]bool{}, map[string]bool{}
	for _, e := range base {
		if e.Key != "" {
			before, inBase[e.Key] = append(before, e.Key), true
		}
	}
	for _, e := range captured {
		if e.Key != "" {
			after, inCaptured[e.Key] = append(after, e.Key), true
		}
	}
	var shared, moved []string
	for _, key := range before {
		if inCaptured[key] {
			shared = append(shared, key)
		}
	}
	for _, key := range after {
		if inBase[key] {
			moved = append(moved, key)
		}
	}
	step := 1
	if !slices.Equal(shared, moved) {
		step = 0
	}
	gaps := make([]lateGap, len(shared)+1)
	at := 0
	for _, key := range before {
		if inCaptured[key] {
			at += step
			continue
		}
		gaps[at].removed = append(gaps[at].removed, key)
	}
	at = 0
	for _, key := range after {
		if inBase[key] {
			at += step
			continue
		}
		gaps[at].added = append(gaps[at].added, key)
	}
	return gaps
}

// digestsByKey is each entry's text's [FileDigest] by its key: the base's own,
// was, for one that says what the base did ([sameText]), and else of the text
// without its last newline where f may leave that off, so two copies compare.
func digestsByKey(f Format, entries []Entry, was map[string]string) map[string]string {
	_, open := f.(LastLineOpen)
	out := make(map[string]string, len(entries))
	for _, e := range entries {
		given, had := was[e.Key]
		switch {
		case had && sameText(f, e.Text, given):
			out[e.Key] = given
		case open:
			out[e.Key] = FileDigest(strings.TrimSuffix(e.Text, "\n"))
		default:
			out[e.Key] = FileDigest(e.Text)
		}
	}
	return out
}
