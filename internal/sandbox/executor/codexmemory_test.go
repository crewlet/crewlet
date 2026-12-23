package executor_test

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/store"
)

// codexMemoryWritten makes, in dir, the database of a memory that a turn of thread
// begun at any time by now has written.
func codexMemoryWritten(t *testing.T, dir, thread string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := store.CreateForeign(t.Context(), filepath.Join(dir, "memories_v2_1.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, s := range []string{`CREATE TABLE jobs (kind TEXT NOT NULL, job_key TEXT NOT NULL, status TEXT NOT NULL,
		worker_id TEXT, started_at INTEGER, finished_at INTEGER, PRIMARY KEY (kind, job_key))`,
		`INSERT INTO jobs VALUES ('memory_consolidate_global', 'global', 'done', '` + thread + `', 4102444800, 4102444801)`} {
		if _, err = db.ExecContext(t.Context(), s); err != nil {
			t.Fatal(err)
		}
	}
}

// A SEAT'S CODEX MEMORY GOES FROM ONE RUN TO THE NEXT, from a real launch to its
// take: the launch puts back what the seat keeps and turns the memory on, the run
// is held until Codex has written it, and the take hands back what the run
// changed, a note a person asked for among it, and nothing Codex makes again. A
// Codex that keeps none is held for nothing, its spend whole.
//
// Mutations, each red: leave the feature off; carry another directory, or what a
// consolidation writes for its own agent; hold a run that keeps none.
func TestASeatsCodexMemoryGoesFromOneRunToTheNext(t *testing.T) {
	t.Parallel()
	const note, held, learned = "memories_v2/MEMORY.md", "deploys on Thursday\n", "deploys on Friday\n"
	const asked = "extensions/ad_hoc/notes/2026-12-22T10-00-00-aaaa-tea.md"
	for name, on := range map[string]bool{"kept": true, "switched off by a person": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, record := codexBox(t, "0.171.0")
			p := executor.PathsFor(box)
			want := held
			if on {
				want = learned
				for name, body := range map[string]string{"MEMORY.md": learned, asked: "likes tea\n",
					"phase2_workspace_diff.md": "a diff\n", ".git/HEAD": "ref: refs/heads/main\n"} {
					plantFile(t, filepath.Join(record, "memory", name), body)
				}
				codexMemoryWritten(t, filepath.Join(record, "sqlite"), codexStandInThread)
			}
			handle, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", MemorySetup: sandbox.MemorySetup{Made: true},
				Memory: &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{{Path: note, Content: held}}}})
			if !res.Success || res.SpendGap != "" {
				t.Fatalf("the run ended %q, its spend marked %q (%q)\n%s", res.Error, res.SpendGap, res.SpendGapWhy, boxFile(t, box, p.Err()))
			}
			if ended := boxFile(t, box, p.PassesEnded()); !strings.Contains(ended, `"pass":"memory","outcome":"done"`) {
				t.Errorf("the run's own work ended as %q, want its memory done", ended)
			}
			if config := recordedFile(t, record, "config.toml"); !strings.Contains(config, "memories = true") {
				t.Errorf("Codex started with no word of its memory:\n%s", config)
			}
			if raw, err := os.ReadFile(filepath.Join(p.CodexHome(), note)); err != nil || string(raw) != want {
				t.Errorf("the box holds %q (%v), want %q", raw, err, want)
			}
			take, err := runner.TakeMemory(t.Context(), box, nil, nil)
			if err != nil || take.Launch != handle.MemoryLaunch || take.Check == nil {
				t.Fatalf("the take came to %+v (%v), want this launch's with Codex's answer to ask for", take, err)
			}
			if unheard, err := take.Check(t.Context()); err != nil || unheard != "" {
				t.Errorf("the take says %q was not read (%v), want all of it", unheard, err)
			}
			changed := map[string]string{}
			for _, c := range take.Changes {
				if c.Captured != nil {
					changed[c.Path] = *c.Captured
				} else {
					changed[c.Path] = "removed"
				}
			}
			kept := map[string]string{}
			if on {
				kept = map[string]string{note: learned, "memories_v2/" + asked: "likes tea\n"}
			}
			if !maps.Equal(changed, kept) || len(take.LeftOut.Files) != 0 {
				t.Errorf("the take hands back %q and leaves out %v, want %q and none", changed, take.LeftOut.Files, kept)
			}
		})
	}
}
