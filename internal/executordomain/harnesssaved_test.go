package executordomain_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// savedBy is turn's capture of files as a save of launch's job, or its final take.
func savedBy(launch, turn string, running bool, files ...executorkeep.FileChange) executordomain.HarnessTurn {
	t := turnOf(turn, files...)
	t.Job = &executordomain.HarnessJob{Launch: launch, Running: running}
	return t
}

// A JOB'S LATER SAVE IS JUDGED AGAINST ITS LAST ONE, not against what its launch
// restored: the box's base is the launch's for the whole job, so against that a
// job would meet its own earlier text as another run's and keep its first text.
//
// Mutations, each red: judge a save by the base it brings; keep no copy of a save;
// leave a job's copies past its final take.
func TestAJobsLaterSaveIsJudgedAgainstItsLast(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	const path = "memory/a.md"
	applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, some("launched with"))))
	turn := newTurnID()
	for _, text := range []string{"first save", "second save"} {
		if res := applyTurn(t, w, savedBy("l1", turn, true, memory(path, some("launched with"), some(text)))); !res.LeftOut.Empty() {
			t.Fatalf("the save of %q left out %+v", text, res.LeftOut)
		}
	}
	// PUT BACK TO THE LAUNCH'S TEXT, which the take's own base calls no change.
	applyTurn(t, w, savedBy("l1", turn, false, memory(path, some("second save"), some("launched with"))))
	if got := harnessSet(t, n).Files; len(got) != 1 || got[0].Digest != executorkeep.FileDigest("launched with") {
		t.Errorf("the set holds %+v; want the job's last text", got)
	}
	if kept := unmergedOf(t, n); len(kept) != 0 {
		t.Errorf("the job's own earlier texts are kept as %+v", kept)
	}
	// A FINAL TAKE ENDED THE COPIES: one more of the job is judged by its own base.
	res := applyTurn(t, w, savedBy("l1", turn, true, memory(path, some("second save"), some("late"))))
	if len(res.LeftOut.Files) != 1 || res.LeftOut.Files[0].Why != executorkeep.LeftChangedMeanwhile {
		t.Errorf("after the final take a save left out %+v; want it judged by the base it brings", res.LeftOut)
	}
}

// A TEXT THE AGENT WAS HANDED GIVES WAY TO WHAT IT WROTE, AND ONLY THAT ONE: not
// said to be merged, it is kept beside the set; said to be, it is not; and where a
// third run wrote since, nothing was seen, so what is stored stands.
//
// Mutations, each red: take a handed text without asking what is stored; drop the
// text replaced; keep it though the agent merged it; keep the job's own past text.
func TestATextTheAgentWasHandedGivesWayToItsOwn(t *testing.T) {
	t.Parallel()
	const path = "memory/a.md"
	digest := executorkeep.FileDigest
	for name, tc := range map[string]struct {
		handed string
		merged bool
		stored string
		beside []string
	}{
		"not merged yet": {handed: "theirs", stored: "both", beside: []string{"theirs"}},
		"merged":         {handed: "theirs", merged: true, stored: "both"},
		"written since":  {handed: "an older one", merged: true, stored: "theirs", beside: []string{"both"}},
		"handed nothing": {stored: "theirs", beside: []string{"both"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, some("launched with"))))
			applyTurn(t, w, turnOf(newTurnID(), memory(path, some("launched with"), some("theirs"))))
			turn := newTurnID()
			applyTurn(t, w, savedBy("l1", turn, true, memory(path, some("launched with"), some("ours"))))
			next := savedBy("l1", turn, true, memory(path, some("launched with"), some("both")))
			if tc.handed != "" {
				next.Job.Handed = map[string]executordomain.HandedText{path: {Digest: digest(tc.handed), Merged: tc.merged}}
				next.Job.Past = []executordomain.HarnessUnmergedText{{Path: path, Digest: digest("ours")}}
			}
			applyTurn(t, w, next)
			if got := harnessSet(t, n).Files[0].Digest; got != digest(tc.stored) {
				t.Errorf("the file is %s; want %q", got, tc.stored)
			}
			want := map[string]bool{}
			for _, text := range tc.beside {
				want[digest(text)] = true
			}
			kept := unmergedOf(t, n)
			for _, u := range kept {
				if !want[u.Digest] {
					t.Errorf("kept beside the set: %+v, which should have gone", u)
				}
			}
			if len(kept) != len(want) {
				t.Errorf("%d texts are kept beside the set, want %q", len(kept), tc.beside)
			}
		})
	}
}

// WHAT STANDS IN A SAVE'S PLACE IS ANSWERED WITH ITS TEXT, for the job's agent to
// merge, at that save and at one asked again whose answer was lost, which puts
// nothing more on the log; a note removed meanwhile is answered with none. The final
// take, which no agent reads, answers nothing.
//
// Mutations, each red: answer no text; answer the take too; publish the save asked
// again; answer a removed note's old text.
func TestASaveAnswersWhatStandsInItsPlace(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	const changed, removed = "memory/a.md", "memory/b.md"
	applyTurn(t, w, turnOf(newTurnID(), memory(changed, nil, some("launched")), memory(removed, nil, some("launched"))))
	applyTurn(t, w, turnOf(newTurnID(), memory(changed, some("launched"), some("theirs")),
		memory(removed, some("launched"), nil)))
	turn := newTurnID()
	ours := []executorkeep.FileChange{memory(changed, some("launched"), some("ours")),
		memory(removed, some("launched"), some("ours too"))}
	digest := executorkeep.FileDigest
	want := []executordomain.HarnessStanding{
		{Path: changed, Wrote: digest("ours"), Stored: digest("theirs"), Content: "theirs"},
		{Path: removed, Wrote: digest("ours too")}}
	first := applyTurn(t, w, savedBy("l1", turn, true, ours...))
	if !slices.Equal(first.Standing, want) {
		t.Errorf("the save answered %+v; want %+v", first.Standing, want)
	}
	again := applyTurn(t, w, savedBy("l1", turn, true, ours...))
	if !slices.Equal(again.Standing, want) || again.Version != 0 {
		t.Errorf("asked again it answered %+v at version %d; want the same texts and nothing on the log",
			again.Standing, again.Version)
	}
	if end := applyTurn(t, w, savedBy("l1", turn, false, ours...)); len(end.Standing) != 0 {
		t.Errorf("the final take answered %+v to nobody", end.Standing)
	}
}

// A TEXT AN EARLIER RUN LEFT COUNTS EACH RUN THAT WAS SHOWN IT and ended without
// merging it, so no launch shows it for ever; one that was not shown it, or that
// goes on, counts nothing.
//
// Mutations, each red: count no run; count a save; count every text of the set.
func TestARunShownATextAndLeavingItIsCounted(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	paths := []string{"memory/a.md", "memory/b.md"}
	for _, path := range paths {
		applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, some("launched"))))
		applyTurn(t, w, turnOf(newTurnID(), memory(path, some("launched"), some("theirs"))))
		applyTurn(t, w, turnOf(newTurnID(), memory(path, some("launched"), some("left"))))
	}
	shown := []executordomain.HarnessUnmergedText{{Path: paths[0], Digest: executorkeep.FileDigest("left")}}
	for run := 1; run <= executorkeep.HarnessUnmergedRuns; run++ {
		launch, turn := fmt.Sprintf("l%d", run), newTurnID()
		for _, running := range []bool{true, false} {
			take := savedBy(launch, turn, running, memory("memory/c.md", nil, some(launch)))
			take.Job.Shown = shown
			applyTurn(t, w, take)
			want := run
			if running {
				want--
			}
			for _, u := range unmergedOf(t, n) {
				if counted := map[bool]int{true: want}[u.Path == paths[0]]; u.Shown != counted {
					t.Errorf("run %d (still running: %t): %s was shown to %d runs, want %d", run, running, u.Path,
						u.Shown, counted)
				}
			}
			// WHAT A LAUNCH SHOWS is every text not shown to enough runs, its words with it.
			open, err := n.reader().HarnessOpen(t.Context(), "ana", "claude-code", stale)
			if err != nil {
				t.Fatal(err)
			}
			shows := slices.ContainsFunc(open.Texts, func(u executordomain.HarnessUnmerged) bool {
				return u.Path == paths[0] && u.Content == "left"
			})
			if shows != (want < executorkeep.HarnessUnmergedRuns) || !open.Complete {
				t.Errorf("after run %d (still running: %t) a launch shows %+v", run, running, open.Texts)
			}
		}
	}
}

// A NOTE A PERSON DELETED CAN BE WRITTEN AGAIN by a job that was told of it, with the
// very text it had saved; one that was not told leaves it deleted.
//
// Mutation: judge the note written again against the copy saved before the delete.
func TestANoteDeletedMeanwhileIsWrittenAgainOnceTheJobWasTold(t *testing.T) {
	t.Parallel()
	const path = "memory/a.md"
	for _, told := range []bool{false, true} {
		t.Run(fmt.Sprintf("told %t", told), func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			turn := newTurnID()
			applyTurn(t, w, savedBy("l1", turn, true, memory(path, nil, some("needed"))))
			applyTurn(t, w, turnOf(newTurnID(), memory(path, some("needed"), nil)))
			again := savedBy("l1", turn, true, memory(path, nil, some("needed")))
			if told {
				again.Job.Handed = map[string]executordomain.HandedText{path: {Merged: true}}
			}
			applyTurn(t, w, again)
			if got := len(harnessSet(t, n).Files); (got == 1) != told {
				t.Errorf("the set holds %d files", got)
			}
		})
	}
}

// AN INDEX THE JOB LEFT THAT NO LONGER SPLITS TAKES THE PLACE OF THE ONE IT SAVED,
// though the two differ: what is stored keeps its own order, and nobody wrote it
// since. Where another run did, the job's is left out.
//
// Mutation: judge it by what the box held at the save, and it is always left out.
func TestAnIndexThatNoLongerSplitsReplacesTheOneItsJobSaved(t *testing.T) {
	t.Parallel()
	const a, b, c = "- [A](a.md)\n", "- [B](b.md)\n", "- [C](c.md)\n"
	entry := func(base, captured string) executorkeep.FileChange {
		return change("MEMORY.md", executorkeep.ClaudeMemoryIndex, some(base), some(captured))
	}
	for _, another := range []bool{false, true} {
		t.Run(fmt.Sprintf("another wrote since %t", another), func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			applyTurn(t, w, turnOf(newTurnID(), change("MEMORY.md", executorkeep.ClaudeMemoryIndex, nil, some(a+b))))
			turn := newTurnID()
			applyTurn(t, w, savedBy("l1", turn, true, entry(b+a, b+a+c))) // the box's own order
			if got := harnessSet(t, n).Files[0].Digest; got == executorkeep.FileDigest(b+a+c) {
				t.Fatal("the case's stored index is in the box's order, so it holds nothing")
			}
			if another {
				applyTurn(t, w, turnOf(newTurnID(), entry(a+b+c, a+b+c+"- [D](d.md)\n")))
			}
			last := b + a + c + a
			res := applyTurn(t, w, savedBy("l1", turn, true, entry(b+a, last)))
			if took := harnessSet(t, n).Files[0].Digest == executorkeep.FileDigest(last); took == another ||
				res.LeftOut.Empty() == another {
				t.Errorf("the job's index was taken: %t, leaving out %+v", took, res.LeftOut)
			}
		})
	}
}

// A RUN THAT WAS CUT OFF REMOVES NO LINE OF A NOTE THAT STANDS, one it saved while it
// worked included: its index may be half written. A deleted note's line goes with the
// note, and a run that ended by itself removes what it removed.
//
// Mutations, each red: judge a cut job's index as an ended one's; keep the line of a
// note the job deleted.
func TestACutRunsIndexDropsNoLineOfANoteThatStands(t *testing.T) {
	t.Parallel()
	const a, b, c = "- [A](a.md)\n", "- [B](b.md)\n", "- [C](c.md)\n"
	entry := func(base, captured string) executorkeep.FileChange {
		return change("MEMORY.md", executorkeep.ClaudeMemoryIndex, some(base), some(captured))
	}
	for cut, want := range map[bool]string{true: a + c, false: a} {
		t.Run(fmt.Sprintf("cut %t", cut), func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			applyTurn(t, w, turnOf(newTurnID(), memory("a.md", nil, some("a")), memory("b.md", nil, some("b")),
				change("MEMORY.md", executorkeep.ClaudeMemoryIndex, nil, some(a+b))))
			turn := newTurnID()
			applyTurn(t, w, savedBy("l1", turn, true, memory("c.md", nil, some("c")), entry(a+b, a+b+c)))
			last := savedBy("l1", turn, false, memory("b.md", some("b"), nil), entry(a+b, a))
			last.Job.Cut = cut
			applyTurn(t, w, last)
			for _, f := range harnessSet(t, n).Files {
				if f.Path == "MEMORY.md" && f.Digest != executorkeep.FileDigest(want) {
					t.Errorf("the index kept is not %q", want)
				}
			}
		})
	}
}

// A TEXT REFUSED ONCE IS LEFT BESIDE THE SET ONCE: deleted there by a person, the job
// that still has it does not leave it again, by a save or by its final take. What it
// writes since is another text; and one the record had no room for was never left, so
// the next save leaves it.
//
// Mutations, each red: leave a refused text again; call one refused that the record
// did not carry; forget the refusal with the job's next save.
func TestATextRefusedOnceIsLeftBesideTheSetOnce(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	const path = "memory/a.md"
	turn := newTurnID()
	save := func(running bool, says string, more ...executorkeep.FileChange) {
		t.Helper()
		applyTurn(t, w, savedBy("l1", turn, running, append(more, memory(path, some("given"), &says))...))
	}
	keeps := func(when string, want ...string) {
		t.Helper()
		if got := unmergedTexts(t, n)[path]; !slices.Equal(got, want) {
			t.Fatalf("%s the set keeps %.40q; want %.40q", when, got, want)
		}
	}
	applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, some("given"))))
	applyTurn(t, w, turnOf(newTurnID(), memory(path, some("given"), some("theirs"))))
	save(true, "ours")
	keeps("after the save", "ours")
	if err := removeUnmerged(t, w, path, executorkeep.FileDigest("ours")); err != nil {
		t.Fatal(err)
	}
	save(true, "ours", memory("memory/b.md", nil, some("another note")))
	keeps("after a person deleted the text and the job saved once more")
	big := strings.Repeat("b", 90<<10)
	var notes []executorkeep.FileChange
	for i := range 240 {
		notes = append(notes, memory(fmt.Sprintf("memory/%s-%03d.md", strings.Repeat("n", 60), i), nil, some(fmt.Sprint(i))))
	}
	save(true, big, notes...)
	keeps("after a save with no room for it")
	save(true, big)
	keeps("after the next one", big)
	if err := removeUnmerged(t, w, path, executorkeep.FileDigest(big)); err != nil {
		t.Fatal(err)
	}
	save(false, big)
	keeps("after the final take")
}

// WHO DELETED A NOTE DECIDES WHAT BECOMES OF A RUN'S TEXT OF IT: a person's delete
// stands, so the text is kept nowhere and the job is told a person did it; another run
// may only have moved what the note said, so the text is kept for the next run. A
// person's delete of a note a run had deleted already is the person's, and one the job
// was launched before stays so for it, though the note was written again since.
//
// Mutations, each red: keep a text a person's delete stands against; drop one another
// run's stands against; let the first delete decide; forget a person's delete once the
// file is written again; ask no job when it was launched.
func TestWhoDeletedANoteDecidesWhatBecomesOfARunsText(t *testing.T) {
	t.Parallel()
	const path = "memory/a.md"
	run := func(files ...executorkeep.FileChange) func(*testing.T, *executordomain.Writer) {
		return func(t *testing.T, w *executordomain.Writer) { applyTurn(t, w, turnOf(newTurnID(), files...)) }
	}
	person := func(t *testing.T, w *executordomain.Writer) { deletes(t, w, path) }
	gone, theirs := memory(path, some("given"), nil), memory(path, some("never given"), some("another's"))
	again, gone2 := memory(path, nil, some("given")), memory(path, some("given"), nil)
	for name, tc := range map[string]struct {
		deletes  []func(*testing.T, *executordomain.Writer)
		launched int // after how many of them
		byPerson bool
		keeps    []string
	}{
		"another run":                       {deletes: []func(*testing.T, *executordomain.Writer){run(gone)}, keeps: []string{"ours"}},
		"a person":                          {deletes: []func(*testing.T, *executordomain.Writer){person}, byPerson: true},
		"another run, then a person":        {deletes: []func(*testing.T, *executordomain.Writer){run(gone), run(theirs), person}, byPerson: true},
		"a person, written again, then run": {deletes: []func(*testing.T, *executordomain.Writer){person, run(again), run(gone2)}, byPerson: true},
		"launched after a person, then run": {deletes: []func(*testing.T, *executordomain.Writer){person, run(again), run(gone2)}, launched: 2, keeps: []string{"ours"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			turn := newTurnID()
			applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, some("given"))))
			var launched int64
			for i, d := range tc.deletes {
				if i == tc.launched {
					launched = readAt(t, n)
				}
				d(t, w)
			}
			save := func(running bool) executordomain.HarnessResult {
				turn := savedBy("l1", turn, running, memory(path, some("given"), some("ours")))
				turn.SetAt = launched
				return applyTurn(t, w, turn)
			}
			res := save(true)
			if len(res.Standing) != 1 || res.Standing[0].Stored != "" || (res.Standing[0].Deleted != 0) != tc.byPerson {
				t.Errorf("the save answered %+v; want the note gone, by a person: %t", res.Standing, tc.byPerson)
			}
			save(false)
			if got := unmergedTexts(t, n)[path]; !slices.Equal(got, tc.keeps) {
				t.Errorf("the set keeps %q; want %q", got, tc.keeps)
			}
			if _, held := fileIn(harnessSet(t, n), path); held {
				t.Error("the deleted note is back")
			}
		})
	}
}

// A SAVE KEEPS THE LINE OF A NOTE THAT STANDS, and says it does: the index a run is
// rewriting may be about to hold the line again, so no save takes it away, whether the
// launch gave it or the run wrote it itself. Once the run ended by itself the line it
// lost goes, though its index is as the save sent it; cut off, it stays; and a note the
// run deleted takes its line along.
//
// Mutations, each red: let a save drop the line; leave the line out of the job's copy;
// keep the digest the box has of it; keep the line of a deleted note; put the same
// save on the log twice.
func TestASaveKeepsTheLineOfANoteThatStands(t *testing.T) {
	t.Parallel()
	const a, b, c = "- [A](a.md)\n", "- [B](b.md)\n", "- [C](c.md)\n"
	index := func(captured string) executorkeep.FileChange {
		return change("MEMORY.md", executorkeep.ClaudeMemoryIndex, some(a+b), some(captured))
	}
	for name, tc := range map[string]struct {
		cut   bool
		notes []executorkeep.FileChange
		want  string
	}{
		"the run ended":       {want: a},
		"the run was cut off": {cut: true, want: a + b + c},
		"cut off, its note deleted": {cut: true, notes: []executorkeep.FileChange{memory("b.md", some("b"), nil)},
			want: a + c},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			holds := func(when, want string) {
				t.Helper()
				if f, _ := fileIn(harnessSet(t, n), "MEMORY.md"); f.Digest != executorkeep.FileDigest(want) {
					t.Fatalf("%s the index is not %q", when, want)
				}
			}
			applyTurn(t, w, turnOf(newTurnID(), memory("a.md", nil, some("a")), memory("b.md", nil, some("b")),
				change("MEMORY.md", executorkeep.ClaudeMemoryIndex, nil, some(a+b))))
			turn, launched := newTurnID(), readAt(t, n)
			applyTurn(t, w, savedBy("l1", turn, true, memory("c.md", nil, some("c")), index(a+b+c)))
			applyTurn(t, w, savedBy("l1", turn, true, index(a)))
			if again := applyTurn(t, w, savedBy("l1", turn, true, index(a))); again.Version != 0 {
				t.Errorf("the same save asked again is on the log at version %d", again.Version)
			}
			holds("after two saves without two lines", a+b+c)
			last := savedBy("l1", turn, false, append(tc.notes, index(a))...)
			last.SetAt, last.Job.Cut = launched, tc.cut
			applyTurn(t, w, last)
			holds("after the final take", tc.want)
		})
	}
}

// THE LINE OF A NOTE A SAVE REMOVED IS NOT KEPT AS THE JOB'S: another run that writes the
// note again, with its line, keeps both, whatever the job's final take still lacks.
//
// Mutation, red: say the job's copy holds the line of a note its save removed.
func TestANoteAnotherRunWritesAgainKeepsItsLine(t *testing.T) {
	t.Parallel()
	const a, b = "- [A](a.md)\n", "- [B](b.md)\n"
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	index := func(base, captured string) executorkeep.FileChange {
		return change("MEMORY.md", executorkeep.ClaudeMemoryIndex, some(base), some(captured))
	}
	applyTurn(t, w, turnOf(newTurnID(), memory("a.md", nil, some("a")), memory("b.md", nil, some("b")),
		change("MEMORY.md", executorkeep.ClaudeMemoryIndex, nil, some(a+b))))
	turn := newTurnID()
	applyTurn(t, w, savedBy("l1", turn, true, memory("b.md", some("b"), nil), index(a+b, a)))
	applyTurn(t, w, turnOf(newTurnID(), memory("b.md", nil, some("b once more")), index(a, a+b)))
	applyTurn(t, w, savedBy("l1", turn, false, index(a+b, a)))
	if f, _ := fileIn(harnessSet(t, n), "MEMORY.md"); f.Digest != executorkeep.FileDigest(a+b) {
		t.Errorf("the index lost the line of a note another run wrote again: %+v", f)
	}
}

// THE LINE OF A NOTE THE RUN NEVER HAD IS NOT ITS TO TAKE, though its own index had one of
// that name: its own text was held back for a person's delete, and once told it took its
// copy and the line away, while another run wrote the note anew. Of a note it was given,
// its end takes the line.
//
// Mutations, each red: call a note another's by a saved copy alone; call each one that.
func TestARunsEndLeavesTheLineOfANoteItNeverHad(t *testing.T) {
	t.Parallel()
	const a, d, index, note = "- [A](a.md)\n", "- [D](d.md)\n", "memory/MEMORY.md", "memory/d.md"
	entry := func(base, captured string) executorkeep.FileChange {
		return change(index, executorkeep.ClaudeMemoryIndex, some(base), some(captured))
	}
	for _, given := range []bool{false, true} {
		t.Run(fmt.Sprintf("given %t", given), func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			launch, want, turn := a, a+d, newTurnID()
			applyTurn(t, w, turnOf(newTurnID(), memory("memory/a.md", nil, some("a")),
				change(index, executorkeep.ClaudeMemoryIndex, nil, some(a))))
			theirs := turnOf(newTurnID(), memory(note, nil, some("theirs")), entry(a, a+d))
			if given {
				launch, want = a+d, a
				applyTurn(t, w, theirs)
			}
			launched := readAt(t, n)
			save := func(running bool, files ...executorkeep.FileChange) executordomain.HarnessResult {
				ht := savedBy("l1", turn, running, files...)
				ht.SetAt = launched
				if !given {
					ht.Open = []string{note} // an earlier run's text of it, the note itself gone
				}
				return applyTurn(t, w, ht)
			}
			if !given {
				applyTurn(t, w, turnOf(newTurnID(), memory(note, nil, some("a third's")), entry(a, a+d)))
				deletes(t, w, note)
				if res := save(true, memory(note, nil, some("ours")), entry(a, a+d)); len(res.Standing) != 1 ||
					res.Standing[0].Deleted == 0 {
					t.Fatalf("the premise: its text is held back, answered %+v", res.Standing)
				}
				applyTurn(t, w, theirs)
			}
			save(true, entry(launch, a))
			save(false, entry(a+d, a))
			if f, _ := fileIn(harnessSet(t, n), index); f.Digest != executorkeep.FileDigest(want) {
				t.Errorf("after the run's end the index is not %q", want)
			}
		})
	}
}

// A NOTE WRITTEN OVER ANOTHER RUN'S BRINGS ITS LINE, where that one had none: the job's
// index, saved with its refused text, has named it since. Refused still, the line waits
// with it; and one a person took out since the launch stays out.
//
// Mutations, each red: ask of the note's version alone; let the line back over a person's
// delete of it.
func TestAMergedNoteBringsItsLine(t *testing.T) {
	t.Parallel()
	const a, b, index, note = "- [A](a.md)\n", "- [B](b.md)\n", "memory/MEMORY.md", "memory/b.md"
	for name, tc := range map[string]struct {
		handed, entry bool
		want          string
	}{
		"merged": {handed: true, want: a + b}, "refused again": {want: a},
		"its line deleted since": {handed: true, entry: true, want: a},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			line := func(base, captured string) executorkeep.FileChange {
				return change(index, executorkeep.ClaudeMemoryIndex, some(base), some(captured))
			}
			given := a
			if tc.entry {
				given = a + b
			}
			applyTurn(t, w, turnOf(newTurnID(), memory("memory/a.md", nil, some("a")),
				change(index, executorkeep.ClaudeMemoryIndex, nil, &given)))
			launched, turn := readAt(t, n), newTurnID()
			applyTurn(t, w, turnOf(newTurnID(), memory(note, nil, some("theirs"))))
			if tc.entry {
				if _, err := w.RemoveHarnessEntry(t.Context(), personDelete(index, "b.md"), "ana", "claude-code", index,
					"b.md"); err != nil {
					t.Fatal(err)
				}
			}
			save := func(says string, handed bool) {
				ht := savedBy("l1", turn, true, memory(note, nil, &says), line(given, a+b))
				ht.SetAt = launched
				if handed {
					ht.Job.Handed = map[string]executordomain.HandedText{note: {Digest: executorkeep.FileDigest("theirs"),
						Merged: true}}
				}
				applyTurn(t, w, ht)
			}
			save("ours", false)
			save("ours and theirs", tc.handed)
			if f, _ := fileIn(harnessSet(t, n), index); f.Digest != executorkeep.FileDigest(tc.want) {
				t.Errorf("the index holds %q, want %q", f.Content, tc.want)
			}
		})
	}
}

// AN INDEX THAT STANDS IN A SAVE'S PLACE IS ANSWERED BY THE LINES THE JOB'S LACKS, each of
// a note that stands: one that does not split merges whole, and all of it would bring
// older lines back. Where the job's lacks none it says so.
//
// Mutations, each red: answer the stored index whole; answer the line of a gone note; say
// nothing of an index that lacks no line.
func TestAnIndexIsAnsweredByTheLinesItLacks(t *testing.T) {
	t.Parallel()
	const a, b, c = "- [A](a.md)\n", "- [B](b.md)\n", "- [C](c.md)\n"
	const twice = a + c + "- [A once more](a.md)\n- [Gone](gone.md)\n"
	for name, tc := range map[string]struct{ mine, want string }{
		"it lacks one":  {mine: a + b, want: c},
		"it lacks none": {mine: a + b + c},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			index := func(base *string, captured string) executorkeep.FileChange {
				return change("memory/MEMORY.md", executorkeep.ClaudeMemoryIndex, base, some(captured))
			}
			applyTurn(t, w, turnOf(newTurnID(), memory("memory/a.md", nil, some("a")), index(nil, a)))
			applyTurn(t, w, turnOf(newTurnID(), memory("memory/c.md", nil, some("c")), index(some(a), twice)))
			res := applyTurn(t, w, savedBy("l1", newTurnID(), true, memory("memory/b.md", nil, some("b")),
				index(some(a), tc.mine)))
			if len(res.Standing) != 1 || res.Standing[0].Path != "memory/MEMORY.md" || !res.Standing[0].Lines ||
				res.Standing[0].Stored != executorkeep.FileDigest(twice) || res.Standing[0].Content != tc.want {
				t.Errorf("the save was answered %+v; want the index's lines %q", res.Standing, tc.want)
			}
		})
	}
}

// A TEXT STAYS BESIDE THE SET UNTIL THE NOTE THAT HOLDS IT IS IN IT: a job that merged it
// into a note its capture left out, by name or past what it names, has it in its box
// alone; into which it did nobody knows, so any holds it. One that merged it into the
// note as stored is done with it.
//
// Mutations, each red: take every merged text for landed; pass over the files counted
// without a name; ask of the note at its path alone.
func TestAMergedTextStaysUntilItsNoteIsKept(t *testing.T) {
	t.Parallel()
	const path = "memory/a.md"
	for name, tc := range map[string]struct {
		left  executorkeep.LeftOuts
		files []executorkeep.FileChange
		stays bool
	}{
		"left out by name": {left: executorkeep.LeftOuts{Files: []executorkeep.LeftOut{{Path: path,
			Why: executorkeep.LeftTooLarge}}}, stays: true},
		"left out unnamed":    {left: executorkeep.LeftOuts{More: 1}, stays: true},
		"another left out":    {left: executorkeep.LeftOuts{Files: []executorkeep.LeftOut{{Path: "memory/b.md", Why: executorkeep.LeftTooLarge}}}, stays: true},
		"another as given":    {left: executorkeep.LeftOuts{Files: []executorkeep.LeftOut{{Path: "memory/b.md", Why: executorkeep.LeftNeverCarried}}}},
		"the note is as kept": {},
		"the note is written": {files: []executorkeep.FileChange{memory(path, some("theirs"), some("both"))}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			for _, change := range []executorkeep.FileChange{memory(path, nil, some("launched")),
				memory(path, some("launched"), some("theirs")), memory(path, some("launched"), some("left"))} {
				applyTurn(t, w, turnOf(newTurnID(), change))
			}
			take := savedBy("l1", newTurnID(), false, tc.files...)
			take.LeftOut, take.SetAt = tc.left, readAt(t, n)
			take.Job.Past = []executordomain.HarnessUnmergedText{{Path: path, Digest: executorkeep.FileDigest("left")}}
			applyTurn(t, w, take)
			if got := len(unmergedOf(t, n)) == 1; got != tc.stays {
				t.Errorf("the merged text is kept beside the set: %t, want %t", got, tc.stays)
			}
		})
	}
}

// A JOB KEEPS ONE TEXT OF A NOTE BESIDE THE SET, its newest there was room for: its
// drafts take no other run's room, and one the set has no room for costs no older one.
// While a note of its own waits each draft stays, and past the room the oldest of those
// goes, never another run's.
//
// Mutations, each red: keep every draft; drop the older for one with no room, by size or
// by its record; forget the older once a newer had no room; have the oldest text go,
// whoever's.
func TestAJobsNewerTextTakesThePlaceOfItsOlder(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	paths := []string{"memory/a.md", "memory/m.md", "memory/x.md"}
	for _, path := range paths {
		applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, some("given"))))
		applyTurn(t, w, turnOf(newTurnID(), memory(path, some("given"), some("stands"))))
	}
	applyTurn(t, w, turnOf(newTurnID(), memory(paths[1], some("given"), some("an earlier run's"))))
	applyTurn(t, w, savedBy("l2", newTurnID(), true, memory(paths[2], some("given"), some("a running job's"))))
	turn := newTurnID()
	keeps := func(when, draft string) {
		t.Helper()
		want := map[string][]string{paths[0]: {draft}, paths[1]: {"an earlier run's"}, paths[2]: {"a running job's"}}
		if got := unmergedTexts(t, n); !maps.EqualFunc(got, want, slices.Equal) {
			t.Fatalf("%s the set keeps %.60q beside it; want %.60q", when, got, want)
		}
	}
	save := func(says string, more ...executorkeep.FileChange) {
		t.Helper()
		res := applyTurn(t, w, savedBy("l1", turn, true, append(more, memory(paths[0], some("given"), &says))...))
		for _, f := range res.LeftOut.Files {
			if f.Why == executorkeep.LeftUnmergedEvicted {
				t.Fatalf("the save of %.20q dropped %+v", says, f)
			}
		}
	}
	for i := range executorkeep.HarnessUnmergedMax + 8 {
		save(fmt.Sprint("draft ", i))
	}
	last := fmt.Sprint("draft ", executorkeep.HarnessUnmergedMax+7)
	keeps("after the drafts", last)
	save(strings.Repeat("b", executordomain.HarnessInlineMaxBytes+1))
	keeps("after a draft past a record", last)
	var notes []executorkeep.FileChange
	for i := range 240 {
		notes = append(notes, memory(fmt.Sprintf("memory/%s-%03d.md", strings.Repeat("n", 60), i), nil, some(fmt.Sprint(i))))
	}
	save(strings.Repeat("c", 90<<10), notes...)
	keeps("after a draft its record had no room for", last)
	save("the next draft")
	keeps("after the next one", "the next draft")
	for i := range executorkeep.HarnessUnmergedMax + 2 {
		says := fmt.Sprint("waiting ", i)
		waits := savedBy("l1", turn, true, memory(paths[0], some("given"), &says))
		waits.Job.Waits = true
		applyTurn(t, w, waits)
	}
	got := unmergedTexts(t, n)
	if len(got[paths[0]]) != executorkeep.HarnessUnmergedMax-2 || len(got[paths[1]]) != 1 || len(got[paths[2]]) != 1 {
		t.Errorf("while a note waits the set keeps %d drafts beside %q and %q; want two fewer than it has room for, and both",
			len(got[paths[0]]), got[paths[1]], got[paths[2]])
	}
}

// WHY A TEXT WENT DECIDES WHETHER ITS JOB'S END LEAVES IT AGAIN: one that gave its room
// to newer ones, or to a draft of another job that wrote the same, was read by nobody;
// one merged or deleted is done with.
//
// Mutations, each red: put none back; put each back; say nothing to the other jobs.
func TestOnlyATextThatWentForRoomIsLeftAgain(t *testing.T) {
	t.Parallel()
	const path = "memory/x.md"
	left := executordomain.HarnessUnmergedText{Path: path, Digest: executorkeep.FileDigest("left")}
	crowd := func(t *testing.T, w *executordomain.Writer) {
		for i := range executorkeep.HarnessUnmergedMax {
			applyTurn(t, w, turnOf(newTurnID(), memory("memory/b.md", some("given"), some(fmt.Sprint("other ", i)))))
		}
	}
	merge := func(t *testing.T, w *executordomain.Writer) {
		other := savedBy("l3", newTurnID(), false, memory(path, some("stands"), some("merged")))
		other.Job.Past = []executordomain.HarnessUnmergedText{left}
		applyTurn(t, w, other)
	}
	for name, tc := range map[string]struct {
		before, after func(*testing.T, *executordomain.Writer)
		again         bool
	}{
		"for room": {after: crowd, again: true},
		"merged":   {after: merge},
		"deleted": {after: func(t *testing.T, w *executordomain.Writer) {
			if err := removeUnmerged(t, w, path, left.Digest); err != nil {
				t.Fatal(err)
			}
		}},
		"for room, left by another, merged": {after: func(t *testing.T, w *executordomain.Writer) {
			crowd(t, w)
			applyTurn(t, w, turnOf(newTurnID(), memory(path, some("given"), some("left"))))
			merge(t, w)
		}},
		"for another job's draft": {before: func(t *testing.T, w *executordomain.Writer) {
			applyTurn(t, w, savedBy("l1", "00000000-0000-4000-8000-000000000001", true, memory(path, some("given"), some("left"))))
		}, after: func(t *testing.T, w *executordomain.Writer) {
			applyTurn(t, w, savedBy("l1", "00000000-0000-4000-8000-000000000001", true, memory(path, some("given"), some("draft"))))
		}, again: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			for _, at := range []string{path, "memory/b.md"} {
				applyTurn(t, w, turnOf(newTurnID(), memory(at, nil, some("given"))))
				applyTurn(t, w, turnOf(newTurnID(), memory(at, some("given"), some("stands"))))
			}
			if tc.before != nil {
				tc.before(t, w)
			}
			turn, change := newTurnID(), memory(path, some("given"), some("left"))
			applyTurn(t, w, savedBy("l2", turn, true, change))
			tc.after(t, w)
			if got := unmergedTexts(t, n)[path]; slices.Contains(got, "left") {
				t.Fatalf("the premise: the text is still kept: %q", got)
			}
			applyTurn(t, w, savedBy("l2", turn, false, change))
			if got := unmergedTexts(t, n)[path]; slices.Contains(got, "left") != tc.again {
				t.Errorf("after the job's end the set keeps %q; want the text again: %t", got, tc.again)
			}
		})
	}
}

// A TEXT MERGED IS THE ONE MERGED, not the draft in its place by then: a run that merged
// the older leaves the newer to the next run; and a text two jobs wrote stays while the
// one that left it first has it. A newer draft waits for its own note as any text does.
//
// Mutations, each red: take a merge of the file's any text for this one's; let a job's
// draft replace a text another turn left; take a draft for landed with its note left out.
func TestAReplacedDraftIsNotTheOneMerged(t *testing.T) {
	t.Parallel()
	const path = "memory/a.md"
	key := func(text string) []executordomain.HarnessUnmergedText {
		return []executordomain.HarnessUnmergedText{{Path: path, Digest: executorkeep.FileDigest(text)}}
	}
	rig := func(t *testing.T) (*writeNode, *executordomain.Writer, func(string, bool, string)) {
		n := newWriteNode(t, openExecutorLog(t), "node-a")
		objects, _ := sessionStore(t, "k1")
		w := harnessWriter(t, n, objects)
		applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, some("given"))))
		applyTurn(t, w, turnOf(newTurnID(), memory(path, some("given"), some("stands"))))
		turns := map[string]string{"l1": newTurnID(), "l2": newTurnID()}
		return n, w, func(launch string, running bool, says string) {
			t.Helper()
			applyTurn(t, w, savedBy(launch, turns[launch], running, memory(path, some("given"), &says)))
		}
	}
	keeps := func(t *testing.T, n *writeNode, want ...string) {
		t.Helper()
		if got := unmergedTexts(t, n)[path]; !slices.Equal(got, want) {
			t.Errorf("the set keeps %q beside it; want %q", got, want)
		}
	}
	t.Run("merged by another run", func(t *testing.T) {
		t.Parallel()
		n, w, save := rig(t)
		save("l1", true, "draft 1")
		save("l1", true, "draft 2")
		merged := savedBy("l3", newTurnID(), false, memory(path, some("stands"), some("stands and draft 1")))
		merged.Job.Past = key("draft 1")
		applyTurn(t, w, merged)
		keeps(t, n, "draft 2")
		open, err := n.reader().HarnessOpen(t.Context(), "ana", "claude-code", stale)
		if err != nil || len(open.Texts) != 1 || open.Texts[0].Content != "draft 2" || open.Texts[0].Shown != 0 {
			t.Errorf("the next launch shows %+v, %v; want the newer draft", open.Texts, err)
		}
	})
	t.Run("another turn's", func(t *testing.T) {
		t.Parallel()
		n, _, save := rig(t)
		save("l2", true, "same")
		save("l2", false, "same")
		save("l1", true, "same")
		save("l1", true, "a draft")
		got := unmergedTexts(t, n)[path]
		slices.Sort(got)
		if !slices.Equal(got, []string{"a draft", "same"}) {
			t.Errorf("the set keeps %q beside it; want the ended run's text too", got)
		}
	})
	t.Run("waits for its note", func(t *testing.T) {
		t.Parallel()
		n, w, save := rig(t)
		save("l1", true, "draft 1")
		save("l1", true, "draft 2")
		end := savedBy("l1", newTurnID(), false)
		end.LeftOut = executorkeep.LeftOuts{Files: []executorkeep.LeftOut{{Path: path, Why: executorkeep.LeftTooLarge}}}
		end.Job.Past = append(key("draft 1"), key("draft 2")...)
		applyTurn(t, w, end)
		keeps(t, n, "draft 2")
	})
}

// A TEXT THE JOB SAYS ITS NOTE HOLDS IS NOT KEPT AS ONE IT REPLACED UNMERGED, though it is
// both: its own first text, which another run then wrote the note as. A record that drops
// and keeps one text is none.
//
// Mutation, red: keep every replaced text the agent did not say it merged.
func TestAReplacedTextTheNoteHoldsIsNotKept(t *testing.T) {
	t.Parallel()
	const path = "memory/a.md"
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	theirs, turn := newTurnID(), newTurnID()
	applyTurn(t, w, savedBy("l2", theirs, true, memory(path, nil, some("theirs"))))
	applyTurn(t, w, savedBy("l1", turn, true, memory(path, nil, some("ours"))))
	merged := savedBy("l2", theirs, true, memory(path, nil, some("ours")))
	applyTurn(t, w, merged)
	first := executorkeep.FileDigest("ours")
	next := savedBy("l1", turn, true, memory(path, nil, some("ours, more")))
	next.Job.Handed = map[string]executordomain.HandedText{path: {Digest: first}}
	next.Job.Past = []executordomain.HarnessUnmergedText{{Path: path, Digest: first}}
	applyTurn(t, w, next)
	if f, _ := fileIn(harnessSet(t, n), path); f.Content != "ours, more" || len(unmergedOf(t, n)) != 0 {
		t.Errorf("the note holds %q, beside it %+v; want the job's text alone", f.Content, unmergedOf(t, n))
	}
}

// A JOB THAT REMOVES ITS NOTE OF A NAME, never stored for another's stood there, takes no
// line of the index with it, as it works or as it ends: the line is the other note's.
//
// Mutations, each red: take the line of every note the job removed; ask only as it works.
func TestANoteNeverStoredTakesNoLineWithIt(t *testing.T) {
	t.Parallel()
	const line, path, at = "- [A](a.md)\n", "memory/a.md", "memory/MEMORY.md"
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	index := func(base, says string) executorkeep.FileChange {
		return change(at, executorkeep.ClaudeMemoryIndex, some(base), some(says))
	}
	applyTurn(t, w, turnOf(newTurnID(), change(at, executorkeep.ClaudeMemoryIndex, nil, some("# Notes\n"))))
	applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, some("theirs")), index("# Notes\n", "# Notes\n"+line)))
	turn := newTurnID()
	applyTurn(t, w, savedBy("l1", turn, true, memory(path, nil, some("ours")), index("# Notes\n", "# Notes\n"+line)))
	for _, running := range []bool{true, false} {
		applyTurn(t, w, savedBy("l1", turn, running, memory(path, nil, nil), index("# Notes\n"+line, "# Notes\n")))
		set := harnessSet(t, n)
		if f, _ := fileIn(set, at); !strings.Contains(f.Content, line) {
			t.Errorf("with the job at work: %t the index says %q; want the line of the note that stands", running, f.Content)
		}
		if f, _ := fileIn(set, path); f.Content != "theirs" {
			t.Errorf("the note holds %q; want the other's", f.Content)
		}
	}
}

// AN INDEX THAT COMES TO SAY WHAT THE SET'S SAID AT A SAVE IS STILL A CHANGE, where that
// save kept a line the job's own lacked: the set's has lost a line since, with the note
// whose removal waited then and that the job writes again.
//
// Mutation, red: take the set's index for the job's own copy.
func TestAnIndexIsNotTakenForTheOneItsSaveMet(t *testing.T) {
	t.Parallel()
	const a, c, at = "- [A](a.md)\n", "- [C](c.md)\n", "memory/MEMORY.md"
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w, turn := harnessWriter(t, n, objects), newTurnID()
	index := func(says string) executorkeep.FileChange {
		return change(at, executorkeep.ClaudeMemoryIndex, some(a+c), some(says))
	}
	applyTurn(t, w, turnOf(newTurnID(), memory("memory/a.md", nil, some("a")), memory("memory/c.md", nil, some("c")),
		change(at, executorkeep.ClaudeMemoryIndex, nil, some(a+c))))
	applyTurn(t, w, turnOf(newTurnID(), memory("memory/x.md", nil, some("theirs"))))
	removes := memory("memory/a.md", some("a"), nil)
	if res := applyTurn(t, w, savedBy("l1", turn, true, memory("memory/x.md", nil, some("ours")), removes,
		index("\n"))); len(res.LeftOut.Files) != 2 {
		t.Fatalf("the save left out %+v; want the note another's stands at, and the removal", res.LeftOut)
	}
	stored, _ := fileIn(harnessSet(t, n), at)
	met := stored.Content
	applyTurn(t, w, savedBy("l1", turn, true, removes, index("\n")))
	applyTurn(t, w, savedBy("l1", turn, true, memory("memory/a.md", some("a"), some("again")), index(met)))
	set := harnessSet(t, n)
	_, there := fileIn(set, "memory/a.md")
	if f, _ := fileIn(set, at); !there || !strings.Contains(f.Content, a) {
		t.Errorf("with the note there: %t the index says %q; want both", there, f.Content)
	}
}
