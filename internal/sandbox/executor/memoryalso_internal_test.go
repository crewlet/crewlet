package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// memoryOfFiles is a seat's set of Claude Code memory holding files.
func memoryOfFiles(files ...sandbox.HarnessMemoryFile) *sandbox.HarnessMemory {
	return &sandbox.HarnessMemory{Files: files}
}

// saidAt writes the run's stream as Claude Code's init line naming auto, the
// memory's directory as the harness prints it.
func saidAt(t *testing.T, box sandbox.Sandbox, auto string) {
	t.Helper()
	line := claudeInitLine + `"memory_paths":{"auto":"` + auto + `"}}` + "\n"
	if err := box.WriteFile(t.Context(), PathsFor(box).Stream(), []byte(line)); err != nil {
		t.Fatal(err)
	}
}

// takenPaths is a take's changes' paths, each removal's after a "-", sorted.
func takenPaths(take sandbox.MemoryTake) []string {
	var got []string
	for _, ch := range take.Changes {
		if ch.Removed() {
			got = append(got, "-"+ch.Path)
		} else {
			got = append(got, ch.Path)
		}
	}
	slices.Sort(got)
	return got
}

// A SEAT'S MEMORY IS RESTORED WHERE THE BOX'S HARNESS LAST KEPT IT, AND TAKEN
// FROM THERE: where the box's last run said it kept the auto memory elsewhere
// than the launch places it, the launch restores the scope's markdown notes
// there too, never a file a runner loads by its name (Copilot's
// `*.instructions.md` included) or from its directory, one under a `.git`, an
// executable one or another kind; the run's script is told both places; and a
// take there carries back only notes, judging removals only among the files
// restored there, so a stored file the place never held is not deleted.
//
// Mutations, each red: restore every file there; drop the name, instructions,
// `.git`, loaded-directory or executable check; judge removals among every
// file; take a file of another kind; announce one place.
func TestAStatedPlaceIsRestoredAndTakenThere(t *testing.T) {
	t.Parallel()
	r, box, dir := memoryBox(t)
	paths := PathsFor(box)
	saidAt(t, box, "~/notes/")
	launchClaudeMemory(t, r, box, memoryOfFiles(
		sandbox.HarnessMemoryFile{Path: cm + claudeMemoryIndex, Content: "- [A](a.md) — a\n"},
		sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a\n"},
		sandbox.HarnessMemoryFile{Path: cm + "t.json", Content: "{}\n"},
		sandbox.HarnessMemoryFile{Path: cm + "run.md", Content: "echo\n", Executable: true},
		sandbox.HarnessMemoryFile{Path: cm + "claude.md", Content: "c\n"},
		sandbox.HarnessMemoryFile{Path: cm + "go.Instructions.md", Content: "i\n"},
		sandbox.HarnessMemoryFile{Path: cm + "g/.git/h.md", Content: "h\n"},
		sandbox.HarnessMemoryFile{Path: cm + "x/.claude/y.md", Content: "y\n"}))
	for rel, want := range map[string]string{"notes/" + claudeMemoryIndex: "- [A](a.md) — a\n", "notes/a.md": "a\n",
		"notes/t.json": "", "notes/run.md": "", "notes/claude.md": "", "notes/go.Instructions.md": "",
		"notes/g/.git/h.md": "", "notes/x/.claude/y.md": ""} {
		if got := readBoxFile(paths.Home, rel); got != want {
			t.Errorf("the place holds %q at %s, want %q", got, rel, want)
		}
	}
	for _, rel := range []string{"a.md", "t.json", "run.md", "claude.md", "go.Instructions.md", "x/.claude/y.md"} {
		if readBoxFile(dir, rel) == "" {
			t.Errorf("the launch's own place lacks %s", rel)
		}
	}
	if got, want := readBoxFile("/", paths.memoryAnnounced()), dir+"\n"+paths.Home+"/notes\n"; got != want {
		t.Errorf("the run's script is told %q, want %q", got, want)
	}
	if err := os.Remove(filepath.Join(paths.Home, "notes/a.md")); err != nil {
		t.Fatal(err)
	}
	put(t, paths.Home, "notes/n.md", "new\n")
	put(t, paths.Home, "notes/e.txt", "another kind\n")
	put(t, paths.Home, "notes/s.md", "a script\n")
	if err := os.Chmod(filepath.Join(paths.Home, "notes/s.md"), 0o700); err != nil {
		t.Fatal(err)
	}
	take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	left := leftByPath(take)
	switch got, want := takenPaths(take), []string{"-" + cm + "a.md", cm + "n.md"}; {
	case !slices.Equal(got, want):
		t.Errorf("the take carried %v, want %v", got, want)
	case left[cm+"e.txt"] != executorkeep.LeftNeverCarried || left[cm+"s.md"] != executorkeep.LeftNeverCarried:
		t.Errorf("the files of another kind are named %v, want %q", take.LeftOut, executorkeep.LeftNeverCarried)
	}
}

// A STATED PLACE A LAUNCH MAY NOT USE IS REFUSED, and never the launch: the
// scope is restored where the launch places it alone. Refused are one in the
// workspace, which every harness reads instructions from; one holding or lying
// in a directory any runner loads its configuration from, at any depth; one
// through a link, below a link (dangling too) or below a file; one in a
// checkout; one whose parent the box cannot write; and one holding a directory
// the box cannot empty. The record names why, a take where the harness kept it
// says so, and nothing at the place is written.
//
// Mutations, each red: skip each check; resolve the place logically; look for
// `.git` only at the place; let a failed mkdir or removal fail the launch.
func TestAStatedPlaceALaunchMayNotUseIsRefused(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, place string
		plant       func(t *testing.T, home string)
		why         executorkeep.LeftOutReason
	}{
		{name: "in the workspace", place: sandbox.WorkspaceSubdir + "/notes", why: executorkeep.LeftInCheckout},
		{name: "in a runner's configuration", place: ".claude/notes", why: executorkeep.LeftHoldsHarnessFiles},
		{name: "holding a runner's configuration", place: ".config", why: executorkeep.LeftHoldsHarnessFiles},
		{name: "in a directory a runner loads at any depth", place: "a/.agents/notes",
			why: executorkeep.LeftHoldsHarnessFiles},
		{name: "through a link", place: "lk", why: executorkeep.LeftPlaceUnusable,
			plant: func(t *testing.T, home string) { link(t, t.TempDir(), filepath.Join(home, "lk")) }},
		{name: "below a link", place: "lk/notes", why: executorkeep.LeftPlaceUnusable,
			plant: func(t *testing.T, home string) { link(t, t.TempDir(), filepath.Join(home, "lk")) }},
		{name: "below a dangling link", place: "lk/notes", why: executorkeep.LeftPlaceUnusable,
			plant: func(t *testing.T, home string) { link(t, filepath.Join(home, "none"), filepath.Join(home, "lk")) }},
		{name: "below a file", place: "f/notes", why: executorkeep.LeftPlaceUnusable,
			plant: func(t *testing.T, home string) { put(t, home, "f", "a file\n") }},
		{name: "in a checkout", place: "repo/deep/notes", why: executorkeep.LeftInCheckout,
			plant: func(t *testing.T, home string) { put(t, home, "repo/.git/HEAD", "ref: refs/heads/main\n") }},
		{name: "below a directory it cannot write", place: "ro/notes", why: executorkeep.LeftPlaceUnusable,
			plant: func(t *testing.T, home string) {
				p := filepath.Join(home, "ro")
				if err := os.MkdirAll(p, 0o555); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(p, 0o700) })
			}},
		{name: "holding a directory it cannot empty", place: "notes", why: executorkeep.LeftPlaceUnusable,
			plant: func(t *testing.T, home string) { lockedDir(t, home, "notes/locked") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, box, dir := memoryBox(t)
			paths := PathsFor(box)
			if c.plant != nil {
				c.plant(t, paths.Home)
			}
			saidAt(t, box, filepath.Join(paths.Home, c.place)+"/")
			launchClaudeMemory(t, r, box, memoryOfFiles(sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a\n"}))
			rec := readLaunchRecord(t, box)
			switch {
			case readBoxFile(dir, "a.md") != "a\n":
				t.Errorf("the scope is not restored where the launch places it")
			case readBoxFile(paths.Home, filepath.Join(c.place, "a.md")) != "":
				t.Errorf("the refused place was restored to")
			case rec.AlsoRefused[claudeAutoMemoryStored] != alsoRefused{Place: c.place, Why: c.why}:
				t.Errorf("the record names %v, want %q refused as %q", rec.AlsoRefused, c.place, c.why)
			}
			take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
			if err != nil {
				t.Fatal(err)
			}
			if got := leftByPath(take)[claudeAutoMemoryStored]; got != c.why || len(take.Changes) != 0 {
				t.Errorf("the take named the scope %q and carried %v; want %q and nothing", got, takenPaths(take), c.why)
			}
		})
	}
}

// A STATED PLACE IS EMPTIED WHOLE, AS THE LAUNCH'S OWN IS, AND NEVER FORGOTTEN:
// every place is this box's own harness's, so whatever it holds goes before
// the seat's memory is restored there. The box keeps the place per harness, so
// a launch after another harness's run, or after a run that died before
// saying where, still empties and rewrites it rather than leave a stale copy
// for the harness to read; and a place the harness no longer uses is emptied.
//
// Mutations, each red: keep what the place holds; forget the place without an
// init line; read another harness's kept place; leave a dropped place.
func TestAStatedPlaceIsEmptiedWholeAndNeverForgotten(t *testing.T) {
	t.Parallel()
	a := sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a\n"}
	for _, c := range []struct {
		name    string
		between func(t *testing.T, box sandbox.Sandbox)
	}{
		{name: "after a run that said it", between: func(t *testing.T, box sandbox.Sandbox) {
			saidAt(t, box, "~/notes/")
		}},
		{name: "after a run that died before saying", between: func(t *testing.T, box sandbox.Sandbox) {
			if err := box.WriteFile(t.Context(), PathsFor(box).Stream(), nil); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "after another harness's run", between: func(t *testing.T, box sandbox.Sandbox) {
			paths := PathsFor(box)
			if err := box.WriteFile(t.Context(), paths.Stream(), []byte(`{"type":"thread.started"}`+"\n")); err != nil {
				t.Fatal(err)
			}
			if _, err := writeMemoryLaunch(t.Context(), box, paths, nil, memoryLaunch{Harness: CodexName}); err != nil {
				t.Fatal(err)
			}
			if err := box.WriteFile(t.Context(), paths.memoryStated(CodexName), []byte("~/elsewhere/")); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, box, _ := memoryBox(t)
			home := PathsFor(box).Home
			saidAt(t, box, "~/notes/")
			launchClaudeMemory(t, r, box, memoryOfFiles(a))
			put(t, home, "notes/cache.bin", "the harness's\n")
			put(t, home, "notes/run.sh", "#!/bin/sh\n")
			put(t, home, "notes/a.md", "a, as the run left it\n")
			c.between(t, box)
			launchClaudeMemory(t, r, box, memoryOfFiles(a))
			if readBoxFile(home, "notes/cache.bin") != "" || readBoxFile(home, "notes/run.sh") != "" ||
				readBoxFile(home, "notes/a.md") != "a\n" {
				t.Errorf("the place was not emptied whole and restored")
			}
		})
	}
	t.Run("no longer used", func(t *testing.T) {
		t.Parallel()
		r, box, dir := memoryBox(t)
		home := PathsFor(box).Home
		saidAt(t, box, "~/notes/")
		launchClaudeMemory(t, r, box, memoryOfFiles(a))
		saidAt(t, box, dir+"/")
		launchClaudeMemory(t, r, box, memoryOfFiles(a))
		if _, err := os.Stat(filepath.Join(home, "notes/a.md")); !os.IsNotExist(err) {
			t.Errorf("a place no launch restores to still holds the seat's memory: %v", err)
		}
	})
}

// A LAUNCH'S OWN MEMORY DIRECTORY IT CANNOT EMPTY LEAVES ITS SCOPE OUT, NEVER
// THE LAUNCH: a run that left a directory in it the box cannot enter has the
// scope neither restored nor taken, named [executorkeep.LeftPlaceUnusable],
// and the rest of the seat's memory restored as ever.
//
// Mutation, red: let the failed removal fail the launch.
func TestALaunchsOwnPlaceItCannotEmptyLeavesItsScopeOut(t *testing.T) {
	t.Parallel()
	r, box, dir := memoryBox(t)
	paths := PathsFor(box)
	rel, err := filepath.Rel(paths.Home, dir)
	if err != nil {
		t.Fatal(err)
	}
	lockedDir(t, paths.Home, rel+"/locked")
	launchClaudeMemory(t, r, box, memoryOfFiles(sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a\n"},
		sandbox.HarnessMemoryFile{Path: claudeUserAgentStored + "/r/MEMORY.md", Content: "r\n"}))
	switch {
	case readBoxFile(dir, "a.md") != "":
		t.Errorf("a scope the launch could not empty was restored to")
	case readBoxFile(paths.Home, ".claude/agent-memory/r/MEMORY.md") != "r\n":
		t.Errorf("the rest of the seat's memory was not restored")
	}
	take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := leftByPath(take)[claudeAutoMemoryStored]; got != executorkeep.LeftPlaceUnusable {
		t.Errorf("the scope is named %q, want %q", got, executorkeep.LeftPlaceUnusable)
	}
}

// pastSecond returns once a file written in dir is stamped after second, by
// the file system's own clock, which may lag the wall clock by a tick: what
// is written next lies in a later second than a file stamped in that one.
func pastSecond(t *testing.T, dir string, second int64) {
	t.Helper()
	probe := filepath.Join(dir, ".probe")
	for {
		if err := os.WriteFile(probe, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if fileCtime(t, probe) > second {
			break
		}
		runtime.Gosched()
	}
	if err := os.Remove(probe); err != nil {
		t.Fatal(err)
	}
}

// mergedSet is the set a take leaves kept, merged as the writer merges it onto
// set ([executorkeep.MergeOn]).
func mergedSet(t *testing.T, set *sandbox.HarnessMemory, take sandbox.MemoryTake) *sandbox.HarnessMemory {
	t.Helper()
	formats := executorkeep.BuiltinFormats()
	kept := map[string]string{}
	for _, f := range set.Files {
		kept[f.Path] = f.Content
	}
	for _, ch := range take.Changes {
		var stored *string
		if c, ok := kept[ch.Path]; ok {
			stored = &c
		}
		m, err := executorkeep.MergeOn(formats[ch.Format], stored, ch.Base, ch.Captured)
		if err != nil {
			t.Fatalf("merging %s: %v", ch.Path, err)
		}
		if m.Content == nil {
			delete(kept, ch.Path)
		} else {
			kept[ch.Path] = *m.Content
		}
	}
	out := &sandbox.HarnessMemory{}
	for _, p := range slices.Sorted(maps.Keys(kept)) {
		out.Files = append(out.Files, sandbox.HarnessMemoryFile{Path: p, Content: kept[p]})
	}
	return out
}

// A BOX'S FIRST RUN AT A STATED PLACE ADDS, AND LOSES NOTHING: where the run's
// harness said it kept the memory elsewhere under the home than the launch
// restored it (a fresh box, its place moved by what the launch could not
// read), the take reads that place from the run's own init line and carries
// what the run added there: a note it wrote, one moved in with an older mtime,
// and new index entries. A note the seat held that the run rewrote keeps the
// seat's version ([executorkeep.LeftHeldBySeat]); a file the box held before
// the launch is never taken; nothing is judged removed. The merged set's next
// restore, in that box (the place and its own) and in another, holds the note.
//
// Mutations, each red: take by mtime, every file, a held note's change or a
// removal; refuse the place.
func TestABoxsFirstRunAtAStatedPlaceAddsAndLosesNothing(t *testing.T) {
	t.Parallel()
	r, box, dir := memoryBox(t)
	paths := PathsFor(box)
	set := memoryOfFiles(sandbox.HarnessMemoryFile{Path: cm + claudeMemoryIndex, Content: "- [A](a.md) — a\n"},
		sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a\n"},
		sandbox.HarnessMemoryFile{Path: cm + "b.md", Content: "b\n"})
	put(t, paths.Home, "moved/old.md", "the image's\n")
	put(t, paths.Home, "elsewhere/in.md", "moved in\n")
	long := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(paths.Home, "elsewhere/in.md"), long, long); err != nil {
		t.Fatal(err)
	}
	pastSecond(t, paths.Home, fileCtime(t, filepath.Join(paths.Home, "moved/old.md")))
	launchClaudeMemory(t, r, box, set)
	saidAt(t, box, paths.Home+"/moved/")
	put(t, paths.Home, "moved/n.md", "new\n")
	put(t, paths.Home, "moved/a.md", "a, as a run that never saw it wrote it\n")
	put(t, paths.Home, "moved/"+claudeMemoryIndex, "- [A](a.md) — the run's\n- [N](n.md) — n\n- [I](in.md) — i\n")
	if err := os.Rename(filepath.Join(paths.Home, "elsewhere/in.md"), filepath.Join(paths.Home, "moved/in.md")); err != nil {
		t.Fatal(err)
	}
	take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	left := leftByPath(take)
	switch got, want := takenPaths(take), []string{cm + claudeMemoryIndex, cm + "in.md", cm + "n.md"}; {
	case !slices.Equal(got, want):
		t.Fatalf("the first take carried %v, want %v", got, want)
	case left[cm+"a.md"] != executorkeep.LeftHeldBySeat || left[claudeAutoMemoryStored] != "":
		t.Errorf("the take named %v; want the held note %q and the scope nothing", take.LeftOut,
			executorkeep.LeftHeldBySeat)
	}
	kept := mergedSet(t, set, take)
	want := map[string]string{cm + claudeMemoryIndex: "- [A](a.md) — a\n- [N](n.md) — n\n- [I](in.md) — i\n",
		cm + "a.md": "a\n", cm + "b.md": "b\n", cm + "n.md": "new\n", cm + "in.md": "moved in\n"}
	if len(kept.Files) != len(want) {
		t.Errorf("the kept set is %+v, want %v", kept.Files, want)
	}
	for _, f := range kept.Files {
		if want[f.Path] != f.Content {
			t.Errorf("the kept set holds %q at %s, want %q", f.Content, f.Path, want[f.Path])
		}
	}
	launchClaudeMemory(t, r, box, kept)
	other, otherBox, otherDir := memoryBox(t)
	launchClaudeMemory(t, other, otherBox, kept)
	for _, at := range []string{filepath.Join(paths.Home, "moved"), dir, otherDir} {
		if readBoxFile(at, "n.md") != "new\n" || readBoxFile(at, "in.md") != "moved in\n" {
			t.Errorf("the restore at %s lacks the first run's notes", at)
		}
	}
	if readBoxFile(filepath.Join(paths.Home, "moved"), "old.md") != "" {
		t.Errorf("the place was not emptied before the restore")
	}
}

// A FIRST TAKE TELLS THE RUN'S FILES BY THEIR STATUS CHANGE UNDER EVERY STAT A
// BOX MAY RUN (coreutils', busybox's): a file changed before the launch
// record's second is not the run's, one changed since is, at any depth, as is
// one in that second (the record itself); with no record none is; and a box
// with no stat says so rather than answer none. The read of what changed after
// the record names nothing of the record's own second, and a directory a file
// went from.
//
// Mutations, each red: compare strictly, or never; read the modification time;
// answer none without stat; name no directory.
func TestAFirstTakeTellsTheRunsFilesByStatusChangeUnderEveryStat(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, path, command string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "sh", "-c", command)
		cmd.Env = append(os.Environ(), "PATH="+path)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("the command failed: %v", err)
		}
		if string(out) == firstTakeUntimed {
			return string(out)
		}
		got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
		slices.Sort(got)
		return strings.Join(got, " ")
	}
	for _, name := range []string{"stat", "busybox"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bin := t.TempDir()
			if err := os.Symlink(prereqtest.OnPath(t, name, "a box's image may run it as its stat",
				"install "+name+", as ci.yml does"), filepath.Join(bin, "stat")); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			at := func(n string) string { return filepath.Join(dir, n) }
			put(t, dir, "before.md", "b\n")
			pastSecond(t, dir, fileCtime(t, at("before.md")))
			put(t, dir, "record", "{}")
			put(t, dir, "deep/same.md", "s\n")
			outside := t.TempDir()
			put(t, outside, "moved.md", "m\n")
			long := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
			if err := os.Chtimes(filepath.Join(outside, "moved.md"), long, long); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(outside, "moved.md"), at("moved.md")); err != nil {
				t.Fatal(err)
			}
			path := bin + ":" + os.Getenv("PATH")
			if got, want := run(t, path, firstTakeCommand(at("record"), dir)), "./deep/same.md ./moved.md ./record"; got != want {
				t.Errorf("the run's files read as %q, want %q", got, want)
			}
			if got := run(t, path, firstTakeCommand(at("none"), dir)); got != "" {
				t.Errorf("with no record the run's files read as %q, want none", got)
			}
			recorded := fileCtime(t, at("record"))
			tied := t.TempDir()
			put(t, tied, "deep/same.md", "s\n")
			put(t, tied, "record", "{}")
			if fileCtime(t, filepath.Join(tied, "deep/same.md")) == fileCtime(t, filepath.Join(tied, "record")) {
				if got := run(t, path, changedAfterCommand(filepath.Join(tied, "record"), tied)); got != "" {
					t.Errorf("in the record's own second %q reads as changed after it, want none", got)
				}
			}
			pastSecond(t, t.TempDir(), max(recorded, fileCtime(t, dir)))
			if err := os.Remove(at("deep/same.md")); err != nil {
				t.Fatal(err)
			}
			if got := run(t, path, changedAfterCommand(at("record"), dir)); got != "./deep" {
				t.Errorf("after a removal %q reads as changed after the record, want its directory", got)
			}
		})
	}
	t.Run("no stat", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		put(t, dir, "record", "{}")
		if got := run(t, os.Getenv("PATH"), withoutStat+firstTakeCommand(filepath.Join(dir, "record"), dir)); got != firstTakeUntimed {
			t.Errorf("a box with no stat answered %q, want %q", got, firstTakeUntimed)
		}
	})
}

// A READ OF WHAT THE RUN CHANGED THAT DID NOT TIME EVERY FILE SAYS SO, beside
// the files it did name: a box where one batch of them failed has not shown
// that the run left the rest alone.
//
// Mutation, red: end the answer the same whether or not a batch failed.
func TestAReadOfWhatTheRunChangedSaysWhereItMissedAFile(t *testing.T) {
	t.Parallel()
	const oneBatchOfTwo = `xargs() { command cat > /dev/null; printf './seen.md\0'; return 123; }` + "\n"
	for _, tc := range []struct {
		prelude string
		timed   bool
	}{{"", true}, {oneBatchOfTwo, false}} {
		_, box, _ := memoryBox(t)
		dir := t.TempDir()
		put(t, dir, "seen.md", "s\n")
		record := filepath.Join(t.TempDir(), "record")
		put(t, filepath.Dir(record), "record", "{}")
		long := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
		if err := os.Chtimes(record, long, long); err != nil {
			t.Fatal(err)
		}
		pastSecond(t, dir, fileCtime(t, record))
		put(t, dir, "seen.md", "again\n")
		changed, timed, err := runChanged(t.Context(), box, tc.prelude+firstTakeCommand(record, dir))
		if err != nil || timed != tc.timed || !slices.Equal(changed, []string{"./seen.md"}) {
			t.Errorf("the read names %v, timed %v (%v), want ./seen.md, %v", changed, timed, err, tc.timed)
		}
	}
}

// A FIRST TAKE CHECKS THE PLACE IN THE BOX AS A LAUNCH DOES, CHANGING
// NOTHING: a place the run's harness named that the launch never saw, through
// or below a link (dangling too) or in a checkout, is left out, named why,
// and nothing there is taken.
//
// Mutations, each red: count a dangling link absent; skip the check.
func TestAFirstTakeChecksThePlaceInTheBox(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, place string
		plant       func(t *testing.T, home string)
		why         executorkeep.LeftOutReason
	}{
		{name: "below a link", place: "lk/notes", why: executorkeep.LeftPlaceUnusable,
			plant: func(t *testing.T, home string) { link(t, t.TempDir(), filepath.Join(home, "lk")) }},
		{name: "below a dangling link", place: "lk/notes", why: executorkeep.LeftPlaceUnusable,
			plant: func(t *testing.T, home string) { link(t, filepath.Join(home, "none"), filepath.Join(home, "lk")) }},
		{name: "in a checkout", place: "repo/notes", why: executorkeep.LeftInCheckout,
			plant: func(t *testing.T, home string) { put(t, home, "repo/.git/HEAD", "ref: refs/heads/main\n") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, box, _ := memoryBox(t)
			home := PathsFor(box).Home
			launchClaudeMemory(t, r, box, memoryOfFiles(sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a\n"}))
			c.plant(t, home)
			saidAt(t, box, filepath.Join(home, c.place)+"/")
			take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
			if err != nil {
				t.Fatal(err)
			}
			if got := leftByPath(take)[claudeAutoMemoryStored]; got != c.why || len(take.Changes) != 0 {
				t.Errorf("the take named the scope %q and carried %v; want %q and nothing", got, takenPaths(take), c.why)
			}
		})
	}
}

// A FIRST TAKE READS ANY NUMBER OF THE RUN'S FILES: more notes at the place
// than one shell argument of 128 KiB holds the names of are each read, as many
// carried as a set may hold and the rest named, and the take does not fail.
//
// Mutation, red: name every file in one command.
func TestAFirstTakeReadsAnyNumberOfTheRunsFiles(t *testing.T) {
	t.Parallel()
	r, box, _ := memoryBox(t)
	home := PathsFor(box).Home
	launchClaudeMemory(t, r, box, memoryOfFiles(sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a\n"}))
	saidAt(t, box, home+"/moved/")
	const n = 1500
	name := strings.Repeat("n", 120)
	for i := range n {
		put(t, home, fmt.Sprintf("moved/%s-%d.md", name, i), "x\n")
	}
	take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
	if err != nil {
		t.Fatalf("the take failed: %v", err)
	}
	over := take.LeftOut.More
	for _, f := range take.LeftOut.Files {
		if f.Why != executorkeep.LeftOverSet {
			t.Errorf("the take left %s out as %q, want it past the set's bound", f.Path, f.Why)
		}
		over++
	}
	if got := len(take.Changes); got != executorkeep.HarnessSetMaxFiles || got+over != n {
		t.Errorf("the take carried %d notes and named %d over the set, want %d and the rest of %d", got, over,
			executorkeep.HarnessSetMaxFiles, n)
	}
}

// A FIRST TAKE IN A BOX THAT CANNOT TIME THE RUN NAMES ITS SCOPE, never
// dropping the run's notes unsaid: with no stat, or one that will not time the
// launch's record (no `-c`), it cannot tell them from the box's own, so it
// takes none.
//
// Mutations, each red: take the scope as if nothing were new; read a record
// stat will not time as no record.
func TestAFirstTakeInABoxWithNoStatNamesItsScope(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, prelude string }{
		{"no stat", withoutStat},
		{"a stat with no -c", "stat() { echo 'stat: unknown option -- c' >&2; return 1; }\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, box, _ := memoryBox(t)
			home := PathsFor(box).Home
			launchClaudeMemory(t, r, box, memoryOfFiles(sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a\n"}))
			saidAt(t, box, home+"/moved/")
			put(t, home, "moved/n.md", "new\n")
			take, err := r.TakeMemory(t.Context(), noStat{homeBox: asHomeBox(box), prelude: c.prelude}, nil, nil, true)
			if err != nil {
				t.Fatal(err)
			}
			if got := leftByPath(take)[claudeAutoMemoryStored]; got != executorkeep.LeftPlaceUntimed || len(take.Changes) != 0 {
				t.Errorf("the take named the scope %q and carried %v; want %q and nothing", got, takenPaths(take),
					executorkeep.LeftPlaceUntimed)
			}
		})
	}
}

// withoutStat is a prelude under which a [statusCommand] finds no stat: a
// FUNCTION, which a shell runs ahead of its applets, since a busybox that
// prefers its own finds its stat whatever PATH holds. That lookup is the
// command's only use of `command`; any other fails the test.
const withoutStat = `command() { [ "$*" = '-v stat' ] || echo "unexpected: command $*"; return 1; }` + "\n"

// noStat is a box whose first-take command runs behind prelude.
type noStat struct {
	homeBox
	prelude string
}

func (b noStat) Exec(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if strings.HasPrefix(cmd, "command -v stat") {
		cmd = b.prelude + cmd
	}
	return b.homeBox.Exec(ctx, cmd, opts)
}

// A RUN CANNOT BREAK A LAUNCH OR A TAKE BY WHAT IT LEAVES WHERE THE BOX KEEPS
// THE PLACE ITS HARNESS LAST NAMED: a directory there, with one inside it the
// box cannot enter, reads as none kept and is removed by the next launch,
// which goes on, as does the take after it, whether the run said a place or
// not; a place said is kept there again.
//
// Mutations, each red: remove it plainly; fail on a kept place that will not
// read.
func TestARunCannotBreakALaunchByWhatItLeavesAtTheKeptPlace(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		at   func(p Paths) string
		said bool
	}{
		{name: "said again", at: func(p Paths) string { return p.memoryStated(ClaudeCodeName) }, said: true},
		{name: "unsaid", at: func(p Paths) string { return p.memoryStated(ClaudeCodeName) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, box, dir := memoryBox(t)
			paths := PathsFor(box)
			mem := memoryOfFiles(sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a\n"})
			launchClaudeMemory(t, r, box, mem)
			rel, err := filepath.Rel(paths.Home, c.at(paths))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(c.at(paths)); err != nil {
				t.Fatal(err)
			}
			lockedDir(t, paths.Home, rel+"/locked")
			if c.said {
				saidAt(t, box, "~/notes/")
			}
			launchClaudeMemory(t, r, box, mem)
			if readBoxFile(dir, "a.md") != "a\n" {
				t.Errorf("the launch did not restore the seat's memory")
			}
			if _, err := r.TakeMemory(t.Context(), box, nil, nil, true); err != nil {
				t.Errorf("the take failed: %v", err)
			}
			if got := readBoxFile("/", c.at(paths)); c.said && got != "~/notes/" {
				t.Errorf("the box keeps %q as the place the run named, want ~/notes/", got)
			}
		})
	}
}

// A TAKE KEEPS ITS OWN HARNESS'S PLACE, NEVER ONE A RECORD NAMES: the record
// is the run's to rewrite, so one naming another harness keeps no place for
// either.
//
// Mutation, red: key the kept place by the record's harness.
func TestATakeKeepsOnlyItsOwnHarnesssPlace(t *testing.T) {
	t.Parallel()
	r, box, _ := memoryBox(t)
	paths := PathsFor(box)
	if _, err := writeMemoryLaunch(t.Context(), box, paths, nil, memoryLaunch{Harness: CodexName}); err != nil {
		t.Fatal(err)
	}
	saidAt(t, box, "~/elsewhere/")
	if _, err := r.TakeMemory(t.Context(), box, nil, nil, true); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{CodexName, ClaudeCodeName} {
		if got := readBoxFile("/", paths.memoryStated(h)); got != "" {
			t.Errorf("the take kept %q as %s's place", got, h)
		}
	}
}

// A LAUNCH READS WHERE THE BOX'S HARNESS LAST KEPT ITS MEMORY BEFORE IT CLEARS
// THE LAST RUN'S ARTEFACTS: a fresh box whose stream alone names the place has
// that place emptied and the seat's memory restored there by Start.
//
// Mutation, red: read the stream after the clear.
func TestStartReadsTheStatedPlaceBeforeItClearsTheStream(t *testing.T) {
	t.Parallel()
	r, box, _ := memoryBox(t)
	paths := PathsFor(box)
	writeHostProgram(t, filepath.Join(paths.BinDir(), "claude"),
		[]byte("#!/bin/sh\n[ \"$1\" != --version ] || echo '2.1.330 (Claude Code)'\n"), 0o700)
	put(t, paths.Home, "notes/stray.bin", "the harness's\n")
	saidAt(t, box, "~/notes/")
	if _, err := r.Start(t.Context(), box, sandbox.RunRequest{Brief: "x",
		Memory: memoryOfFiles(sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a\n"})}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if readBoxFile(paths.Home, "notes/stray.bin") != "" || readBoxFile(paths.Home, "notes/a.md") != "a\n" {
		t.Errorf("Start did not empty and restore the place the stream named")
	}
}

// A PLACE THE MEMORY MOVED FROM THAT WILL NOT EMPTY IS LEFT, NEVER THE
// SCOPE: only the launch's current place, unemptied, leaves its scope out.
//
// Mutation, red: mark the scope uncleared for its prior place.
func TestAPriorPlaceThatWillNotEmptyLeavesNoScopeOut(t *testing.T) {
	t.Parallel()
	r, box, _ := memoryBox(t)
	paths := PathsFor(box)
	mem := memoryOfFiles(sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a\n"})
	put(t, paths.ClaudeConfigDir(), "settings.json", `{"autoMemoryDirectory":"~/notes"}`)
	launchClaudeMemory(t, r, box, mem)
	lockedDir(t, paths.Home, "notes/locked")
	put(t, paths.ClaudeConfigDir(), "settings.json", `{"autoMemoryDirectory":"~/elsewhere"}`)
	launchClaudeMemory(t, r, box, mem)
	if readBoxFile(paths.Home, "elsewhere/a.md") != "a\n" {
		t.Errorf("the memory was not restored where it moved")
	}
	if rec := readLaunchRecord(t, box); len(rec.Uncleared) != 0 {
		t.Errorf("the launch named %v uncleared, want none", rec.Uncleared)
	}
}

// A PLACE IS FORGOTTEN ONCE THE HARNESS SAYS IT KEEPS NO MEMORY: a run whose
// init line names no directory (memory off) has the next launch restore where
// it places the memory alone, and keep no place for a later one.
//
// Mutation, red: keep the place through a line that names none.
func TestAPlaceIsForgottenOnceTheHarnessKeepsNoMemory(t *testing.T) {
	t.Parallel()
	r, box, dir := memoryBox(t)
	paths := PathsFor(box)
	mem := memoryOfFiles(sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a\n"})
	saidAt(t, box, "~/notes/")
	launchClaudeMemory(t, r, box, mem)
	off := claudeInitLine + `"cwd":"/w"}` + "\n"
	if err := box.WriteFile(t.Context(), paths.Stream(), []byte(off)); err != nil {
		t.Fatal(err)
	}
	launchClaudeMemory(t, r, box, mem)
	switch {
	case readBoxFile(dir, "a.md") != "a\n":
		t.Errorf("the launch did not restore where it places the memory")
	case readBoxFile(paths.Home, "notes/a.md") != "":
		t.Errorf("the launch restored at a place the harness no longer keeps")
	case readBoxFile("/", paths.memoryStated(ClaudeCodeName)) != "":
		t.Errorf("the box still keeps the place")
	}
}

// A FORGED RECORD OF A STATED PLACE IS NEITHER EMPTIED NOR READ: the launch
// record is the box's, which a run may rewrite, so a place it names that no
// launch may use (here the harness's own configuration) is held to the same
// checks before a launch empties it or a take reads it.
//
// Mutations, each red: trust the record's place.
func TestAForgedRecordOfAStatedPlaceIsNeitherEmptiedNorRead(t *testing.T) {
	t.Parallel()
	r, box, dir := memoryBox(t)
	paths := PathsFor(box)
	rel, err := filepath.Rel(paths.Home, dir)
	if err != nil {
		t.Fatal(err)
	}
	put(t, paths.Home, ".claude/keep/x.md", "the harness's own\n")
	if _, err := writeMemoryLaunch(t.Context(), box, paths, nil, memoryLaunch{Harness: ClaudeCodeName,
		Places: map[string]string{claudeAutoMemoryStored: rel}, Also: map[string]string{claudeAutoMemoryStored: ".claude/keep"},
		AlsoFiles: map[string][]string{claudeAutoMemoryStored: {cm + "x.md"}}}); err != nil {
		t.Fatal(err)
	}
	saidAt(t, box, "~/.claude/keep/")
	take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(take.Changes) != 0 {
		t.Errorf("the take read the forged place: %v", takenPaths(take))
	}
	launchClaudeMemory(t, r, box, memoryOfFiles(sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a\n"}))
	if readBoxFile(paths.Home, ".claude/keep/x.md") == "" {
		t.Errorf("the launch emptied the forged place")
	}
}

// EVERY RUNNER DECLARES WHAT IT LOADS OF A HOME, so a stated place holds no
// file any harness of a seat's chain would load as its own configuration or
// instructions: a runner added without its declaration fails here.
func TestEveryRunnerDeclaresWhatItLoadsOfAHome(t *testing.T) {
	t.Parallel()
	paths := Paths{Home: "/home/agent"}
	for _, h := range Registered() {
		l, ok := h.(homeLoader)
		if !ok {
			t.Errorf("%s declares nothing it loads of a home", h.Name())
			continue
		}
		got := l.homeLoads(paths)
		if len(got.Dirs) == 0 || len(got.Names) == 0 {
			t.Errorf("%s declares directories %v and names %v; want some of each", h.Name(), got.Dirs, got.Names)
		}
		for _, d := range got.Dirs {
			if !executorkeep.ValidHarnessPath(d) {
				t.Errorf("%s declares %q, no path under a home", h.Name(), d)
			}
		}
	}
	all := allHomeLoads(paths)
	for _, name := range []string{"agents.md", "CLAUDE.md", "QWEN.md", "GEMINI.md", "copilot-instructions.md",
		executorkeep.SkillFile, "HERMES.md"} {
		if !all.loadedName(name) {
			t.Errorf("no runner declares %s", name)
		}
	}
	for _, rel := range []string{".claude", ".codex/x", ".gemini", "a/b/.agents", "a/b/_agent", ".copilot/n",
		".grok", ".qwen", ".config/opencode", ".kimi-code", ".hermes", ".pi"} {
		if !all.holds(rel) {
			t.Errorf("no runner declares %s", rel)
		}
	}
}

// readLaunchRecord is the box's record of its last memory restore.
func readLaunchRecord(t *testing.T, box sandbox.Sandbox) memoryLaunch {
	t.Helper()
	raw, err := box.ReadFile(t.Context(), PathsFor(box).memoryLaunchRecord())
	if err != nil {
		t.Fatal(err)
	}
	var rec memoryLaunch
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

// link makes a symbolic link at at naming to.
func link(t *testing.T, to, at string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(to, at); err != nil {
		t.Fatal(err)
	}
}

// A KEPT PLACE THE BOX REFUSES TO READ IS NONE KEPT; ONE IT CANNOT REACH FAILS:
// what stands at the file is the run's to break (keepStated), but a box that
// does not answer has not kept nothing, as a launch's prior record tells them
// ([Runner.priorPlaces]).
//
// Mutation: read every failed read as none kept.
func TestAKeptPlaceTheBoxCannotReachIsNotNoneKept(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		err   error
		fails bool
	}{
		{"refused", fs.ErrPermission, false},
		{"not a regular file", sandbox.ErrNotRegularFile, false},
		{"unreachable", errors.New("box unreachable"), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			box := sandbox.NewFakeSandbox("box-1")
			paths := PathsFor(box)
			box.ReadErr = func(p string) error {
				if p == paths.memoryStated(ClaudeCodeName) {
					return c.err
				}
				return nil
			}
			got, err := keepStated(t.Context(), box, paths, ClaudeCodeName, "", statedUnread)
			if (err != nil) != c.fails || got != "" {
				t.Errorf("keepStated = %q, %v; want none kept, failing %v", got, err, c.fails)
			}
		})
	}
}

// A FIRST TAKE COMPARES TIMES OF ANY DIGITS UNDER EVERY SHELL A BOX MAY RUN:
// a status change past 2³¹ seconds (2038-01-19) is no earlier than one before
// it, as a shell of 32-bit integers (mksh) would otherwise wrap it; one of more
// digits is later, of fewer earlier, and an equal one is the run's, but not a
// change after it.
//
// Mutations, each red: compare the two as numbers, and mksh reads 2³¹ as before
// 2³¹ - 1; print an equal one whatever the second argument.
func TestAFirstTakeComparesTimesOfAnyDigitsUnderEveryShell(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// The stand-in stat, a function so no busybox prefers its own applet,
	// prints the file's own bytes as its status change.
	const standIn = `stat() { cat -- "$4"; }; `
	times := map[string]string{"past": "2147483648", "before": "2147483646", "same": "2147483647", "longer": "10000000000",
		"shorter": "999999999"}
	for name, at := range times {
		put(t, dir, name, at)
	}
	want := map[string]string{"1": "./longer ./past ./same", "0": "./longer ./past"}
	for _, shell := range []string{"sh", "dash", "bash", "mksh", "busybox"} {
		argv := []string{prereqtest.OnPath(t, shell, "a box's image may run its scripts under it", "install "+shell+", as ci.yml does")}
		if shell == "busybox" {
			argv = append(argv, "sh")
		}
		for same, names := range want {
			args := append(slices.Clone(argv), "-c", standIn+firstTakeEach, "_", "2147483647", same)
			for _, name := range slices.Sorted(maps.Keys(times)) {
				args = append(args, "./"+name)
			}
			cmd := exec.CommandContext(t.Context(), args[0], args[1:]...)
			cmd.Dir = dir
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%s: %v", shell, err)
			}
			got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
			slices.Sort(got)
			if strings.Join(got, " ") != names {
				t.Errorf("%s, an equal time as %s, took %q, want %q", shell, same, got, names)
			}
		}
	}
}

// A STATED PLACE BESIDE A KEYED SCOPE CARRIES WHAT ITS ROW DECLARES THERE, a
// store and the harness's state as well as its notes; one it does not declare,
// or an executable, is restored and taken at the launch's own place alone.
//
// Mutations, each red: carry markdown alone; carry every file; carry an
// executable.
func TestAStatedPlaceCarriesWhatAKeyedScopesRowDeclares(t *testing.T) {
	t.Parallel()
	row := memoryStore{Root: func(p Paths) string { return p.Home }, Stores: []string{"projects/*/state.sqlite"},
		Unloaded: []string{"projects/*/state.sqlite", "projects/*/meta.json"}}
	keyed := memoryScope{Dir: "projects", Kind: executorkeep.FileMemory,
		Key: func(memoryFacts) (string, bool) { return "here", true }}
	paths := Paths{Home: "/home/user"}
	for name, want := range map[string]bool{"state.sqlite": true, "meta.json": true, "memory/a.md": true,
		"other.sqlite": false, "run.sh": false} {
		if got := row.alsoCarries(paths, keyed, "projects/there", keyed.stored()+"/"+name, false, homeLoads{}); got != want {
			t.Errorf("%s is carried at the stated place: %v, want %v", name, got, want)
		}
	}
	if row.alsoCarries(paths, keyed, "projects/there", keyed.stored()+"/state.sqlite", true, homeLoads{}) {
		t.Error("an executable is carried at the stated place")
	}
}

// A LAUNCH'S MEMORY RECORD IS TOLD BEFORE IT REPLACES THE LAST ONE, and is not written where
// it could not be: a box whose launch then fails is known by whichever of the two it holds.
//
// Mutation: write the record first, or whatever the telling answers.
func TestALaunchsMemoryRecordIsToldBeforeItReplacesTheLast(t *testing.T) {
	t.Parallel()
	_, box, _ := memoryBox(t)
	paths := PathsFor(box)
	last, err := writeMemoryLaunch(t.Context(), box, paths, nil, memoryLaunch{Harness: CodexName})
	if err != nil {
		t.Fatal(err)
	}
	held := func() string {
		raw, readErr := box.ReadFile(t.Context(), paths.memoryLaunchRecord())
		if readErr != nil {
			t.Fatal(readErr)
		}
		return memoryLaunchDigest(raw)
	}
	refused := errors.New("the box's record could not be written")
	var told string
	var answer error
	next := func(_ context.Context, digest string) error {
		if told = digest; held() != last {
			t.Error("the record was replaced before its digest was told")
		}
		return answer
	}
	answer = refused
	if _, err = writeMemoryLaunch(t.Context(), box, paths, next, memoryLaunch{Harness: ClaudeCodeName}); !errors.Is(err,
		refused) || held() != last {
		t.Fatalf("a refused record = %v, the box holding the last one: %v", err, held() == last)
	}
	answer = nil
	digest, err := writeMemoryLaunch(t.Context(), box, paths, next, memoryLaunch{Harness: ClaudeCodeName})
	if err != nil || digest != told || held() != told {
		t.Errorf("the record = %q, %v, told as %q, the box holding %q; want the one told", digest, err, told, held())
	}
}
