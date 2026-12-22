package executor

import (
	"bytes"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// hermesOwnFiles are the files of a skill Hermes wrote as name, by path in its
// directory: scripts-old.md and scripts/run.py sort one way as paths' names and
// the other as strings.
func hermesOwnFiles(name string) map[string]string {
	return map[string]string{"SKILL.md": hermesSkill(name), "scripts/run.py": "print(1)\n", "scripts-old.md": "old\n"}
}

// hermesRuntimeCaches are what a run of a skill's script leaves beside it, by
// path in the skill's directory, which no hash of Hermes's counts.
var hermesRuntimeCaches = map[string]string{"scripts/__pycache__/run.cpython-313.pyc": "x", "scripts/run.pyc": "y"}

// The hashes of [hermesOwnFiles] by Hermes's own functions at v0.23.3
// (tools/skills_sync.py's dir_hash, tools/skills_guard.py's content_hash).
const (
	alphaBundled = "611fe0360f2d1f5d689e65b4ad7e04aa"
	betaBundled  = "612eb6a9011d4f45fd6f0ec89a941350"
	fetchedHub   = "sha256:a15c42917c673cfd"
	otherHub     = "sha256:90ddc53d9af5af86"
)

// A SKILL OF HERMES'S OWN THE RUN CHANGED IS NAMED, once by its directory, and
// an untouched one never: Hermes's agent edits a bundled or a fetched skill in
// place, so a note's text may have been moved there, which no take carries. It
// is told by the hash Hermes keeps of what it wrote, a script's caches aside,
// and only where that hash answers for a skill of the box; a file that stood at
// the launch is told by its own digest. A file in no skill is named, a
// category's DESCRIPTION.md never.
//
// Mutations, each red: name nothing Hermes wrote; name each file of a skill;
// count the caches; order one hash's files as the other's; compare with no
// proof the rule holds; prove it by the added skills alone.
func TestASkillOfHermessOwnTheRunChangedIsNamed(t *testing.T) {
	t.Parallel()
	const alpha, beta = "skills/apps/alpha", "skills/apps/beta"
	const fetched, other = "skills/fetched", "skills/other"
	manifest := "alpha:" + alphaBundled + "\nbeta:" + betaBundled + "\n"
	write := func(t *testing.T, home, dir string, files map[string]string) {
		t.Helper()
		for rel, content := range files {
			put(t, home, dir+"/"+rel, content)
		}
	}
	for name, c := range map[string]struct {
		stood    bool   // the bundled skills stood at the launch, as in a kept box
		manifest string // "" for the true one
		run      map[string]string
		want     []string
	}{
		"nothing": {run: map[string]string{"skills/apps/DESCRIPTION.md": "Apps\n"}},
		"a bundled skill edited": {run: map[string]string{beta + "/SKILL.md": hermesSkill("beta") + "a note\n"},
			want: []string{beta}},
		"a file added to a bundled skill": {run: map[string]string{beta + "/notes.md": "a note\n"}, want: []string{beta}},
		"a fetched skill edited":          {run: map[string]string{other + "/scripts-old.md": "a note\n"}, want: []string{other}},
		"a file in no skill":              {run: map[string]string{"skills/apps/notes.md": "a note\n"}, want: []string{"skills/apps/notes.md"}},
		"a file added to one that stood at the launch": {stood: true,
			run: map[string]string{beta + "/notes.md": "a note\n"}, want: []string{beta}},
		"a file edited that stood at the launch": {stood: true,
			run:  map[string]string{beta + "/SKILL.md": hermesSkill("beta") + "a note\n", beta + "/notes.md": "more\n"},
			want: []string{beta + "/SKILL.md"}},
		"a rule of hashing this build does not know": {manifest: "alpha:" + betaBundled + "\nbeta:" + alphaBundled + "\n",
			run: map[string]string{beta + "/notes.md": "a note\n"}},
		"a skill Hermes keeps no hash of": {manifest: "alpha:" + alphaBundled + "\nbeta\n",
			run: map[string]string{beta + "/notes.md": "a note\n"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, home := hermesMemoryBox(t)
			bundle := func() {
				write(t, home, alpha, hermesOwnFiles("alpha"))
				write(t, home, beta, hermesOwnFiles("beta"))
				if c.manifest == "" {
					c.manifest = manifest
				}
				put(t, home, "skills/.bundled_manifest", c.manifest)
			}
			if c.stood {
				bundle()
			}
			launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
			if !c.stood {
				bundle()
			}
			write(t, home, fetched, hermesOwnFiles("fetched"))
			write(t, home, other, hermesOwnFiles("other"))
			put(t, home, "skills/.hub/lock.json", `{"installed": {"fetched": {"install_path": "fetched", "content_hash": "`+
				fetchedHub+`"}, "other": {"install_path": "other", "content_hash": "`+otherHub+`"}}}`)
			for _, dir := range []string{alpha, fetched} {
				write(t, home, dir, hermesRuntimeCaches)
			}
			write(t, home, "", c.run)
			take, err := r.TakeMemory(t.Context(), box, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			left := leftByPath(take)
			if got := keysOf(left); !slices.Equal(got, c.want) || len(take.Changes) != 0 || len(take.LeftOut.Files) != len(c.want) {
				t.Errorf("the take names %v and changes %v, want %v named and no change", take.LeftOut.Files,
					keysOf(changesByPath(take)), c.want)
			}
			for p, why := range left {
				if why != executorkeep.LeftDelivered {
					t.Errorf("%s is left out as %s, want %s", p, why, executorkeep.LeftDelivered)
				}
			}
		})
	}
}

// A FILE THE LAUNCH RESTORED IS THE RUN'S ONLY WHERE THE RUN CHANGED IT, in
// what reads as Hermes's own too: a skill's file with no SKILL.md beside it, or
// a skill of a name a later Hermes ships. Named untouched, it would hold the
// seat's removals at every take of every box, and a seat could delete nothing.
// One the run did change is named, as no take carries it.
//
// Mutations, each red: read no restored file as the launch's; name an unchanged
// one; pass over a changed one.
func TestARestoredFileAmongHermessOwnIsNamedOnlyOnceChanged(t *testing.T) {
	t.Parallel()
	const page, script, shipped = "skills/deploy/SKILL.md", "skills/deploy/run.sh", "skills/beta/SKILL.md"
	alone := map[string]string{script: "echo 1\n"}
	whole := map[string]string{page: hermesSkill("deploy"), script: "echo 1\n"}
	named := map[string]string{shipped: hermesSkill("beta")}
	for name, c := range map[string]struct {
		stored  map[string]string
		run     map[string]string // by path, "" to delete it
		removed []string
		want    []string
	}{
		"a file with no page beside it":           {stored: alone},
		"a file with no page beside it, edited":   {stored: alone, run: map[string]string{script: "a note\n"}, want: []string{script}},
		"a page deleted alone":                    {stored: whole, run: map[string]string{page: ""}, removed: []string{page}},
		"a skill of a name Hermes ships":          {stored: named},
		"a skill of a name Hermes ships, edited":  {stored: named, run: map[string]string{shipped: hermesSkill("beta") + "a note\n"}, want: []string{shipped}},
		"a skill of a name Hermes ships, grown":   {stored: named, run: map[string]string{"skills/beta/notes.md": "a note\n"}, want: []string{"skills/beta"}},
		"a skill of a name Hermes ships, deleted": {stored: named, run: map[string]string{shipped: ""}, removed: []string{shipped}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, home := hermesMemoryBox(t)
			set := &sandbox.HarnessMemory{}
			for _, p := range slices.Sorted(maps.Keys(c.stored)) {
				set.Files = append(set.Files, sandbox.HarnessMemoryFile{Path: p, Content: c.stored[p]})
			}
			launchMemory(t, r, box, set, sandbox.MemorySetup{Made: true})
			for rel, content := range hermesOwnFiles("alpha") {
				put(t, home, "skills/apps/alpha/"+rel, content)
			}
			put(t, home, "skills/.bundled_manifest", "alpha:"+alphaBundled+"\nbeta:"+betaBundled+"\n")
			for p, content := range c.run {
				if content != "" {
					put(t, home, p, content)
				} else if err := os.Remove(filepath.Join(home, p)); err != nil {
					t.Fatal(err)
				}
			}
			take, err := r.TakeMemory(t.Context(), box, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := keysOf(leftByPath(take)); !slices.Equal(got, c.want) || take.LeftOut.HoldRemovals() != (len(c.want) > 0) {
				t.Errorf("the take names %+v, want %v", take.LeftOut.Files, c.want)
			}
			changes := changesByPath(take)
			if got := keysOf(changes); !slices.Equal(got, c.removed) {
				t.Errorf("the take changes %v, want %v removed", got, c.removed)
			}
			for p, change := range changes {
				if !change.Removed() {
					t.Errorf("%s came back as %+v, want a removal", p, change)
				}
			}
		})
	}
}

// A RESTORED SKILL UNDER THE NAME OF ONE THE LAUNCH LEFT HOLDS NOTHING UNTIL
// CHANGED: a person's setup may add a skill of a stored one's name in another
// directory. No take carries the stored one's changes then, so a changed file
// is named; an untouched one, named, would hold every removal in every box.
//
// Mutations, each red: name an untouched file; name no restored one.
func TestARestoredSkillUnderASetupsNameIsNamedOnlyOnceChanged(t *testing.T) {
	t.Parallel()
	const mine, old = "skills/deploy/SKILL.md", "skills/old/SKILL.md"
	for name, c := range map[string]struct {
		run     map[string]string
		gone    string
		removed []string
		want    []string
	}{
		"untouched": {removed: []string{old}},
		"edited": {run: map[string]string{mine: hermesSkill("deploy") + "a note\n"}, removed: []string{old},
			want: []string{mine}},
		"a file added": {run: map[string]string{"skills/deploy/notes.md": "a note\n"}, removed: []string{old},
			want: []string{"skills/deploy/notes.md"}},
		"deleted": {gone: mine, removed: []string{mine, old}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, home := hermesMemoryBox(t)
			put(t, home, "skills/ops/deploy/SKILL.md", hermesSkill("deploy")+"the setup's\n")
			launchMemory(t, r, box, &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
				{Path: mine, Content: hermesSkill("deploy")}, {Path: old, Content: hermesSkill("old")}}},
				sandbox.MemorySetup{Made: true})
			for p, content := range c.run {
				put(t, home, p, content)
			}
			for _, p := range []string{old, c.gone} {
				if p == "" {
					continue
				}
				if err := os.Remove(filepath.Join(home, p)); err != nil {
					t.Fatal(err)
				}
			}
			take, err := r.TakeMemory(t.Context(), box, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := keysOf(leftByPath(take)); !slices.Equal(got, c.want) || take.LeftOut.HoldRemovals() != (len(c.want) > 0) {
				t.Errorf("the take names %+v, want %v", take.LeftOut.Files, c.want)
			}
			changes := changesByPath(take)
			if got := keysOf(changes); !slices.Equal(got, c.removed) {
				t.Errorf("the take changes %v, want %v removed", got, c.removed)
			}
			for p, change := range changes {
				if !change.Removed() {
					t.Errorf("%s came back as %+v, want a removal", p, change)
				}
			}
		})
	}
}

// A HASH NO SKILL ANSWERS IS WARNED OF, NEVER SILENT: under a rule this build
// does not know, an edited skill of Hermes's own is not told, so nothing is
// left out for it and no removal is held, and the log names the release whose
// rule that is. Not parallel: the log is the process's.
//
// Mutations, each red: warn of nothing; leave the release out; name every skill
// that does not answer.
func TestAHashNoSkillAnswersIsWarnedOfWithHermessRelease(t *testing.T) {
	r, box, home := hermesMemoryBox(t)
	launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	for _, name := range []string{"alpha", "beta"} {
		for rel, content := range hermesOwnFiles(name) {
			put(t, home, "skills/apps/"+name+"/"+rel, content)
		}
	}
	put(t, home, "skills/.bundled_manifest", "alpha:"+betaBundled+"\nbeta:"+alphaBundled+"\n")
	put(t, home, "skills/apps/beta/notes.md", "a note\n")
	writeHostProgram(t, filepath.Join(PathsFor(box).BinDir(), "hermes"),
		[]byte("#!/bin/sh\necho 'Hermes Agent v9.8.7 (2030.1.1)'\n"), 0o700)
	var out bytes.Buffer
	logging.Configure(slog.LevelWarn, logging.FormatText, &out)
	t.Cleanup(func() { logging.Configure(slog.LevelError, logging.FormatText, io.Discard) })
	take, err := r.TakeMemory(t.Context(), box, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !take.LeftOut.Empty() || take.LeftOut.HoldRemovals() || len(take.Changes) != 0 {
		t.Errorf("the take leaves out %+v and changes %v, want nothing told", take.LeftOut, keysOf(changesByPath(take)))
	}
	for _, want := range []string{"hermes_skill_hash_unmatched", "release=9.8.7", "hash=md5"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the log says %q, want %s in it", out.String(), want)
		}
	}
}

// HERMES'S HASHES ARE HERMES'S UNDER EVERY SHELL A BOX MAY RUN: each directory
// answers what Hermes's own function does, a line each, caches aside, and one
// that is not there an empty line, so the rest keep their places.
//
// Mutations, each red: drop the empty line; order a bundled skill's files as
// strings; end a hub's path with no NUL.
func TestHermessHashesAreHermessUnderEveryShell(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, name := range []string{"alpha", "beta", "fetched", "other"} {
		files := hermesOwnFiles(name)
		maps.Copy(files, hermesRuntimeCaches)
		for rel, content := range files {
			put(t, dir, name+"/"+rel, content)
		}
	}
	at := func(names ...string) []string {
		for i, n := range names {
			names[i] = filepath.Join(dir, n)
		}
		return names
	}
	for _, shell := range []string{"sh", "dash", "bash", "mksh", "busybox"} {
		argv := []string{prereqtest.OnPath(t, shell, "a box's image may run its scripts under it", "install "+shell+", as ci.yml does")}
		if shell == "busybox" {
			argv = append(argv, "sh")
		}
		for _, c := range []struct {
			sum  hermesSum
			dirs []string
			kept []string
		}{{hermesBundledSum, at("alpha", "none", "beta"), []string{alphaBundled, "", betaBundled}},
			{hermesHubSum, at("fetched", "none", "other"), []string{fetchedHub, "", otherHub}}} {
			args := append(slices.Clone(argv), "-c", hermesSumsCommand(c.sum, c.dirs))
			out, err := exec.CommandContext(t.Context(), args[0], args[1:]...).Output()
			got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
			if err != nil || len(got) != len(c.kept) || got[1] != "" || !c.sum.answers(got[0], c.kept[0]) ||
				!c.sum.answers(got[2], c.kept[2]) || c.sum.answers(got[0], c.kept[2]) {
				t.Errorf("%s: %s of %v came to %q (%v), want %q", shell, c.sum.tool, c.dirs, got, err, c.kept)
			}
		}
	}
}

// A FILE THE LAUNCH OR THE SETUP LEFT IS NAMED ONCE THE RUN MADE IT ONE THE TAKE
// CANNOT READ, a note's text appended to it perhaps: grown past a file's bound,
// or a link in its place. One already past the bound at the launch is not told
// changed, and is not named.
//
// Mutations, each red: pass over a launch's file too large; pass over one not
// read; name one with no digest.
func TestALaunchsFileTheTakeCannotReadIsNamedWhereItsRunChangedIt(t *testing.T) {
	t.Parallel()
	r, box, home := hermesMemoryBox(t)
	huge := strings.Repeat("x", executorkeep.HarnessFileMaxBytes+1)
	const grown, linked, setup, large = "skills/tool/SKILL.md", "skills/tool/ref.md", "skills/set/SKILL.md", "skills/tool/large.md"
	put(t, home, setup, hermesSkill("set"))
	paths := PathsFor(box)
	req := sandbox.RunRequest{Memory: &sandbox.HarnessMemory{}, MemorySetup: sandbox.MemorySetup{Made: true}}
	cleared, err := r.clearMemory(t.Context(), box, paths, req, "")
	if err != nil {
		t.Fatal(err)
	}
	for rel, content := range map[string]string{grown: hermesSkill("tool"), linked: "ref\n", large: huge} {
		put(t, home, rel, content) // the launch's
	}
	if _, err := r.restoreMemory(t.Context(), box, paths, req, cleared); err != nil {
		t.Fatal(err)
	}
	put(t, home, grown, hermesSkill("tool")+huge)
	put(t, home, setup, hermesSkill("set")+huge)
	if err := os.Remove(filepath.Join(home, linked)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, grown), filepath.Join(home, linked)); err != nil {
		t.Fatal(err)
	}
	take, err := r.TakeMemory(t.Context(), box, nil, nil)
	want := map[string]executorkeep.LeftOutReason{grown: executorkeep.LeftDelivered,
		linked: executorkeep.LeftDelivered, setup: executorkeep.LeftDelivered}
	if left := leftByPath(take); err != nil || !maps.Equal(left, want) || len(take.Changes) != 0 {
		t.Errorf("the take leaves out %v and changes %v (%v), want %v", left, keysOf(changesByPath(take)), err, want)
	}
}

// A STORED FILE THE LAUNCH DID NOT RESTORE IS NAMED BESIDE ITS SKILL'S CHANGES,
// by the stored copy's digest: a setup's own file at a path in the seat's skill,
// or a link the launch found above it, keeps the seat's from being restored, and
// unnamed the apply would read the stored one as another run's and leave the
// skill's every later change out.
//
// Mutations, each red: record no skipped file; record none behind a link.
func TestAStoredSkillFileTheLaunchSkippedIsNamedBesideItsSkill(t *testing.T) {
	t.Parallel()
	const page, ref = "skills/deploy/SKILL.md", "skills/deploy/scripts/ref.md"
	for name, linked := range map[string]bool{"a setup's own file": false, "a file behind a setup's link": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, home := hermesMemoryBox(t)
			if linked {
				put(t, PathsFor(box).Home, "plain/ref.md", "the setup's\n")
				if err := os.MkdirAll(filepath.Join(home, path.Dir(page)), 0o755); err != nil {
					t.Fatal(err)
				}
				link(t, filepath.Join(PathsFor(box).Home, "plain"), filepath.Join(home, path.Dir(ref)))
			} else {
				put(t, home, ref, "the setup's\n")
			}
			launchMemory(t, r, box, &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
				{Path: page, Content: hermesSkill("deploy")}, {Path: ref, Content: "the seat's\n"}}}, sandbox.MemorySetup{Made: true})
			if raw, _ := os.ReadFile(filepath.Join(home, ref)); string(raw) != "the setup's\n" {
				t.Fatalf("the launch left %q at the setup's file", raw)
			}
			put(t, home, page, hermesSkill("deploy")+"learned more\n")
			take, err := r.TakeMemory(t.Context(), box, nil, nil)
			if want := map[string]string{ref: executorkeep.FileDigest("the seat's\n")}; err != nil ||
				!slices.Equal(keysOf(changesByPath(take)), []string{page}) || !maps.Equal(take.Beside, want) {
				t.Errorf("the take changes %v beside %v (%v), want %s beside %v", keysOf(changesByPath(take)), take.Beside,
					err, page, want)
			}
		})
	}
}

// EVERY FILE A ROW NAMES APART HOLDS TEXT OR IS DECLARED STATE: losing one of
// its harness's state files holds nothing the run removed
// ([memoryStore.StateFiles]), and a note's file declared so would lose the text
// moved into it. So a new one answers here, and each declared is one a row keeps.
//
// Mutations, each red: drop a state file's declaration; declare MEMORY.md one.
func TestEveryFileARowNamesApartHoldsTextOrIsDeclaredState(t *testing.T) {
	t.Parallel()
	// Each path a row names that may hold a note's text.
	text := []string{"MEMORY.md", "USER.md", ".archive", "observations"}
	named := 0
	for harness, row := range harnessMemory {
		paths := Paths{Home: "/home/user"}
		var files []string
		for f := range row.Formats {
			files = append(files, row.homeRel(paths, f))
		}
		for _, s := range row.Scopes {
			if s.File {
				files = append(files, row.homeRel(paths, s.stored()))
			}
		}
		files = slices.Concat(files, row.Carried, row.Unloaded)
		// A format names a keyed scope's file by the key's token, a glob by `*`.
		names := func(glob, f string) bool { ok, err := path.Match(glob, f); return err == nil && ok }
		for _, f := range files {
			named++
			state := slices.ContainsFunc(row.StateFiles, func(glob string) bool { return names(glob, f) })
			if state == slices.Contains(text, path.Base(f)) {
				t.Errorf("%s's row names %s, declared state %v: declare it in StateFiles where it holds no note's "+
					"text, else list it here", harness, f, state)
			}
		}
		for _, f := range row.StateFiles {
			if !slices.ContainsFunc(files, func(file string) bool { return names(f, file) }) {
				t.Errorf("%s's row declares %s its state, a file it names nowhere else", harness, f)
			}
		}
	}
	if named < 12 {
		t.Errorf("%d files are named across the rows: the walk reads too few", named)
	}
}

// A STATE FILE THE TAKE CANNOT KEEP IS NAMED ONE, and its change is marked, so
// neither the take nor the apply holds what the run removed for it. Mutations,
// each red: name it by why; mark no change.
func TestAStateFileTheTakeCannotKeepHoldsNothing(t *testing.T) {
	t.Parallel()
	r, box, home := hermesMemoryBox(t)
	launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	put(t, home, "skills/.curator_state", "\xff\xfe")
	put(t, home, "skills/.curator_suppressed", "apple-notes\n")
	put(t, home, "memories/MEMORY.md", "a note")
	take, err := r.TakeMemory(t.Context(), box, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []executorkeep.LeftOut{{Path: "skills/.curator_state", Why: executorkeep.LeftStateFile}}
	if got := changesByPath(take); !slices.Equal(take.LeftOut.Files, want) || take.LeftOut.HoldRemovals() ||
		!got["skills/.curator_suppressed"].StateFile || got["memories/MEMORY.md"].StateFile {
		t.Errorf("the take leaves out %+v and changes %+v, want %+v and the curator's file alone marked state",
			take.LeftOut.Files, got, want)
	}
}
