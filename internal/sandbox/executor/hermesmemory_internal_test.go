package executor

import (
	"os"
	"path"
	"path/filepath"
	"strings"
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

// A HERMES RUN'S MEMORY AND ITS OWN SKILLS ARE RESTORED WHERE HERMES READS
// THEM AND TAKEN BACK, AND NOTHING ELSE IN ITS HOME IS: the stored MEMORY.md
// lands in ~/.hermes/memories, a run's added entry and its new skill come
// back, and what Hermes keeps beside them never does: its locks, its writes'
// temporary files, its hidden state (the bundled manifest, the hub's lock, the
// usage counts), a skill's dependency tree, the skills its start synced from
// its own release (named in .bundled_manifest, a category's DESCRIPTION.md
// among them) and one `hermes skills install` fetched. A skill written under
// a delivered skill's name is left out as delivered (condition 4 of #2612).
//
// Mutations, each red: drop Others from the row (the bundled and hub skills
// come back); take a Never path; leave the shadowing skill to be taken.
func TestAHermesRunsMemoryAndOwnSkillsAreTheOnlyFilesCarried(t *testing.T) {
	t.Parallel()
	r, box, home := hermesMemoryBox(t)
	ctx := t.Context()
	paths := PathsFor(box)
	mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: "memories/MEMORY.md", Content: "deploys on Thursday"},
		{Path: "skills/kept-skill/SKILL.md", Content: hermesSkill("kept-skill")},
	}}
	if err := r.clearMemory(ctx, box, paths, sandbox.RunRequest{Memory: mem}); err != nil {
		t.Fatal(err)
	}
	put(t, home, "skills/tool-skill/SKILL.md", hermesSkill("tool-skill")) // the launch's
	if _, err := r.restoreMemory(ctx, box, paths, sandbox.RunRequest{Memory: mem}); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(filepath.Join(home, "memories", "MEMORY.md")); string(raw) != "deploys on Thursday" {
		t.Fatalf("the stored MEMORY.md was restored as %q", raw)
	}
	// What the run and Hermes's start then wrote.
	put(t, home, "memories/MEMORY.md", "deploys on Thursday\n§\nstaging is eu-west-1")
	for rel, content := range map[string]string{
		"memories/MEMORY.md.lock":            "",
		"memories/.mem_abc123":               "partial",
		"memories/MEMORY.md.bak.1797000000":  "backup",
		"skills/new-skill/SKILL.md":          hermesSkill("new-skill"),
		"skills/new-skill/scripts/run.sh":    "echo hi\n",
		"skills/new-skill/node_modules/x.js": "x",
		"skills/new-skill/.git/HEAD":         "ref: refs/heads/main\n",
		"skills/.bundled_manifest":           "apple-notes:0123abcd\n",
		"skills/.usage.json":                 "{}",
		"skills/.curator_ledger.jsonl":       "{}\n",
		"skills/apple/DESCRIPTION.md":        "Apple apps\n",
		"skills/apple/apple-notes/SKILL.md":  hermesSkill("apple-notes"),
		"skills/.hub/lock.json":              `{"installed": {"fetched": {"install_path": "fetched-dir"}}}`,
		"skills/fetched-dir/SKILL.md":        hermesSkill("fetched"),
		"skills/shadow/SKILL.md":             hermesSkill("tool-skill"),
	} {
		put(t, home, rel, content)
	}
	take, err := r.TakeMemory(ctx, box, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := changesByPath(take)
	for _, want := range []string{"memories/MEMORY.md", "skills/new-skill/SKILL.md", "skills/new-skill/scripts/run.sh"} {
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
	if len(got) != 3 {
		t.Errorf("the take handed back %v; want the run's memory and its own skill alone", keysOf(got))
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
		if got := hermesSkillName(content, "dir"); got != want {
			t.Errorf("%q names %q, want %q", content, got, want)
		}
	}
}

// A SKILL THE RUN'S SCRIPT INSTALLS IS THE LAUNCH'S, NEVER THE SEAT'S: Hermes's
// script copies the run's skills into ~/.hermes/skills after the restore, so
// the restore writes nothing in their directories and records them, and a take
// passes over one as installed, names one the run edited or added to as
// delivered, and names a seat's skill that takes a delivered skill's name as
// delivered too, even once the run removed the delivered one (condition 4).
//
// Mutations, each red: drop Installs from Hermes's row (the installed skill is
// taken, and the stored file under it restored); name a removed delivered
// skill by nothing.
func TestASkillTheRunsScriptInstallsIsNeverTheSeats(t *testing.T) {
	t.Parallel()
	skill := sandbox.Skill{Name: "deploy", Description: "how to deploy", Body: "Run make deploy.\n"}
	installed, err := hermesInstalls(sandbox.RunRequest{Skills: []sandbox.Skill{skill}})
	if err != nil || len(installed) != 1 {
		t.Fatalf("hermesInstalls = %v, %v", keysOf(installed), err)
	}
	dir := path.Join(hermesSkillsDir, skill.Listed())
	t.Run("installed", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		r, box, home := hermesMemoryBox(t)
		paths := PathsFor(box)
		req := sandbox.RunRequest{Skills: []sandbox.Skill{skill}, Memory: &sandbox.HarnessMemory{
			Files: []sandbox.HarnessMemoryFile{{Path: dir + "/stale.md", Content: "an older capture\n"}}}}
		if err := r.clearMemory(ctx, box, paths, req); err != nil {
			t.Fatal(err)
		}
		if _, err := r.restoreMemory(ctx, box, paths, req); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(home, dir, "stale.md")); err == nil {
			t.Error("the restore wrote into the directory the run's script installs a skill in")
		}
		for p, content := range installed { // the script's copy
			put(t, home, p, content)
		}
		take, err := r.TakeMemory(ctx, box, nil)
		if err != nil || len(take.Changes) != 0 || !take.LeftOut.Empty() {
			t.Fatalf("an untouched installed skill is taken as %v, left out %v (%v)",
				keysOf(changesByPath(take)), take.LeftOut, err)
		}
		put(t, home, dir+"/SKILL.md", "rewritten by the run\n")
		put(t, home, dir+"/notes.md", "added by the run\n")
		take, err = r.TakeMemory(ctx, box, nil)
		left := leftByPath(take)
		if err != nil || len(take.Changes) != 0 || left[dir+"/SKILL.md"] != executorkeep.LeftDelivered ||
			left[dir+"/notes.md"] != executorkeep.LeftDelivered {
			t.Errorf("the run's edits to an installed skill are taken as %v, left out %v (%v): want both "+
				"named delivered", keysOf(changesByPath(take)), left, err)
		}
	})
	t.Run("named like one", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		r, box, home := hermesMemoryBox(t)
		paths := PathsFor(box)
		req := sandbox.RunRequest{Skills: []sandbox.Skill{skill}, Memory: &sandbox.HarnessMemory{}}
		if err := r.clearMemory(ctx, box, paths, req); err != nil {
			t.Fatal(err)
		}
		if _, err := r.restoreMemory(ctx, box, paths, req); err != nil {
			t.Fatal(err)
		}
		put(t, home, "skills/mine/SKILL.md", hermesSkill(skill.Listed())) // the run removed the installed one
		take, err := r.TakeMemory(ctx, box, nil)
		if why := leftByPath(take)["skills/mine/SKILL.md"]; err != nil || len(take.Changes) != 0 ||
			why != executorkeep.LeftDelivered {
			t.Errorf("a seat skill named %s is taken as %v, left out as %q (%v): want it named delivered",
				skill.Listed(), keysOf(changesByPath(take)), why, err)
		}
	})
}

// A SHARED SCOPE KEEPS ONLY WHAT AN OWNER IS SHOWN TO OWN, ON A FIRST LAUNCH
// TOO (#2612): before the config, Hermes's skills directory keeps the skills
// its start synced (.bundled_manifest), the hub's (.hub/lock.json), the one
// the run's script installs, the box's setup's (its listing) and Hermes's
// hidden state, and loses a skill no owner names, whole, its .git included,
// with the directory it leaves; the unshared memories are emptied as ever.
// The setup's skill, listed at the launch, is then never taken for the seat's.
//
// Mutations, each red: keep what no owner names; ignore the setup's listing.
func TestASharedScopeKeepsOnlyWhatAnOwnerIsShownToOwn(t *testing.T) {
	t.Parallel()
	r, box, home := hermesMemoryBox(t)
	ctx := t.Context()
	paths := PathsFor(box)
	skill := sandbox.Skill{Name: "deploy", Description: "how to deploy", Body: "Run make deploy.\n"}
	installDir := path.Join(hermesSkillsDir, skill.Listed())
	setup := map[string]string{
		".hermes/skills/from-setup/SKILL.md": executorkeep.FileDigest(hermesSkill("from-setup")),
		".hermes/skills/from-setup/ref.md":   executorkeep.FileDigest("reference\n"),
	}
	kept := map[string]string{
		"skills/.bundled_manifest":          "apple-notes:0123abcd\n",
		"skills/apple/DESCRIPTION.md":       "Apple apps\n",
		"skills/apple/apple-notes/SKILL.md": hermesSkill("apple-notes"),
		"skills/.hub/lock.json":             `{"installed": {"fetched": {"install_path": "fetched-dir"}}}`,
		"skills/fetched-dir/SKILL.md":       hermesSkill("fetched"),
		"skills/fetched-dir/scripts/x.sh":   "echo x\n",
		"skills/from-setup/SKILL.md":        hermesSkill("from-setup"),
		"skills/from-setup/ref.md":          "reference\n",
		installDir + "/SKILL.md":            "an earlier launch's copy\n",
		"skills/.usage.json":                "{}",
	}
	gone := map[string]string{
		"skills/stranger/SKILL.md":    hermesSkill("stranger"),
		"skills/stranger/notes.md":    "another seat's\n",
		"skills/stranger/.git/HEAD":   "ref: refs/heads/main\n",
		"skills/tools/older/SKILL.md": hermesSkill("older"),
		"skills/tools/older/run.sh":   "echo older\n",
		"memories/MEMORY.md":          "another seat's memory",
	}
	for rel, content := range kept {
		put(t, home, rel, content)
	}
	for rel, content := range gone {
		put(t, home, rel, content)
	}
	req := sandbox.RunRequest{Skills: []sandbox.Skill{skill}, Memory: &sandbox.HarnessMemory{}, SetupListing: setup}
	if err := r.clearMemory(ctx, box, paths, req); err != nil {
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
	for _, dir := range []string{"skills/stranger", "skills/tools"} {
		if _, err := os.Lstat(filepath.Join(home, dir)); err == nil {
			t.Errorf("the clear left %s behind", dir)
		}
	}
	if _, err := r.restoreMemory(ctx, box, paths, req); err != nil {
		t.Fatal(err)
	}
	take, err := r.TakeMemory(ctx, box, nil)
	if err != nil {
		t.Fatal(err)
	}
	for p := range changesByPath(take) {
		if strings.HasPrefix(p, "skills/from-setup/") {
			t.Errorf("the take handed back the setup's %s as the seat's", p)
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
