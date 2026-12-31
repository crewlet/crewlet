package engine

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// mergingClaude is a stand-in for Claude Code whose agent merges each text its hooks hand
// it into the note of that name in $dir, removes the text's file as it is told to, and
// ends. $after is what it does last. A case puts both before it, after [sandboxtest.ClaudeFires].
const mergingClaude = `[ "$1" != --version ] || { echo '2.1.330 (Claude Code)'; exit 0; }
plugin=
while [ $# -gt 0 ]; do
	case $1 in --plugin-dir) case $2 in */claude-memory-saves) plugin=$2 ;; esac ;; esac
	shift
done
fire() { echo '{}' | fires "$plugin" "$1"; }
if [ -n "$plugin" ]; then
	told=$(fire PostToolBatch)
	for text in "${plugin%/*}"/memory-saves/merge/*; do
		case $told in *KEPT-ASIDE*) cat "$text" >> "$dir/deploy.md" && rm "$text" ;; esac
	done
	fire Stop > /dev/null
fi
eval "$after"
`

// A TEXT KEPT FOR A SEAT GOES ONLY ONCE ITS SET HOLDS A NOTE IT WAS MERGED INTO: from the
// launch that hands it to the run, through the run's own helper and the job's take, to the
// set the next launch reads. Merged into a directory that is not the seat's, a
// repository's its setting names or one the run then put out of reach, it waits for the
// next run, or its words would be nowhere.
//
// Mutations, each red: start the helper where the launch left the directory alone; have a
// take say what was merged into a directory it left out.
func TestAMergedTextGoesOnlyWithTheNoteThatHoldsIt(t *testing.T) {
	t.Parallel()
	e := bootDirectoryNode(t, nil)
	eventually(t, "every node to say it reads a seat's harness files", func() bool {
		return e.executorMediaRead(t.Context()).harness.reads
	})
	const seat, note, aside = "ceo", ".claude/projects/crewlet/memory/deploy.md", "KEPT-ASIDE of the seat's\n"
	apply := func(t *testing.T, take sandbox.MemoryTake, job *sandbox.MemoryJob) {
		t.Helper()
		left, as, _ := harnessMemoryOf(e).ApplyMemory(t.Context(), sandbox.MemoryCapture{Handle: seat,
			Harness: executor.ClaudeCodeName, Provenance: executorkeep.TurnProvenance{Turn: uuid.NewString()},
			Changes: take.Changes, LeftOut: take.LeftOut, Beside: take.Beside, SetAt: take.SetAt, Open: take.Open,
			Launch: uuid.NewString(), State: executorkeep.TakeFinal, MintedAt: time.Now(), Job: job})
		if as != executorkeep.TakeFinal {
			t.Fatalf("the take was applied as %q and left out %+v", as, left.Files)
		}
	}
	wrote := func(base *string, text string) sandbox.MemoryTake {
		c := executorkeep.FileChange{Path: note, Kind: executorkeep.FileMemory, Format: executorkeep.WholeFile.Name(),
			Digest: executorkeep.FileDigest(text), Size: int64(len(text)), Captured: &text}
		if base != nil {
			c.Base = &executorkeep.FileBase{Digest: executorkeep.FileDigest(*base)}
		}
		return sandbox.MemoryTake{Changes: []executorkeep.FileChange{c}}
	}
	given := "given\n"
	apply(t, wrote(nil, given), nil)
	apply(t, wrote(&given, "the first's\n"), nil)
	apply(t, wrote(&given, aside), nil)

	// ONE AFTER THE OTHER, over one set: the last is the run that keeps the text.
	for _, tc := range []struct {
		name, settings, dir, after string
		why                        executorkeep.LeftOutReason // the directory's, "" for one that is taken
	}{
		{name: "into a repository's directory", settings: `{"autoMemoryDirectory":"~/workspace/repo/notes"}`,
			dir: "workspace/repo/notes", why: executorkeep.LeftInCheckout},
		{name: "into one the run then put out of reach", dir: filepath.Dir(note),
			after: `mv "$dir" "$dir-moved" && ln -s nowhere "$dir"`, why: executorkeep.LeftUnlisted},
		{name: "into the seat's own", dir: filepath.Dir(note)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mem := e.launchMemory(t.Context(), seat, executor.ClaudeCodeName, memoryWork{})
			if mem == nil || len(mem.Open) != 1 || mem.Open[0].Content != aside {
				t.Fatalf("the launch is handed %+v, want the one text kept", mem)
			}
			local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			box, err := local.Create(t.Context(), sandbox.Spec{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { box.Close(context.WithoutCancel(t.Context())) })
			paths := executor.PathsFor(box)
			dir := filepath.Join(paths.Home, tc.dir)
			files := map[string]string{paths.BinDir() + "/claude": "#!/bin/sh\n" + sandboxtest.ClaudeFires(t) +
				"dir='" + dir + "' after='" + strings.ReplaceAll(tc.after, "'", `'\''`) + "'\n" + mergingClaude}
			if tc.settings != "" {
				files[paths.Home+"/.claude/settings.json"] = tc.settings
				files[paths.Home+"/workspace/repo/.git/HEAD"] = "ref: refs/heads/main\n"
				files[dir+"/deploy.md"] = "the repository's\n"
			}
			for at, content := range files {
				if err = box.WriteFile(t.Context(), at, []byte(content)); err != nil {
					t.Fatal(err)
				}
			}
			if res, err := box.Exec(t.Context(), "chmod 700 '"+paths.BinDir()+"/claude'", sandbox.ExecOptions{}); err != nil ||
				res.ExitCode != 0 {
				t.Fatalf("making the stand-in executable: %+v, %v", res, err)
			}
			// WHAT A RUN SAVES AS IT WORKS IS DECLINED HERE, so its end alone says what it merged.
			route := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{"declined":true}`)
			}))
			t.Cleanup(route.Close)
			runner := executor.NewClaudeCode()
			handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "go on", Memory: mem,
				MemorySaves: route.URL, MemorySetup: sandbox.MemorySetup{Made: true}})
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			eventually(t, "the stand-in's job to end", func() bool {
				state, err := runner.Poll(t.Context(), box, handle)
				return err == nil && state.Over()
			})
			take, err := runner.TakeSavedMemory(t.Context(), box, nil, nil, true, nil)
			if err != nil {
				t.Fatal(err)
			}
			var why executorkeep.LeftOutReason
			for _, f := range take.LeftOut.Files {
				if f.Path == filepath.Dir(note) && f.Why != executorkeep.LeftPlaceUnchecked {
					why = f.Why
				}
			}
			if why != tc.why {
				t.Errorf("the take leaves the directory out as %q, want %q", why, tc.why)
			}
			apply(t, take, &sandbox.MemoryJob{Handed: take.Handed, Deleted: take.Deleted, Past: take.Past, Shown: take.Shown})

			next := e.launchMemory(t.Context(), seat, executor.ClaudeCodeName, memoryWork{})
			if next == nil || len(next.Files) != 1 {
				t.Fatalf("the next launch is handed %+v, want the one note", next)
			}
			merged := strings.Contains(next.Files[0].Content, aside)
			if waits := len(next.Open) == 1; merged != (tc.why == "") || waits == merged {
				t.Errorf("the seat's note holds the text: %t, and it waits for the next run: %t; want it in one of the two",
					merged, waits)
			}
			if raw, err := os.ReadFile(filepath.Join(dir, "deploy.md")); tc.settings != "" && (err != nil || string(raw) != "the repository's\n") { //nolint:gosec // the case's own box
				t.Errorf("the repository's note reads %q (%v), want it as it was", raw, err)
			}
		})
	}
}
