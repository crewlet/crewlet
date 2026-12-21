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

// cutOnce is a stand-in's line that, where `$HOME/.cut` stands, removes it
// and kills the run's script as the harness starts: a run killed before its
// script put anything back. A release or settings query, the engine's, passes.
const cutOnce = `case " $* " in *" --version "* | *" config "*) ;; *) if [ -e "$HOME/.cut" ]; then ` +
	`rm -f "$HOME/.cut"; kill -KILL "$PPID"; exit 1; fi ;; esac
`

// cutting is script with [cutOnce] after its first line.
func cutting(script string) string {
	first, rest, _ := strings.Cut(script, "\n")
	return first + "\n" + cutOnce + rest
}

// linkedEntry is one of #2891's home entries kept as a link: entry, under
// the home, links to a copy outside it holding file (relative to the entry,
// "" where the entry is the file) with own in it.
type linkedEntry struct {
	entry, file, own string
}

// EVERY HOME ENTRY KEPT AS A LINK LAUNCHES AND CLEARS, ITS LINK AND TARGET
// KEPT: for each runner that holds or writes a home file, each entry of
// #2891's table linked to a dotfiles checkout outside the home, a launch, a
// launch killed as its harness starts, and the next launch of another
// harness all start, the link stays to its target, and the target holds the
// person's own once the last run ends.
//
// Mutations, each red: reach one runner's home file around its HomeFiles;
// hold a refused link; leave a runner's put-back out of the clear.
func TestEveryLinkedHomeEntryLaunchesAndClears(t *testing.T) {
	t.Parallel()
	kimi := map[string]string{"kimi": kimiStandIns["kimi"], "node": cutting(kimiStandIns["node"])}
	grok := map[string]string{"grok": cutting(grokStandIn)}
	muse := map[string]string{"muse": "#!/bin/sh\n" + cutOnce +
		"case \"$1\" in --version) echo 'Muse Code 1.4.25 (1.4.25-R9361.1)';; esac\n"}
	copilot := map[string]string{"copilot": cutting(copilotLoadsStandIn)}
	for _, c := range []struct {
		name       string
		runner     func() *executor.Runner
		standIns   map[string]string
		linked     linkedEntry
		next       func() *executor.Runner
		nextStands map[string]string
	}{
		{"kimi mcp.json", executor.NewKimi, kimi,
			linkedEntry{".kimi-code/mcp.json", "", `{"mcpServers":{"home":{"command":"h"}}}`}, executor.NewGrok, grok},
		{"kimi home", executor.NewKimi, kimi,
			linkedEntry{".kimi-code", "mcp.json", `{"mcpServers":{"home":{"command":"h"}}}`}, executor.NewGrok, grok},
		{"grok config.toml", executor.NewGrok, grok,
			linkedEntry{".grok/config.toml", "", "model = \"grok-4.6\"\n"}, executor.NewKimi, kimi},
		{"grok home", executor.NewGrok, grok,
			linkedEntry{".grok", "config.toml", "model = \"grok-4.6\"\n"}, executor.NewKimi, kimi},
		{"muse settings.json", executor.NewMuse, muse,
			linkedEntry{".config/muse/settings.json", "", `{"schema_version":1}`}, executor.NewKimi, kimi},
		{"muse config", executor.NewMuse, muse,
			linkedEntry{".config", "muse/settings.json", `{"schema_version":1}`}, executor.NewKimi, kimi},
		{"copilot home", executor.NewCopilot, copilot,
			linkedEntry{".copilot", "settings.json", `{"theme":"dark"}`}, executor.NewKimi, kimi},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runner, box := standInBox(t, c.runner(), c.standIns)
			target := filepath.Join(t.TempDir(), "dotfiles", filepath.Base(c.linked.entry))
			file := filepath.Join(target, c.linked.file)
			plantFile(t, file, c.linked.own)
			at := filepath.Join(box.Home(), c.linked.entry)
			if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, at); err != nil {
				t.Fatal(err)
			}
			kept := func(t *testing.T, step string) {
				t.Helper()
				if got, err := os.Readlink(at); err != nil || got != target {
					t.Errorf("after %s the entry leads to %q (%v), want its link to %s kept", step, got, err, target)
				}
			}
			if err := launched(t, runner, box); err != nil {
				t.Fatalf("the first launch: %v", err)
			}
			kept(t, "the first launch")
			if got := hostFile(t, file); got != c.linked.own {
				t.Errorf("after the first run the target holds %q, want the person's own %q", got, c.linked.own)
			}
			plantFile(t, box.Home()+"/.cut", "")
			if err := launched(t, runner, box); err != nil {
				t.Fatalf("the killed launch: %v", err)
			}
			if _, err := os.Stat(box.Home() + "/.cut"); !os.IsNotExist(err) {
				t.Fatal("the stand-in never cut the run, so this case shows nothing")
			}
			kept(t, "the killed launch")
			next := c.next()
			if err := next.Install(t.Context(), box); err != nil {
				t.Fatalf("Install: %v", err)
			}
			for name, script := range c.nextStands {
				writeBoxStandIn(t, box, executor.PathsFor(box).BinDir()+"/"+name, script)
			}
			handle, err := next.Start(t.Context(), box, sandbox.RunRequest{Brief: "work"})
			if err != nil {
				t.Fatalf("the next launch, of another harness: %v", err)
			}
			awaitOver(t, next, box, handle, time.Minute, "the stand-in exits at once, so the run is stuck")
			kept(t, "the next launch")
			if got := hostFile(t, file); got != c.linked.own {
				t.Errorf("after the next launch the target holds %q, want the person's own %q", got, c.linked.own)
			}
		})
	}
}
