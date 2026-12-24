package executor

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A REUSED BOX KEEPS NO HARNESS'S ARTIFACTS, whichever runner clears it: the
// clear removes every registered harness's files one by one (Codex's
// configuration, socket and routes among them) and every harness's
// directories whole (Claude Code's skills plugin, OpenCode's values and
// plugins, Codex's answers), each from the interface that names it, and never
// Codex's skill root, which the home's own skills share. Before any of it, it
// opens the work directory, then ends a Stop hook and a turn's beat the run's
// script left running ([holdStops]).
//
// Mutation: skip artifactDirHolder in ClearArtifacts, or skip artifactHolder,
// or open the work directory or end the holds after a harness's mend, or name
// Codex's skill root among its directories, and a case goes red.
func TestAReusedBoxKeepsNoHarnesssFilesOrDirectories(t *testing.T) {
	t.Parallel()
	box := sandbox.NewFakeSandbox("box-1")
	p := PathsFor(box)
	if _, err := NewCodex().ClearArtifacts(t.Context(), box); err != nil {
		t.Fatalf("ClearArtifacts: %v", err)
	}
	execs := box.Execs()
	if len(execs) == 0 {
		t.Fatal("the clear ran nothing in the box")
	}
	first, clear := execs[0].Command, ClearOf(t, box)
	opens, rest, _ := strings.Cut(first, "\n")
	if !strings.Contains(opens, "chmod u+rwx -- "+shellword.Quote(p.WorkDir())) || rest != holdStops(p)+heldRefreshStop(p) {
		t.Errorf("the clear does not first open the work directory, then end a Stop hook, a turn's beat and a holds' "+
			"refresher left running:\n%s", first)
	}
	cleared, ok := ClearedPaths(clear)
	if !ok {
		t.Fatalf("the clear is not one removal of every artefact before the rest:\n%s", clear)
	}
	removes := func(path string) bool { return slices.Contains(cleared, shellword.Quote(path)) }
	for _, path := range (Codex{}).artifactFiles(p) {
		if !removes(path) {
			t.Errorf("the clear leaves Codex's %s:\n%s", path, clear)
		}
	}
	for _, path := range slices.Concat((ClaudeCode{}).artifactDirs(p), (OpenCode{}).artifactDirs(p),
		(Codex{}).artifactDirs(p)) {

		if !removes(path) {
			t.Errorf("the clear leaves the directory %s:\n%s", path, clear)
		}
	}
	if removes(p.CodexSkills()) {
		t.Error("the clear removes Codex's skill root, which the home's own skills share")
	}
}

// KIMI CODE'S, COPILOT'S, MUSE CODE'S, QWEN CODE'S AND HERMES'S ARTIFACTS ARE
// CLEARED, each split as the contract names them: their files one by one
// (Kimi's driver and settings, Copilot's instructions and tool environment,
// Muse's note helper and take configs, Qwen's settings and helper, Hermes's
// overlay and records) and their directories whole (Kimi's profile directory,
// Copilot's extension, Muse's MCP servers and plugin, Qwen's skills, Hermes's
// staging), whichever runner clears the box.
// Named through the old (files, dirs) method, none satisfied the contract and
// the clear left their files behind.
//
// Mutation: drop any of their artifactFiles or artifactDirs, and its row goes
// red. A directory among its files is TestARunnersArtifactFilesAndDirectoriesAreDisjoint.
func TestAReusedBoxKeepsNoneOfASplitRunnersArtifacts(t *testing.T) {
	t.Parallel()
	box := sandbox.NewFakeSandbox("box-1")
	p := PathsFor(box)
	if _, err := NewClaudeCode().ClearArtifacts(t.Context(), box); err != nil {
		t.Fatalf("ClearArtifacts: %v", err)
	}
	clear := ClearOf(t, box)
	cleared, _ := ClearedPaths(clear)
	// A DIRECTORY AMONG THE HOME'S OWN goes by a removal of its own, once it is known
	// to lie in the box's home ([clearHomeDirs]).
	removes := func(path string) bool {
		return slices.Contains(cleared, shellword.Quote(path)) || strings.Contains(clear, "; then ("+clearLaunchFiles(p.WorkDir(), path)+"); fi")
	}
	for _, c := range []struct {
		name  string
		files []string
		dirs  []string
	}{
		{"kimi-code", (Kimi{}).artifactFiles(p), (Kimi{}).homeArtifactDirs(p)},
		{"copilot", (Copilot{}).artifactFiles(p), (Copilot{}).artifactDirs(p)},
		{"muse-code", (Muse{}).artifactFiles(p), (Muse{}).artifactDirs(p)},
		{"qwen-code", (QwenCode{}).artifactFiles(p), (QwenCode{}).artifactDirs(p)},
		{"hermes", (Hermes{}).artifactFiles(p), (Hermes{}).artifactDirs(p)},
	} {
		if len(c.files) == 0 || len(c.dirs) == 0 {
			t.Errorf("%s names files %v and directories %v, want both", c.name, c.files, c.dirs)
		}
		for _, path := range c.files {
			if !removes(path) {
				t.Errorf("the clear leaves %s's file %s", c.name, path)
			}
		}
		for _, path := range c.dirs {
			if !removes(path) {
				t.Errorf("the clear leaves %s's directory %s", c.name, path)
			}
		}
	}
}

// A RUNNER NAMES EACH ARTIFACT ONCE, A FILE OR A DIRECTORY: the clear removes
// both alike, whatever a run left there, so a path in both lists is one the
// runner says two things of, and a test of either list alone passes it. Every
// registered runner that names both keeps them disjoint.
//
// Mutation: list one of any runner's directories among its files, and its
// row goes red.
func TestARunnersArtifactFilesAndDirectoriesAreDisjoint(t *testing.T) {
	t.Parallel()
	p := PathsFor(sandbox.NewFakeSandbox("box-1"))
	both := 0
	for _, h := range Registered() {
		files, ok := h.(artifactHolder)
		dirs, okDirs := h.(artifactDirHolder)
		if !ok || !okDirs {
			continue
		}
		both++
		for _, dir := range dirs.artifactDirs(p) {
			if slices.Contains(files.artifactFiles(p), dir) {
				t.Errorf("%s names %s both a file and a directory", h.Name(), dir)
			}
		}
	}
	if both == 0 {
		t.Fatal("no registered runner names both files and directories, so nothing was held")
	}
}

// EACH JOB WRITES ITS STREAMS AS NEW FILES: the clear removes the error stream
// and the event stream with the rest, so the next job's `>` and `2>` make new
// files rather than cut the last job's under a read of it still under way,
// which would then join two jobs' bytes ([sandbox.ChangeOf]).
//
// Mutation: leave either stream out of the clear.
func TestEachJobWritesItsStreamsAsNewFiles(t *testing.T) {
	t.Parallel()
	for _, r := range []*Runner{NewClaudeCode(), NewOpenCode()} {
		box := sandbox.NewFakeSandbox("box-1")
		p := PathsFor(box)
		if _, err := r.ClearArtifacts(t.Context(), box); err != nil {
			t.Fatalf("%s: ClearArtifacts: %v", r.Name(), err)
		}
		clear := ClearOf(t, box)
		cleared, _ := ClearedPaths(clear)
		for _, path := range []string{p.Err(), r.harness.Output(p).Stdout} {
			if !slices.Contains(cleared, shellword.Quote(path)) {
				t.Errorf("%s's clear leaves %s for the next job to write into:\n%s", r.Name(), path, clear)
			}
		}
	}
}
