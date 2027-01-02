package harnesscheck

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// bringsWhatItWrote holds a harness whose own folder is the seat's ([rig.ownFiles]), and the one
// where its runs start, with what it reads beside the two, to what keeping them goes by. What a run
// finds there afterwards that nobody wrote is known for the harness's own, or every later run of the
// seat would start with it. What one run wrote there, or an installer linked there, the next loads in
// another box, less each setting or file the harness says it can't read, or would not run the seat's
// next run with; and what a run adds to a file the harness keeps more in ([rig.ownAdds]) is taken of it
// alone, and is in that box too. All of it is written once the run is over, where its take finds it.
//
// Mutations, each red: drop a name the harness writes from executor's claudeFolderScope, codexFolderScope,
// qwenFolderScope or copilotFolderScope; hand the next run none of the take's files; keep what the harness
// can't read; take a file it keeps more in whole; lay it where it isn't read; keep nothing of where a run
// starts, or of the home itself, or have a Codex or a Qwen Code run not trust where it starts.
func (f *fact) bringsWhatItWrote(t *testing.T) {
	c, first, made := f.check, f.check.box(t), sandbox.MemorySetup{Made: true}
	run := c.run(t, first, "own-folder", sandbox.RunRequest{Brief: firstBrief, Memory: &sandbox.HarnessMemory{},
		MemorySetup: made})
	f.ended(run, firstAnswer)
	for at, to := range c.rig.ownLinks {
		from, behind := filepath.Join(first.Home(), at), filepath.Join(first.Home(), to)
		if err := errors.Join(os.MkdirAll(behind, 0o700), os.MkdirAll(filepath.Dir(from), 0o700), os.Symlink(behind, from)); err != nil {
			t.Fatal(err)
		}
	}
	for path, body := range c.rig.ownFiles {
		writeFile(t, filepath.Join(first.Home(), path), body)
	}
	for path, adds := range c.rig.ownAdds {
		if added, err := first.Exec(t.Context(), adds.command, sandbox.ExecOptions{}); err != nil || added.ExitCode != 0 {
			f.broke("%s, by which a run adds to %s, failed: %v (%d, %s)", adds.command, path, err, added.ExitCode, added.Stderr)
		}
	}
	take, err := c.runner.TakeMemory(t.Context(), first, []string{key}, nil, true)
	if err != nil {
		f.broke("what the run wrote for itself could not be taken from its box: %v", err)
		return
	}
	if !slices.Equal(take.LeftOut.Files, c.rig.ownFaults) {
		f.broke("the take of a run that wrote %q for itself names %+v left out, want %+v alone, which the harness says itself "+
			"it can't read or would stop at (claudeFaults, codexFaults, codexConfigFaultsOf, qwenFaultsBeside, openCodeFaults, "+
			"openCodeSettingFaults and copilotFaults in internal/sandbox/executor)",
			slices.Sorted(maps.Keys(c.rig.ownFiles)), take.LeftOut.Files, c.rig.ownFaults)
	}
	next, kept := &sandbox.HarnessMemory{}, maps.Clone(c.rig.ownFiles)
	for _, fault := range c.rig.ownFaults {
		if fault.Entry == "" {
			delete(kept, fault.Path) // Left out whole.
		}
	}
	for _, change := range take.Changes {
		if c.rig.isNote(change.Path) {
			continue // A run starts the index of them: none of its folder's.
		}
		_, wrote := kept[change.Path]
		adds, added := c.rig.ownAdds[change.Path]
		if !wrote && !added || change.Captured == nil {
			f.broke("nobody wrote %s, and the seat's every later run would start with it: name it as the harness's own "+
				"(claudeFolderScope, claudeWorkFolderScope, codexFolderScope, codexWorkFolderScope, qwenFolderScope, "+
				"qwenWorkFolderScope, openCodeScopes, copilotFolderScope in internal/sandbox/executor)", change.Path)
			continue
		}
		if added {
			entries, err := executorkeep.BuiltinFormats()[change.Format].Split(*change.Captured)
			if err != nil || len(entries) != 1 || entries[0].Key != adds.entry {
				f.broke("of %s the take holds %+v (%v), want %s alone, which the run added", change.Path, entries, err, adds.entry)
			}
		}
		next.Files = append(next.Files, sandbox.HarnessMemoryFile{Path: change.Path, Content: *change.Captured,
			Executable: change.Executable})
	}
	if len(next.Files) != len(kept)+len(c.rig.ownAdds) {
		f.broke("the run wrote %q for itself and added to %q, and its take holds %d of them", slices.Sorted(maps.Keys(kept)),
			slices.Sorted(maps.Keys(c.rig.ownAdds)), len(next.Files))
	}
	second := c.box(t)
	later := c.run(t, second, "own-folder-next", sandbox.RunRequest{Brief: hostBrief, Memory: next, MemorySetup: made})
	f.ended(later, hostAnswer)
	for _, word := range c.rig.ownWords {
		if !later.held(word) {
			f.broke("no request of the seat's next run held %q, which its last one wrote for its later ones", word)
		}
	}
	for path, adds := range c.rig.ownAdds {
		if _, err = os.Stat(filepath.Join(second.Home(), adds.leaves)); err != nil {
			f.broke("the seat's next run did not start the MCP server its last one added to %s: %v", path, err)
		}
	}
}

// ownAdd is a command by which a run adds an MCP server to a file its harness keeps more in, the entry
// of it that is then the run's, by the key its format gives it, and the file that server leaves in its
// box's home as it starts, by path below it.
type ownAdd struct{ command, entry, leaves string }
