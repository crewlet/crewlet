package executor

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// TWO RUNS WRITING THROUGH LINKS TO ONE FILE DO NOT CLASH: each stages its
// copy beside the file under a name of its own, so neither moves the other's
// half-written copy over it, and none is left behind.
//
// Mutation, red: stage under one fixed name beside the file.
func TestTwoRunsWritingThroughLinksToOneFileDoNotClash(t *testing.T) {
	const beside = "/x/settings.json"
	if a, b := homeStagingName(beside), homeStagingName(beside); a == b ||
		!strings.HasPrefix(a, beside+".crewlet-part.") || !strings.HasPrefix(b, beside+".crewlet-part.") {
		t.Errorf("two writes to %s stage as %q and %q, want two names of their own beside it", beside, a, b)
	}
	target := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	const runs = 8
	boxes, paths := make([]sandbox.Sandbox, runs), make([]Paths, runs)
	for i := range runs {
		local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		if boxes[i], err = local.Create(t.Context(), sandbox.Spec{}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { boxes[i].Close(t.Context()) })
		paths[i] = PathsFor(boxes[i])
		if err = os.MkdirAll(paths[i].CopilotHome(), 0o700); err != nil {
			t.Fatal(err)
		}
		if err = os.Symlink(target, paths[i].CopilotSettings()); err != nil {
			t.Fatal(err)
		}
	}
	errs, bodies := make([]error, runs), map[string]bool{}
	var wg sync.WaitGroup
	for i := range runs {
		body := fmt.Sprintf(`{"run":%d}`, i)
		bodies[body] = true
		wg.Go(func() { errs[i] = writeHome(t.Context(), boxes[i], paths[i], paths[i].CopilotSettings(), []byte(body)) })
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("run %d's write through its link: %v", i, err)
		}
	}
	if raw, err := os.ReadFile(target); err != nil || !bodies[string(raw)] {
		t.Errorf("the shared file holds %q (%v), want one run's whole copy", raw, err)
	}
	if left, _ := filepath.Glob(target + ".crewlet-part*"); len(left) != 0 {
		t.Errorf("staged copies left beside the file: %q", left)
	}
}
