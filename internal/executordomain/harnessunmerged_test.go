package executordomain_test

import (
	"errors"
	"fmt"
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
// alone, a file another turn left as this one did, and one past what a record
// holds, which the left-out files name all the same.
//
// Mutations, each red: keep an index whole for a line of it; keep a text past the
// inline bound.
func TestWhatHasNoTextToMergeKeepsNone(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	line := func(said string) *string { return some("- memory/x.md " + said + "\n") }
	big := strings.Repeat("b", executordomain.HarnessInlineMaxBytes+1)
	base := []executorkeep.FileChange{index(nil, line("given")), memory("memory/big.md", nil, some("given")),
		memory("memory/gone.md", nil, some("given")), memory("memory/same.md", nil, some("given"))}
	applyTurn(t, w, turnOf(newTurnID(), base...))
	applyTurn(t, w, turnOf(newTurnID(), index(line("given"), line("theirs")),
		memory("memory/big.md", some("given"), some("theirs")), memory("memory/gone.md", some("given"), some("theirs")),
		memory("memory/same.md", some("given"), some("ours"))))
	res := applyTurn(t, w, late(turnOf(newTurnID(), index(line("given"), line("mine")),
		memory("memory/big.md", some("given"), some(big)), memory("memory/gone.md", some("given"), nil),
		memory("memory/same.md", some("given"), some("ours")))))
	if left := unmergedOf(t, n); left == nil || len(left) != 0 {
		t.Errorf("the set keeps %+v to merge; want an empty list", left)
	}
	if !slices.ContainsFunc(res.LeftOut.Files, func(f executorkeep.LeftOut) bool {
		return f.Path == "memory/big.md" && f.Why == executorkeep.LeftChangedMeanwhile && f.Size == int64(len(big))
	}) {
		t.Errorf("the text too large to keep is not named: %+v", res.LeftOut)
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
// answer a text not kept as deleted; leave the rows of a removed seat.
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
	lose("memory/a.md", "after the delete")
	if got := unmergedTexts(t, n)["memory/a.md"]; !slices.Equal(got, []string{"after the delete"}) {
		t.Fatalf("a text of a deleted file: %q; want it kept", got)
	}
	deletes(t, w, "memory/a.md")
	if got := unmergedTexts(t, n)["memory/a.md"]; len(got) != 0 {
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

// A TEXT TO MERGE NEVER COSTS A CHANGE ITS ROOM: where one record cannot hold both,
// every change of the turn lands and the text is named as left out alone.
//
// Mutation, red: leave out a change for the text.
func TestATextToMergeNeverCostsAChangeItsRoom(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	applyTurn(t, w, turnOf(newTurnID(), memory("memory/a.md", nil, some("stands"))))
	lost := strings.Repeat("l", 90<<10)
	const many = 240
	files := []executorkeep.FileChange{memory("memory/a.md", some("never given"), &lost)}
	for i := range many {
		files = append(files, memory(fmt.Sprintf("memory/%s-%03d.md", strings.Repeat("n", 60), i), nil,
			some(fmt.Sprintf("note %d", i))))
	}
	res := applyTurn(t, w, turnOf(newTurnID(), files...))
	want := []executorkeep.LeftOut{{Path: "memory/a.md", Why: executorkeep.LeftChangedMeanwhile, Size: int64(len(lost))}}
	if got := len(harnessSet(t, n).Files); got != many+1 || !slices.Equal(res.LeftOut.Files, want) {
		t.Errorf("the set holds %d files and the take left out %+v; want all %d and the text alone", got, res.LeftOut,
			many+1)
	}
	if kept := unmergedOf(t, n); len(kept) != 0 {
		t.Errorf("a record with no room for it keeps %+v", kept)
	}
}
