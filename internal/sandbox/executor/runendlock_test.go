package executor_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// holdsNothing is each harness whose run in its [creditBoxes] box holds no file
// of the home's beside the file itself.
var holdsNothing = map[string]bool{executor.AntigravityCLIName: true, executor.ClaudeCodeName: true, executor.HermesName: true,
	executor.OpenCodeName: true, executor.PiName: true, executor.QwenCodeName: true}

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
				// THE HOME'S OWN INSTRUCTIONS STAY AS THEY ARE, held by no run of
				// either.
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

// A RUN THAT ENDS BEFORE ITS HARNESS STARTS PUTS BACK WHAT ITS START WROTE in the
// home, stopped, exiting as the signal says, or refused for its harness's
// release: the script holds nothing yet, but the settings of Codex, Copilot, Grok
// Build and Muse Code, Kimi Code's servers and the skills of Codex, Grok Build,
// Hermes Agent and Muse Code were written before it began. It is stopped as it
// has published itself, and its release answered, by functions: a busybox that
// prefers its applets passes over a stand-in on PATH.
//
// Mutation: set the traps of any of the six only where its harness starts.
func TestARunThatEndsBeforeItsHarnessStartsPutsTheHomeBack(t *testing.T) {
	t.Parallel()
	own := func(home string, p executor.Paths) map[string]string {
		return map[string]string{p.CopilotSettings(): `{"model":"own"}`, p.CopilotHome() + "/copilot-instructions.md": "OWN\n",
			p.MuseSettings(): `{"own":1}`, p.CodexLiveConfig(): "model = \"own\"\n", p.GrokConfig(): "own = 1\n",
			p.KimiMCPConfig():           `{"mcpServers":{},"note":"own"}`,
			home + "/.claude/CLAUDE.md": "OWN\n", home + "/.qwen/QWEN.md": "OWN\n"}
	}
	stopped := `mv() { command mv "$@" || return; case "$3" in */job-script) kill -s TERM $$;; esac; }` + "\n"
	programs := map[string]string{executor.CodexName: "codex", executor.CopilotName: "copilot", executor.GrokName: "grok",
		executor.KimiName: "kimi", executor.MuseName: "muse"}
	for name, boxed := range creditBoxes {
		for how, exits := range map[string]string{"stopped": "143\n", "refused": "1\n"} {
			prelude := stopped
			if how == "refused" {
				if programs[name] == "" {
					continue
				}
				prelude = programs[name] + "() { echo '" + programs[name] + "-cli 0.0.1'; }\n"
			}
			t.Run(name+"/"+how, func(t *testing.T) {
				t.Parallel()
				forEachShell(t, func(t *testing.T, sh boxShell) {
					runner, box := boxed(t)
					if err := runner.Install(t.Context(), box); err != nil {
						t.Fatal(err)
					}
					runsUnder(t, box, sh, prelude)
					p := executor.PathsFor(box)
					for file, text := range own(box.Home(), p) {
						plantFile(t, file, text)
					}
					req := handedASkill()
					req.System = "Work well."
					if linkedHomes[name].noSkills {
						req.Skills, req.SkillLoads = nil, sandbox.SkillWiring{}
					}
					handle, err := runner.Start(t.Context(), box, req)
					if err != nil {
						t.Fatalf("Start: %v", err)
					}
					awaitOver(t, runner, box, handle, time.Minute, "its script ends before its harness starts")
					if done := boxFile(t, box, p.Done()); done != exits {
						t.Errorf("%s as it began the script exited %q, want %q", how, done, exits)
					}
					for file, text := range own(box.Home(), p) {
						if got := boxFile(t, box, file); got != text {
							t.Errorf("the run ended with the home's own %s holding %q", file, got)
						}
					}
					if left := heldBeside(t, box.Home()); len(left) != 0 {
						t.Errorf("the run ended and left of its holds %q", left)
					}
				})
			})
		}
	}
}

// A MUSE CODE RUN WHOSE SETTINGS ARE BACK LEAVES THE NEXT RUN'S ALONE: its script
// puts them back as muse stops and once more at its end, by when another box that
// shares the directory may hold the file and have written its own run's there. The
// first script, ended by itself or stopped at that point, leaves that file and that
// hold as they stand, and the second gives the person's own back.
//
// Mutation: write the home's own back wherever a shared copy of it stands, and both
// rows go red.
func TestAMuseCodeRunWhoseSettingsAreBackLeavesTheNextRunsAlone(t *testing.T) {
	t.Parallel()
	const own = `{"own":1}`
	waits := func(file, forFile string) string {
		return `echo x > "$HOME/` + file + `"; while [ ! -e "$HOME/` + forFile + `" ]; do sleep 0.05; done`
	}
	for how, end := range map[string]struct{ last, exits string }{
		"ended by itself": {":", "0\n"}, "stopped": {"kill -s TERM $$", "143\n"},
	} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			forEachShell(t, func(t *testing.T, sh boxShell) {
				shared := t.TempDir()
				start := func(prelude, scenario string) (over func(), box sandbox.Sandbox, p executor.Paths) {
					runner, box := creditBoxes[executor.MuseName](t)
					if err := runner.Install(t.Context(), box); err != nil {
						t.Fatal(err)
					}
					runsUnder(t, box, sh, prelude)
					p = executor.PathsFor(box)
					plantFile(t, box.Home()+"/scenario.sh", scenario+"\n")
					if err := errors.Join(os.MkdirAll(filepath.Dir(p.MuseConfig()), 0o700), os.Symlink(shared, p.MuseConfig())); err != nil {
						t.Fatal(err)
					}
					handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "go", System: "Work well."})
					if err != nil {
						t.Fatalf("Start: %v", err)
					}
					return func() { awaitOver(t, runner, box, handle, time.Minute, "nothing holds it any more") }, box, p
				}
				settings := filepath.Join(shared, filepath.Base(executor.Paths{}.MuseSettings()))
				plantFile(t, settings, own)
				firstOver, first, p := start(`printf() { command printf "$@"; case "$*" in *'`+executor.RecordsReadMark+`'*) `+
					waits("back", "go")+"; "+end.last+";; esac; }\n", ":")
				boxFileAppears(t, first, first.Home()+"/back", "the first script to read its records")
				if got := boxFileIfAny(settings); got != own {
					t.Fatalf("muse has stopped and the home's own settings hold %q", got)
				}
				secondOver, second, _ := start("", waits("runs", "go"))
				boxFileAppears(t, second, second.Home()+"/runs", "the second run's muse")
				wrote, held := boxFileIfAny(settings), heldBeside(t, shared)
				if wrote == own || len(held) == 0 {
					t.Fatalf("the second run wrote %q under the holds %q, want its own settings, held", wrote, held)
				}
				plantFile(t, first.Home()+"/go", "")
				firstOver()
				if done := boxFile(t, first, p.Done()); done != end.exits {
					t.Errorf("the first script exited %q, want %q", done, end.exits)
				}
				if got, still := boxFileIfAny(settings), heldBeside(t, shared); got != wrote || !slices.Equal(still, held) {
					t.Errorf("the first script's end left the settings %q under the holds %q, want the second run's %q under %q", got, still, wrote, held)
				}
				plantFile(t, second.Home()+"/go", "")
				secondOver()
				if got, left := boxFileIfAny(settings), heldBeside(t, shared); got != own || len(left) != 0 {
					t.Errorf("both runs ended and left the settings %q under the holds %q, want the home's own under none", got, left)
				}
			})
		})
	}
}

// A STOP AFTER ITS HARNESS PUTS THE HOME BACK TOO, and exits as the signal says:
// Muse Code's settings go back as muse stops, its records read and its session
// packed after, so one stop comes while they are; the others while the home's own
// file, Kimi Code's servers or those settings, is put back, to the script and to the
// put-back's own shell, as it marks the write and before it asks the note helper for it,
// as a teardown's signal to the job does.
//
// Mutation: drop the traps once the harness is gone, and the file put back is the
// run's.
func TestAStopAfterItsHarnessPutsTheHomeBack(t *testing.T) {
	t.Parallel()
	const own = `{"mcpServers":{},"own":1}`
	putBack := func(file string) string {
		return `printf() { case ${k-} in */` + filepath.Base(file) + `.crewlet-shared) if [ /dev/stdin -ef "$k" ] && ( set -C; : > "$HOME/stopped" ) 2> /dev/null; ` +
			`then kill -s TERM $$; exit 1; fi;; esac; command printf "$@"; }`
	}
	for when, c := range map[string]struct {
		harness, stops string
		file           func(p executor.Paths) string
	}{
		"muse's records read": {executor.MuseName, `printf() { command printf "$@"; case "$*" in *'` + executor.RecordsReadMark +
			`'*) : > "$HOME/stopped"; kill -s TERM $$;; esac; }`, executor.Paths.MuseSettings},
		"muse's settings put back": {executor.MuseName, putBack(executor.Paths{}.MuseSettings()), executor.Paths.MuseSettings},
		"kimi's servers put back":  {executor.KimiName, putBack(executor.Paths{}.KimiMCPConfig()), executor.Paths.KimiMCPConfig},
	} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			forEachShell(t, func(t *testing.T, sh boxShell) {
				runner, box := creditBoxes[c.harness](t)
				if err := runner.Install(t.Context(), box); err != nil {
					t.Fatal(err)
				}
				runsUnder(t, box, sh, c.stops+"\n")
				p := executor.PathsFor(box)
				plantFile(t, c.file(p), own)
				handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "go", System: "Work well.",
					MCPServers: map[string]sandbox.MCPServer{"desk": {Transport: sandbox.TransportHTTP, URL: "http://127.0.0.1:1/mcp"}}})
				if err != nil {
					t.Fatalf("Start: %v", err)
				}
				awaitOver(t, runner, box, handle, time.Minute, "its script stops itself")
				if done := boxFile(t, box, p.Done()); done != "143\n" {
					t.Errorf("stopped after its harness the script exited %q, want 143", done)
				}
				if _, err := os.Stat(box.Home() + "/stopped"); err != nil {
					t.Fatalf("the script was not stopped there: %v", err)
				}
				if got := boxFile(t, box, c.file(p)); got != own {
					t.Errorf("the run ended with the home's own %s holding %q", filepath.Base(c.file(p)), got)
				}
			})
		})
	}
}

// A SIGNAL BEFORE A SCRIPT TRAPS IT TO END ITS HARNESS RUNS THE PUT-BACK ONCE
// and exits as the signal says, under every sh a box may have.
//
// Mutation: leave it to the EXIT trap, and dash and busybox put nothing back; or
// exit through that trap, and mksh exits 0.
func TestASignalBeforeAScriptsHarnessRunsItsPutBack(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		for signal, code := range map[string]int{"TERM": 143, "INT": 130, "HUP": 129} {
			run := startPieces(t, sh, "put() { echo put; }; trap put EXIT\n"+executor.PutOnSignal("put")+
				"kill -s "+signal+" $$\necho went-on\n").wait()
			if run.code != code || run.stdout != "put\n" {
				t.Errorf("on SIG%s the script exited %d and said %q, want %d and one put-back", signal, run.code, run.stdout, code)
			}
		}
	})
}
