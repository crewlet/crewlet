package executor_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// scriptHolder is a runner whose script holds a home instruction file: its box
// and the file it holds in a home that keeps none.
type scriptHolder struct {
	name string
	file string
	box  func(t *testing.T) (*executor.Runner, sandbox.Sandbox)
	// second says file is not the first its harness reads: one that leads
	// nowhere is passed over for the first.
	second bool
}

// claudeAt is a box whose Claude Code prints release and finishes at once.
func claudeAt(release string) func(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
	return func(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
		t.Helper()
		return standInBox(t, executor.NewClaudeCode(), map[string]string{
			"claude": "#!/bin/sh\ncase \"$1\" in --version) echo '" + release + " (Claude Code)';; esac\nexit 0\n"})
	}
}

var scriptHolders = []scriptHolder{
	{"claude-code", ".claude/CLAUDE.md", claudeAt("2.1.310"), false},
	{"kimi", ".kimi-code/AGENTS.md", func(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
		t.Helper()
		return standInBox(t, executor.NewKimi(), kimiStandIns)
	}, false},
	{"grok", ".grok/AGENTS.md", func(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
		t.Helper()
		return standInBox(t, executor.NewGrok(), map[string]string{"grok": grokStandIn})
	}, false},
	{"muse, its second candidate", ".config/muse/CLAUDE.md", func(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
		t.Helper()
		return standInBox(t, executor.NewMuse(), map[string]string{"muse": museLoadsStandIn})
	}, true},
	{"qwen-code, as its settings name it", ".qwen/CTX.md", func(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
		t.Helper()
		runner, box := qwenBox(t, `echo '{"type":"crewlet_qwen_end","stop_reason":"end_turn"}'
`)
		plant(t, box, map[string]string{".qwen/settings.json": `{"context":{"fileName":["CTX.md"]}}`})
		return runner, box
	}, false},
}

// unholdable is each way a home file is one no put-back could write: what
// makes the file at live so, work being the engine's directory, and why its
// refusal says so.
var unholdable = map[string]struct {
	stand func(t *testing.T, live, work string)
	why   string
}{
	"a link into the engine's directory": {why: ".crewlet", stand: func(t *testing.T, live, work string) {
		plantFile(t, work+"/notes.md", "the engine's")
		linkAt(t, work+"/notes.md", live)
	}},
	"links that never end": {why: "more links than", stand: func(t *testing.T, live, _ string) {
		linkAt(t, live, live)
	}},
	"a directory": {why: "no regular file", stand: func(t *testing.T, live, _ string) {
		plantFile(t, live+"/kept", "")
	}},
	"a read-only file": {why: "read-only", stand: func(t *testing.T, live, _ string) {
		target := filepath.Join(t.TempDir(), "dotfiles.md")
		plantFile(t, target, "the person's")
		if err := os.Chmod(target, 0o444); err != nil {
			t.Fatal(err)
		}
		linkAt(t, target, live)
	}},
	"a directory closed to writes": {why: "make the directory writable", stand: func(t *testing.T, live, _ string) {
		target := filepath.Join(t.TempDir(), "closed", "dotfiles.md")
		plantFile(t, target, "the person's")
		if err := os.Chmod(filepath.Dir(target), 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Dir(target), 0o700) })
		linkAt(t, target, live)
	}},
}

// linkAt makes at a link to target, its directory with it.
func linkAt(t *testing.T, target, at string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, at); err != nil {
		t.Fatal(err)
	}
}

// A HOME INSTRUCTION FILE THAT COULD NOT BE PUT BACK FAILS THE LAUNCH THAT WOULD
// HOLD IT, naming the file and why, before its script holds it: held, its
// put-back would fail every later launch's clear in the home. Nothing of the
// person's changes and nothing is held, so another harness's next launch in
// that home runs.
//
// Mutation: start a run without the check, or ask it of a harness's first
// candidate alone, and a case goes red.
func TestAHomeInstructionFileThatCannotGoBackFailsItsLaunchAlone(t *testing.T) {
	t.Parallel()
	for _, r := range scriptHolders {
		for kind, c := range unholdable {
			if kind == "links that never end" && r.second {
				continue // PASSED OVER, as no harness reads one
			}
			if kind == "a directory closed to writes" && os.Geteuid() == 0 {
				continue // NO DIRECTORY IS CLOSED TO ROOT
			}
			t.Run(r.name+", "+kind, func(t *testing.T) {
				t.Parallel()
				runner, box := r.box(t)
				live := filepath.Join(box.Home(), r.file)
				c.stand(t, live, executor.PathsFor(box).WorkDir())
				before, err := os.Lstat(live)
				if err != nil {
					t.Fatal(err)
				}
				_, err = runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "work"})
				if err == nil || !strings.Contains(err.Error(), live) || !strings.Contains(err.Error(), c.why) {
					t.Fatalf("the launch answered %v, want it refused for %s, saying %q", err, live, c.why)
				}
				if after, err := os.Lstat(live); err != nil || !os.SameFile(before, after) {
					t.Errorf("after the refused launch %s is not as the person keeps it (%v)", r.file, err)
				}
				// ANOTHER HARNESS IN THE SAME HOME, whose clear puts back whatever
				// any harness held.
				standIn := executor.PathsFor(box).BinDir()
				next := executor.NewPi()
				writeBoxStandIn(t, box, standIn+"/pi", piLoadsStandIn)
				if err := launched(t, next, box); err != nil {
					t.Errorf("another harness's next launch in the home: %v", err)
				}
			})
		}
	}
}

// A CLAUDE CODE TOO OLD TO BE HANDED ITS CHECKOUTS HOLDS NO HOME FILE, so a
// CLAUDE.md no put-back could write is no reason to refuse its run.
//
// Mutation: refuse whatever the box's release, and this goes red.
func TestARunWhoseReleaseHoldsNoHomeFileIsNotRefusedForOne(t *testing.T) {
	t.Parallel()
	runner, box := claudeAt("2.1.309")(t)
	live := filepath.Join(box.Home(), ".claude/CLAUDE.md")
	unholdable["a read-only file"].stand(t, live, "")
	if err := launched(t, runner, box); err != nil {
		t.Fatalf("the launch: %v", err)
	}
	if got := hostFile(t, live); got != "the person's" {
		t.Errorf("after the run the home's CLAUDE.md holds %q, want the person's own", got)
	}
}
