package executor_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A RUN THAT CANNOT BE GIVEN ITS INSTRUCTIONS SAYS SO AND STARTS NO HARNESS,
// whatever went wrong in its box between the launch and its start: here as its
// script asks the harness for its release.
//
// Mutation: end any of these starts by a bare `exit 1`.
func TestARunThatCannotBeGivenItsInstructionsSaysSo(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Fatal("run the suite as a user of its own: nothing is closed to root")
	}
	q := shellword.Quote
	const copilotRelease = "GitHub Copilot CLI 1.0.129."
	const started = `: > "$HOME/started"` + "\n"
	qwen := func(t *testing.T) (*executor.Runner, sandbox.Sandbox) { return qwenBox(t, started) }
	copilot := func(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
		return standInBox(t, executor.NewCopilot(), nil)
	}
	for name, c := range map[string]struct {
		box              func(t *testing.T) (*executor.Runner, sandbox.Sandbox)
		harness, release string
		spoiled          func(p executor.Paths) string
		says             string
	}{
		"qwen, its context files": {qwen, "qwen", qwenCapturedRelease, func(p executor.Paths) string {
			return "mkdir -p " + q(p.QwenContextFile())
		}, "the context files Qwen Code reads could not be settled"},
		"qwen, its directory": {qwen, "qwen", qwenCapturedRelease, func(p executor.Paths) string {
			return "mkdir -p " + q(p.QwenInstructions()+"/closed/x") + "; chmod a-w " + q(p.QwenInstructions()+"/closed")
		}, "the run's own directory of instructions could not be made"},
		"copilot, its directory": {copilot, "copilot", copilotRelease, func(p executor.Paths) string {
			return "rm -rf " + q(p.CopilotInstructionsDir()) + "; : > " + q(p.CopilotInstructionsDir())
		}, "the run's own directory of instructions could not be made"},
		"copilot, its attempt": {copilot, "copilot", copilotRelease, func(p executor.Paths) string {
			return "mkdir -p " + q(p.CopilotAttempt())
		}, "which launch of Copilot's this is could not be recorded"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box := c.box(t)
			p := executor.PathsFor(box)
			t.Cleanup(func() { _ = os.Chmod(p.QwenInstructions()+"/closed", 0o700) }) //nolint:gosec // the test's own directory
			writeBoxStandIn(t, box, p.BinDir()+"/"+c.harness, "#!/bin/sh\ncase \"$1\" in --version) "+c.spoiled(p)+
				"; echo "+q(c.release)+"; exit 0;; esac\ncase \" $* \" in *\" config --list --json\"*) echo '{}'; exit 0;; esac\n"+started)
			_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", Env: map[string]string{"OPENAI_API_KEY": "key-placeholder"}})
			if said := boxFile(t, box, p.Err()); res.Success || !strings.Contains(said, "crewlet: "+c.says+", so the run does not start\n") {
				t.Errorf("the run ended well %v, saying\n%s\nwant it to say that %s", res.Success, said, c.says)
			}
			if _, err := os.Stat(filepath.Join(box.Home(), "started")); err == nil {
				t.Error("the harness was started")
			}
		})
	}
}
