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
	const copilotRelease, codexRelease = "GitHub Copilot CLI 1.0.129.", "0.180.0"
	const started = `: > "$HOME/started"` + "\n"
	qwen := func(t *testing.T) (*executor.Runner, sandbox.Sandbox) { return qwenBox(t, started) }
	copilot := func(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
		return standInBox(t, executor.NewCopilot(), nil)
	}
	// CODEX WITH A CHECKOUT, whose instructions its script puts in the start directory; its
	// stand-in's own part follows the case's.
	codex := func(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
		runner, box, _ := codexBox(t, codexRelease)
		plant(t, box, map[string]string{"workspace/repo/.git/HEAD": "ref: refs/heads/main\n", "workspace/repo/.git/index": "DIRC",
			"workspace/repo/.git/refs/heads/main": strings.Repeat("0", 40) + "\n", "workspace/repo/AGENTS.md": "REPO\n"})
		return runner, box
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
		"codex, its file's name": {codex, "codex", codexRelease, func(p executor.Paths) string {
			return ": > " + q(p.CodexStartDocs())
		}, "Codex could not be told of the run's file of its repositories' instructions"},
		"codex, its start directory": {codex, "codex", codexRelease, func(p executor.Paths) string {
			return "rm -f " + q(p.CodexStartAsked())
		}, "what its launch found in the run's start directory could not be read"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box := c.box(t)
			p := executor.PathsFor(box)
			t.Cleanup(func() { _ = os.Chmod(p.QwenInstructions()+"/closed", 0o700) }) //nolint:gosec // the test's own directory
			standIn := "#!/bin/sh\ncase \"$1\" in --version) " + c.spoiled(p) + ";; esac\n"
			if c.harness == "codex" {
				own := boxFile(t, box, p.BinDir()+"/codex")
				standIn += "case \" $* \" in *\" --listen \"*) " + started + ";; esac\n" + own
			} else {
				standIn += "case \" $* \" in \" --version \") echo " + q(c.release) + "; exit 0;; *\" config --list --json\"*) echo '{}'; exit 0;; esac\n" + started
			}
			writeBoxStandIn(t, box, p.BinDir()+"/"+c.harness, standIn)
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
