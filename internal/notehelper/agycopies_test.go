package main

import (
	"bytes"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// agyCopied is a box whose main agent gave its sub-agent, and that one its own, a branched
// workspace, as Antigravity CLI lays each out: run, the run directory, and the copies by
// the conversation that branched them.
type agyCopied struct {
	agyBox
	run, kept string
}

const (
	agyBranched = "5457e841-5575-482b-8d05-791bfc746659"
	agyNested   = "db70bef4-0000-4000-8000-000000000001"
	agyAnother  = "9e485f62-6a7e-4243-b17f-ece417364e27"
	agyRunCopy  = "subagent-Probe-a-self-3622a3ac-crewlet-agy-run"
	agyHomeCopy = "subagent-Probe-a-self-3622a3ac-user"
	agyRepoCopy = "subagent-Probe-a-self-3622a3ac-site"
	agyFileCopy = "subagent-Probe-a-self-3622a3ac-plain"
)

func newAgyCopied(t *testing.T) agyCopied {
	t.Helper()
	b := newAgyBox(t)
	dir := t.TempDir()
	c := agyCopied{agyBox: b, run: filepath.Join(dir, "crewlet-agy-run"), kept: filepath.Join(filepath.Dir(b.f.dir), "worktrees")}
	c.f.state = filepath.Join(dir, "user", ".crewlet", "agy-state")
	c.f.run, c.f.thread = c.run, agyMain
	b.starts(t, b.kept, agyBranched, "a", 1, 0)
	b.starts(t, agyKept(b.f.dir, agyBranched), agyNested, "b", 1, 0)
	for _, id := range []string{agyMain, agyBranched, agyNested, agyAnother} {
		run := filepath.Join(c.kept, id, agyRunCopy)
		write(t, filepath.Join(run, "AGENTS.md"), "an earlier run's\n")
		write(t, filepath.Join(run, ".agents", "mcp_config.json"), "an earlier token")
		write(t, filepath.Join(run, ".agents", "rules", "gone.md"), "an earlier rule\n")
		write(t, filepath.Join(run, "found.txt"), "the sub-agent's own\n")
		home := filepath.Join(c.kept, id, agyHomeCopy)
		write(t, home+".jetski-dircopy", "/home/user\n")
		write(t, filepath.Join(home, ".crewlet", "agy-state", "fired"), "\n")
		write(t, filepath.Join(home, ".crewlet", "agy-take.json"), "an earlier token")
		write(t, filepath.Join(home, "site", ".crewlet", "checks.yaml"), "checks: []\n")
		write(t, filepath.Join(c.kept, id, agyRepoCopy, ".crewlet", "checks.yaml"), "checks: []\n")
		write(t, filepath.Join(c.kept, id, agyFileCopy, ".crewlet"), "a file of that name\n")
	}
	return c
}

// lays writes the run directory as a start leaves it.
func (c agyCopied) lays(t *testing.T) {
	t.Helper()
	write(t, filepath.Join(c.run, "AGENTS.md"), "this run's\n")
	write(t, filepath.Join(c.run, ".agents", "hooks.json"), "{}")
	write(t, filepath.Join(c.run, ".agents", "mcp_config.json"), "this run's token")
	write(t, filepath.Join(c.run, ".agents", "skills", "s", "SKILL.md"), "a skill\n")
	write(t, filepath.Join(c.run, ".git", "HEAD"), "ref: refs/heads/main\n")
}

// brings runs the adapter, which is to exit with want.
func (c agyCopied) brings(t *testing.T, want int) {
	t.Helper()
	var said bytes.Buffer
	if got := runAgyCopies(t.Context(), c.f, nil, io.Discard, &said, hookEnv); got != want {
		t.Fatalf("agy-copies exits %d, want %d: %s", got, want, &said)
	}
}

// EVERY COPY OF THE RUN DIRECTORY HOLDS WHAT IT DOES NOW, one a sub-agent's sub-agent was
// given among them: a sub-agent of an earlier run, given more to do, works under this run's
// hooks and rules and with its servers and skills, and with none of the earlier one's. What
// a sub-agent wrote beside them stays, and another conversation's copies are left alone.
//
// Mutations, each red: lay the files over the old ones; bring up the main agent's copies
// alone; bring up every copy there is; lay every file at 0644.
func TestACopyOfTheRunDirectoryHoldsWhatTheRunDirectoryDoes(t *testing.T) {
	t.Parallel()
	c := newAgyCopied(t)
	c.lays(t)
	another := treeOf(t, filepath.Join(c.kept, agyAnother))
	c.brings(t, exitDone)
	want := treeOf(t, c.run)
	maps.DeleteFunc(want, func(name, _ string) bool { return strings.HasPrefix(name, ".git") })
	want["found.txt"] = "the sub-agent's own\n"
	for _, id := range []string{agyMain, agyBranched, agyNested} {
		if got := treeOf(t, filepath.Join(c.kept, id, agyRunCopy)); !maps.Equal(got, want) {
			t.Errorf("%s's copy holds %v, want %v", id, got, want)
		}
		held, err := os.Stat(filepath.Join(c.kept, id, agyRunCopy, ".agents", "mcp_config.json"))
		if err != nil || held.Mode().Perm() != 0o600 {
			t.Errorf("the token's file in %s's copy: %v (%v), want it the user's alone, as the run directory's", id, held, err)
		}
	}
	if got := treeOf(t, filepath.Join(c.kept, agyAnother)); !maps.Equal(got, another) {
		t.Errorf("another conversation's copies hold %v, want them as they were: %v", got, another)
	}
}

// A RUN'S TOKEN OUTLIVES IT IN NO COPY: with the run directory gone, a copy of it holds none
// of its files, and a copy of the home nothing of the run's own directory, while what the
// sub-agent wrote stays, and so does the `.crewlet` of each checkout.
//
// Mutations, each red: leave the copies as they are once the directory is gone; leave the
// home's copy; take `.crewlet` out of every copy.
func TestNoCopyKeepsARunsTokenPastTheRun(t *testing.T) {
	t.Parallel()
	c := newAgyCopied(t)
	c.brings(t, exitDone)
	want := map[string]string{
		agyRunCopy + "/found.txt":                  "the sub-agent's own\n",
		agyHomeCopy + ".jetski-dircopy":            "/home/user\n",
		agyHomeCopy + "/site/.crewlet/checks.yaml": "checks: []\n",
		agyRepoCopy + "/.crewlet/checks.yaml":      "checks: []\n",
		agyFileCopy + "/.crewlet":                  "a file of that name\n",
	}
	for _, id := range []string{agyMain, agyBranched, agyNested} {
		if got := treeOf(t, filepath.Join(c.kept, id)); !maps.Equal(got, want) {
			t.Errorf("%s's copies hold %v, want %v", id, got, want)
		}
	}
}

// NOTHING OUTSIDE A COPY IS WRITTEN OR REMOVED, whatever a sub-agent made of its own: a copy
// that is a link is left, and a link in the place of a copy's files goes, its target kept.
//
// Mutations, each red: bring up a copy that is a link; remove what a link leads to.
func TestALinkASubAgentLeftLeadsTheCopiesNowhere(t *testing.T) {
	t.Parallel()
	c := newAgyCopied(t)
	c.lays(t)
	theirs := t.TempDir()
	write(t, filepath.Join(theirs, "rules", "own.md"), "a person's\n")
	run := filepath.Join(c.kept, agyMain, agyRunCopy)
	if err := os.RemoveAll(filepath.Join(run, ".agents")); err != nil {
		t.Fatal(err)
	}
	for at, to := range map[string]string{filepath.Join(run, ".agents"): theirs,
		filepath.Join(c.kept, agyMain, "x-crewlet-agy-run"): theirs} {
		if err := os.Symlink(to, at); err != nil {
			t.Fatal(err)
		}
	}
	c.brings(t, exitDone)
	if got := treeOf(t, theirs); !maps.Equal(got, map[string]string{"rules/own.md": "a person's\n"}) {
		t.Errorf("what the links lead to holds %v, want it as it was", got)
	}
	if got := treeOf(t, run)[".agents/mcp_config.json"]; got != "this run's token" {
		t.Errorf("the copy whose files were a link holds %q, want the run's own files", got)
	}
}

// ONLY A CONVERSATION'S OWN ID NAMES ITS COPIES, never a path: another is refused before
// anything is touched.
//
// Mutation: take any thread.
func TestCopiesAreFoundByAConversationsIDAlone(t *testing.T) {
	t.Parallel()
	c := newAgyCopied(t)
	before := treeOf(t, c.kept)
	for _, id := range []string{"", ".", "../" + filepath.Base(c.kept) + "/" + agyMain} {
		c.f.thread = id
		c.brings(t, exitUsage)
	}
	if got := treeOf(t, c.kept); !maps.Equal(got, before) {
		t.Errorf("the copies hold %v, want them as they were", got)
	}
}
