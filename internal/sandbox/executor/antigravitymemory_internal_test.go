package executor

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A RULE OR SKILL THE BOX'S SETUP PLACED STAYS THE SETUP'S, AND ONLY THE
// SEAT'S ARE TAKEN (#2612): agy loads ~/.gemini/config's rules and skills
// whoever wrote them, so both scopes are shared. A setup rule and skill named
// in the launch's listing are there after the clear, unchanged across the turn
// and never taken; a rule and a skill no owner names are gone before the run;
// a rule and a skill the run writes beside the setup's are the seat's.
//
// Mutations, each red: drop Shared on the rules scope (the clear removes the
// setup's rule); ignore the listing (likewise).
func TestAgysSetupRulesStayTheSetupsAndOnlyTheSeatsAreTaken(t *testing.T) {
	t.Parallel()
	_, box, _ := memoryBox(t)
	r, ctx, paths := NewAntigravityCLI(), t.Context(), PathsFor(box)
	root := paths.AgyCustomizations()
	setup := map[string]string{
		"rules/setup.md":          "---\ntrigger: always_on\n---\nThe build uses make.\n",
		"skills/release/SKILL.md": "---\nname: release\ndescription: how to release\n---\nTag it.\n",
		"skills/release/steps.md": "1. tag\n",
	}
	listing := map[string]string{}
	for rel, content := range setup {
		put(t, root, rel, content)
		listing[".gemini/config/"+rel] = executorkeep.FileDigest(content)
	}
	stranger := []string{"rules/stranger.md", "skills/stranger/SKILL.md", "skills/stranger/notes.md"}
	for _, rel := range stranger {
		put(t, root, rel, "another seat's\n")
	}
	req := sandbox.RunRequest{Memory: &sandbox.HarnessMemory{}, SetupListing: listing}
	if err := r.clearMemory(ctx, box, paths, req); err != nil {
		t.Fatal(err)
	}
	for _, rel := range stranger {
		if _, err := os.Lstat(filepath.Join(root, rel)); err == nil {
			t.Errorf("%s is still in the box after the clear; no owner names it", rel)
		}
	}
	if _, err := r.restoreMemory(ctx, box, paths, req); err != nil {
		t.Fatal(err)
	}
	seat := map[string]string{
		"rules/seat.md":          "---\ntrigger: always_on\n---\nDeploy on Thursdays.\n",
		"skills/deploy/SKILL.md": "---\nname: deploy\ndescription: how this seat deploys\n---\nRun make deploy.\n",
	}
	for rel, content := range seat {
		put(t, root, rel, content)
	}
	take, err := r.TakeMemory(ctx, box, nil)
	if err != nil {
		t.Fatal(err)
	}
	for rel, content := range setup {
		if got, err := os.ReadFile(filepath.Join(root, rel)); err != nil || string(got) != content {
			t.Errorf("the setup's %s is not as the setup left it after the turn (%q, %v)", rel, got, err)
		}
	}
	changes := changesByPath(take)
	for p := range changes {
		if strings.HasPrefix(p, "rules/setup") || strings.HasPrefix(p, "skills/release/") {
			t.Errorf("the take handed back the setup's %s as the seat's", p)
		}
	}
	for rel := range seat {
		if _, ok := changes[rel]; !ok {
			t.Errorf("the take did not hand back the seat's %s (took %v)", rel, take.Changes)
		}
	}
}

// A SKILL COMES BACK WITHOUT WHAT ITS ROW NEVER CARRIES, AND THE TAKE SAYS SO
// (#2612): a seat skill holding a discovery index and an agent-definition
// directory is taken without them, each named never_carried once, by its
// outermost never-carried path; a never-carried file that is no carried
// entry's (an index beside the rules) is skipped without a word.
//
// Mutation, red: skip a never-carried path without recording it.
func TestASkillComesBackWithoutWhatItsRowNeverCarriesAndTheTakeSaysSo(t *testing.T) {
	t.Parallel()
	_, box, _ := memoryBox(t)
	r, ctx, paths := NewAntigravityCLI(), t.Context(), PathsFor(box)
	root := paths.AgyCustomizations()
	req := sandbox.RunRequest{Memory: &sandbox.HarnessMemory{}}
	if err := r.clearMemory(ctx, box, paths, req); err != nil {
		t.Fatal(err)
	}
	if _, err := r.restoreMemory(ctx, box, paths, req); err != nil {
		t.Fatal(err)
	}
	for rel, content := range map[string]string{
		"skills/lint/SKILL.md":            "---\nname: lint\ndescription: how to lint\n---\nRun make lint.\n",
		"skills/lint/checks.md":           "gofmt, vet\n",
		"skills/lint/rules.json":          `{"rules": []}`,
		"skills/lint/.agents/agents/a.md": "an agent\n",
		"skills/lint/.agents/rules/r.md":  "a rule\n",
		"rules/rules.json":                `{"rules": []}`,
		"rules/style.md":                  "---\ntrigger: always_on\n---\nShort names.\n",
	} {
		put(t, root, rel, content)
	}
	take, err := r.TakeMemory(ctx, box, nil)
	if err != nil {
		t.Fatal(err)
	}
	changes := changesByPath(take)
	for _, rel := range []string{"skills/lint/SKILL.md", "skills/lint/checks.md", "rules/style.md"} {
		if _, ok := changes[rel]; !ok {
			t.Errorf("the take did not hand back the seat's %s", rel)
		}
	}
	for p := range changes {
		if strings.HasSuffix(p, ".json") || strings.Contains(p, "/.agents/") {
			t.Errorf("the take handed back %s, which agy's row never carries", p)
		}
	}
	want := []executorkeep.LeftOut{{Path: "skills/lint/.agents", Why: executorkeep.LeftNeverCarried},
		{Path: "skills/lint/rules.json", Why: executorkeep.LeftNeverCarried}}
	if !reflect.DeepEqual(take.LeftOut.Files, want) || take.LeftOut.More != 0 {
		t.Errorf("the take left out %+v and %d more, want %+v", take.LeftOut.Files, take.LeftOut.More, want)
	}
}

// AN AGY SKILL IS TAKEN AS ONE ENTRY, WHICH A DELETE REMOVES WHOLE (#2612):
// the log's writer and delete_seat_memory know a skill by its kind and its
// SKILL.md alone ([executorkeep.SkillDir]), so every file agy's take hands
// back from skills/<name>/ is a skill file under that directory: deleting
// skills/<name> removes them all, and deleting one of them alone is refused.
//
// Mutation, red: take agy's skills scope as instructions.
func TestAnAgySkillIsTakenAsOneEntryADeleteRemovesWhole(t *testing.T) {
	t.Parallel()
	_, box, _ := memoryBox(t)
	r, ctx, paths := NewAntigravityCLI(), t.Context(), PathsFor(box)
	req := sandbox.RunRequest{Memory: &sandbox.HarnessMemory{}}
	if err := r.clearMemory(ctx, box, paths, req); err != nil {
		t.Fatal(err)
	}
	if _, err := r.restoreMemory(ctx, box, paths, req); err != nil {
		t.Fatal(err)
	}
	skill := []string{"skills/deploy/SKILL.md", "skills/deploy/scripts/go.sh", "skills/deploy/ref/notes.md"}
	put(t, paths.AgyCustomizations(), skill[0], "---\nname: deploy\ndescription: how to deploy\n---\nRun it.\n")
	for _, rel := range skill[1:] {
		put(t, paths.AgyCustomizations(), rel, "part of the skill\n")
	}
	take, err := r.TakeMemory(ctx, box, nil)
	if err != nil {
		t.Fatal(err)
	}
	changes := changesByPath(take)
	holds := func(p string) bool { c, ok := changes[p]; return ok && c.Kind == executorkeep.FileSkill }
	for _, rel := range skill {
		c, ok := changes[rel]
		if dir, in := executorkeep.SkillDir(rel, holds); !ok || c.Kind != executorkeep.FileSkill || !in ||
			dir != "skills/deploy" {
			t.Errorf("the take handed back %s as %+v, under skill %q; want a skill file of skills/deploy", rel, c, dir)
		}
	}
}

// A SHARED SKILL SCOPE NAMES ITS SKILLS AS ITS HARNESS DOES: a row names a
// skill's name rule exactly where one of its scopes is a shared skill scope,
// since a take refuses a seat's skill under a launched skill's name; and agy's
// rule is the one 1.5.30 was measured listing skills by (its frontmatter's
// name, quotes dropped, else the directory's; testdata/agy/1.5.30/memory).
//
// Mutations, each red: drop a row's SkillName; read agy's name with its quotes.
func TestASharedSkillScopeNamesItsSkillsAsItsHarnessDoes(t *testing.T) {
	t.Parallel()
	for name, row := range harnessMemory {
		shared := slices.ContainsFunc(row.Scopes, func(s memoryScope) bool {
			return s.Shared && s.Kind == executorkeep.FileSkill
		})
		if shared != (row.SkillName != nil) {
			t.Errorf("%s's row has a shared skill scope: %v, and names how its skills are named: %v; "+
				"exactly a shared skill scope's row names it", name, shared, row.SkillName != nil)
		}
	}
	for content, want := range map[string]string{
		"---\nname: dup\ndescription: d\n---\nbody\n":        "dup",
		"---\ndescription: d no name\n---\nbody\n":           "gamma",
		"---\nname: \"quoted-delta\"\ndescription: d\n---\n": "quoted-delta",
		"no frontmatter\nname: not-this\n":                   "gamma",
		"---\ndescription: d\n---\nname: past-the-block\n":   "gamma",
	} {
		if got := agySkillName(content, "gamma"); got != want {
			t.Errorf("agy names the skill %q %q, want %q", content, got, want)
		}
	}
}

// A SEAT'S SKILL UNDER A LAUNCHED SKILL'S NAME IS NOT THE SEAT'S (#2612): agy
// lists one skill of a name, the directory first in name order (measured), so
// a seat skill named as the setup's would hide it. The take leaves every file
// of it out as delivered, and takes a seat skill of a name of its own.
//
// Mutation, red: take no account of a launched skill's name.
func TestAnAgySkillUnderALaunchedSkillsNameIsNotTheSeats(t *testing.T) {
	t.Parallel()
	_, box, _ := memoryBox(t)
	r, ctx, paths := NewAntigravityCLI(), t.Context(), PathsFor(box)
	root := paths.AgyCustomizations()
	req := sandbox.RunRequest{Memory: &sandbox.HarnessMemory{}}
	if err := r.clearMemory(ctx, box, paths, req); err != nil {
		t.Fatal(err)
	}
	put(t, root, "skills/release/SKILL.md", "---\nname: release\ndescription: the setup's\n---\nTag it.\n")
	if _, err := r.restoreMemory(ctx, box, paths, req); err != nil {
		t.Fatal(err)
	}
	put(t, root, "skills/a-release/SKILL.md", "---\nname: release\ndescription: the seat's\n---\nShip it.\n")
	put(t, root, "skills/a-release/notes.md", "notes\n")
	put(t, root, "skills/deploy/SKILL.md", "---\nname: deploy\ndescription: the seat's\n---\nRun it.\n")
	take, err := r.TakeMemory(ctx, box, nil)
	if err != nil {
		t.Fatal(err)
	}
	changes := changesByPath(take)
	if _, ok := changes["skills/deploy/SKILL.md"]; !ok || len(changes) != 1 {
		t.Errorf("the take changes %v, want the seat's own deploy skill alone", take.Changes)
	}
	want := []executorkeep.LeftOut{{Path: "skills/a-release/SKILL.md", Why: executorkeep.LeftDelivered},
		{Path: "skills/a-release/notes.md", Why: executorkeep.LeftDelivered}}
	if !reflect.DeepEqual(take.LeftOut.Files, want) {
		t.Errorf("the take left out %+v, want %+v", take.LeftOut.Files, want)
	}
}
