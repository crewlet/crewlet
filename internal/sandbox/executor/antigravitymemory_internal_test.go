package executor

import (
	"os"
	"path/filepath"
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
