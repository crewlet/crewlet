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

// bringsWhatItWrote holds a harness whose own folder is the seat's ([rig.ownFiles]) to what
// keeping it goes by: everything a run finds there afterwards that nobody wrote is known for the
// harness's own, or every later run of the seat would start with it and a person would read it as
// a turn's work; and what one run wrote there, or an installer linked there, the next loads in
// another box, less the one setting the harness says it can't read, for which it would load none.
// The files are written once the run is over, where its take finds them as it would the run's.
//
// Mutations, each red: drop a name the harness writes from executor's claudeFolderScope; hand
// the next run none of the take's files; read no setting out of what the harness says it can't read.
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
	take, err := c.runner.TakeMemory(t.Context(), first, []string{key}, nil, true)
	if err != nil {
		f.broke("what the run wrote for itself could not be taken from its box: %v", err)
		return
	}
	if !slices.Equal(take.LeftOut.Files, []executorkeep.LeftOut{c.rig.ownFault}) {
		f.broke("the take of a run that wrote %q for itself names %+v left out, want %+v alone, which the harness says itself "+
			"it can't read (claudeFaults, internal/sandbox/executor/claudekeptsettings.go)",
			slices.Sorted(maps.Keys(c.rig.ownFiles)), take.LeftOut.Files, c.rig.ownFault)
	}
	next := &sandbox.HarnessMemory{}
	for _, change := range take.Changes {
		if _, wrote := c.rig.ownFiles[change.Path]; !wrote || change.Captured == nil {
			f.broke("nobody wrote %s, and the seat's every later run would start with it: name it as the harness's own "+
				"(claudeFolderScope, internal/sandbox/executor/claudefolder.go)", change.Path)
			continue
		}
		next.Files = append(next.Files, sandbox.HarnessMemoryFile{Path: change.Path, Content: *change.Captured,
			Executable: change.Executable})
	}
	if len(next.Files) != len(c.rig.ownFiles) {
		f.broke("the run wrote %q for itself and its take holds %d of them", slices.Sorted(maps.Keys(c.rig.ownFiles)),
			len(next.Files))
	}
	later := c.run(t, c.box(t), "own-folder-next", sandbox.RunRequest{Brief: hostBrief, Memory: next, MemorySetup: made})
	f.ended(later, hostAnswer)
	for _, word := range []string{ownWord, ownAgent, ownSkill, linkedSkill, ownHookWord} {
		if !later.held(word) {
			f.broke("no request of the seat's next run held %q, which its last one wrote in its harness's own folder", word)
		}
	}
}
