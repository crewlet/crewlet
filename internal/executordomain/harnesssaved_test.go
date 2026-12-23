package executordomain_test

import (
	"fmt"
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
		"written since":  {handed: "an older one", merged: true, stored: "theirs", beside: []string{"both", "ours"}},
		"handed nothing": {stored: "theirs", beside: []string{"both", "ours"}},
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
// person's delete of a note a run had deleted already is the person's, and the note
// written again ends it.
//
// Mutations, each red: keep a text a person's delete stands against; drop one another
// run's stands against; let the first delete decide; keep a person's delete past the
// file written again.
func TestWhoDeletedANoteDecidesWhatBecomesOfARunsText(t *testing.T) {
	t.Parallel()
	const path = "memory/a.md"
	run := func(files ...executorkeep.FileChange) func(*testing.T, *executordomain.Writer) {
		return func(t *testing.T, w *executordomain.Writer) { applyTurn(t, w, turnOf(newTurnID(), files...)) }
	}
	person := func(t *testing.T, w *executordomain.Writer) { deletes(t, w, path) }
	gone, theirs := memory(path, some("given"), nil), memory(path, some("never given"), some("another's"))
	for name, tc := range map[string]struct {
		deletes  []func(*testing.T, *executordomain.Writer)
		byPerson bool
		keeps    []string
	}{
		"another run":                       {deletes: []func(*testing.T, *executordomain.Writer){run(gone)}, keeps: []string{"ours"}},
		"a person":                          {deletes: []func(*testing.T, *executordomain.Writer){person}, byPerson: true},
		"another run, then a person":        {deletes: []func(*testing.T, *executordomain.Writer){run(gone), run(theirs), person}, byPerson: true},
		"a person, written again, then run": {deletes: []func(*testing.T, *executordomain.Writer){person, run(memory(path, nil, some("again"))), run(memory(path, some("again"), nil))}, keeps: []string{"ours"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, some("given"))))
			for _, d := range tc.deletes {
				d(t, w)
			}
			turn := newTurnID()
			res := applyTurn(t, w, savedBy("l1", turn, true, memory(path, some("given"), some("ours"))))
			if len(res.Standing) != 1 || res.Standing[0].Stored != "" || res.Standing[0].ByPerson != tc.byPerson {
				t.Errorf("the save answered %+v; want the note gone, by a person: %t", res.Standing, tc.byPerson)
			}
			applyTurn(t, w, savedBy("l1", turn, false, memory(path, some("given"), some("ours"))))
			if got := unmergedTexts(t, n)[path]; !slices.Equal(got, tc.keeps) {
				t.Errorf("the set keeps %q; want %q", got, tc.keeps)
			}
			if _, held := fileIn(harnessSet(t, n), path); held {
				t.Error("the deleted note is back")
			}
		})
	}
}

// A NEW NOTE A PERSON DELETED COMES BACK BY NO SAVE OF THE SAME TEXT: two runs made one
// at the same path, a person deletes the one that stands, and the other run's text,
// refused before, does not land in its place as if it were new. Written again by an
// agent told of the delete, it does.
//
// Mutations, each red: let a refused text land where nothing stands; refuse what a told
// agent wrote again.
func TestARefusedNewNoteDoesNotLandOnceAPersonDeletedTheOther(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	const path = "memory/a.md"
	turn := newTurnID()
	applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, some("theirs"))))
	ours := savedBy("l1", turn, true, memory(path, nil, some("ours")))
	applyTurn(t, w, ours)
	deletes(t, w, path)
	res := applyTurn(t, w, ours)
	if f, held := fileIn(harnessSet(t, n), path); held || len(unmergedOf(t, n)) != 0 ||
		len(res.Standing) != 1 || !res.Standing[0].ByPerson {
		t.Errorf("saved again the text is %+v, beside it %+v, answered %+v; want it nowhere, and the job told", f,
			unmergedOf(t, n), res.Standing)
	}
	ours.Job.Handed = map[string]executordomain.HandedText{path: {Merged: true}}
	applyTurn(t, w, ours)
	if f, _ := fileIn(harnessSet(t, n), path); f.Content != "ours" {
		t.Errorf("the note a told agent wrote again is %+v; want it kept", f)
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
			turn := newTurnID()
			applyTurn(t, w, savedBy("l1", turn, true, memory("c.md", nil, some("c")), index(a+b+c)))
			applyTurn(t, w, savedBy("l1", turn, true, index(a)))
			if again := applyTurn(t, w, savedBy("l1", turn, true, index(a))); again.Version != 0 {
				t.Errorf("the same save asked again is on the log at version %d", again.Version)
			}
			holds("after two saves without two lines", a+b+c)
			last := savedBy("l1", turn, false, append(tc.notes, index(a))...)
			last.Job.Cut = tc.cut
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
// alone, and one that merged it into the note as stored is done with it.
//
// Mutations, each red: take every merged text for landed; pass over the files counted
// without a name.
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
		"another left out":    {left: executorkeep.LeftOuts{Files: []executorkeep.LeftOut{{Path: "memory/b.md", Why: executorkeep.LeftTooLarge}}}},
		"the note is as kept": {},
		"the note is written": {left: executorkeep.LeftOuts{More: 1},
			files: []executorkeep.FileChange{memory(path, some("theirs"), some("both"))}},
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
			take.LeftOut = tc.left
			take.Job.Past = []executordomain.HarnessUnmergedText{{Path: path, Digest: executorkeep.FileDigest("left")}}
			applyTurn(t, w, take)
			if got := len(unmergedOf(t, n)) == 1; got != tc.stays {
				t.Errorf("the merged text is kept beside the set: %t, want %t", got, tc.stays)
			}
		})
	}
}
