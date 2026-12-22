package executor_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// A RUN ITS SCRIPT REFUSES GIVES THE PERSON'S OWN BACK ITSELF, at the end of
// the run and not at the box's next clear, which may be days off: for each
// harness holding a home file while it runs, a box whose harness is older
// than Crewlet supports ends the script at its release check, before anything
// of the session, and the file is the person's own, through the link they
// keep, with nothing held.
//
// Mutation: arm a script's exit put-back after its release check, and its
// case goes red.
func TestARunRefusedAtItsReleaseCheckGivesThePersonsOwnBack(t *testing.T) {
	t.Parallel()
	// What a launch asks before its script checks the release: Copilot its
	// settings, Codex the layers of its configuration.
	const layers = `{"id":2,"result":{"config":{},"layers":[{"name":{"type":"sessionFlags"},"config":{}}]}}`
	old := func(printed string) string {
		return "#!/bin/sh\ncase \" $* \" in *\" config --list --json\"*) cat \"$HOME/.copilot/settings.json\"; echo; exit 0;;\n" +
			"*\" app-server --listen\"*) ;; *\" app-server\"*) echo '" + layers + "'; exit 0;; esac\n" +
			"case \"$1\" in --version) echo '" + printed + "'; exit 0;; inspect) exit 1;; esac\n: > \"$HOME/.up\"\n"
	}
	for _, r := range []sharedHolder{
		{"kimi", executor.NewKimi, map[string]string{"kimi": old("0.0.1"), "node": old("v0.0.1")},
			".kimi-code/mcp.json", `{"mcpServers":{"home":{"command":"h"}}}`, executor.Paths.KimiHomeMCPConfig},
		{"grok", executor.NewGrok, map[string]string{"grok": old("grok 0.0.1 (f5c6f2a85b5a, public 0.0.1) [unified]")},
			".grok/config.toml", "model = \"grok-4.6\"\n", executor.Paths.GrokConfigBox},
		{"muse", executor.NewMuse, map[string]string{"muse": old("Muse Code 0.0.1 (0.0.1-R1.1)")},
			".config/muse/settings.json", `{"schema_version":1}`, executor.Paths.MuseHeldSettings},
		{"copilot", executor.NewCopilot, map[string]string{"copilot": old("GitHub Copilot CLI 0.0.1.")},
			".copilot/settings.json", `{"theme":"dark"}`, executor.Paths.CopilotHeldSettings},
		{"codex", executor.NewCodex, map[string]string{"codex": old("codex-cli 0.0.1")},
			".codex/config.toml", "model = \"gpt-5\"\n", executor.Paths.CodexHomeConfig},
	} {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			target, runners, boxes := r.linked(t)
			runner, box := runners[0], boxes[0]
			handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "work", MCPServers: loadsBridge})
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			awaitOver(t, runner, box, handle, time.Minute, "the refused run is stuck")
			if said := boxFile(t, box, executor.PathsFor(box).Err()); !strings.Contains(said, "0.0.1") {
				t.Fatalf("the run was not refused for its release, so this case shows nothing:\n%s", said)
			}
			if _, err := os.Stat(filepath.Join(box.Home(), ".up")); !os.IsNotExist(err) {
				t.Errorf("the refused harness started (%v)", err)
			}
			if got := hostFile(t, target); got != r.own {
				t.Errorf("after the refused run the file holds %q, want the person's own %q", got, r.own)
			}
			if got, err := os.Readlink(filepath.Join(box.Home(), r.entry)); err != nil || got != target {
				t.Errorf("the home's %s leads to %q (%v), want its link kept", r.entry, got, err)
			}
			if _, err := os.Lstat(r.held(executor.PathsFor(box))); !os.IsNotExist(err) {
				t.Errorf("the refused run left its held copy (%v)", err)
			}
			if beside, err := os.ReadDir(filepath.Dir(target)); err != nil || len(beside) != 1 {
				t.Errorf("beside the file after the refused run: %v (%v), want nothing", beside, err)
			}
		})
	}
}
