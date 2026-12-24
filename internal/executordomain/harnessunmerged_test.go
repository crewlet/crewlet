package executordomain_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

var stale = statelog.Freshness{Level: statelog.ReadStale}

// unmergedOf is each text of ana's Claude Code files no run has merged, as a
// person's listing names them.
func unmergedOf(t *testing.T, n *writeNode) []executordomain.HarnessUnmerged {
	t.Helper()
	page, err := n.reader().HarnessSets(statelog.WithAnswerBytes(t.Context(), statelog.AnswerBytes), "ana", "", stale)
	if err != nil {
		t.Fatalf("list ana's harness files: %v", err)
	}
	for _, set := range page.Sets {
		if set.Harness == "claude-code" {
			return set.Unmerged
		}
	}
	return nil
}

// unmergedTexts is the content of each, by its path.
func unmergedTexts(t *testing.T, n *writeNode) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, u := range unmergedOf(t, n) {
		text, err := n.reader().HarnessUnmerged(t.Context(), "ana", "claude-code", u.Path, u.Digest, stale)
		if err != nil {
			t.Fatalf("read %s's text %s: %v", u.Path, u.Digest, err)
		}
		out[u.Path] = append(out[u.Path], text.Content)
	}
	return out
}

// removeUnmerged is a person's delete of one text of path.
func removeUnmerged(t *testing.T, w *executordomain.Writer, path, digest string) error {
	t.Helper()
	by := iam.Actor{Name: "jane", Kind: iam.ActorHuman, OperatorID: "session:jane-1"}
	_, err := w.RemoveHarnessUnmerged(t.Context(), executordomain.Call{By: by,
		OpID: executordomain.HarnessRemoveUnmergedOpID(time.Now(), newTurnID(), by, "ana", "claude-code", path, digest)},
		"ana", "claude-code", path, digest)
	return err
}

// THE TEXT OF A NOTE ANOTHER RUN CHANGED FIRST IS KEPT: the first run's stands in
// the file and the second's beside it, with its turn, what that turn had read and
// its instant, while what a launch restores holds nothing of it. The same text
// lost again is one row, and one the file says by now is no text to merge.
//
// Mutations, each red: keep nothing; write the row over for the same text; keep the
// row once the file says the same; drop its turn's provenance.
func TestTheTextOfANoteAnotherRunChangedFirstIsKept(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	const path = "memory/a.md"
	applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, some("given"))))
	applyTurn(t, w, turnOf(newTurnID(), memory(path, some("given"), some("the first's"))))
	second := turnOf(newTurnID(), memory(path, some("given"), some("the second's")))
	second.Provenance.Outside = true
	applyTurn(t, w, second)

	kept := unmergedOf(t, n)
	if len(kept) != 1 || kept[0].Path != path || kept[0].Turn != second.Provenance.Turn || kept[0].KeptAt.IsZero() ||
		kept[0].Content != "" || kept[0].Provenance == nil || !kept[0].Provenance.Outside {
		t.Fatalf("the listing names %+v; want the second's text, its turn, what it read and when, no content", kept)
	}
	if got := unmergedTexts(t, n)[path]; !slices.Equal(got, []string{"the second's"}) {
		t.Errorf("the text kept is %q; want the second's", got)
	}
	set := harnessSet(t, n)
	if f, _ := fileIn(set, path); f.Content != "the first's" || len(set.Files) != 1 {
		t.Errorf("a launch restores %+v; want the first's file alone", set.Files)
	}

	applyTurn(t, w, turnOf(newTurnID(), memory(path, some("given"), some("the second's"))))
	if again := unmergedOf(t, n); len(again) != 1 || again[0].Turn != second.Provenance.Turn {
		t.Errorf("the same text lost again leaves %+v; want the one row, as it was", again)
	}
	applyTurn(t, w, turnOf(newTurnID(), memory(path, some("the first's"), some("the second's"))))
	if left := unmergedOf(t, n); len(left) != 0 {
		t.Errorf("the file says the second's text and %+v is still to merge; want none", left)
	}
}

// WHAT HAS NO TEXT TO MERGE KEEPS NONE: a removal, a store's, a line of an index
// alone, a file another turn left as this one did, a skill's script the turn made
// executable and wrote nothing in, and one past what a record holds, which the
// left-out files name as kept nowhere.
//
// Mutations, each red: keep an index whole for a line of it; keep a text past the
// inline bound; name that one as if it were kept; keep the text the turn was given.
func TestWhatHasNoTextToMergeKeepsNone(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	line := func(said string) *string { return some("- memory/x.md " + said + "\n") }
	const script = "skills/x/run.sh"
	big := strings.Repeat("b", executordomain.HarnessInlineMaxBytes+1)
	base := []executorkeep.FileChange{index(nil, line("given")), memory("memory/big.md", nil, some("given")),
		memory("memory/gone.md", nil, some("given")), memory("memory/same.md", nil, some("given")),
		skillFile("skills/x/SKILL.md", nil, some("given")), skillFile(script, nil, some("given"))}
	applyTurn(t, w, turnOf(newTurnID(), base...))
	applyTurn(t, w, turnOf(newTurnID(), index(line("given"), line("theirs")),
		memory("memory/big.md", some("given"), some("theirs")), memory("memory/gone.md", some("given"), some("theirs")),
		memory("memory/same.md", some("given"), some("ours")), skillFile(script, some("given"), some("theirs"))))
	bit := skillFile(script, some("given"), some("given"))
	bit.Executable = true
	mine := turnOf(newTurnID(), bit, index(line("given"), line("mine")),
		memory("memory/big.md", some("given"), some(big)), memory("memory/gone.md", some("given"), nil),
		memory("memory/same.md", some("given"), some("ours")))
	mine.Beside = map[string]string{"skills/x/SKILL.md": executorkeep.FileDigest("given")}
	res := applyTurn(t, w, late(mine))
	if left := unmergedOf(t, n); left == nil || len(left) != 0 {
		t.Errorf("the set keeps %+v to merge; want an empty list", left)
	}
	if !slices.ContainsFunc(res.LeftOut.Files, func(f executorkeep.LeftOut) bool {
		return f.Path == "memory/big.md" && f.Why == executorkeep.LeftChangedUnkept && f.Size == int64(len(big))
	}) {
		t.Errorf("the text too large to keep is not named: %+v", res.LeftOut)
	}
	if !slices.ContainsFunc(res.LeftOut.Files, func(f executorkeep.LeftOut) bool {
		return f.Path == script && f.Why == executorkeep.LeftChangedMeanwhile
	}) {
		t.Errorf("the file made executable is not named as changed meanwhile: %+v", res.LeftOut)
	}
}

// A SET KEEPS ITS NEWEST UNMERGED TEXTS, within their count and their bytes, and
// the oldest dropped for a newer one is named on the take that dropped it.
//
// Mutations, each red: bound neither; drop the newest; drop one without a word.
func TestASetKeepsItsNewestUnmergedTexts(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ takes, size, keeps int }{
		"by count": {executorkeep.HarnessUnmergedMax + 1, 8, executorkeep.HarnessUnmergedMax},
		"by bytes": {5, 60 << 10, executorkeep.HarnessUnmergedMaxBytes / (60 << 10)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			applyTurn(t, w, turnOf(newTurnID(), memory("memory/a.md", nil, some("given"))))
			applyTurn(t, w, turnOf(newTurnID(), memory("memory/a.md", some("given"), some("stands"))))
			texts := make([]string, tc.takes)
			var last executordomain.HarnessResult
			for i := range texts {
				texts[i] = fmt.Sprintf("%0*d", tc.size, i)
				last = applyTurn(t, w, turnOf(newTurnID(), memory("memory/a.md", some("given"), &texts[i])))
			}
			got := unmergedTexts(t, n)["memory/a.md"]
			slices.Sort(got)
			if want := texts[tc.takes-tc.keeps:]; !slices.Equal(got, want) {
				t.Errorf("the set keeps %d texts, the first %.12q; want its newest %d", len(got), slices.Concat(got, []string{""})[0],
					tc.keeps)
			}
			if !slices.ContainsFunc(last.LeftOut.Files, func(f executorkeep.LeftOut) bool {
				return f.Path == "memory/a.md" && f.Why == executorkeep.LeftUnmergedEvicted && f.Size == int64(tc.size)
			}) {
				t.Errorf("the last take names %+v; want the text dropped for it", last.LeftOut.Files)
			}
		})
	}
}

// A PERSON'S DELETE TAKES THE TEXTS TOO: one of them alone, by its digest, the file
// standing; a file's with the file, or a run would be handed what they deleted; and
// a text whose file is gone, by its path. What the set does not keep is not found,
// and the seat's removal takes every one.
//
// Mutations, each red: delete the file and leave its texts; take another file's;
// answer a text not kept as deleted; leave the rows of a removed seat; let a run's
// text of a file a person deleted in.
func TestAPersonsDeleteTakesTheUnmergedTexts(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	lose := func(path, said string) {
		applyTurn(t, w, turnOf(newTurnID(), memory(path, some("never given"), some(said))))
	}
	for _, path := range []string{"memory/a.md", "memory/b.md"} {
		applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, some("stands"))))
		lose(path, "one")
		lose(path, "two")
	}
	if err := removeUnmerged(t, w, "memory/a.md", executorkeep.FileDigest("one")); err != nil {
		t.Fatalf("delete one text: %v", err)
	}
	if got := unmergedTexts(t, n); !slices.Equal(got["memory/a.md"], []string{"two"}) || len(got["memory/b.md"]) != 2 {
		t.Errorf("after one text's delete the set keeps %q; want a's other and both of b's", got)
	}
	if _, held := fileIn(harnessSet(t, n), "memory/a.md"); !held {
		t.Error("a text's delete took its file")
	}
	if err := removeUnmerged(t, w, "memory/a.md", executorkeep.FileDigest("one")); !errors.Is(err,
		executordomain.ErrNotFound) {
		t.Errorf("a text not kept: %v; want not found", err)
	}
	deletes(t, w, "memory/a.md")
	if got := unmergedTexts(t, n); len(got["memory/a.md"]) != 0 || len(got["memory/b.md"]) != 2 {
		t.Errorf("after a's delete the set keeps %q; want both of b's alone", got)
	}
	// ONE A RUN DELETED keeps its texts, and those of runs after, until a person's
	// delete by its path; from then on no run leaves one.
	applyTurn(t, w, turnOf(newTurnID(), memory("memory/b.md", some("stands"), nil)))
	lose("memory/b.md", "after the delete")
	if got := unmergedTexts(t, n)["memory/b.md"]; len(got) != 3 {
		t.Fatalf("the texts of a file a run deleted: %q; want all three kept", got)
	}
	deletes(t, w, "memory/b.md")
	lose("memory/b.md", "after a person's")
	if got := unmergedTexts(t, n)["memory/b.md"]; len(got) != 0 {
		t.Errorf("a deleted file's text outlives a delete by its path: %q", got)
	}
	if _, err := n.writer.DeleteSeat(t.Context(), engineCall(), "ana"); err != nil {
		t.Fatalf("remove the seat: %v", err)
	}
	if left := unmergedOf(t, n); len(left) != 0 {
		t.Errorf("a removed seat keeps %+v", left)
	}
}

// A TAKE PLANNED BEFORE ITS TEXT WAS DELETED KEEPS ITS OWN: node b plans on rows
// that hold the text already, so it would keep nothing, while on node a a person has
// just deleted it, a record that changes no file and no turn. It plans again, or the
// text would be dropped without a word.
//
// Mutation, red: judge a plan stale by the set's files and turns alone.
func TestATakePlannedBeforeItsTextWasDeletedKeepsItsOwn(t *testing.T) {
	t.Parallel()
	log := openExecutorLog(t)
	a, b := newWriteNode(t, log, "node-a"), newWriteNode(t, log, "node-b")
	objects, _ := sessionStore(t, "k1")
	onA, onB := harnessWriter(t, a, objects), harnessWriter(t, b, objects)
	const path = "memory/a.md"
	losing := func() executordomain.HarnessTurn {
		return turnOf(newTurnID(), memory(path, some("never given"), some("lost")))
	}
	applyTurn(t, onA, turnOf(newTurnID(), memory(path, nil, some("stands"))))
	first := losing()
	first.Files = append(first.Files, memory("memory/b.md", nil, some("the first's other note")))
	applyTurn(t, onA, first)
	b.drain()
	if err := removeUnmerged(t, onA, path, executorkeep.FileDigest("lost")); err != nil {
		t.Fatal(err)
	}
	if held := unmergedOf(t, b); len(held) != 1 {
		t.Fatalf("node b holds %+v, so its take would not be planned behind the delete", held)
	}
	second := losing()
	applyTurn(t, onB, second)
	if kept := unmergedOf(t, b); len(kept) != 1 || kept[0].Turn != second.Provenance.Turn {
		t.Errorf("the set keeps %+v; want the second take's own text", kept)
	}
}

// A TEXT TO MERGE NEVER COSTS A CHANGE ITS ROOM, nor an older text its own where the
// record then cannot carry it: every change of the turn lands, what the set kept
// stays, and the text is named as kept nowhere.
//
// Mutations, each red: leave out a change for the text; make room in the set for a
// text before the record is packed; name it as if it were kept.
func TestATextToMergeNeverCostsAChangeItsRoom(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	applyTurn(t, w, turnOf(newTurnID(), memory("memory/a.md", nil, some("stands"))))
	for i := range 3 {
		old := strings.Repeat(fmt.Sprint(i), 80<<10)
		applyTurn(t, w, turnOf(newTurnID(), memory("memory/a.md", some("never given"), &old)))
	}
	lost := strings.Repeat("l", 90<<10)
	const many = 240
	files := []executorkeep.FileChange{memory("memory/a.md", some("never given"), &lost)}
	for i := range many {
		files = append(files, memory(fmt.Sprintf("memory/%s-%03d.md", strings.Repeat("n", 60), i), nil,
			some(fmt.Sprintf("note %d", i))))
	}
	res := applyTurn(t, w, turnOf(newTurnID(), files...))
	want := []executorkeep.LeftOut{{Path: "memory/a.md", Why: executorkeep.LeftChangedUnkept, Size: int64(len(lost))}}
	if got := len(harnessSet(t, n).Files); got != many+1 || !slices.Equal(res.LeftOut.Files, want) {
		t.Errorf("the set holds %d files and the take left out %+v; want all %d and the text alone", got, res.LeftOut,
			many+1)
	}
	if kept := unmergedOf(t, n); len(kept) != 3 || slices.ContainsFunc(kept, func(u executordomain.HarnessUnmerged) bool {
		return u.Digest == executorkeep.FileDigest(lost)
	}) {
		t.Errorf("a record with no room for it keeps %+v; want the three the set held", kept)
	}
}

// A TURN THAT LOSES MORE TEXTS THAN CAN BE KEPT STILL LANDS: past the count a set
// holds or the bytes one take keeps, the texts that fit are kept in path order, each
// other is named as kept nowhere, however many files are only counted, and a note
// nobody else touched is stored.
//
// Mutations, each red: keep every text of the turn's; name one past the bound as if
// it were kept; name only the first files left out.
func TestATurnThatLosesMoreTextsThanCanBeKeptStillLands(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ loses, size, keeps int }{
		"by count": {executorkeep.HarnessUnmergedMax + 1, 8, executorkeep.HarnessUnmergedMax},
		"by bytes": {4, 30 << 10, executordomain.HarnessInlineMaxBytes / (30 << 10)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			var stand, lose []executorkeep.FileChange
			for i := range tc.loses {
				path, said := fmt.Sprintf("memory/n%02d.md", i), fmt.Sprintf("%0*d", tc.size, i)
				stand = append(stand, memory(path, nil, some("stands")))
				lose = append(lose, memory(path, some("never given"), &said))
			}
			applyTurn(t, w, turnOf(newTurnID(), stand...))
			res := applyTurn(t, w, turnOf(newTurnID(), append(lose, memory("memory/new.md", nil, some("its own")))...))
			if f, held := fileIn(harnessSet(t, n), "memory/new.md"); !held || f.Content != "its own" {
				t.Errorf("the note nobody else touched is %+v; want it stored", f)
			}
			kept := unmergedTexts(t, n)
			for i, f := range lose {
				if _, ok := kept[f.Path]; ok != (i < tc.keeps) {
					t.Errorf("%s's text is kept: %t; want the first %d alone", f.Path, ok, tc.keeps)
				}
			}
			var nowhere []string
			for _, f := range res.LeftOut.Files {
				if f.Why == executorkeep.LeftChangedUnkept && f.Size == int64(tc.size) {
					nowhere = append(nowhere, f.Path)
				}
			}
			if want := lose[tc.keeps].Path; !slices.Equal(nowhere, []string{want}) ||
				len(res.LeftOut.Files)+res.LeftOut.More != tc.loses {
				t.Errorf("named as kept nowhere: %q of %+v; want %q alone, of %d", nowhere, res.LeftOut, want, tc.loses)
			}
		})
	}
}

// A TEXT LOST AGAIN IS AS NEW AS THE TURN THAT LOST IT, still the first one's: the
// next to go for a newer one is another, the oldest by when each was last lost.
//
// Mutations, each red: leave the row as old as it was; give it the later turn.
func TestATextLostAgainIsNotTheOldest(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	applyTurn(t, w, turnOf(newTurnID(), memory("memory/a.md", nil, some("stands")),
		memory("memory/b.md", nil, some("stands"))))
	again := memory("memory/a.md", some("never given"), some("lost again"))
	first := newTurnID()
	applyTurn(t, w, turnOf(first, again))
	other := func(i int) executorkeep.FileChange {
		return memory("memory/b.md", some("never given"), some(fmt.Sprintf("other %02d", i)))
	}
	for i := range executorkeep.HarnessUnmergedMax - 1 {
		applyTurn(t, w, turnOf(newTurnID(), other(i)))
	}
	// LOST WITH ONE MORE, and then before one more.
	for i, files := range [][]executorkeep.FileChange{{again, other(90)}, {other(91)}} {
		applyTurn(t, w, turnOf(newTurnID(), files...))
		texts := unmergedTexts(t, n)
		if len(texts["memory/a.md"]) != 1 || slices.Contains(texts["memory/b.md"], fmt.Sprintf("other %02d", i)) {
			t.Errorf("after take %d the set keeps %q; want the text lost again, and the oldest other gone", i+1, texts)
		}
	}
	for _, u := range unmergedOf(t, n) {
		if u.Path == "memory/a.md" && u.Turn != first {
			t.Errorf("the text lost again is turn %s's; want the first's, %s", u.Turn, first)
		}
	}
}

// ONLY A SKILL'S DIRECTORY NAMES THE TEXTS BELOW IT: a skill's delete takes them, gone
// already or not, as it takes the skill's files; another directory's is not found and
// takes nothing.
//
// Mutations, each red: take every text below any path; take only the text at the path.
func TestOnlyASkillsDirectoryNamesTheTextsBelowIt(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	const md, script = "skills/x/SKILL.md", "skills/x/scripts/run.sh"
	lose := func() {
		lost := turnOf(newTurnID(), skillFile(md, some("never given"), some("lost")),
			skillFile(script, some("never given"), some("lost")), memory("memory/a.md", some("never given"), some("lost")))
		lost.SetAt = readAt(t, n)
		applyTurn(t, w, lost)
		if got := unmergedTexts(t, n); len(got) != 3 {
			t.Fatalf("the premise: the set keeps %q; want three texts", got)
		}
	}
	applyTurn(t, w, turnOf(newTurnID(), skillFile(md, nil, some("stands")), skillFile(script, nil, some("stands")),
		memory("memory/a.md", nil, some("stands"))))
	lose()
	for _, dir := range []string{"memory", "skills", "skills/x/scripts"} {
		if _, err := w.RemoveHarnessFile(t.Context(), personDelete(dir, ""), "ana", "claude-code", dir, nil); !errors.Is(err,
			executordomain.ErrNotFound) {
			t.Errorf("a delete of the directory %s: %v; want not found", dir, err)
		}
	}
	if got := unmergedTexts(t, n); len(got) != 3 {
		t.Errorf("after directories' deletes the set keeps %q; want all three texts", got)
	}
	for _, gone := range []string{"with its skill", "its skill gone already"} {
		deletes(t, w, "skills/x")
		if got := unmergedTexts(t, n); len(got) != 1 || len(got["memory/a.md"]) != 1 {
			t.Errorf("%s: the set keeps %q; want the note's text alone", gone, got)
		}
		if gone == "with its skill" { // written again, and deleted by a run, which leaves the texts be
			applyTurn(t, w, turnOf(newTurnID(), skillFile(md, nil, some("stands")), skillFile(script, nil, some("stands"))))
			applyTurn(t, w, turnOf(newTurnID(), skillFile(md, some("stands"), nil), skillFile(script, some("stands"), nil)))
			lose()
		}
	}
}

// A SKILL BELOW ONE A PERSON DELETED IS ANOTHER, whether the set holds it or the turn made
// it: what a run loses of either is kept, and of the deleted one nothing is.
//
// Mutations, each red: judge a file by the nearest deleted skill above it; leave out the
// skills the set holds, or those the turn made.
func TestASkillBelowADeletedOneKeepsItsTexts(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	lost := func(path string) executorkeep.FileChange { return skillFile(path, some("never given"), some("lost")) }
	applyTurn(t, w, turnOf(newTurnID(), skillFile("skills/ops/SKILL.md", nil, some("s")),
		skillFile("skills/ops/release/SKILL.md", nil, some("s"))))
	deletes(t, w, "skills/ops")
	applyTurn(t, w, turnOf(newTurnID(), lost("skills/ops/a.md"), lost("skills/ops/release/a.md"),
		skillFile("skills/ops/made/SKILL.md", nil, some("s")), lost("skills/ops/made/a.md"),
		lost("skills/ops/other/SKILL.md")))
	if got := slices.Sorted(maps.Keys(unmergedTexts(t, n))); !slices.Equal(got,
		[]string{"skills/ops/made/a.md", "skills/ops/other/SKILL.md", "skills/ops/release/a.md"}) {
		t.Errorf("the set keeps the texts of %q; want those of the three skills below the deleted one", got)
	}
}

// A FILE KEPT BY ENTRIES KEEPS WHAT IT LOST TOO, whole, until the file goes: Hermes'
// notes, whose one entry two runs rewrote, the second applied late. Its last entry's
// delete is the file's, and takes the text.
//
// Mutations, each red: keep no text of a file merged by entry; leave the text when the
// last entry's delete takes the file.
func TestAFileKeptByEntriesKeepsWhatItLostUntilItGoes(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	const path = "memories/MEMORY.md"
	at := func(base, captured *string) executorkeep.FileChange {
		return change(path, executorkeep.BuiltinFormats()["hermes_memory_entries"], base, captured)
	}
	applyTurn(t, w, turnOf(newTurnID(), at(nil, some("given"))))
	applyTurn(t, w, turnOf(newTurnID(), at(some("given"), some("theirs"))))
	applyTurn(t, w, late(turnOf(newTurnID(), at(some("given"), some("mine")))))
	if got := unmergedTexts(t, n)[path]; !slices.Equal(got, []string{"mine"}) {
		t.Fatalf("the set keeps %q; want the late turn's text", got)
	}
	f, _ := fileIn(harnessSet(t, n), path)
	for _, e := range f.Entries {
		if _, err := w.RemoveHarnessEntry(t.Context(), personDelete(path, e.Key), "ana", "claude-code", path,
			e.Key); err != nil {
			t.Fatalf("delete entry %q: %v", e.Key, err)
		}
	}
	if _, held := fileIn(harnessSet(t, n), path); held || len(unmergedOf(t, n)) != 0 {
		t.Errorf("after its last entry's delete the file is held: %t, and the set keeps %+v; want neither", held,
			unmergedOf(t, n))
	}
}

// A TURN'S OLDER DRAFTS GIVE THEIR ROOM BEFORE ANY RUN'S ONLY COPY, whoever writes: kept
// while a note of the job waits, they would push out an earlier run's text at another
// run's take, or at the job's own next note.
//
// Mutations, each red: let the oldest go first; know the writer's own drafts alone, or
// those of the notes it writes now.
func TestATurnsOlderDraftsGoBeforeAnothersOnlyCopy(t *testing.T) {
	t.Parallel()
	const a, m, x = "memory/a.md", "memory/m.md", "memory/x.md"
	for name, own := range map[string]bool{"another run writes": false, "the job writes its next note": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			for _, path := range []string{a, m, x} {
				applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, some("given"))))
				applyTurn(t, w, turnOf(newTurnID(), memory(path, some("given"), some("stands"))))
			}
			applyTurn(t, w, turnOf(newTurnID(), memory(m, some("given"), some("an earlier run's"))))
			turn, last := newTurnID(), ""
			for i := range executorkeep.HarnessUnmergedMax - 1 {
				last = fmt.Sprint("draft ", i)
				ht := savedBy("l1", turn, true, memory(a, some("given"), &last))
				ht.Job.Waits = true
				applyTurn(t, w, ht)
			}
			if got := unmergedOf(t, n); len(got) != executorkeep.HarnessUnmergedMax {
				t.Fatalf("the set keeps %d texts beside it, want all it has room for", len(got))
			}
			next := turnOf(newTurnID(), memory(x, some("given"), some("refused")))
			if own {
				next = savedBy("l1", turn, true, memory(x, some("given"), some("refused")))
				next.Job.Waits = true
			}
			applyTurn(t, w, next)
			got := unmergedTexts(t, n)
			if !slices.Equal(got[m], []string{"an earlier run's"}) || !slices.Equal(got[x], []string{"refused"}) ||
				!slices.Contains(got[a], last) || slices.Contains(got[a], "draft 0") {
				t.Errorf("beside the set are %q; want the job's oldest draft gone, and no other text", got)
			}
		})
	}
}

// A NOTE'S OWN WORDS ARE NOT OVER WHILE ANOTHER'S STAND IN ITS PLACE: an earlier run's text
// put back word for word as the note, then refused, is that note's only copy, whatever the
// job says of it and of its end.
//
// Mutation, red: have the text go as the job says.
func TestATextIsNotOverWhereItsNoteStandsRefused(t *testing.T) {
	t.Parallel()
	const path, knew = "memory/deploy.md", "what the earlier run knew"
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, some("first"))))
	applyTurn(t, w, turnOf(newTurnID(), memory(path, some("first"), nil)))
	applyTurn(t, w, turnOf(newTurnID(), memory(path, some("first"), some(knew))))
	launched, turn := readAt(t, n), newTurnID()
	applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, some("another run's, meanwhile"))))
	save := func(running, past bool, files ...executorkeep.FileChange) {
		t.Helper()
		ht := savedBy("l1", turn, running, files...)
		ht.SetAt, ht.Open = launched, []string{path}
		if past {
			ht.Job.Past = []executordomain.HarnessUnmergedText{{Path: path, Digest: executorkeep.FileDigest(knew)}}
		}
		applyTurn(t, w, ht)
		if got := unmergedTexts(t, n)[path]; !slices.Equal(got, []string{knew}) {
			t.Fatalf("running %t, said to be over %t: beside the note is %q, want %q", running, past, got, knew)
		}
	}
	save(true, false, memory(path, nil, some(knew)))
	save(true, true)
	save(false, false, memory(path, nil, some(knew)))
}
