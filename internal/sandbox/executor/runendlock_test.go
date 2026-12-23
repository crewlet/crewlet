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

// A RUN THAT ENDS BEFORE ITS HARNESS STARTS PUTS BACK WHAT ITS START WROTE in the
// home, stopped, exiting as the signal says, or refused for its harness's
// release: the script holds nothing yet, but Codex's, Copilot's, Grok Build's
// and Muse Code's settings were written before it began (Kimi Code's servers
// too, which wait for the next run's clear). It is stopped as it has published
// itself, and its release answered, by functions: a busybox that prefers its
// applets passes over a stand-in on PATH.
//
// Mutation: set the traps of any of the four only where its harness starts.
func TestARunThatEndsBeforeItsHarnessStartsPutsTheHomeBack(t *testing.T) {
	t.Parallel()
	own := func(home string, p executor.Paths) map[string]string {
		return map[string]string{p.CopilotSettings(): `{"model":"own"}`, p.CopilotInstructions(): "OWN\n",
			p.MuseSettings(): `{"own":1}`, p.CodexLiveConfig(): "model = \"own\"\n", p.GrokConfig(): "own = 1\n",
			home + "/.claude/CLAUDE.md": "OWN\n", home + "/.qwen/QWEN.md": "OWN\n"}
	}
	stopped := `mv() { command mv "$@" || return; case "$3" in */job-script) kill -s TERM $$;; esac; }` + "\n"
	programs := map[string]string{executor.CodexName: "codex", executor.CopilotName: "copilot", executor.GrokName: "grok",
		executor.MuseName: "muse"}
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
					handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "go", System: "Work well."})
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

// A STOP AFTER ITS HARNESS PUTS A MUSE CODE HOME BACK TOO: its settings go back
// last, once its records are read and its session packed, so a stop while they
// are, or while the settings themselves are put back, still runs the put-back
// whole, and exits as the signal says. The second stops the script and the
// put-back's own shell, as a teardown's signal to the job does.
//
// Mutation: drop the traps once the harness is gone, and dash and busybox leave
// the run's settings from the first, every shell from the second.
func TestAStopAfterMuseCodePutsItsHomeBack(t *testing.T) {
	t.Parallel()
	held := filepath.Base(executor.Paths{}.MuseHeldSettings())
	for when, stops := range map[string]string{
		"its records read": `printf() { command printf "$@"; case "$*" in *'` + executor.RecordsReadMark + `'*) : > "$HOME/stopped"; kill -s TERM $$;; esac; }`,
		"its settings put back": `cat() { case "$1" in */` + held + `) if ( set -C; : > "$HOME/stopped" ) 2> /dev/null; then kill -s TERM $$; exit 1; fi;; esac; ` +
			`command cat "$@"; }`,
	} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			forEachShell(t, func(t *testing.T, sh boxShell) {
				runner, box := creditBoxes[executor.MuseName](t)
				if err := runner.Install(t.Context(), box); err != nil {
					t.Fatal(err)
				}
				runsUnder(t, box, sh, stops+"\n")
				p := executor.PathsFor(box)
				const own = `{"own":1}`
				plantFile(t, p.MuseSettings(), own)
				handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "go", System: "Work well."})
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
				if got := boxFile(t, box, p.MuseSettings()); got != own {
					t.Errorf("the run ended with the home's own settings holding %q", got)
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
