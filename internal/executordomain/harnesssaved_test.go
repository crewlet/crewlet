package executordomain_test

import (
	"fmt"
	"slices"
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
		}
	}
}
