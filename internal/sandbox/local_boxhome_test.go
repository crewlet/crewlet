package sandbox_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// A CELL SAYS WHERE ITS BOXES' HOMES LIE BEFORE IT MAKES ONE, and every box it
// makes keeps its home there: a direct cell's under the directory its boxes are
// made in, links resolved as the box's own path resolves, before that directory
// exists; one with a fixed home at it; and a cell no backend serves says
// nothing.
//
// Mutation, red: answer the state directory unresolved, or the fixed home's
// cell the box root.
func TestACellSaysWhereItsBoxesHomesLie(t *testing.T) {
	t.Parallel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "real"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "real"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	for name, opts := range map[string]sandbox.LocalOptions{
		"direct, through a link": {Placement: sandbox.Direct, StateDir: filepath.Join(dir, "link", "state")},
		"direct, a fixed home": {Placement: sandbox.Direct, StateDir: filepath.Join(dir, "fixed"),
			Home: filepath.Join(dir, "home")},
	} {
		local, err := sandbox.NewLocal(opts)
		if err != nil {
			t.Fatalf("%s: NewLocal: %v", name, err)
		}
		manager, err := sandbox.NewManager(sandbox.ManagerOptions{
			Providers: map[sandbox.Placement]sandbox.Provider{sandbox.Direct: local}, DefaultPlacement: sandbox.Direct,
			Runners: map[string]sandbox.Runner{"r": sandbox.NewFakeRunner("r")}})
		if err != nil {
			t.Fatalf("%s: NewManager: %v", name, err)
		}
		at := manager.BoxHome(sandbox.Direct)
		if strings.Contains(at, "link") || at == "" {
			t.Errorf("%s: the cell's homes lie at %q, want the path resolved", name, at)
		}
		box, err := local.Create(t.Context(), sandbox.Spec{Placement: sandbox.Direct, TurnID: "turn-1"})
		if err != nil {
			t.Fatalf("%s: Create: %v", name, err)
		}
		home, err := filepath.EvalSymlinks(box.Home())
		if err != nil {
			t.Fatal(err)
		}
		if home != at && !strings.HasPrefix(home, at+"/") {
			t.Errorf("%s: a box's home is %q, not at or under %q, where its cell said", name, home, at)
		}
		if got := manager.BoxHome(sandbox.Container); got != "" {
			t.Errorf("%s: a cell no backend serves says its homes lie at %q", name, got)
		}
		if err := box.Close(t.Context()); err != nil {
			t.Errorf("%s: Close: %v", name, err)
		}
	}
}
