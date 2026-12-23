package executor_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// EVERY RUNNER FINDS THE REPOSITORY IN ITS BOX'S WORKSPACE, wherever its script
// stands: each registered runner's whole run in a real box whose workspace holds
// one checkout, where every clone goes, its harness a stand-in recording which
// files of the home, the workspace apart, name that checkout as the harness
// starts: the run's own, or its harness's instruction file. A runner that
// looked elsewhere would hand its model none of a repository's instructions and
// say nothing, as Grok Build's and Antigravity CLI's did from the home.
//
// Mutation: name the home in the launch config, or drop the gate from any
// runner's script, and that runner is named.
func TestEveryRunnerFindsTheRepositoryInItsWorkspace(t *testing.T) {
	t.Parallel()
	for _, name := range executor.Names() {
		boxed, ok := creditBoxes[name]
		if !ok {
			t.Errorf("runner %s has no box in creditBoxes, so nothing shows it finds its repositories", name)
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box := boxed(t)
			root := sandbox.WorkspaceSubdir + "/repo"
			plant(t, box, piCheckout(root, map[string]string{"AGENTS.md": "REPO\n", "CLAUDE.md": "REPO\n"}))
			plant(t, box, map[string]string{"scenario.sh": `root=$(cd "$HOME/` + root + `" && pwd -P) &&
grep -rlF --exclude-dir=` + sandbox.WorkspaceSubdir + ` "$root" "$HOME"` + "\n"})
			handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "go"})
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			awaitOver(t, runner, box, handle, time.Minute, "the stand-in reads a few files and ends")
			if boxFile(t, box, box.Home()+"/observed") == "" {
				t.Errorf("no file of the home names the checkout %s as its harness starts, so it was never found:\n%s", root,
					boxFile(t, box, executor.PathsFor(box).Err()))
			}
		})
	}
}
