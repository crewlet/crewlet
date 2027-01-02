package executor_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// THE TAKE OF A CODEX RUN IS WHAT THE RUN WROTE FOR ITSELF AND NOTHING OF ITS LAUNCH'S. Codex reads the
// run's skills, a repository's, its configuration and its instructions beside the seat's own, and none
// of those is taken for the seat's. So a whole run that wrote one skill hands back that skill and names
// nothing; the seat's next run has it among the others, and the seat's own AGENTS.md beside the
// repository's; and one that rewrote a skill of its launch's is told that this goes with the run. THE
// TAKE SAYS THE WEB WAS READ where a sub-agent of the run searched, and of that run alone.
//
// Mutations, each red: keep Codex's folder from no run; lay none of the seat's files; take its
// instructions there for the start directory's; say nothing of the sub-agent's search, or say it of the
// next run too; know none of the launch's skills for its own.
func TestTheTakeOfACodexRunIsWhatItWroteForItself(t *testing.T) {
	t.Parallel()
	runner, box, record := codexBox(t, "0.180.0")
	plant(t, box, clonedRepo("workspace/repo", map[string]string{"AGENTS.md": "REPO-INSTRUCTIONS\n",
		".agents/skills/lint/SKILL.md": hermesSkill("lint", "Lint.")}))
	const mine = ".codex/skills/mine/SKILL.md"
	content, written := hermesSkill("mine", "Its own way."), t.TempDir()
	plantFile(t, filepath.Join(written, "SKILL.md"), content)
	plantFile(t, filepath.Join(record, "clone-src"), written)
	plantFile(t, filepath.Join(record, "clone-dst"), filepath.Join(box.Home(), ".codex/skills/mine"))
	raw, err := os.ReadFile("testdata/codex/0.180.0/web/hosted.subagent.rollout.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	_, lines, _ := strings.Cut(strings.TrimSuffix(string(raw), "\n"), "\n") // The stand-in writes its first.
	plantFile(t, filepath.Join(record, "spawn"), "sub|"+strings.ReplaceAll(lines, "\n", "\nsub|")+"\n")
	req := sandbox.RunRequest{Brief: "go", System: "STANDING", MCPServers: loadsBridge, Skills: loadsSkills,
		SkillLoads: loadsSkillLoads, Memory: &sandbox.HarnessMemory{}, MemorySetup: sandbox.MemorySetup{Made: true}}
	ran := func(want ...string) sandbox.RunHandle {
		t.Helper()
		handle, res := runToEnd(t, runner, box, req)
		if !res.Success {
			t.Fatalf("the run failed: %s", res.Error)
		}
		skills := treeOf(t, filepath.Join(record, "skills"))
		for _, name := range append(want, "crewlet:deploy/SKILL.md", "repo:lint/SKILL.md") {
			if skills[name] == "" {
				t.Errorf("Codex's folder held no %s during the run: %v", name, skills)
			}
		}
		return handle
	}
	take := func(web bool) sandbox.MemoryTake {
		t.Helper()
		got, err := runner.TakeMemory(t.Context(), box, nil, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		if !got.LeftOut.Empty() || got.Web != web {
			t.Errorf("the take leaves out %+v and says the web was read %v, want nothing and %v", got.LeftOut, got.Web, web)
		}
		return got
	}

	first := ran("mine/SKILL.md")
	if got := take(true).Changes; len(got) != 1 || got[0].Path != mine || got[0].Captured == nil {
		t.Fatalf("the take of a run that wrote %s holds %+v, want that alone", mine, got)
	}
	plantFile(t, filepath.Join(record, "clone-dst"), t.TempDir()) // The next one writes nothing of its own.
	if err = os.Remove(filepath.Join(record, "spawn")); err != nil {
		t.Fatal(err)
	}
	req.Memory = &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{{Path: mine, Content: content},
		{Path: ".codex/AGENTS.md", Content: "SEAT'S\n"}}}
	req.MemorySetup = sandbox.MemorySetup{From: first.MemoryLaunch}
	next := ran("mine/SKILL.md")
	if own, start := recordedFile(t, record, "AGENTS.md"), recordedFile(t, record, "start.md"); own != "SEAT'S\n" ||
		!strings.Contains(start, "REPO-INSTRUCTIONS") {
		t.Errorf("Codex started on %q in its folder and %q in the start directory; want the seat's and the repository's", own, start)
	}
	if got := boxFile(t, box, executor.PathsFor(box).CodexSkills()+"/mine/SKILL.md"); got != content {
		t.Errorf("after the next run the seat's skill reads %q, want %q", got, content)
	}
	if got := take(false).Changes; len(got) != 0 {
		t.Errorf("the take of a run that wrote nothing holds %+v", got)
	}
	rewritten := filepath.Join(t.TempDir(), "crewlet:deploy")
	plantFile(t, filepath.Join(rewritten, "SKILL.md"), hermesSkill("crewlet:deploy", "Another way."))
	plantFile(t, filepath.Join(record, "clone-src"), rewritten)
	plantFile(t, filepath.Join(record, "clone-dst"), executor.PathsFor(box).CodexSkills())
	req.MemorySetup = sandbox.MemorySetup{From: next.MemoryLaunch}
	ran("mine/SKILL.md")
	got, err := runner.TakeMemory(t.Context(), box, nil, nil, true)
	want := []executorkeep.LeftOut{{Path: ".codex/skills/crewlet:deploy/SKILL.md", Why: executorkeep.LeftDelivered}}
	if err != nil || len(got.Changes) != 0 || !slices.Equal(got.LeftOut.Files, want) {
		t.Errorf("the take of a run that rewrote a skill of its launch's holds %+v and leaves out %+v (%v), want %+v alone",
			got.Changes, got.LeftOut, err, want)
	}
}
