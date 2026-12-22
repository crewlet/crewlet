package executor

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	rememberedA = "01a29ce3-926f-78c0-8943-e6a898fdb063"
	rememberedB = "01a29ce3-9110-7252-b484-fe9343922b7e"
	rememberedC = "01a29ce3-935b-7ac3-9378-b65f662e220d"
	rememberedD = "01a29ce3-e506-7f71-aa2b-1dc270bbcc77"
)

// sessionsIn is each file under paths' sessions directory by its path there,
// but what a launch keeps for the next one.
func sessionsIn(t *testing.T, paths Paths) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(paths.CodexSessions(), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() == codexRememberedPlaced {
			return err
		}
		raw, err := os.ReadFile(p)
		rel, _ := filepath.Rel(paths.CodexSessions(), p)
		files[rel] = string(raw)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// remember runs a launch's shell over threads in paths' home.
func remember(t *testing.T, paths Paths, rows [][]string, summaries []string) {
	t.Helper()
	put(t, paths.Home, strings.TrimPrefix(paths.CodexRemembered(), paths.Home+"/"),
		codexRemembered(paths, codexRememberedThreads(rows), summaries))
	if out, err := exec.CommandContext(t.Context(), "sh", "-ec", codexForget(paths)+codexRemember(paths)).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

// EACH THREAD A CODEX MEMORY IS OF HAS A SESSION FILE IN THE BOX: one line,
// at the path and of the directory and branch its summary names, with its own
// last time as the file's. A thread whose session the home holds keeps the
// file it has. The next launch in that home removes what this one placed and
// nothing else: not a session a person went on with in such a file.
//
// Mutations, each red: place every file in the launch's own directory, leave
// the file's time as it was written, write over a session the home holds,
// remove nothing, or remove one that went on.
func TestEachThreadOfACodexMemoryHasASessionFileInTheBox(t *testing.T) {
	t.Parallel()
	_, box, _ := memoryBox(t)
	paths := PathsFor(box)
	held := "2026/12/01/rollout-2026-12-01T08-00-00-" + rememberedB + ".jsonl"
	put(t, paths.CodexSessions(), held, "a session\nof two lines\n")
	named := "2026/12/02/rollout-2026-12-02T09-10-11-" + rememberedA + ".jsonl"
	summary := "thread_id: " + rememberedA + "\nupdated_at: 2026-12-02T10:00:00+00:00\nrollout_path: " +
		paths.CodexSessions() + "/" + named + "\ncwd: /work/\"it\"\ngit_branch: main\n\ncwd: /elsewhere\n"
	rows := [][]string{{rememberedA, "1796205600"}, {rememberedB, "1796112000"}, {rememberedC, "1796112000"},
		{rememberedD, "1796112000"}}
	remember(t, paths, slices.Delete(slices.Clone(rows), 2, 3), []string{summary})

	own := "remembered/rollout-2020-01-01T00-00-00-" + rememberedD + ".jsonl"
	files := sessionsIn(t, paths)
	if len(files) != 3 || files[held] != "a session\nof two lines\n" || files[named] == "" || files[own] == "" {
		t.Fatalf("the home holds %q, want the held session, %s and %s", files, named, own)
	}
	var line struct {
		Type    string `json:"type"`
		Payload struct {
			ID, Cwd string
			Git     struct{ Branch string }
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(files[named]), &line); err != nil || strings.Count(files[named], "\n") != 1 ||
		line.Type != "session_meta" || line.Payload.ID != rememberedA || line.Payload.Cwd != `/work/"it"` ||
		line.Payload.Git.Branch != "main" {
		t.Errorf("the thread's file holds %q (%v)", files[named], err)
	}
	info, err := os.Stat(filepath.Join(paths.CodexSessions(), named))
	if want := time.Unix(1796205600, 0); err != nil || !info.ModTime().Equal(want) {
		t.Errorf("the thread's file is of %v (%v), want its last time %v", info.ModTime(), err, want)
	}

	put(t, paths.CodexSessions(), own, files[own]+"a person's turn\n")
	remember(t, paths, rows[2:3], nil)
	files = sessionsIn(t, paths)
	next := strings.Replace(own, rememberedD, rememberedC, 1)
	if len(files) != 3 || files[held] == "" || files[own] == "" || files[next] == "" {
		t.Errorf("after the next launch the home holds %q, want the held session, the one that went on and %s",
			files, next)
	}
}

// A PLACED FILE CODEX COMPRESSED SINCE IS TOLD AS A PLAIN ONE IS: written plain
// first, it goes where it still has its one line, and stays where a person's
// session went on in it.
//
// Mutation, red: leave every compressed one, or remove it unread.
func TestAPlacedFileCodexCompressedIsToldByWhatItHolds(t *testing.T) {
	t.Parallel()
	for name, went := range map[string]string{"one line": "", "a session": "a person's turn\n"} {
		_, box, _ := memoryBox(t)
		paths := PathsFor(box)
		put(t, paths.CodexSessions(), "keep", "")
		put(t, paths.WorkDir(), "keep", "")
		remember(t, paths, [][]string{{rememberedD, "1796112000"}}, nil)
		own := filepath.Join(paths.CodexSessions(), "remembered/rollout-2020-01-01T00-00-00-"+rememberedD+".jsonl")
		raw, err := os.ReadFile(own)
		if err == nil {
			err = os.WriteFile(own+".zst", append(raw, went...), 0o600) // the stand-in's compression keeps the words
		}
		if err == nil {
			err = os.Remove(own)
		}
		if err != nil {
			t.Fatal(err)
		}
		put(t, filepath.Dir(paths.CodexNoteHelper()), filepath.Base(paths.CodexNoteHelper()),
			"#!/bin/sh\nfor f in "+paths.CodexSessions()+"/*/*-"+rememberedD+".jsonl.zst; do mv \"$f\" \"${f%.zst}\"; done\n"+
				"case \"$*\" in *' -thread "+rememberedD+"') ;; *) exit 1 ;; esac\n")
		remember(t, paths, nil, nil)
		if held := sessionsIn(t, paths); (len(held) == 2) != (went != "") {
			t.Errorf("%s: the home holds %q", name, held)
		}
	}
}

// A LAUNCH WRITES OVER NOTHING THAT STANDS WHERE A THREAD'S FILE WOULD GO: a
// session behind a linked directory is held as any other is, and the next
// launch leaves it.
//
// Mutation, red: go by the search alone, which does not follow the link.
func TestASessionBehindALinkedDirectoryIsHeld(t *testing.T) {
	t.Parallel()
	_, box, _ := memoryBox(t)
	paths := PathsFor(box)
	elsewhere := t.TempDir()
	const session = "a session\nof two lines\n"
	name := "rollout-2026-12-02T09-10-11-" + rememberedA + ".jsonl"
	put(t, elsewhere, "12/02/"+name, session)
	put(t, paths.CodexSessions(), "keep", "")
	put(t, paths.WorkDir(), "keep", "")
	if err := os.Symlink(elsewhere, filepath.Join(paths.CodexSessions(), "2026")); err != nil {
		t.Fatal(err)
	}
	summary := "thread_id: " + rememberedA + "\nrollout_path: " + paths.CodexSessions() + "/2026/12/02/" + name + "\n"
	for range 2 {
		remember(t, paths, [][]string{{rememberedA, "1796112000"}}, []string{summary})
		if raw, err := os.ReadFile(filepath.Join(elsewhere, "12/02", name)); err != nil || string(raw) != session {
			t.Fatalf("the session behind the link holds %q (%v), want it untouched", raw, err)
		}
		if ids, err := os.ReadFile(paths.codexRememberIDs()); err != nil || string(ids) != rememberedA+"\theld\n" {
			t.Errorf("the run asks for %q (%v), want the thread held", ids, err)
		}
	}
}

// NO WORD OF A BOX'S DATABASE OR SUMMARY LEADS A FILE OUT OF THE SESSIONS
// DIRECTORY: an id that is none, or a time that is none, is no thread; and a
// path elsewhere, of another thread, or of characters Codex names no session
// with, is not taken.
//
// Mutation, red: take an id unread, or a path by its prefix alone.
func TestNoWordOfABoxLeadsAFileOutOfCodexsSessions(t *testing.T) {
	t.Parallel()
	_, box, _ := memoryBox(t)
	paths := PathsFor(box)
	if got := codexRememberedThreads([][]string{{"../../x", "1"}, {strings.ToUpper(rememberedA), "1"},
		{rememberedA, "soon"}, {rememberedA, "0"}, {rememberedA, "999999999999999"}, {rememberedA}}); len(got) != 0 {
		t.Errorf("these were read as threads: %v", got)
	}
	thread := codexRememberedThreads([][]string{{rememberedA, "1796112000"}})[0]
	for _, rollout := range []string{
		"/etc/rollout-1-" + rememberedA + ".jsonl",
		paths.CodexSessions() + "/../rollout-1-" + rememberedA + ".jsonl",
		paths.CodexSessions() + "/2026/../../rollout-1-" + rememberedA + ".jsonl",
		paths.CodexSessions() + "/rollout-1-" + rememberedB + ".jsonl",
		paths.CodexSessions() + "/a\tb/rollout-1-" + rememberedA + ".jsonl",
		paths.CodexSessions() + "/" + rememberedA + ".jsonl",
	} {
		got := codexRememberedPath(paths, thread, codexSummaryHead{thread: rememberedA, rollout: rollout})
		later := thread
		later.last = later.last.Add(time.Hour)
		if moved := codexRememberedPath(paths, later, codexSummaryHead{}); moved != got {
			t.Errorf("the thread's own place moved from %q to %q with its last time", got, moved)
		}
		if !strings.HasPrefix(got, "remembered/") {
			t.Errorf("%q was taken as %q", rollout, got)
		}
	}
	line := codexRemembered(paths, []codexRememberedThread{thread},
		[]string{"thread_id: " + rememberedA + "\ncwd: /a\tb\n"})
	if fields := strings.Split(line, "\t"); len(fields) != 4 || !slices.Contains(fields, rememberedA) {
		t.Errorf("a directory with a tab in its name broke the line: %q", line)
	}
}
