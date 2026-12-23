package executordomain_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// TWO RUNS ON DIFFERENT PROJECTS AT ONCE BOTH LAND, each laid the one stored
// index in its own order and in two files, and each changing what it was given:
// the second, planned on a node that had not applied the first, merges onto what
// that one kept, and the index stays one, in the order it was stored in.
//
// Mutations, each red: send the first file alone; store a run's order; publish
// the second's plan whatever the set holds by then.
func TestTwoRunsLaidTheirOwnOrderOfOneIndexBothLand(t *testing.T) {
	t.Parallel()
	log := openExecutorLog(t)
	a, b := newWriteNode(t, log, "node-a"), newWriteNode(t, log, "node-b")
	objects, _ := sessionStore(t, "k1")
	const notes = 300
	line := func(i int) string {
		return fmt.Sprintf("- [Note %03d](%s-%03d.md) — says %d\n", i, []string{"eng", "ops", "all"}[i%3], i, i)
	}
	var stored strings.Builder
	for i := range notes {
		stored.WriteString(line(i))
	}
	seed := stored.String()
	applyTurn(t, harnessWriter(t, a, objects), turnOf(newTurnID(), change("MEMORY.md", executorkeep.ClaudeMemoryIndex, nil, &seed)))

	// run is the change a run on project leaves, given what edit makes of the
	// two files it was laid.
	run := func(project string, edit func(first, more string) (string, string)) executorkeep.FileChange {
		laid, stop := executorkeep.OrderClaudeIndex(seed, func(file string) executorkeep.IndexedNote {
			note := executorkeep.IndexedNote{Standing: executorkeep.NoteOfAnother, Written: time.Unix(int64(len(file)), 0)}
			switch of, _, _ := strings.Cut(file, "-"); of {
			case "all":
				note.Standing = executorkeep.NoteGeneral
			case project:
				note.Standing = executorkeep.NoteOfRun
			}
			return note
		})
		first, rest := executorkeep.CutClaudeIndex(laid)
		if stop != "" || rest == "" || !strings.Contains(first, "("+project+"-") {
			t.Fatalf("the run on %s is laid (stopped by %q) %d lines beside a first file of %d", project, stop,
				strings.Count(rest, "\n"), strings.Count(first, "\n"))
		}
		f, m := edit(first, rest)
		left := executorkeep.JoinClaudeIndex(f, m, rest)
		c := change("MEMORY.md", executorkeep.ClaudeMemoryIndex, &laid, &left)
		c.Base.Digest = executorkeep.FileDigest(seed) // as a take sends it
		return c
	}
	const saved, noted = "- [Deploy](deploy.md) — [eng] new\n", "- [Pager](pager.md) — [ops] new\n"
	reworded := strings.Replace(line(0), "says 0", "says it better", 1)
	eng := run("eng", func(first, more string) (string, string) {
		return strings.Replace(first, line(0), reworded, 1) + saved, more
	})
	ops := run("ops", func(first, more string) (string, string) {
		return first + noted, strings.Replace(more, line(3), "", 1)
	})
	applyTurn(t, harnessWriter(t, a, objects), turnOf(newTurnID(), eng))
	// B HAS NOT APPLIED THE FIRST RUN'S when the second's is planned.
	applyTurn(t, harnessWriter(t, b, objects), turnOf(newTurnID(), ops))

	f, _ := fileIn(harnessSet(t, b), "MEMORY.md")
	got := strings.SplitAfter(strings.TrimSuffix(f.Content, "\n"), "\n")
	kept := slices.DeleteFunc(slices.Clone(got), func(l string) bool { return strings.HasPrefix(l, "- [Deploy]") || strings.HasPrefix(l, "- [Pager]") })
	want := strings.Replace(strings.Replace(seed, line(0), reworded, 1), line(3), "", 1)
	switch {
	case strings.TrimSuffix(strings.Join(kept, ""), "\n") != strings.TrimSuffix(want, "\n"):
		t.Errorf("the stored lines are not as stored with the first run's rewording and without what the second removed:\n%s", f.Content)
	case !strings.Contains(f.Content, strings.TrimSuffix(saved, "\n")) || !strings.Contains(f.Content, strings.TrimSuffix(noted, "\n")):
		t.Error("a run's new line is not in the index")
	case len(got) != notes+1:
		t.Errorf("the index holds %d lines, want %d", len(got), notes+1)
	}
}
