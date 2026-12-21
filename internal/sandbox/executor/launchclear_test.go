package executor_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// kimiStandIns is a Kimi Code run whose harness answers its release and
// exits at once, and grokStandIn a Grok Build one alike: a launch that starts.
var (
	kimiStandIns = map[string]string{
		"kimi": "#!/bin/sh\ncase \"$1\" in --version) echo 2.7.2; exit 0;; esac\nexit 1\n",
		"node": "#!/bin/sh\nexit 0\n",
	}
	grokStandIn = "#!/bin/sh\ncase \"$1\" in --version) echo 'grok 2.0.15 (f5c6f2a85b5a, public 1.0.106) " +
		"[unified]'; exit 0;; inspect) exit 1;; esac\nexit 0\n"
)

// launched starts runner's run in box and waits it out: the launch's error,
// nil once the run ended.
func launched(t *testing.T, runner *executor.Runner, box sandbox.Sandbox) error {
	t.Helper()
	handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "work"})
	if err != nil {
		return err
	}
	awaitOver(t, runner, box, handle, time.Minute, "the stand-in exits at once, so the run is stuck")
	return nil
}

// recordsLeft is what stands in the home writes' records directory.
func recordsLeft(t *testing.T, box sandbox.Sandbox) []string {
	t.Helper()
	entries, err := os.ReadDir(executor.PathsFor(box).WorkDir() + "/home-staged")
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// A HOME WRITE KILLED BETWEEN ITS STAGE AND ITS RENAME LEAVES THE PERSON'S
// FILE WHOLE, AND THE NEXT LAUNCH, OF ANY HARNESS, REMOVES ITS STAGE AND ITS
// RECORD before it writes the home: the clear before a launch is the one
// clear of staged writes ([executor.Runner.Start]).
//
// Mutation: leave the staged clear out of the launch's clear, and this goes
// red.
func TestAKilledHomeWriteLeavesNoStrayPastTheNextLaunch(t *testing.T) {
	t.Parallel()
	runner, box := standInBox(t, executor.NewKimi(), kimiStandIns)
	file := filepath.Join(box.Home(), "dotfiles", "notes.md")
	plantFile(t, file, "the person's own\n")
	if err := os.Symlink(file, filepath.Join(box.Home(), ".notes.md")); err != nil {
		t.Fatal(err)
	}
	stage := sandboxtest.KilledHomeWrite(t, box, box.Home()+"/.notes.md", "half a run's")
	if !filepath.IsAbs(stage) {
		stage = filepath.Join(box.Home(), stage)
	}
	if _, err := os.Stat(stage); err != nil || len(recordsLeft(t, box)) == 0 {
		t.Fatalf("the killed write left no stage (%v) or no record (%v), so this case shows nothing", err,
			recordsLeft(t, box))
	}
	if got := hostFile(t, file); got != "the person's own\n" {
		t.Fatalf("the killed write left the person's file as %q, want it whole", got)
	}
	if err := launched(t, runner, box); err != nil {
		t.Fatalf("the next launch: %v", err)
	}
	if _, err := os.Lstat(stage); !os.IsNotExist(err) {
		t.Errorf("the killed write's stage %s outlived the next launch (%v)", stage, err)
	}
	if left := recordsLeft(t, box); len(left) != 0 {
		t.Errorf("the killed write's records %v outlived the next launch", left)
	}
	if got := hostFile(t, file); got != "the person's own\n" {
		t.Errorf("the next launch left the person's file as %q, want it whole", got)
	}
}

// A CLEAR OF STAGED WRITES THE HOME REFUSES NEVER FAILS A LAUNCH: a run may
// leave a link out of the work directory where the records lie, or a pipe
// among them; each launch says so and starts, the next one too, rather than
// refuse every later turn in the box.
//
// Mutation: fail the launch on a refused clear, or read a record that is no
// regular file, and a case goes red.
func TestARefusedClearOfStagedWritesNeverFailsALaunch(t *testing.T) {
	t.Parallel()
	for name, plant := range map[string]func(t *testing.T, records string){
		"records linked out": func(t *testing.T, records string) {
			out := t.TempDir()
			plantFile(t, filepath.Join(out, "kept"), "elsewhere\n")
			if err := os.Symlink(out, records); err != nil {
				t.Fatal(err)
			}
		},
		"a pipe for a record": func(t *testing.T, records string) {
			if err := os.MkdirAll(records, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(filepath.Join(records, "pipe"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box := standInBox(t, executor.NewKimi(), kimiStandIns)
			plant(t, executor.PathsFor(box).WorkDir()+"/home-staged")
			for i := range 2 {
				if err := launched(t, runner, box); err != nil {
					t.Fatalf("launch %d: %v", i+1, err)
				}
			}
		})
	}
}

// A HOME FILE A LAUNCH COULD NEVER PUT BACK FAILS THAT LAUNCH BY NAME WITH
// NOTHING HELD, AND THE NEXT LAUNCH OF ANOTHER HARNESS STARTS: Kimi Code's
// mcp.json linked into the engine's own directory, or to a read-only file, is
// refused before its hold ([sandbox.HomeFiles.Writable]), its link and target
// kept as they were.
//
// Mutation: hold before the check, and the held copy stays to fail the clear.
func TestAHomeFileALaunchCouldNotPutBackFailsItWithNothingHeld(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		target  func(box sandbox.Sandbox) string
		refusal sandbox.PathRefusal
	}{
		"into the engine's directory": {func(box sandbox.Sandbox) string {
			return executor.PathsFor(box).WorkDir() + "/mine.json"
		}, sandbox.PathEngineDir},
		"to a read-only file": {func(box sandbox.Sandbox) string {
			return box.Home() + "/dotfiles/kimi/mcp.json"
		}, sandbox.PathDenied},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box := standInBox(t, executor.NewKimi(), kimiStandIns)
			p := executor.PathsFor(box)
			const own = `{"mcpServers":{"home":{"command":"h"}}}`
			target := c.target(box)
			plantFile(t, target, own)
			if c.refusal == sandbox.PathDenied {
				if err := os.Chmod(target, 0o444); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.MkdirAll(filepath.Dir(p.KimiMCPConfig()), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, p.KimiMCPConfig()); err != nil {
				t.Fatal(err)
			}
			err := launched(t, runner, box)
			var refused *sandbox.PathRefusedError
			if !errors.As(err, &refused) || refused.Refusal != c.refusal ||
				!strings.Contains(err.Error(), p.KimiMCPConfig()) {
				t.Fatalf("the launch answered %v, want refused as %s naming %s", err, c.refusal, p.KimiMCPConfig())
			}
			if left, _ := filepath.Glob(p.KimiHomeMCPConfig() + "*"); len(left) != 0 {
				t.Errorf("the refused launch held %v", left)
			}
			grok := executor.NewGrok()
			if err := grok.Install(t.Context(), box); err != nil {
				t.Fatalf("Install: %v", err)
			}
			writeBoxStandIn(t, box, p.BinDir()+"/grok", grokStandIn)
			if err := launched(t, grok, box); err != nil {
				t.Fatalf("the next launch, of Grok Build: %v", err)
			}
			if at, err := os.Readlink(p.KimiMCPConfig()); err != nil || at != target {
				t.Errorf("the link is %q (%v), want it kept to %s", at, err, target)
			}
			if got := hostFile(t, target); got != own {
				t.Errorf("the link's target holds %q, want the person's own", got)
			}
		})
	}
}

// hostFile is the file at path as the host reads it, "" where there is none.
func hostFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path) //nolint:gosec // the case's own box
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(raw)
}
