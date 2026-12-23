package executor_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// holdsNothing is each harness whose run in its [creditBoxes] box holds no file
// of the home's beside the file itself.
var holdsNothing = map[string]bool{executor.AntigravityCLIName: true, executor.HermesName: true, executor.OpenCodeName: true}

// heldBeside is what of the shared holds of home's files stands in home.
func heldBeside(t *testing.T, home string) []string {
	t.Helper()
	var held []string
	err := filepath.WalkDir(home, func(path string, _ os.DirEntry, err error) error {
		if strings.Contains(filepath.Base(path), ".crewlet-shared") {
			held = append(held, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return held
}

// A RUN THAT ENDS BY ITSELF LEAVES NOTHING OF ITS HOLDS IN THE HOME, its locks
// least of all, whichever harness it runs and under every sh a box may have: a
// lock left there is broken only once it stood 30 s, so the home's next run
// would wait them out before its harness starts.
//
// Mutation: release the lock by its EXIT trap alone, and under busybox, which
// runs none inside a script's own, every harness whose script puts the home back
// from there leaves one.
func TestARunsOwnEndLeavesNoLockOfItsHolds(t *testing.T) {
	t.Parallel()
	for name, boxed := range creditBoxes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			forEachShell(t, func(t *testing.T, sh boxShell) {
				runner, box := boxed(t)
				if err := runner.Install(t.Context(), box); err != nil {
					t.Fatal(err)
				}
				runsUnder(t, box, sh, "")
				// A FILE THE HOME HAS NO DIRECTORY FOR is held in the run's own
				// state alone, so the two whose box has none get theirs.
				own := map[string]string{".claude/CLAUDE.md": "OWN\n", ".qwen/QWEN.md": "OWN\n"}
				plant(t, box, own)
				plant(t, box, map[string]string{"scenario.sh": `find "$HOME" -name '*.crewlet-shared*'` + "\n"})
				_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go"})
				if held := boxFile(t, box, box.Home()+"/observed"); (held == "") != holdsNothing[name] {
					t.Errorf("while the harness ran the home's holds were %q; want none: %v (the run: %s)", held, holdsNothing[name], res.Error)
				}
				if left := heldBeside(t, box.Home()); len(left) != 0 {
					t.Errorf("the run ended and left of its holds %q", left)
				}
				for file, text := range own {
					if got := boxFile(t, box, filepath.Join(box.Home(), file)); got != text {
						t.Errorf("the run ended with the home's own %s holding %q", file, got)
					}
				}
			})
		})
	}
}
