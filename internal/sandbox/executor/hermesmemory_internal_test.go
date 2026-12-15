package executor

import (
	"os"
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
	if err := r.clearMemory(ctx, box, paths, mem); err != nil {
		t.Fatal(err)
	}
	put(t, home, "skills/tool-skill/SKILL.md", hermesSkill("tool-skill")) // the launch's
	if _, err := r.restoreMemory(ctx, box, paths, mem); err != nil {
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
