package executor_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// homeInstructions is, for every registered runner, the home instruction file
// its script holds, "" for one that holds none: where the harness reads one of
// several, one that is not its first choice.
var homeInstructions = map[string]string{
	executor.ClaudeCodeName:     ".claude/CLAUDE.md",
	executor.CodexName:          ".codex/AGENTS.md",
	executor.CopilotName:        ".copilot/copilot-instructions.md",
	executor.GrokName:           ".grok/AGENTS.md",
	executor.KimiName:           ".kimi-code/AGENTS.md",
	executor.MuseName:           ".config/muse/CLAUDE.md",
	executor.PiName:             ".pi/agent/CLAUDE.md",
	executor.QwenCodeName:       ".qwen/QWEN.md",
	executor.AntigravityCLIName: "",
	executor.HermesName:         "",
	executor.OpenCodeName:       "",
}

// everyInstructionHolder runs row for each runner whose script holds a home
// instruction file.
func everyInstructionHolder(t *testing.T, row func(t *testing.T, name, file string)) {
	t.Helper()
	for name := range creditBoxes {
		file, listed := homeInstructions[name]
		if !listed {
			t.Errorf("homeInstructions does not say which home instruction file %s holds", name)
		}
		if file != "" {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				row(t, name, file)
			})
		}
	}
}

// persons is the person's own text of a closed home file.
const persons = "THE PERSON'S OWN\n"

// closedHome is a box of name's harness whose home links file to a dotfiles
// file of the person's, with the modes given it and its directory.
type closedHome struct {
	name         string
	runner       *executor.Runner
	box          sandbox.Sandbox
	live, target string
}

func newClosedHome(t *testing.T, name, file string, mode, dirMode os.FileMode) closedHome {
	t.Helper()
	runner, box := creditBoxes[name](t)
	h := closedHome{name: name, runner: runner, box: box, live: filepath.Join(box.Home(), file),
		target: filepath.Join(t.TempDir(), "store", "dotfiles.md")}
	plantFile(t, h.target, persons)
	h.chmod(t, mode, dirMode)
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(h.target), 0o700) })
	linkAt(t, h.target, h.live)
	return h
}

func (h closedHome) chmod(t *testing.T, mode, dirMode os.FileMode) {
	t.Helper()
	for at, m := range map[string]os.FileMode{h.target: mode, filepath.Dir(h.target): dirMode} {
		if err := os.Chmod(at, m); err != nil {
			t.Fatal(err)
		}
	}
}

// run launches the harness once, does run over its home file as it works, and
// answers what the file held as the harness started ("" where it never did),
// the run's exit code and its error stream. The launch itself is never refused.
func (h closedHome) run(t *testing.T, does string) (saw, exit, said string) {
	t.Helper()
	at := filepath.Join(h.box.Home(), ".saw")
	if err := os.Remove(at); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	plant(t, h.box, map[string]string{"scenario.sh": `live="` + h.live + `"; target="` + h.target + `"` + "\n" +
		`cat "$live" > "$HOME/.saw"` + "\n" + does + "\n"})
	if err := launched(t, h.runner, h.box); err != nil {
		t.Fatalf("the launch was refused: %v", err)
	}
	p := executor.PathsFor(h.box)
	if saw := hostFile(t, at); strings.Contains(saw, startsOwn) {
		t.Errorf("the home's file brought the harness the instructions of the checkout it starts in: %q", saw)
	}
	return hostFile(t, at), strings.TrimSpace(hostFile(t, p.ExitCode())), hostFile(t, p.Err())
}

// holds checks the person's file against want and mode, and its link.
func (h closedHome) holds(t *testing.T, when, want string, mode os.FileMode) {
	t.Helper()
	fi, err := os.Stat(h.target)
	if err != nil {
		t.Fatal(err)
	}
	if got := hostFile(t, h.target); got != want || fi.Mode().Perm() != mode {
		t.Errorf("%s the person's file holds %q at mode %v, want %q at %v", when, got, fi.Mode().Perm(), want, mode)
	}
	if to, err := os.Readlink(h.live); err != nil || to != h.target {
		t.Errorf("%s the home's file leads to %q (%v), want its link kept", when, to, err)
	}
}

// checkedOut is a finished clone directly below the directory h's harness starts
// in, its instructions under every name a harness reads them by.
func (h closedHome) checkedOut(t *testing.T) {
	t.Helper()
	at := "workspace/repo"
	if h.name == executor.GrokName { // which starts in the box home
		at = "repo"
	}
	plant(t, h.box, piCheckout(at, map[string]string{"AGENTS.md": "THE REPOSITORY'S\n",
		"CLAUDE.md": "THE REPOSITORY'S\n", "QWEN.md": "THE REPOSITORY'S\n"}))
	if h.name == executor.CopilotName {
		// THE CHECKOUT COPILOT STARTS IN, by its name the first, whose
		// instructions it reads itself.
		plant(t, h.box, piCheckout("workspace/first", map[string]string{"AGENTS.md": startsOwn, "CLAUDE.md": startsOwn}))
	}
}

// startsOwn is the instructions of the checkout a harness starts in, which the
// home's file never brings it too.
const startsOwn = "THE START'S OWN\n"

// handed reports whether saw holds the checkout's instructions: their words, or
// for Claude Code, which imports them, their path.
func (h closedHome) handed(saw string) bool {
	if h.name == executor.ClaudeCodeName {
		return strings.Contains(saw, "/workspace/repo/CLAUDE.md")
	}
	return strings.Contains(saw, "THE REPOSITORY'S")
}

// addsAlways reports whether every run of name has instructions to add to the
// home's file: Copilot's own share it.
func addsAlways(name string) bool { return name == executor.CopilotName }

// closedWhy is what a run with instructions to add to a read-only file says.
const closedWhy = "it is read-only: make it writable"

// A HOME INSTRUCTION FILE CLOSED TO WRITES FAILS NO LAUNCH IT NEED NOT, for
// every harness whose script holds one: a run with nothing to add to it runs,
// again and again, and leaves it as it was; one with instructions to add (its
// checkout's, or Copilot's own) runs where the file can be written, and else
// fails before its harness starts, naming the file and the way out, leaving
// nothing that fails the next.
//
// Mutations, each red: write a file back that is as it was held; judge it by
// its bytes alone; leave out the check before the sections are written.
func TestAHomeInstructionFileClosedToWritesFailsNoLaunchItNeedNot(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Fatal("run the suite as a user of its own: nothing is closed to root")
	}
	everyInstructionHolder(t, func(t *testing.T, name, file string) {
		for what, c := range map[string]struct {
			mode, dir os.FileMode
			checkout  bool
			does      string
		}{
			"read-only":                                   {mode: 0o444, dir: 0o700},
			"read-only, opened by the run":                {mode: 0o444, dir: 0o700, does: `chmod u+w "$target"`},
			"read-only, a checkout to add":                {mode: 0o444, dir: 0o700, checkout: true},
			"read-only in a closed directory":             {mode: 0o444, dir: 0o500},
			"read-only in a closed directory, a checkout": {mode: 0o444, dir: 0o500, checkout: true},
			"writable in a closed directory, a checkout":  {mode: 0o640, dir: 0o500, checkout: true},
			"writable, closed by the run":                 {mode: 0o640, dir: 0o700, does: `chmod a-w "$target"`},
		} {
			if addsAlways(name) && c.mode&0o200 != 0 && c.does != "" {
				continue // the file changed before it was closed: the next test's
			}
			why := "" // why the run fails before its harness, "" where it runs
			if (c.checkout || addsAlways(name)) && c.mode&0o200 == 0 {
				why = closedWhy
			}
			t.Run(what, func(t *testing.T) {
				t.Parallel()
				h := newClosedHome(t, name, file, c.mode, c.dir)
				if c.checkout {
					h.checkedOut(t)
				}
				for _, launch := range []string{"after launch 1", "after launch 2", "after launch 3"} {
					saw, exit, said := h.run(t, c.does)
					if ran := saw != ""; ran != (why == "") {
						t.Fatalf("%s the harness had started: %v, want %v (exit %s): %s", launch, ran, !ran, exit, said)
					}
					if why != "" && (exit == "0" || !strings.Contains(said, h.live) || !strings.Contains(said, why)) {
						t.Errorf("%s the run had exited %s saying %q, want it failed for %s, saying %q", launch, exit, said, h.live, why)
					}
					if why == "" && h.handed(saw) != c.checkout {
						t.Errorf("%s the harness had started on %q, want the checkout's instructions in it: %v", launch, saw, c.checkout)
					}
					if strings.Contains(said, "not put back") {
						t.Errorf("%s the run had said %q, want nothing to put back", launch, said)
					}
					h.holds(t, launch, persons, c.mode)
				}
				if beside, err := os.ReadDir(filepath.Dir(h.target)); err != nil || len(beside) != 1 {
					t.Errorf("after the runs %v stands beside the person's file (%v), want it alone", beside, err)
				}
			})
		}
	})
}

// A CLOSED HOME FILE THE RUN CHANGED ALL THE SAME IS SAID, FAILS NOTHING, AND IS
// NEVER TAKEN FOR THE PERSON'S OWN, for every harness whose script holds one:
// the run's words name the file and the person's own stays held, the next launch
// runs (Copilot's, with its own instructions to add, fails naming the file), and
// once the person opens the file as told the one after starts its harness on
// their own text and gives it back, the file left open.
//
// Mutations, each red: fail the put-back; drop what is held with the words;
// close the file again as the person's own goes back.
func TestAClosedHomeFileTheRunChangedIsNeverTakenForThePersons(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Fatal("run the suite as a user of its own: nothing is closed to root")
	}
	const runs = "THE RUN'S\n"
	changes := `chmod u+w "$target"; printf "` + strings.TrimSuffix(runs, "\n") + `\n" > "$target"; chmod 444 "$target"`
	everyInstructionHolder(t, func(t *testing.T, name, file string) {
		for where, dir := range map[string]os.FileMode{"its directory open": 0o700, "its directory closed": 0o500} {
			t.Run(where, func(t *testing.T) {
				t.Parallel()
				mode := os.FileMode(0o444)
				if addsAlways(name) {
					mode = 0o644 // or no run of it starts, to change the file
				}
				h := newClosedHome(t, name, file, mode, dir)
				_, exit, said := h.run(t, changes)
				if exit != "0" || !strings.Contains(said, h.live+" was not put back") || !strings.Contains(said, "chmod u+w") {
					t.Errorf("the run that changed the file exited %s saying %q, want it said as not put back, and what to do", exit, said)
				}
				h.holds(t, "after the run that changed it", runs, 0o444)
				saw, exit, said := h.run(t, "")
				if addsAlways(name) {
					if saw != "" || exit == "0" || !strings.Contains(said, closedWhy) {
						t.Errorf("the next run exited %s, its harness started on %q, want it failed for the closed file: %s", exit, saw, said)
					}
				} else if saw != runs || exit != "0" {
					t.Errorf("the next run exited %s, its harness started on %q, want it run on the file as it stands: %s", exit, saw, said)
				}
				h.chmod(t, 0o644, dir)
				h.checkedOut(t)
				saw, exit, said = h.run(t, "")
				if exit != "0" || !strings.Contains(saw, persons) || strings.Contains(saw, runs) || !h.handed(saw) {
					t.Errorf("with the file opened the run exited %s, its harness started on %q, want the person's own and the "+
						"checkout's, never the last run's: %s", exit, saw, said)
				}
				h.holds(t, "after the run with it opened", persons, 0o644)
			})
		}
	})
}

// WHAT IS STILL HELD OF ONE HOME FILE NEVER GOES INTO ANOTHER: where a harness
// reads the first of several files and a closed one a run changed is still
// held, a file of an earlier name the person adds meanwhile is theirs, and the
// held copy goes back into the one it was taken from.
//
// Mutation: choose the file to hold afresh while one is held, and a case goes
// red.
func TestACopyStillHeldGoesBackIntoItsOwnFile(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Fatal("run the suite as a user of its own: nothing is closed to root")
	}
	for _, name := range []string{executor.MuseName, executor.PiName} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newClosedHome(t, name, homeInstructions[name], 0o444, 0o700)
			h.run(t, `chmod u+w "$target"; echo changed > "$target"; chmod 444 "$target"`)
			h.holds(t, "after the run that changed it", "changed\n", 0o444)
			const added = "ADDED SINCE\n"
			first := filepath.Join(filepath.Dir(h.live), "AGENTS.md")
			plantFile(t, first, added)
			h.run(t, "")
			h.chmod(t, 0o644, 0o700)
			h.run(t, "")
			h.holds(t, "once it was opened", persons, 0o644)
			if got := hostFile(t, first); got != added {
				t.Errorf("the file added since holds %q, want the person's %q", got, added)
			}
		})
	}
}
