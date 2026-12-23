package executor

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/kubetest"
)

// agyCell is a box of one cell for agy's memory, and the host directory its
// ~/.gemini/config is at, where a case plants what a setup or a run wrote.
type agyCell func(t *testing.T) (sandbox.Sandbox, string)

// agyCells are the cells whose box doubles run a real shell: a direct box,
// and a kubernetes box of a stand-in cluster (kubetest).
var agyCells = map[string]agyCell{
	"direct": func(t *testing.T) (sandbox.Sandbox, string) {
		_, box, _ := memoryBox(t)
		return box, PathsFor(box).AgyCustomizations()
	},
	"kubernetes": func(t *testing.T) (sandbox.Sandbox, string) {
		box, home := kubeMemoryBox(t)
		return box, home + strings.TrimPrefix(PathsFor(box).AgyCustomizations(), box.Home())
	},
}

// A RULE OR SKILL THE BOX'S SETUP PLACED STAYS THE SETUP'S, IN EVERY CELL
// (#2612): the box made for a job lists what its setup left before anything of
// the seat's; that rule and skill are there after the clear, unchanged across
// the turn and never taken, while a rule and a skill the run writes beside
// them are the seat's. A same-turn continuation running no setup step carries
// the listing, and its clear removes another seat's rule and skill but keeps
// the setup's (a kept box's next job, listed afresh, is #2692's). The path is
// the box's Exec and file calls alone, so the container cell differs from
// these two only in the runtime under Exec.
//
// Mutations, each red: drop Shared on the rules scope; ignore the listing.
func TestAgysSetupRulesStayTheSetupsAndOnlyTheSeatsAreTaken(t *testing.T) {
	t.Parallel()
	for cell, fresh := range agyCells {
		t.Run(cell, func(t *testing.T) {
			t.Parallel()
			box, root := fresh(t)
			r, ctx, paths := NewAntigravityCLI(), t.Context(), PathsFor(box)
			setup := map[string]string{
				"rules/setup.md":          "---\ntrigger: always_on\n---\nThe build uses make.\n",
				"skills/release/SKILL.md": "---\nname: release\ndescription: how to release\n---\nTag it.\n",
				"skills/release/steps.md": "1. tag\n",
			}
			for rel, content := range setup {
				put(t, root, rel, content) // a setup step's, cached or run in the box
			}
			first := sandbox.RunRequest{Memory: &sandbox.HarnessMemory{}, MemorySetup: sandbox.MemorySetup{Made: true}}
			listed, err := r.clearMemory(ctx, box, paths, first, "")
			if err != nil {
				t.Fatal(err)
			}
			launch, err := r.restoreMemory(ctx, box, paths, first, listed)
			if err != nil {
				t.Fatal(err)
			}
			seat := map[string]string{
				"rules/seat.md":          "---\ntrigger: always_on\n---\nDeploy on Thursdays.\n",
				"skills/deploy/SKILL.md": "---\nname: deploy\ndescription: how this seat deploys\n---\nRun it.\n",
			}
			for rel, content := range seat {
				put(t, root, rel, content)
			}
			take, err := r.TakeMemory(ctx, box, nil, nil, true)
			if err != nil {
				t.Fatal(err)
			}
			changes := changesByPath(take)
			for rel := range seat {
				if _, ok := changes[rel]; !ok {
					t.Errorf("the take did not hand back the seat's %s (took %v)", rel, take.Changes)
				}
			}
			for p := range changes {
				if _, ok := setup[p]; ok {
					t.Errorf("the take handed back the setup's %s as the seat's", p)
				}
			}
			stranger := []string{"rules/stranger.md", "skills/stranger/SKILL.md", "skills/stranger/notes.md"}
			for _, rel := range stranger {
				put(t, root, rel, "another seat's\n")
			}
			// the turn continuing in the box, no setup step run since the listing
			next := sandbox.RunRequest{Memory: &sandbox.HarnessMemory{}, MemorySetup: sandbox.MemorySetup{From: launch}}
			if _, err := r.clearMemory(ctx, box, paths, next, ""); err != nil {
				t.Fatal(err)
			}
			for rel, content := range setup {
				if got, err := os.ReadFile(filepath.Join(root, rel)); err != nil || string(got) != content {
					t.Errorf("the setup's %s is not as the setup left it (%q, %v)", rel, got, err)
				}
			}
			for _, rel := range append(stranger, "rules/seat.md", "skills/deploy/SKILL.md") {
				if _, err := os.Lstat(filepath.Join(root, rel)); err == nil {
					t.Errorf("%s is still in the box after the next job's clear; no owner names it", rel)
				}
			}
		})
	}
}

// A BOX WHOSE SETUP CANNOT BE LISTED KEEPS AGY'S RULES AND SKILLS OUT OF THE
// TURN (#2612): a box restored from its sealed archive names no listing, so
// what of ~/.gemini/config is the setup's is unknown. The clear removes
// nothing there, nothing is restored into it, and the take takes nothing from
// it and names both scopes setup_unknown, and nothing in them never_carried;
// it never reads the unknown as empty.
//
// Mutations, each red: read a listing never recorded as one that holds
// nothing; list a passed-over scope.
func TestAnAgyBoxWhoseSetupCannotBeListedTakesNoRuleOrSkill(t *testing.T) {
	t.Parallel()
	for cell, fresh := range agyCells {
		t.Run(cell, func(t *testing.T) {
			t.Parallel()
			box, root := fresh(t)
			r, ctx, paths := NewAntigravityCLI(), t.Context(), PathsFor(box)
			put(t, root, "rules/there.md", "already here\n")
			stored := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
				{Path: "rules/stored.md", Content: "the seat's\n"}}}
			req := sandbox.RunRequest{Memory: stored} // MemorySetup unknown: neither made nor carried
			listed, err := r.clearMemory(ctx, box, paths, req, "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.restoreMemory(ctx, box, paths, req, listed); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(root, "rules/there.md")); err != nil {
				t.Errorf("the clear removed rules/there.md, whose owner is unknown: %v", err)
			}
			if _, err := os.Stat(filepath.Join(root, "rules/stored.md")); err == nil {
				t.Error("the launch restored the seat's rule into a directory whose setup is unknown")
			}
			put(t, root, "rules/written.md", "the run's\n")
			put(t, root, "skills/new/SKILL.md", "---\nname: new\ndescription: d\n---\n")
			put(t, root, "skills/new/rules.json", `{"rules": []}`) // never carried, in a scope not taken
			take, err := r.TakeMemory(ctx, box, nil, nil, true)
			if err != nil {
				t.Fatal(err)
			}
			if len(take.Changes) != 0 {
				t.Errorf("the take changed %v of a memory whose setup is unknown", take.Changes)
			}
			want := []executorkeep.LeftOut{{Path: "rules", Why: executorkeep.LeftSetupUnknown},
				{Path: "skills", Why: executorkeep.LeftSetupUnknown}}
			if !reflect.DeepEqual(take.LeftOut.Files, want) {
				t.Errorf("the take left out %+v, want %+v", take.LeftOut.Files, want)
			}
		})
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
	req := sandbox.RunRequest{Memory: &sandbox.HarnessMemory{}, MemorySetup: sandbox.MemorySetup{Made: true}}
	listed, err := r.clearMemory(ctx, box, paths, req, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.restoreMemory(ctx, box, paths, req, listed); err != nil {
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
	take, err := r.TakeMemory(ctx, box, nil, nil, true)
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
	req := sandbox.RunRequest{Memory: &sandbox.HarnessMemory{}, MemorySetup: sandbox.MemorySetup{Made: true}}
	listed, err := r.clearMemory(ctx, box, paths, req, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.restoreMemory(ctx, box, paths, req, listed); err != nil {
		t.Fatal(err)
	}
	skill := []string{"skills/deploy/SKILL.md", "skills/deploy/scripts/go.sh", "skills/deploy/ref/notes.md"}
	put(t, paths.AgyCustomizations(), skill[0], "---\nname: deploy\ndescription: how to deploy\n---\nRun it.\n")
	for _, rel := range skill[1:] {
		put(t, paths.AgyCustomizations(), rel, "part of the skill\n")
	}
	take, err := r.TakeMemory(ctx, box, nil, nil, true)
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
// name, quotes dropped, else the directory's; testdata/agy/1.5.30/memory). A
// row reserving names has such a scope.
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
		if row.Reserved != nil && !shared {
			t.Errorf("%s's row reserves skill names with no shared skill scope to hold them to", name)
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
	put(t, root, "skills/release/SKILL.md", "---\nname: release\ndescription: the setup's\n---\nTag it.\n")
	req := sandbox.RunRequest{Memory: &sandbox.HarnessMemory{}, MemorySetup: sandbox.MemorySetup{Made: true}}
	listed, err := r.clearMemory(ctx, box, paths, req, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.restoreMemory(ctx, box, paths, req, listed); err != nil {
		t.Fatal(err)
	}
	put(t, root, "skills/a-release/SKILL.md", "---\nname: release\ndescription: the seat's\n---\nShip it.\n")
	put(t, root, "skills/a-release/notes.md", "notes\n")
	put(t, root, "skills/deploy/SKILL.md", "---\nname: deploy\ndescription: the seat's\n---\nRun it.\n")
	take, err := r.TakeMemory(ctx, box, nil, nil, true)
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

// kubeMemoryBox is a kubernetes box of a stand-in cluster whose pod runs each
// exec's real shell (kubetest), and the host directory its home is at.
func kubeMemoryBox(t *testing.T) (sandbox.Sandbox, string) {
	t.Helper()
	cluster := kubetest.New(t)
	cluster.OnSecret = func(pod corev1.Pod, _ corev1.Secret) { cluster.Ready(pod.Name) }
	boxes, err := sandbox.NewKubeBoxes(sandbox.KubeBoxesOptions{
		Namespace: "acme-box", Image: "registry.example/box@sha256:" + strings.Repeat("a", 64),
		DefaultSize: sandbox.KubeSize{CPUMillicores: 500, MemoryMiB: 1024},
		Ceiling:     sandbox.KubeSize{CPUMillicores: 2000, MemoryMiB: 4096}, MaxRunSeconds: 3600,
		Owner: "f1eet/node-1", HostGrace: time.Minute, API: cluster.API(), Uses: memory.NewFleet(),
	})
	if err != nil {
		t.Fatalf("NewKubeBoxes: %v", err)
	}
	box, err := boxes.Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-1"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { box.Close(context.WithoutCancel(t.Context())) })
	pods := cluster.Pods()
	if len(pods) != 1 {
		t.Fatalf("the stand-in cluster holds pods %v, want the box's alone", pods)
	}
	return box, cluster.Home(pods[0])
}
