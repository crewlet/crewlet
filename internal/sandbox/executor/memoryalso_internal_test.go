package executor

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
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
	take, err := r.TakeMemory(t.Context(), box, nil)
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

// lockedDir makes dir under home with a file in it, then takes every
// permission from it, so nothing removes it; given back at the test's end.
func lockedDir(t *testing.T, home, dir string) {
	t.Helper()
	put(t, home, dir+"/f.md", "kept\n")
	p := filepath.Join(home, dir)
	if err := os.Chmod(p, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(p, 0o700) })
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
			take, err := r.TakeMemory(t.Context(), box, nil)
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
			if _, err := writeMemoryLaunch(t.Context(), box, paths, memoryLaunch{Harness: CodexName}); err != nil {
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
	take, err := r.TakeMemory(t.Context(), box, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := leftByPath(take)[claudeAutoMemoryStored]; got != executorkeep.LeftPlaceUnusable {
		t.Errorf("the scope is named %q, want %q", got, executorkeep.LeftPlaceUnusable)
	}
}

// fileCtime is the second the file at p last changed status.
func fileCtime(t *testing.T, p string) int64 {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "stat", "-c", "%Z", "--", p).Output()
	if err != nil {
		t.Fatalf("stat %s: %v", p, err)
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n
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
	take, err := r.TakeMemory(t.Context(), box, nil)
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
// record's second is not the run's, one changed since is, as is one in that
// second (the record itself); a file gone is not, and with no record none is.
//
// Mutations, each red: compare strictly; read the modification time; answer
// nothing for a file gone.
func TestAFirstTakeTellsTheRunsFilesByStatusChangeUnderEveryStat(t *testing.T) {
	t.Parallel()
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
			put(t, dir, "same.md", "s\n")
			put(t, dir, "elsewhere/moved.md", "m\n")
			long := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
			if err := os.Chtimes(at("elsewhere/moved.md"), long, long); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(at("elsewhere/moved.md"), at("moved.md")); err != nil {
				t.Fatal(err)
			}
			for _, c := range []struct {
				record string
				want   string
			}{{at("record"), "0\n1\n1\n1\n0\n"}, {at("none"), "0\n0\n0\n0\n0\n"}} {
				files := []string{at("before.md"), at("record"), at("same.md"), at("moved.md"), at("gone.md")}
				cmd := exec.CommandContext(t.Context(), "sh", "-c", firstTakeCommand(c.record, files))
				cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
				out, err := cmd.Output()
				if err != nil || string(out) != c.want {
					t.Errorf("with record %s: %q, %v; want %q", c.record, out, err, c.want)
				}
			}
		})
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
			take, err := r.TakeMemory(t.Context(), box, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := leftByPath(take)[claudeAutoMemoryStored]; got != c.why || len(take.Changes) != 0 {
				t.Errorf("the take named the scope %q and carried %v; want %q and nothing", got, takenPaths(take), c.why)
			}
		})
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
	put(t, paths.BinDir(), "claude", "#!/bin/sh\n[ \"$1\" != --version ] || echo '2.1.330 (Claude Code)'\n")
	if err := os.Chmod(filepath.Join(paths.BinDir(), "claude"), 0o700); err != nil {
		t.Fatal(err)
	}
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
	if _, err := writeMemoryLaunch(t.Context(), box, paths, memoryLaunch{Harness: ClaudeCodeName,
		Places: map[string]string{claudeAutoMemoryStored: rel}, Also: map[string]string{claudeAutoMemoryStored: ".claude/keep"},
		AlsoFiles: map[string][]string{claudeAutoMemoryStored: {cm + "x.md"}}}); err != nil {
		t.Fatal(err)
	}
	saidAt(t, box, "~/.claude/keep/")
	take, err := r.TakeMemory(t.Context(), box, nil)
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
