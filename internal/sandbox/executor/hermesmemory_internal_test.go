package executor

import (
	"context"
	"errors"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// hermesMemoryBox is a real box on the engine host, its Hermes home, and a
// Hermes runner.
func hermesMemoryBox(t *testing.T) (*Runner, sandbox.Sandbox, string) {
	t.Helper()
	_, box, _ := memoryBox(t)
	return NewHermes(), box, PathsFor(box).HermesHome()
}

// hermesSkill is a SKILL.md naming name in its frontmatter.
func hermesSkill(name string) string {
	return "---\nname: " + name + "\ndescription: x\n---\n# " + name + "\n"
}

// A HERMES RUN'S MEMORY, OWN SKILLS AND CURATOR STATE ARE RESTORED AND TAKEN
// BACK, AND NOTHING ELSE IN ITS HOME IS: never its locks, temporary files,
// other hidden state, a skill's dependency tree or .git, the skills its start
// synced (.bundled_manifest, a category's DESCRIPTION.md among them) or
// `hermes skills install` fetched. A skill under a delivered skill's name is
// left out as delivered (#2612); an archived skill is carried unloaded,
// shadowing no delivered one, as Hermes never loads it.
//
// Mutations, each red: drop Others from the row (the bundled and hub skills
// come back); take a Never path; leave the shadowing skill to be taken; drop
// the curator's files from the row's Carried, or leave them to Others; drop
// the row's Unloaded; judge an archived skill as shadowing.
func TestAHermesRunsMemoryAndOwnSkillsAreTheOnlyFilesCarried(t *testing.T) {
	t.Parallel()
	r, box, home := hermesMemoryBox(t)
	ctx := t.Context()
	paths := PathsFor(box)
	mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: "memories/MEMORY.md", Content: "deploys on Thursday"},
		{Path: "skills/kept-skill/SKILL.md", Content: hermesSkill("kept-skill")},
	}}
	made := sandbox.MemorySetup{Made: true}
	if _, err := r.clearMemory(ctx, box, paths, sandbox.RunRequest{Memory: mem, MemorySetup: made}, ""); err != nil {
		t.Fatal(err)
	}
	put(t, home, "skills/tool-skill/SKILL.md", hermesSkill("tool-skill")) // the launch's
	if _, err := r.restoreMemory(ctx, box, paths, sandbox.RunRequest{Memory: mem}, noSetup); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(filepath.Join(home, "memories", "MEMORY.md")); string(raw) != "deploys on Thursday" {
		t.Fatalf("the stored MEMORY.md was restored as %q", raw)
	}
	// What the run and Hermes's start then wrote.
	put(t, home, "memories/MEMORY.md", "deploys on Thursday\n§\nstaging is eu-west-1")
	for rel, content := range map[string]string{
		"memories/MEMORY.md.lock":             "",
		"memories/.mem_abc123":                "partial",
		"memories/MEMORY.md.bak.1797000000":   "backup",
		"skills/new-skill/SKILL.md":           hermesSkill("new-skill"),
		"skills/new-skill/scripts/run.sh":     "echo hi\n",
		"skills/new-skill/node_modules/x.js":  "x",
		"skills/new-skill/.git/HEAD":          "ref: refs/heads/main\n",
		"skills/.bundled_manifest":            "apple-notes:0123abcd\n",
		"skills/.usage.json":                  "{\n  \"new-skill\": {\n    \"created_by\": \"agent\"\n  }\n}",
		"skills/.usage_tmp1234":               "{}",
		"skills/.curator_state":               "{\n  \"run_count\": 1\n}",
		"skills/.curator_suppressed":          "apple-notes\n",
		"skills/.archive/old/SKILL.md":        hermesSkill("old"),
		"skills/.archive/old/.git/HEAD":       "ref: refs/heads/main\n",
		"skills/.curator_ledger.jsonl":        "{}\n",
		"skills/apple/DESCRIPTION.md":         "Apple apps\n",
		"skills/apple/apple-notes/SKILL.md":   hermesSkill("apple-notes"),
		"skills/.hub/lock.json":               `{"installed": {"fetched": {"install_path": "fetched-dir"}}}`,
		"skills/fetched-dir/SKILL.md":         hermesSkill("fetched"),
		"skills/shadow/SKILL.md":              hermesSkill("tool-skill"),
		"skills/.archive/tool-skill/SKILL.md": hermesSkill("tool-skill"),
	} {
		put(t, home, rel, content)
	}
	take, err := r.TakeMemory(ctx, box, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	got := changesByPath(take)
	carried := []string{"memories/MEMORY.md", "skills/new-skill/SKILL.md", "skills/new-skill/scripts/run.sh",
		"skills/.usage.json", "skills/.curator_state", "skills/.curator_suppressed", "skills/.archive/old/SKILL.md",
		"skills/.archive/tool-skill/SKILL.md"}
	for _, want := range carried {
		if _, ok := got[want]; !ok {
			t.Errorf("the take left out the run's %s; it holds %v", want, keysOf(got))
		}
	}
	if c := got["memories/MEMORY.md"]; c.Format != executorkeep.HermesMemoryEntries.Name() ||
		c.Kind != executorkeep.FileMemory || c.Base == nil {
		t.Errorf("MEMORY.md came back as format %q, kind %q, based %v", c.Format, c.Kind, c.Base != nil)
	}
	if c := got["skills/new-skill/SKILL.md"]; c.Kind != executorkeep.FileSkill {
		t.Errorf("the run's skill came back as kind %q, want %q", c.Kind, executorkeep.FileSkill)
	}
	if c := got["skills/.usage.json"]; c.Format != executorkeep.HermesSkillUsage.Name() {
		t.Errorf(".usage.json came back as format %q, want %q", c.Format, executorkeep.HermesSkillUsage.Name())
	}
	for p, c := range got {
		if archived := strings.HasPrefix(p, "skills/.archive/"); c.Unloaded != archived {
			t.Errorf("%s came back marked unloaded %v; Hermes loads no skill under .archive/ alone", p, c.Unloaded)
		}
	}
	if len(got) != len(carried) {
		t.Errorf("the take handed back %v; want the run's memory, its own skills and its curator's files alone",
			keysOf(got))
	}
	if why := leftByPath(take)["skills/shadow/SKILL.md"]; why != executorkeep.LeftDelivered {
		t.Errorf("a skill under a delivered skill's name is left out as %q, want %q", why,
			executorkeep.LeftDelivered)
	}
	if _, gone := got["skills/kept-skill/SKILL.md"]; gone {
		t.Error("the restored skill the run left alone came back as a change")
	}
}

// HERMES NAMES A SKILL AS ITS FRONTMATTER DOES, else by its directory: the
// first non-empty `name:` between the first two `---` lines, its quotes
// stripped, within the file's first 4,000 characters (tools/skill_usage.py
// at v0.23.3). Mutation: read the name past the frontmatter, or keep its
// quotes, and a row goes red.
func TestHermesNamesASkillAsItsFrontmatterDoes(t *testing.T) {
	t.Parallel()
	for content, want := range map[string]string{
		"---\nname: alpha\n---\n":                                   "alpha",
		"---\nname: \"quoted\"\n---\n":                              "quoted",
		"---\nname:\nname: second\n---\n":                           "second",
		"# no frontmatter\nname: body\n":                            "dir",
		"---\ndescription: x\n---\nname: after\n":                   "dir",
		"---\n" + strings.Repeat("x", 4000) + "\nname: late\n---\n": "dir",
	} {
		if got := executorkeep.HermesSkillName(content, "dir"); got != want {
			t.Errorf("%q names %q, want %q", content, got, want)
		}
	}
}

// A SKILL THE RUN'S SCRIPT INSTALLS IS THE LAUNCH'S, NEVER THE SEAT'S: Hermes's
// launch writes the run's skills into ~/.hermes/skills before the restore, so
// the restore writes nothing in their directories and records them, and a take
// passes over one as installed, names one the run edited or added to as
// delivered, and names a seat's skill that takes a delivered skill's name as
// delivered too, even once the run removed the delivered one (condition 4).
//
// Mutations, each red: drop Installs from Hermes's row (the installed skill is
// taken, and the stored file under it restored); name a removed delivered
// skill by nothing; keep the digest of one past what a take reads.
func TestASkillTheRunsScriptInstallsIsNeverTheSeats(t *testing.T) {
	t.Parallel()
	skill := sandbox.Skill{Name: "deploy", Description: "how to deploy", Body: "Run make deploy.\n"}
	installed, err := skillInstalls(hermesSkillsDir)(sandbox.RunRequest{Skills: []sandbox.Skill{skill}})
	if err != nil || len(installed) != 1 {
		t.Fatalf("skillInstalls = %v, %v", keysOf(installed), err)
	}
	dir := path.Join(hermesSkillsDir, skill.Listed())
	t.Run("installed", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		r, box, home := hermesMemoryBox(t)
		paths := PathsFor(box)
		req := sandbox.RunRequest{Skills: []sandbox.Skill{skill}, MemorySetup: sandbox.MemorySetup{Made: true},
			Memory: &sandbox.HarnessMemory{
				Files: []sandbox.HarnessMemoryFile{{Path: dir + "/stale.md", Content: "an older capture\n"}}}}
		if _, err := r.clearMemory(ctx, box, paths, req, ""); err != nil {
			t.Fatal(err)
		}
		writeHermesSkills(t, box, skill)
		if _, err := r.restoreMemory(ctx, box, paths, req, noSetup); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(home, dir, "stale.md")); err == nil {
			t.Error("the restore wrote into the directory of a skill of the run's")
		}
		for p, content := range installed {
			if got := readBoxFile(home, p); got != content {
				t.Fatalf("the launch wrote %q at %s, want %q", got, p, content)
			}
		}
		take, err := r.TakeMemory(ctx, box, nil, nil, true)
		if err != nil || len(take.Changes) != 0 || !take.LeftOut.Empty() {
			t.Fatalf("an untouched installed skill is taken as %v, left out %v (%v)",
				keysOf(changesByPath(take)), take.LeftOut, err)
		}
		put(t, home, dir+"/SKILL.md", "rewritten by the run\n")
		put(t, home, dir+"/notes.md", "added by the run\n")
		take, err = r.TakeMemory(ctx, box, nil, nil, true)
		left := leftByPath(take)
		if err != nil || len(take.Changes) != 0 || left[dir+"/SKILL.md"] != executorkeep.LeftDelivered ||
			left[dir+"/notes.md"] != executorkeep.LeftDelivered {
			t.Errorf("the run's edits to an installed skill are taken as %v, left out %v (%v): want both "+
				"named delivered", keysOf(changesByPath(take)), left, err)
		}
	})
	t.Run("past what a take reads", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		r, box, home := hermesMemoryBox(t)
		paths := PathsFor(box)
		large := sandbox.Skill{Name: "large", Description: "a long one",
			Body: strings.Repeat("x", executorkeep.HarnessFileMaxBytes+1)}
		req := sandbox.RunRequest{Skills: []sandbox.Skill{large}, Memory: &sandbox.HarnessMemory{}}
		files, err := skillInstalls(hermesSkillsDir)(req)
		if err != nil || len(files) != 1 {
			t.Fatalf("skillInstalls = %v, %v", keysOf(files), err)
		}
		writeHermesSkills(t, box, large)
		if _, err = r.restoreMemory(ctx, box, paths, req, noSetup); err != nil {
			t.Fatal(err)
		}
		for p, content := range files {
			if got := readBoxFile(home, p); got != content {
				t.Fatalf("the launch wrote %d bytes at %s, want %d", len(got), p, len(content))
			}
		}
		take, err := r.TakeMemory(ctx, box, nil, nil, true)
		if err != nil || len(take.Changes) != 0 || !take.LeftOut.Empty() {
			t.Errorf("an untouched installed skill past a file's bound is taken as %v, left out %v (%v): want neither",
				keysOf(changesByPath(take)), take.LeftOut, err)
		}
	})
	t.Run("named like one", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		r, box, home := hermesMemoryBox(t)
		paths := PathsFor(box)
		req := sandbox.RunRequest{Skills: []sandbox.Skill{skill}, Memory: &sandbox.HarnessMemory{},
			MemorySetup: sandbox.MemorySetup{Made: true}}
		if _, err := r.clearMemory(ctx, box, paths, req, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := r.restoreMemory(ctx, box, paths, req, noSetup); err != nil {
			t.Fatal(err)
		}
		put(t, home, "skills/mine/SKILL.md", hermesSkill(skill.Listed())) // the run removed the installed one
		take, err := r.TakeMemory(ctx, box, nil, nil, true)
		if why := leftByPath(take)["skills/mine/SKILL.md"]; err != nil || len(take.Changes) != 0 ||
			why != executorkeep.LeftDelivered {
			t.Errorf("a seat skill named %s is taken as %v, left out as %q (%v): want it named delivered",
				skill.Listed(), keysOf(changesByPath(take)), why, err)
		}
	})
}

// A SHARED SCOPE KEEPS ONLY WHAT AN OWNER IS SHOWN TO OWN (#2612): a box lists
// what its setup left before anything of the seat's is in it, and a job
// continuing in it carries that listing by the engine's record, never listing
// again. Its clear keeps the synced, hub and setup skills and Hermes's hidden
// state, and loses a skill no owner names, one under a name the run brings
// among them, whole, with
// the directory it leaves; the memories and the curator's files (the seat's
// alone) are emptied. The setup's skill is never taken.
//
// Mutations, each red: keep what no owner names; ignore the listing; list
// again in a box a job continues in; list after the restore.
func TestASharedScopeKeepsOnlyWhatAnOwnerIsShownToOwn(t *testing.T) {
	t.Parallel()
	r, box, home := hermesMemoryBox(t)
	ctx := t.Context()
	paths := PathsFor(box)
	skill := sandbox.Skill{Name: "deploy", Description: "how to deploy", Body: "Run make deploy.\n"}
	installDir := path.Join(hermesSkillsDir, skill.Listed())
	put(t, home, "skills/from-setup/SKILL.md", hermesSkill("from-setup")) // a setup step's, cached or not
	put(t, home, "skills/from-setup/ref.md", "reference\n")
	stored := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: "skills/mine/SKILL.md", Content: hermesSkill("mine")}}}
	first := sandbox.RunRequest{Skills: []sandbox.Skill{skill}, Memory: stored, MemorySetup: sandbox.MemorySetup{Made: true}}
	setup, err := r.clearMemory(ctx, box, paths, first, "")
	if err != nil {
		t.Fatal(err)
	}
	launch, err := r.restoreMemory(ctx, box, paths, first, setup)
	if err != nil {
		t.Fatal(err)
	}
	put(t, home, "skills/mine/SKILL.md", hermesSkill("mine")+"learned more\n") // the run's
	take, err := r.TakeMemory(ctx, box, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := changesByPath(take)["skills/mine/SKILL.md"]; !ok {
		t.Errorf("the first job's take left out the seat's own skill: it holds %v", keysOf(changesByPath(take)))
	}
	// What the first job, Hermes's start and another seat then left.
	kept := map[string]string{
		"skills/.bundled_manifest":          "apple-notes:0123abcd\n",
		"skills/apple/DESCRIPTION.md":       "Apple apps\n",
		"skills/apple/apple-notes/SKILL.md": hermesSkill("apple-notes"),
		"skills/.hub/lock.json":             `{"installed": {"fetched": {"install_path": "fetched-dir"}}}`,
		"skills/fetched-dir/SKILL.md":       hermesSkill("fetched"),
		"skills/fetched-dir/scripts/x.sh":   "echo x\n",
		"skills/from-setup/SKILL.md":        hermesSkill("from-setup"),
		"skills/from-setup/ref.md":          "reference\n",
	}
	gone := map[string]string{
		installDir + "/SKILL.md":      "nobody's\n",
		"skills/stranger/SKILL.md":    hermesSkill("stranger"),
		"skills/stranger/notes.md":    "another seat's\n",
		"skills/stranger/.git/HEAD":   "ref: refs/heads/main\n",
		"skills/tools/older/SKILL.md": hermesSkill("older"),
		"skills/tools/older/run.sh":   "echo older\n",
		"memories/MEMORY.md":          "another seat's memory",
		"skills/.usage.json":          "{}",
		"skills/.curator_state":       "{}",
	}
	for rel, content := range kept {
		put(t, home, rel, content)
	}
	for rel, content := range gone {
		put(t, home, rel, content)
	}
	next := sandbox.RunRequest{Skills: []sandbox.Skill{skill}, Memory: &sandbox.HarnessMemory{},
		MemorySetup: sandbox.MemorySetup{From: launch}}
	if setup, err = r.clearMemory(ctx, box, paths, next, ""); err != nil {
		t.Fatal(err)
	}
	for rel := range kept {
		if _, err := os.Stat(filepath.Join(home, rel)); err != nil {
			t.Errorf("the clear removed %s, which an owner is shown to own", rel)
		}
	}
	for rel := range gone {
		if _, err := os.Lstat(filepath.Join(home, rel)); err == nil {
			t.Errorf("%s is still in the box after the clear; no owner names it", rel)
		}
	}
	for _, dir := range []string{"skills/stranger", "skills/tools", "skills/mine"} {
		if _, err := os.Lstat(filepath.Join(home, dir)); err == nil {
			t.Errorf("the clear left %s behind", dir)
		}
	}
	if _, err = r.restoreMemory(ctx, box, paths, next, setup); err != nil {
		t.Fatal(err)
	}
	if take, err = r.TakeMemory(ctx, box, nil, nil, true); err != nil {
		t.Fatal(err)
	}
	for p := range changesByPath(take) {
		if strings.HasPrefix(p, "skills/from-setup/") {
			t.Errorf("the take handed back the setup's %s as the seat's", p)
		}
	}
}

// A SETUP'S EXECUTABLE FILE IS THE SETUP'S ON A BOX'S FIRST LAUNCH: the
// clear reads its digest like any other file's, so it is kept in place, its
// mode with it, and the skills scope is neither lost nor named.
//
// Mutation, red: a clear's reader that knows `F` records and not `X`.
func TestASetupsExecutableFileIsKeptOnABoxsFirstLaunch(t *testing.T) {
	t.Parallel()
	r, box, home := hermesMemoryBox(t)
	ctx := t.Context()
	paths := PathsFor(box)
	put(t, home, "skills/from-setup/SKILL.md", hermesSkill("from-setup"))
	put(t, home, "skills/from-setup/scripts/run.sh", "echo run\n")
	put(t, home, "skills/from-setup/z-last.md", "listed after the script\n")
	if err := os.Chmod(filepath.Join(home, "skills/from-setup/scripts/run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	req := sandbox.RunRequest{Memory: &sandbox.HarnessMemory{}, MemorySetup: sandbox.MemorySetup{Made: true}}
	setup, err := r.clearMemory(ctx, box, paths, req, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.restoreMemory(ctx, box, paths, req, setup); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"skills/from-setup/scripts/run.sh", "skills/from-setup/z-last.md"} {
		if _, err := os.Stat(filepath.Join(home, rel)); err != nil {
			t.Errorf("the first launch's clear removed the setup's %s: %v", rel, err)
		}
	}
	if fi, err := os.Stat(filepath.Join(home, "skills/from-setup/scripts/run.sh")); err != nil || fi.Mode()&0o111 == 0 {
		t.Errorf("the setup's script lost its mode at the first launch (%v, %v)", fi, err)
	}
	take, err := r.TakeMemory(ctx, box, nil, nil, true)
	if err != nil || leftByPath(take)[hermesSkillsDir] != "" {
		t.Errorf("a first launch over a setup's executable file names its skills %q (%v), want nothing",
			leftByPath(take)[hermesSkillsDir], err)
	}
}

// A SETUP FILE A JOB CHANGED IS PUT BACK, judged by its content, never its
// path alone: in a box a job continues in, the setup's skill rewritten, a
// file of it deleted and its script rewritten without its mode are put back
// from the setup's copy as the setup left them, the script executable still;
// the rewrite is named delivered and never carried. A copy the box rewrote
// too vouches for nothing: the file is removed and the scope named lost.
//
// Mutations, each red: keep by path alone; put back only what is found; put
// back from a copy whatever its digest.
func TestASetupFileAJobChangedIsPutBackFromTheSetupsCopy(t *testing.T) {
	t.Parallel()
	r, box, home := hermesMemoryBox(t)
	ctx := t.Context()
	paths := PathsFor(box)
	setupSkill, script := hermesSkill("from-setup"), "echo run\n"
	put(t, home, "skills/from-setup/SKILL.md", setupSkill)
	put(t, home, "skills/from-setup/ref.md", "reference\n")
	put(t, home, "skills/from-setup/scripts/run.sh", script)
	if err := os.Chmod(filepath.Join(home, "skills/from-setup/scripts/run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	launch := func(src sandbox.MemorySetup) string {
		t.Helper()
		req := sandbox.RunRequest{Memory: &sandbox.HarnessMemory{}, MemorySetup: src}
		setup, err := r.clearMemory(ctx, box, paths, req, "")
		if err != nil {
			t.Fatal(err)
		}
		digest, err := r.restoreMemory(ctx, box, paths, req, setup)
		if err != nil {
			t.Fatal(err)
		}
		return digest
	}
	first := launch(sandbox.MemorySetup{Made: true})
	put(t, home, "skills/from-setup/SKILL.md", setupSkill+"the seat's own rule\n")
	put(t, home, "skills/from-setup/scripts/run.sh", "echo changed\n") // 0600: its mode lost too
	if err := os.Remove(filepath.Join(home, "skills/from-setup/ref.md")); err != nil {
		t.Fatal(err)
	}
	take, err := r.TakeMemory(ctx, box, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if why := leftByPath(take)["skills/from-setup/SKILL.md"]; why != executorkeep.LeftDelivered ||
		len(take.Changes) != 0 {
		t.Errorf("the take carried %v and named the setup's rewritten skill %q, want nothing carried and %q",
			keysOf(changesByPath(take)), why, executorkeep.LeftDelivered)
	}
	second := launch(sandbox.MemorySetup{From: first})
	for rel, want := range map[string]string{"skills/from-setup/SKILL.md": setupSkill,
		"skills/from-setup/ref.md": "reference\n", "skills/from-setup/scripts/run.sh": script} {
		if got, err := os.ReadFile(filepath.Join(home, rel)); err != nil || string(got) != want {
			t.Errorf("after the next clear %s holds %q (%v), want the setup's %q", rel, got, err, want)
		}
	}
	if fi, err := os.Stat(filepath.Join(home, "skills/from-setup/scripts/run.sh")); err != nil || fi.Mode()&0o111 == 0 {
		t.Errorf("the setup's script was put back without its mode (%v, %v)", fi, err)
	}
	if take, err = r.TakeMemory(ctx, box, nil, nil, true); err != nil || leftByPath(take)[hermesSkillsDir] != "" {
		t.Errorf("a box whose setup was put back names its skills %q (%v)", leftByPath(take)[hermesSkillsDir], err)
	}
	// THE COPY REWRITTEN TOO vouches for nothing.
	copied := filepath.Join(paths.memorySetupCopy(), strings.TrimPrefix(home, paths.Home+"/"), "skills/from-setup/SKILL.md")
	put(t, home, "skills/from-setup/SKILL.md", "the seat's own rule\n")
	if err = os.WriteFile(copied, []byte("the seat's own rule\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	launch(sandbox.MemorySetup{From: second})
	if _, err := os.Lstat(filepath.Join(home, "skills/from-setup/SKILL.md")); err == nil {
		t.Error("a setup file whose copy the box rewrote is still in the box after the clear")
	}
	if take, err = r.TakeMemory(ctx, box, nil, nil, true); err != nil || len(take.Changes) != 0 ||
		leftByPath(take)[hermesSkillsDir] != executorkeep.LeftSetupUnknown {
		t.Errorf("a box whose setup is lost carried %v and named its skills %q (%v), want nothing and %q",
			keysOf(changesByPath(take)), leftByPath(take)[hermesSkillsDir], err, executorkeep.LeftSetupUnknown)
	}
}

// THE SETUP'S TREE IS PUT BACK AS THE SETUP LEFT IT, links and modes too: a
// link in place of a setup's file or of its directory, content and all, is
// not the setup's, and neither is a script whose executable bit a job changed
// with its content alone. What the link named is the box's, never written.
//
// Mutations, each red: judge a file by its content alone; by its content and
// bit, wherever its path leads; keep a link no skill's directory holds as the
// harness's.
func TestASetupsTreeIsPutBackWhateverAJobPutInItsPlace(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(t *testing.T, skill, aside string){
		"a link for its directory": func(t *testing.T, skill, aside string) {
			if err := errors.Join(os.Rename(skill, aside), os.Symlink(aside, skill)); err != nil {
				t.Fatal(err)
			}
		},
		"a link for a file": func(t *testing.T, skill, aside string) {
			if err := errors.Join(os.Rename(skill+"/SKILL.md", aside), os.Symlink(aside, skill+"/SKILL.md")); err != nil {
				t.Fatal(err)
			}
		},
		"a file for its directory": func(t *testing.T, skill, aside string) {
			if err := errors.Join(os.Rename(skill, aside), os.WriteFile(skill, []byte("a file\n"), 0o600)); err != nil {
				t.Fatal(err)
			}
		},
		"a script made unrunnable": func(t *testing.T, skill, _ string) {
			if err := os.Chmod(skill+"/scripts/run.sh", 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"a file made runnable": func(t *testing.T, skill, _ string) {
			if err := os.Chmod(skill+"/SKILL.md", 0o755); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, home := hermesMemoryBox(t)
			skill, aside := filepath.Join(home, "skills/from-setup"), filepath.Join(home, "aside")
			put(t, home, "skills/from-setup/SKILL.md", hermesSkill("from-setup"))
			put(t, home, "skills/from-setup/scripts/run.sh", "echo run\n")
			if err := os.Chmod(skill+"/scripts/run.sh", 0o755); err != nil {
				t.Fatal(err)
			}
			want := treeOf(t, skill)
			first := launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
			change(t, skill, aside)
			before := treeOf(t, aside)
			launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{From: first})
			if got := treeOf(t, skill); !maps.Equal(got, want) {
				t.Errorf("after the next clear the setup's skill is %v, want %v", got, want)
			}
			if got := treeOf(t, aside); !maps.Equal(got, before) {
				t.Errorf("the clear changed what the job moved aside: %v, want %v", got, before)
			}
			if take, err := r.TakeMemory(t.Context(), box, nil, nil, true); err != nil || !take.LeftOut.Empty() || len(take.Changes) != 0 {
				t.Errorf("a take after the put-back = %+v (%v), want nothing", take, err)
			}
		})
	}
}

// A SETUP FILE STILL AS THE SETUP LEFT IT STAYS, never removed for the
// put-back to make again: its copy changed or gone, the file is the setup's
// all the same and its scope not lost. Nor does a file that is put back take
// its skill's unlisted state with it, which no copy holds.
//
// Mutations, each red: keep nothing the judge names; judge by the copy before
// the file; leave a file to put back out of what is kept.
func TestASetupFileStillInPlaceOutlivesItsCopy(t *testing.T) {
	t.Parallel()
	const rel = "skills/from-setup/ref.md"
	for name, change := range map[string]func(file, copied string) error{
		"its copy rewritten": func(_, copied string) error { return os.WriteFile(copied, []byte("changed\n"), 0o600) },
		"its copy gone":      func(_, copied string) error { return os.Remove(copied) },
		"the file rewritten": func(file, _ string) error { return os.WriteFile(file, []byte("changed\n"), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, home := hermesMemoryBox(t)
			paths := PathsFor(box)
			put(t, home, "skills/from-setup/SKILL.md", hermesSkill("from-setup"))
			put(t, home, "skills/from-setup/.git/HEAD", "ref: refs/heads/main\n")
			put(t, home, rel, "reference\n")
			want := treeOf(t, filepath.Join(home, "skills/from-setup"))
			first := launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
			copies := filepath.Join(paths.memorySetupCopy(), strings.TrimPrefix(home, paths.Home+"/"))
			for _, p := range []string{rel, "skills/from-setup/SKILL.md"} {
				if err := change(filepath.Join(home, p), filepath.Join(copies, p)); err != nil {
					t.Fatal(err)
				}
			}
			launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{From: first})
			if got := treeOf(t, filepath.Join(home, "skills/from-setup")); !maps.Equal(got, want) {
				t.Errorf("after the next clear the setup's skill is %v, want %v", got, want)
			}
			if take, err := r.TakeMemory(t.Context(), box, nil, nil, true); err != nil || leftByPath(take)[hermesSkillsDir] != "" {
				t.Errorf("the next take names the skills %q (%v), want nothing lost", leftByPath(take)[hermesSkillsDir], err)
			}
		})
	}
}

// A COPY WHOSE MODE A JOB CHANGED TOO VOUCHES FOR NOTHING, its content the
// setup's still: a script put back from it would not run, so it is removed and
// its scope named, as for a copy rewritten.
//
// Mutation: judge the copy by its content alone, and it goes red.
func TestASetupScriptWhoseCopyLostItsBitIsNotPutBack(t *testing.T) {
	t.Parallel()
	r, box, home := hermesMemoryBox(t)
	const rel = "skills/from-setup/scripts/run.sh"
	script := filepath.Join(home, rel)
	copied := filepath.Join(PathsFor(box).memorySetupCopy(), strings.TrimPrefix(home, PathsFor(box).Home+"/"), rel)
	put(t, home, "skills/from-setup/SKILL.md", hermesSkill("from-setup"))
	put(t, home, rel, "echo run\n")
	if err := os.Chmod(script, 0o755); err != nil {
		t.Fatal(err)
	}
	first := launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	if err := errors.Join(os.Chmod(script, 0o644), os.Chmod(copied, 0o644)); err != nil {
		t.Fatal(err)
	}
	launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{From: first})
	if _, err := os.Lstat(script); err == nil {
		t.Error("the setup's script is in the box without its executable bit")
	}
	if take, err := r.TakeMemory(t.Context(), box, nil, nil, true); err != nil ||
		leftByPath(take)[hermesSkillsDir] != executorkeep.LeftSetupUnknown {
		t.Errorf("the take left out %+v (%v), want the skills named %q", take.LeftOut, err, executorkeep.LeftSetupUnknown)
	}
}

// treeOf is each entry under dir, by path, with its kind, its mode and a
// regular file's content; nothing where dir is missing.
func treeOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		rel, content := strings.TrimPrefix(p, dir), []byte(nil)
		fi, err := d.Info()
		if err == nil && d.Type().IsRegular() {
			content, err = os.ReadFile(p)
		}
		if err != nil {
			return err
		}
		if d.IsDir() {
			out[rel] = "directory" // its mode is the box's umask's, never the setup's
			return nil
		}
		out[rel] = fi.Mode().String() + " " + string(content)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// launchMemory clears box's memory and restores mem, as a launch does, and
// answers its record's digest.
func launchMemory(t *testing.T, r *Runner, box sandbox.Sandbox, mem *sandbox.HarnessMemory,
	src sandbox.MemorySetup) string {
	t.Helper()
	return launchBy(t, r, box, sandbox.RunRequest{Memory: mem, MemorySetup: src})
}

// launchBy is that for a launch by req.
func launchBy(t *testing.T, r *Runner, box sandbox.Sandbox, req sandbox.RunRequest) string {
	t.Helper()
	setup, err := r.clearMemory(t.Context(), box, PathsFor(box), req, "")
	if err != nil {
		t.Fatal(err)
	}
	digest, err := r.restoreMemory(t.Context(), box, PathsFor(box), req, setup)
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

// fillMemory writes mib files of one MiB each under dir.
func fillMemory(t *testing.T, dir string, mib int) {
	t.Helper()
	for i := range mib {
		put(t, dir, "ref-"+strconv.Itoa(i)+".md", strings.Repeat("x", executorkeep.HarnessFileMaxBytes))
	}
}

// A SETUP LISTED WHOLE LEAVES ROOM FOR THE SEAT'S: one bound holds every
// listing, so a setup of skills past what the seat may keep hides neither a
// skill the run wrote nor one it deleted.
//
// Mutation: bound a take's listing at what the seat may keep, and it goes red.
func TestALargeSetupHidesNothingTheRunDid(t *testing.T) {
	t.Parallel()
	r, box, home := hermesMemoryBox(t)
	put(t, home, "skills/from-setup/SKILL.md", hermesSkill("from-setup"))
	fillMemory(t, filepath.Join(home, "skills/from-setup"), 4)
	launchMemory(t, r, box, &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: "skills/stored/SKILL.md", Content: hermesSkill("stored")}}}, sandbox.MemorySetup{Made: true})
	put(t, home, "skills/new/SKILL.md", hermesSkill("new"))
	if err := os.RemoveAll(filepath.Join(home, "skills/stored")); err != nil {
		t.Fatal(err)
	}
	take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
	got := changesByPath(take)
	if err != nil || len(got) != 2 || got["skills/new/SKILL.md"].Digest == "" || got["skills/stored/SKILL.md"].Digest != "" ||
		!take.LeftOut.Empty() {
		t.Errorf("the take handed back %v and left out %+v (%v), want the new skill and the deleted one alone",
			keysOf(got), take.LeftOut, err)
	}
}

// A DIRECTORY PAST WHAT A LISTING READS IS NAMED, at a take and at a launch:
// a take reads no file of it as deleted while a directory it did list whole
// still tells one, and a launch that did not see all its config left there
// neither restores into it nor lets a take read it.
//
// Mutations, each red: drop the naming; read a cut directory's missing file
// as deleted; restore into one; stop telling every directory's deletions at
// one's cut.
func TestAMemoryDirectoryPastAListingIsNamed(t *testing.T) {
	t.Parallel()
	mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: "memories/MEMORY.md", Content: "deploys on Thursday"},
		{Path: "skills/stored/SKILL.md", Content: hermesSkill("stored")}}}
	t.Run("at a take", func(t *testing.T) {
		t.Parallel()
		r, box, home := hermesMemoryBox(t)
		launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
		put(t, home, "skills/huge/SKILL.md", hermesSkill("huge"))
		fillMemory(t, filepath.Join(home, "skills/huge"), 9)
		if err := errors.Join(os.RemoveAll(filepath.Join(home, "skills/stored")),
			os.Remove(filepath.Join(home, "memories/MEMORY.md"))); err != nil {
			t.Fatal(err)
		}
		take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		if why := leftByPath(take)[hermesSkillsDir]; why != executorkeep.LeftUnlisted {
			t.Errorf("a directory past the listing is left out as %q, want %q", why, executorkeep.LeftUnlisted)
		}
		got := changesByPath(take)
		if _, ok := got["skills/stored/SKILL.md"]; ok {
			t.Error("a file the cut listing did not reach was read as deleted")
		}
		if c, ok := got["memories/MEMORY.md"]; !ok || c.Digest != "" {
			t.Errorf("the memory deleted from a directory listed whole came back as %+v, want its removal", c)
		}
	})
	t.Run("at a launch", func(t *testing.T) {
		t.Parallel()
		r, box, home := hermesMemoryBox(t)
		req := sandbox.RunRequest{Memory: mem, MemorySetup: sandbox.MemorySetup{Made: true}}
		setup, err := r.clearMemory(t.Context(), box, PathsFor(box), req, "")
		if err != nil {
			t.Fatal(err)
		}
		fillMemory(t, filepath.Join(home, "skills/configured"), 9) // as the launch's config would
		if _, err = r.restoreMemory(t.Context(), box, PathsFor(box), req, setup); err != nil {
			t.Fatal(err)
		}
		if _, err = os.Stat(filepath.Join(home, "skills/stored")); err == nil {
			t.Error("the restore wrote into a directory it could not list")
		}
		if err = os.RemoveAll(filepath.Join(home, "skills/configured")); err != nil {
			t.Fatal(err)
		}
		put(t, home, "skills/new/SKILL.md", hermesSkill("new"))
		take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
		if err != nil || len(take.Changes) != 0 || leftByPath(take)[hermesSkillsDir] != executorkeep.LeftUnlisted ||
			len(take.LeftOut.Files) != 1 {
			t.Errorf("the take handed back %v and left out %+v (%v), want nothing and the directory named once",
				keysOf(changesByPath(take)), take.LeftOut, err)
		}
	})
}

// A KEPT BOX'S SETUP IS ITS LAST LAUNCH'S: its take brings its shared scope
// back to the setup the last launch listed before the steps run again, the
// seat's skill and rewrites gone as a new box's would be, and the launch lists
// and copies afresh, so a step run in every box keeps its update, listed as the
// setup's, never reverted, never taken; a skill only the box's creation placed
// lives through every launch. A last listing that is unknown is not reverted.
//
// Mutations, each red: keep the creation's copy; take a box whose last
// listing is unknown; class a box that did not answer as a refused record.
func TestAKeptBoxsSetupIsItsLastLaunchs(t *testing.T) {
	t.Parallel()
	r, box, home := hermesMemoryBox(t)
	ctx := t.Context()
	paths := PathsFor(box)
	created, v1, v2 := hermesSkill("created"), hermesSkill("updated")+"v1\n", hermesSkill("updated")+"v2\n"
	put(t, home, "skills/created/SKILL.md", created)
	put(t, home, "skills/updated/SKILL.md", v1)
	mine := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: "skills/mine/SKILL.md", Content: hermesSkill("mine")}}}
	launch := func(src sandbox.MemorySetup) string {
		t.Helper()
		req := sandbox.RunRequest{Memory: mine, MemorySetup: src}
		setup, err := r.clearMemory(ctx, box, paths, req, "")
		if err != nil {
			t.Fatal(err)
		}
		digest, err := r.restoreMemory(ctx, box, paths, req, setup)
		if err != nil {
			t.Fatal(err)
		}
		return digest
	}
	take := func(src sandbox.MemorySetup, from string) sandbox.MemorySetup {
		t.Helper()
		reverted, err := r.RevertSetup(ctx, box, from)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(filepath.Join(home, "skills/mine")); err == nil {
			t.Error("the kept box's revert left the seat's skill, which a new box would not hold")
		}
		put(t, home, "skills/updated/SKILL.md", v2) // a step run in every box
		src.Reverted = reverted
		return src
	}
	last := launch(sandbox.MemorySetup{Made: true})
	for turn := 2; turn <= 3; turn++ {
		put(t, home, "skills/created/SKILL.md", "the seat's rewrite\n")
		put(t, home, "skills/updated/SKILL.md", "the seat's rewrite\n")
		last = launch(take(sandbox.MemorySetup{Made: true}, last))
		for rel, want := range map[string]string{"skills/created/SKILL.md": created, "skills/updated/SKILL.md": v2} {
			if got, err := os.ReadFile(filepath.Join(home, rel)); err != nil || string(got) != want {
				t.Errorf("launch %d: %s holds %q (%v), want %q", turn, rel, got, err, want)
			}
		}
		got, err := r.TakeMemory(ctx, box, nil, nil, true)
		if err != nil || leftByPath(got)[hermesSkillsDir] != "" || len(got.Changes) != 0 {
			t.Errorf("launch %d's take carried %v and named its skills %q (%v), want nothing and nothing",
				turn, keysOf(changesByPath(got)), leftByPath(got)[hermesSkillsDir], err)
		}
	}
	record := paths.memoryLaunchRecord()
	lastRecord, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	unknown := launch(sandbox.MemorySetup{})
	for name, from := range map[string]string{"no record": "", "no listing": unknown, "another record": last} {
		if _, err := r.RevertSetup(ctx, box, from); !errors.Is(err, sandbox.ErrSetupUnknown) {
			t.Errorf("%s: the revert answered %v, want the box not taken (%v)", name, err, sandbox.ErrSetupUnknown)
		}
	}
	for name, replace := range map[string]func() error{
		"a pipe for its record": func() error { return errors.Join(os.Remove(record), syscall.Mkfifo(record, 0o600)) },
		"an oversize record": func() error { // never written through the other case's pipe
			return errors.Join(os.Remove(record),
				os.WriteFile(record, []byte(strings.Repeat("x", sandbox.MaxFileBytes+1)), 0o600))
		},
		"its own record made unreadable": func() error {
			return errors.Join(os.Remove(record), os.WriteFile(record, lastRecord, 0o600), os.Chmod(record, 0))
		},
	} {
		if err := replace(); err != nil {
			t.Fatal(err)
		}
		_, err := r.RevertSetup(ctx, box, last)
		if name == "its own record made unreadable" && os.Geteuid() == 0 {
			// ROOT READS ANY MODE, so the box reads its own record whole and
			// the revert takes it as the engine's. Asked of the process, never
			// by opening the record: a pipe in its place blocks an open.
			if err != nil {
				t.Errorf("%s, read as root: the revert answered %v, want the box taken", name, err)
			}
			continue
		}
		if !errors.Is(err, sandbox.ErrSetupUnknown) {
			t.Errorf("%s: the revert answered %v, want the box not taken (%v)", name, err, sandbox.ErrSetupUnknown)
		}
	}
	// A BOX THAT DID NOT ANSWER is no record refused: the take's own failure,
	// never a tombstone telling the next turn its setup was unknown.
	if err := errors.Join(os.Remove(record), os.WriteFile(record, lastRecord, 0o600)); err != nil {
		t.Fatal(err) // REPLACED, not written over: the last case may have closed its mode
	}
	silent := silentRecordBox{homeBox: asHomeBox(box), record: record}
	if _, err := r.RevertSetup(ctx, silent, last); err == nil || errors.Is(err, sandbox.ErrSetupUnknown) {
		t.Errorf("a box that did not answer: the revert answered %v, want its read's error", err)
	}
}

// silentRecordBox is a box that does not answer a read of record.
type silentRecordBox struct {
	homeBox
	record string
}

func (b silentRecordBox) ReadFile(ctx context.Context, p string) ([]byte, error) {
	if p == b.record {
		return nil, errors.New("the box did not answer")
	}
	return b.homeBox.ReadFile(ctx, p)
}

// A KEPT BOX'S REVERT KEEPS WHAT A CLEAR KEEPS of the harness's own: the
// skills Hermes's start synced (.bundled_manifest) and the hub's
// (.hub/lock.json), whose records the revert never lists, so a skill of
// theirs removed would never come back. The seat's own skill goes.
//
// Mutation: keep the harness's own skills only where a run is launching, and
// it goes red.
func TestAKeptBoxsRevertKeepsTheHarnesssOwnSkills(t *testing.T) {
	t.Parallel()
	r, box, home := hermesMemoryBox(t)
	ctx := t.Context()
	put(t, home, "skills/from-setup/SKILL.md", hermesSkill("from-setup"))
	last := launchMemory(t, r, box, &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: "skills/mine/SKILL.md", Content: hermesSkill("mine")}}}, sandbox.MemorySetup{Made: true})
	theirs := map[string]string{
		"skills/.bundled_manifest":          "apple-notes:0123abcd\n",
		"skills/apple/DESCRIPTION.md":       "Apple apps\n",
		"skills/apple/apple-notes/SKILL.md": hermesSkill("apple-notes"),
		"skills/.hub/lock.json":             `{"installed": {"fetched": {"install_path": "fetched-dir"}}}`,
		"skills/fetched-dir/SKILL.md":       hermesSkill("fetched"),
		"skills/fetched-dir/scripts/x.sh":   "echo x\n",
	}
	for rel, content := range theirs {
		put(t, home, rel, content)
	}
	if got, err := r.RevertSetup(ctx, box, last); err != nil || len(got.Lost)+len(got.Unseen) != 0 {
		t.Fatalf("the revert could not bring back %+v (%v), want nothing", got, err)
	}
	for rel, want := range theirs {
		if got, err := os.ReadFile(filepath.Join(home, rel)); err != nil || string(got) != want {
			t.Errorf("after the revert %s holds %q (%v), want the harness's own %q", rel, got, err, want)
		}
	}
	if _, err := os.Lstat(filepath.Join(home, "skills/mine")); err == nil {
		t.Error("the revert left the seat's own skill, which a new box would not hold")
	}
	if _, err := os.Stat(filepath.Join(home, "skills/from-setup/SKILL.md")); err != nil {
		t.Error("the revert removed the setup's skill")
	}
}

// A FAILED READ OF THE SEAT'S MEMORY KEEPS THE SETUP LISTING for the jobs
// after it in the box: the launch empties and restores nothing and its take
// carries nothing, but it records the listing, so the next job's shared
// scope is judged by it, never left out as unknown.
func TestAFailedReadKeepsTheSetupListingForTheJobsAfter(t *testing.T) {
	t.Parallel()
	r, box, home := hermesMemoryBox(t)
	ctx := t.Context()
	paths := PathsFor(box)
	put(t, home, "skills/from-setup/SKILL.md", hermesSkill("from-setup"))
	put(t, home, "memories/MEMORY.md", "an earlier job's")
	unread := sandbox.RunRequest{MemorySetup: sandbox.MemorySetup{Made: true}}
	setup, err := r.clearMemory(ctx, box, paths, unread, "")
	if err != nil {
		t.Fatal(err)
	}
	first, err := r.restoreMemory(ctx, box, paths, unread, setup)
	if err != nil || first == "" {
		t.Fatalf("an unread launch recorded %q (%v), want its record", first, err)
	}
	if raw, _ := os.ReadFile(filepath.Join(home, "memories/MEMORY.md")); string(raw) != "an earlier job's" {
		t.Errorf("an unread launch emptied the seat's memory to %q", raw)
	}
	if take, err := r.TakeMemory(ctx, box, nil, nil, true); err != nil || len(take.Changes) != 0 || take.Launch != "" {
		t.Errorf("an unread launch's take carried %v of record %q (%v), want nothing", keysOf(changesByPath(take)),
			take.Launch, err)
	}
	next := sandbox.RunRequest{Memory: &sandbox.HarnessMemory{}, MemorySetup: sandbox.MemorySetup{From: first}}
	if setup, err = r.clearMemory(ctx, box, paths, next, ""); err != nil || setup.Files == nil {
		t.Fatalf("the next job carries listing %v (%v), want the unread launch's", setup.Files, err)
	}
	if _, err = r.restoreMemory(ctx, box, paths, next, setup); err != nil {
		t.Fatal(err)
	}
	take, err := r.TakeMemory(ctx, box, nil, nil, true)
	if err != nil || leftByPath(take)[hermesSkillsDir] != "" {
		t.Errorf("the next job names its skills %q (%v), want them judged by the listing", leftByPath(take)[hermesSkillsDir],
			err)
	}
	if _, err := os.Stat(filepath.Join(home, "skills/from-setup/SKILL.md")); err != nil {
		t.Error("the next job's clear removed the setup's skill")
	}
}

// THE EXECUTOR'S OWN DIRECTORY IS NEVER MEMORY, the setup's copy in it: no
// row's scope holds it and every row's never-carried set does.
func TestTheSetupsCopyIsNeverMemory(t *testing.T) {
	t.Parallel()
	paths := Paths{Home: "/home/agent"}
	rel := strings.TrimPrefix(paths.memorySetupCopy(), paths.Home+"/") + "/.hermes/skills/x/SKILL.md"
	for name, row := range harnessMemory {
		if !row.neverCarried(rel) {
			t.Errorf("%s may carry the setup's copy %s", name, rel)
		}
		if row.Root == nil {
			continue
		}
		root, abs := row.Root(paths), path.Join(paths.Home, rel)
		if _, in := row.scopeOf(paths, strings.TrimPrefix(abs, root+"/")); in && within(abs, root) {
			t.Errorf("%s's scopes hold the setup's copy %s", name, rel)
		}
	}
}

// A SHARED SCOPE IS NEVER KEYED: its owners name its files by their paths in
// the box, which a keyed scope's stored paths are not.
func TestNoSharedMemoryScopeIsKeyed(t *testing.T) {
	t.Parallel()
	for name, row := range harnessMemory {
		for _, s := range row.Scopes {
			if s.Shared && s.Key != nil {
				t.Errorf("%s's scope %s is shared and keyed", name, s.Dir)
			}
		}
	}
}

// A SHARED SCOPE WHOSE SETUP CANNOT BE LISTED IS NEITHER EMPTIED, RESTORED NOR
// TAKEN, AND IS NAMED: what of it is the setup's is not known, so a clear
// would delete the setup's skills and a take would carry them as the seat's.
// The launch's record holds no listing of it, and a take on any node reads that
// record; the unshared memories carry as ever.
//
// Mutation: read an unknown listing as an empty one, and a case goes red.
func TestASharedScopeWhoseSetupIsUnknownIsLeftAlone(t *testing.T) {
	t.Parallel()
	r, box, home := hermesMemoryBox(t)
	ctx := t.Context()
	paths := PathsFor(box)
	put(t, home, "skills/placed/SKILL.md", hermesSkill("placed")) // a setup step no listing covers
	mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: "memories/MEMORY.md", Content: "deploys on Thursday"},
		{Path: "skills/stored/SKILL.md", Content: hermesSkill("stored")},
	}}
	req := sandbox.RunRequest{Memory: mem}
	cleared, err := r.clearMemory(ctx, box, paths, req, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.restoreMemory(ctx, box, paths, req, cleared); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, "skills/placed/SKILL.md")); err != nil {
		t.Error("the clear removed a skill from a setup it could not list")
	}
	if _, err := os.Stat(filepath.Join(home, "skills/stored/SKILL.md")); err == nil {
		t.Error("the restore wrote the seat's skill into a scope whose setup is unknown")
	}
	if raw, _ := os.ReadFile(filepath.Join(home, "memories/MEMORY.md")); string(raw) != "deploys on Thursday" {
		t.Errorf("the unshared memories were restored as %q", raw)
	}
	put(t, home, "memories/MEMORY.md", "deploys on Thursday\n§\nstaging is eu-west-1")
	put(t, home, "skills/new/SKILL.md", hermesSkill("new"))
	take, err := r.TakeMemory(ctx, box, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	got := changesByPath(take)
	if _, ok := got["memories/MEMORY.md"]; !ok || len(got) != 1 {
		t.Errorf("the take handed back %v; want the memories alone", keysOf(got))
	}
	if why := leftByPath(take)[hermesSkillsDir]; why != executorkeep.LeftSetupUnknown {
		t.Errorf("the skills scope is left out as %q, want %q", why, executorkeep.LeftSetupUnknown)
	}
}

// A LINK THE BOX'S SETUP LEFT IN A SKILL'S PLACE STANDS AT EVERY LAUNCH, and
// what it leads to with it: a run may load that skill, so one of the seat's by
// the same name elsewhere, which would hide it, is left out as the launch's, and
// the seat's others go beside it.
//
// Mutations, each red: list a setup without the link it holds; judge no name by a
// link; judge a linked file inside a skill as one more skill.
func TestALinkTheSetupLeftInASkillsPlaceStands(t *testing.T) {
	t.Parallel()
	r, box, home := hermesMemoryBox(t)
	theirs := filepath.Join(PathsFor(box).Home, "dotfiles", "linked")
	put(t, theirs, "SKILL.md", hermesSkill("linked"))
	put(t, home, "skills/placed/SKILL.md", hermesSkill("placed"))
	link(t, theirs, filepath.Join(home, "skills", "linked"))
	link(t, theirs, filepath.Join(home, "skills", "placed", "refs"))
	mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: "skills/stored/SKILL.md", Content: hermesSkill("stored")}}}
	src := sandbox.MemorySetup{Made: true}
	for _, launch := range []string{"first", "next"} {
		src = sandbox.MemorySetup{From: launchMemory(t, r, box, mem, src)}
		if to, err := os.Readlink(filepath.Join(home, "skills", "linked")); err != nil || to != theirs {
			t.Errorf("after the %s launch the setup's link leads to %q (%v), want %q", launch, to, err, theirs)
		}
		if readBoxFile(theirs, "SKILL.md") != hermesSkill("linked") || readBoxFile(home, "skills/placed/SKILL.md") != hermesSkill("placed") {
			t.Errorf("the %s launch changed what the setup left", launch)
		}
		if readBoxFile(home, "skills/stored/SKILL.md") != hermesSkill("stored") {
			t.Errorf("the %s launch did not put the seat's skill beside the link", launch)
		}
		put(t, home, "skills/hides/SKILL.md", hermesSkill("linked"))
		put(t, home, "skills/new/SKILL.md", hermesSkill("refs"))
		take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
		if got := takenPaths(take); err != nil || !slices.Equal(got, []string{"skills/new/SKILL.md"}) ||
			!slices.Equal(take.LeftOut.Files, []executorkeep.LeftOut{{Path: "skills/hides/SKILL.md", Why: executorkeep.LeftDelivered}}) {
			t.Errorf("the take after the %s launch changes %v and leaves out %+v (%v), want the new skill alone, and the one "+
				"that takes the linked one's name named", launch, got, take.LeftOut, err)
		}
	}
}

// A SETUP LISTING THE BOX REWROTE IS REFUSED: it rides the launch's record,
// whose digest the run's record keeps, so a take of a record whose listing
// was changed hands back another digest, which no apply takes, and a job
// continuing in the box carries no listing from a record not the engine's.
//
// Mutation: carry a record's listing whatever its digest, and it goes red.
func TestASetupListingTheBoxRewroteIsRefused(t *testing.T) {
	t.Parallel()
	r, box, home := hermesMemoryBox(t)
	ctx := t.Context()
	paths := PathsFor(box)
	put(t, home, "skills/from-setup/SKILL.md", hermesSkill("from-setup"))
	req := sandbox.RunRequest{Memory: &sandbox.HarnessMemory{}, MemorySetup: sandbox.MemorySetup{Made: true}}
	setup, err := r.clearMemory(ctx, box, paths, req, "")
	if err != nil {
		t.Fatal(err)
	}
	launch, err := r.restoreMemory(ctx, box, paths, req, setup)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := box.ReadFile(ctx, paths.memoryLaunchRecord())
	if err != nil || !strings.Contains(string(raw), "from-setup") {
		t.Fatalf("the launch's record %s (%v) does not carry the setup listing", raw, err)
	}
	forged := strings.Replace(string(raw), "from-setup/SKILL.md", "seats-own/SKILL.md", 1)
	if err = box.WriteFile(ctx, paths.memoryLaunchRecord(), []byte(forged)); err != nil {
		t.Fatal(err)
	}
	take, err := r.TakeMemory(ctx, box, nil, nil, true)
	if err != nil || take.Launch == launch || take.Launch == "" {
		t.Errorf("a take of the rewritten record hands back digest %q (%v), the launch's being %q: want another",
			take.Launch, err, launch)
	}
	next := sandbox.RunRequest{Memory: &sandbox.HarnessMemory{}, MemorySetup: sandbox.MemorySetup{From: launch}}
	setup, err = r.clearMemory(ctx, box, paths, next, "")
	if _, unknown := setup.Unknown[hermesSkillsDir]; err != nil || !unknown || len(setup.Files) != 0 {
		t.Errorf("a job continuing in the box carries %v (%v) from a record not the engine's: want unknown", setup, err)
	}
}

// HERMES'S CURATOR STATE IS THE SEAT'S AT EVERY LAUNCH, NEVER A SETUP'S: a
// setup's .usage.json (as `hermes skills install` writes one) has the seat's
// restored over it at each launch of the box, another seat's curator files
// are cleared, and a take then changes nothing and leaves none of the seat's
// files out as delivered. An oversize file or a link at a carried path leaves
// the setup's listing known.
//
// Mutations, each red: list a carried path as the setup's (the setup's
// .usage.json comes back over the seat's at the next launch, and the take
// leaves the seat's out as delivered); keep the curator's files out of the
// clear; judge the unreadable before leaving the carried out.
func TestHermessCuratorStateIsTheSeatsAtEveryLaunch(t *testing.T) {
	t.Parallel()
	r, box, home := hermesMemoryBox(t)
	ctx, paths := t.Context(), PathsFor(box)
	seats := map[string]string{
		"skills/.usage.json":           "{\n  \"mine\": {\n    \"created_by\": \"agent\"\n  }\n}",
		"skills/.curator_state":        "{\n  \"run_count\": 3\n}",
		"skills/.archive/old/SKILL.md": hermesSkill("old"),
		"skills/mine/SKILL.md":         hermesSkill("mine"),
	}
	mem := &sandbox.HarnessMemory{}
	for _, rel := range slices.Sorted(maps.Keys(seats)) {
		mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: rel, Content: seats[rel]})
	}
	put(t, home, "skills/.usage.json", "{\n  \"hub-skill\": {}\n}") // the setup's install
	put(t, home, "skills/.curator_suppressed", "another seat's\n")
	put(t, home, "skills/.archive/theirs/SKILL.md", hermesSkill("theirs"))
	// what no digest holds at a carried path: a file past the bound, and a link
	put(t, home, "skills/.archive/huge/SKILL.md", strings.Repeat("x", executorkeep.HarnessFileMaxBytes+1))
	if err := os.Symlink("nowhere", filepath.Join(home, "skills", ".curator_state")); err != nil {
		t.Fatal(err)
	}
	first := sandbox.RunRequest{Memory: mem, MemorySetup: sandbox.MemorySetup{Made: true}}
	listed, err := r.clearMemory(ctx, box, paths, first, "")
	if err != nil {
		t.Fatal(err)
	}
	launch, err := r.restoreMemory(ctx, box, paths, first, listed)
	if err != nil {
		t.Fatal(err)
	}
	restored := func(when string) {
		t.Helper()
		for rel, content := range seats {
			if got, err := os.ReadFile(filepath.Join(home, rel)); err != nil || string(got) != content {
				t.Errorf("%s: the seat's %s is %q (%v), want %q", when, rel, got, err, content)
			}
		}
		for _, rel := range []string{"skills/.curator_suppressed", "skills/.archive/theirs/SKILL.md",
			"skills/.archive/huge/SKILL.md"} {
			if _, err := os.Lstat(filepath.Join(home, rel)); err == nil {
				t.Errorf("%s: another seat's %s is still in the box", when, rel)
			}
		}
	}
	restored("the first launch")
	take, err := r.TakeMemory(ctx, box, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := changesByPath(take); len(got) > 0 {
		t.Errorf("the take handed back %v for files the run left as restored", keysOf(got))
	}
	left := leftByPath(take)
	for rel := range seats {
		if why, ok := left[rel]; ok {
			t.Errorf("the take left out the seat's %s as %q; it is the seat's own", rel, why)
		}
	}
	for p, why := range left {
		if why == executorkeep.LeftSetupUnknown {
			t.Errorf("the take named %s %q; what no digest holds at a carried path is no setup's", p, why)
		}
	}
	put(t, home, "skills/.curator_suppressed", "another seat's\n")
	next := sandbox.RunRequest{Memory: mem, MemorySetup: sandbox.MemorySetup{From: launch}}
	listed, err = r.clearMemory(ctx, box, paths, next, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.restoreMemory(ctx, box, paths, next, listed); err != nil {
		t.Fatal(err)
	}
	restored("the kept box's next launch")
}
