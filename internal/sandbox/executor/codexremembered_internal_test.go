package executor

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path"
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
// remove nothing, remove one that went on, or leave its history's mode unsaid.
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

	own := "2026/12/22/rollout-2026-12-22T08-35-10-" + rememberedD + ".jsonl"
	files := sessionsIn(t, paths)
	if len(files) != 3 || files[held] != "a session\nof two lines\n" || files[named] == "" || files[own] == "" {
		t.Fatalf("the home holds %q, want the held session, %s and %s", files, named, own)
	}
	var line struct {
		Type    string `json:"type"`
		Payload struct {
			ID, Cwd string
			History string `json:"history_mode"`
			Git     struct{ Branch string }
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(files[named]), &line); err != nil || strings.Count(files[named], "\n") != 1 ||
		line.Type != "session_meta" || line.Payload.ID != rememberedA || line.Payload.Cwd != `/work/"it"` ||
		line.Payload.Git.Branch != "main" || line.Payload.History != "paginated" {
		t.Errorf("the thread's file holds %q (%v)", files[named], err)
	}
	info, err := os.Stat(filepath.Join(paths.CodexSessions(), named))
	if want := time.Unix(1796205600, 0); err != nil || !info.ModTime().Equal(want) {
		t.Errorf("the thread's file is of %v (%v), want its last time %v", info.ModTime(), err, want)
	}

	put(t, paths.CodexSessions(), own, files[own]+"a person's turn\n")
	remember(t, paths, rows[2:3], nil)
	files = sessionsIn(t, paths)
	next := "2026/12/22/rollout-2026-12-22T08-34-49-" + rememberedC + ".jsonl"
	if len(files) != 3 || files[held] == "" || files[own] == "" || files[next] == "" {
		t.Errorf("after the next launch the home holds %q, want the held session, the one that went on and %s",
			files, next)
	}
}

// A HOME GOES ON WITH THE PATH IT WAS FIRST GIVEN A THREAD AT, which its own
// database names for good: a later launch whose summary names another places it
// there again, and one between that hands no thread forgets nothing. A line a
// cut launch left unfinished takes no other with it, and a link there that
// leads nowhere is no session.
//
// Mutations, each red: place it where the summary names; drop the list with the
// files; write on from a torn line; or keep the dead link.
func TestAThreadIsPlacedAgainWhereItsHomeKnowsIt(t *testing.T) {
	t.Parallel()
	_, box, _ := memoryBox(t)
	paths := PathsFor(box)
	put(t, paths.CodexSessions(), "keep", "")
	put(t, paths.WorkDir(), "keep", "")
	row, own := [][]string{{rememberedD, "1796112000"}}, "2026/12/22/rollout-2026-12-22T08-35-10-"+rememberedD+".jsonl"
	named := "thread_id: " + rememberedD + "\nrollout_path: " + paths.CodexSessions() +
		"/2026/12/22/rollout-2026-12-22T09-35-11-" + rememberedD + ".jsonl\n\nwords\n"
	remember(t, paths, row, nil)
	remember(t, paths, nil, nil)
	if files := sessionsIn(t, paths); len(files) != 1 || files[own] != "" {
		t.Fatalf("a launch handing no thread left %q, want the home's own file alone", files)
	}
	const torn = "2026/12/22/rollout-2026-12"
	list := filepath.Join(paths.CodexSessions(), codexRememberedPlaced)
	if err := os.WriteFile(list, []byte(own+"\n"+torn), 0o600); err != nil {
		t.Fatal(err)
	}
	remember(t, paths, [][]string{{rememberedC, "1796112000"}}, nil)
	next := "2026/12/22/rollout-2026-12-22T08-34-49-" + rememberedC + ".jsonl"
	if err := os.Symlink("gone.jsonl", filepath.Join(paths.CodexSessions(), own)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		remember(t, paths, row, []string{named})
		if files := sessionsIn(t, paths); len(files) != 2 || files[own] == "" {
			t.Errorf("the home holds %q, want the thread at %s again", files, own)
		}
	}
	if raw, _ := os.ReadFile(list); string(raw) != own+"\n"+torn+"\n"+next+"\n" {
		t.Errorf("the home's list holds %q, want %s and %s once each", raw, own, next)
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
		own := filepath.Join(paths.CodexSessions(), "2026/12/22/rollout-2026-12-22T08-35-10-"+rememberedD+".jsonl")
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
			"#!/bin/sh\nfor f in "+paths.CodexSessions()+"/*/*/*/*-"+rememberedD+".jsonl.zst; do mv \"$f\" \"${f%.zst}\"; done\n"+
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
// The path a summary names is the session's own in WHATEVER HOME it was, and a
// thread no summary names has the one its id's time gives: the same at every
// launch, so a kept home's database goes on naming a file that is there.
//
// Mutations, each red: take an id unread, or a name of another thread or form;
// keep the directories the summary names; or name a thread by its last time.
func TestNoWordOfABoxLeadsAFileOutOfCodexsSessions(t *testing.T) {
	t.Parallel()
	_, box, _ := memoryBox(t)
	paths := PathsFor(box)
	if got := codexRememberedThreads([][]string{{"../../x", "1"}, {strings.ToUpper(rememberedA), "1"},
		{rememberedA, "soon"}, {rememberedA, "0"}, {rememberedA, "999999999999999"}, {rememberedA}}); len(got) != 0 {
		t.Errorf("these were read as threads: %v", got)
	}
	thread := codexRememberedThreads([][]string{{rememberedA, "1796112000"}})[0]
	own, session := "2026/12/22/rollout-2026-12-22T08-34-49-"+rememberedA+".jsonl", "2026/12/02/rollout-2026-12-02T09-10-11-"+rememberedA+".jsonl"
	for rollout, want := range map[string]string{
		"/etc/rollout-1-" + rememberedA + ".jsonl":                                        own,
		paths.CodexSessions() + "/../../rollout-../../x-" + rememberedA + ".jsonl":        own,
		paths.CodexSessions() + "/rollout-2026-12-02T09-10-11-" + rememberedB + ".jsonl":  own,
		paths.CodexSessions() + "/rollout-2026-12-02T09\t10-11-" + rememberedA + ".jsonl": own,
		paths.CodexSessions() + "/" + rememberedA + ".jsonl":                              own,
		"":                                    own,
		paths.CodexSessions() + "/" + session: session,
		"/another/home/.codex/sessions/" + session:                                 session,
		"/moved/by/a/person/rollout-2026-12-02T09-10-11-" + rememberedA + ".jsonl": session,
	} {
		for _, later := range []time.Duration{0, time.Hour} {
			at := thread
			at.last = at.last.Add(later)
			if got := codexRememberedPath(at, codexSummaryHead{thread: rememberedA, rollout: rollout}); got != want {
				t.Errorf("a session named %q goes to %q, want %q", rollout, got, want)
			}
		}
	}
	line := codexRemembered(paths, []codexRememberedThread{thread},
		[]string{"thread_id: " + rememberedA + "\ncwd: /a\tb\n"})
	if fields := strings.Split(line, "\t"); len(fields) != 4 || !slices.Contains(fields, rememberedA) {
		t.Errorf("a directory with a tab in its name broke the line: %q", line)
	}
}

// A SESSION OPENS WHERE A LAUNCH HAD CODEX READ ITS THREAD: Codex's database
// names that path for good, so it links to the session the home restored or
// kept, and again once the link leads nowhere. ONE A PERSON MOVED goes back to
// the path Codex gave it, and the link leads there, no longer to where it was
// moved. A line that is no session's path, or another thread's, links nothing.
//
// Mutations, each red: link no path of the list; make no directory for the
// link; link whatever the list names; or leave a link that opens as it is.
func TestASessionOpensWhereALaunchHadItsThreadRead(t *testing.T) {
	t.Parallel()
	whole := codexRolloutFixture(t)
	packed := codexBox(t, whole)
	if _, said, code := codexShell(t, packed.Home, "sid="+codexThread+" packed=\n"+codexCapture(packed)); code != 0 {
		t.Fatalf("the capture exited %d: %s", code, said)
	}
	placed := "2026/11/20/rollout-2026-11-20T07-08-09-" + codexThread + ".jsonl"
	summary := "thread_id: " + codexThread + "\nrollout_path: /a/home/.codex/sessions/" + placed + "\n\nwords\n"
	for name, kept := range map[string]string{"restored": "", "kept": codexOwnPath, "kept, moved": "mine/" + path.Base(codexOwnPath)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := codexBox(t, nil)
			put(t, p.CodexSessions(), "keep", "")
			put(t, p.WorkDir(), "keep", "")
			remember(t, p, [][]string{{codexThread, "1796112000"}}, []string{summary})
			remember(t, p, nil, nil)
			list := filepath.Join(p.CodexSessions(), codexRememberedPlaced)
			stray := []string{"../stray-" + codexThread + ".jsonl", "mine/rollout-2026-11-20T07-08-09-" + codexThread + ".jsonl",
				"2026/11/20/rollout-2026-11-20T07-08-09-" + rememberedB + ".jsonl"}
			if err := os.WriteFile(list, []byte(string(codexFile(t, list))+strings.Join(stray, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			at := codexDated(p)
			if kept != "" {
				put(t, p.CodexSessions(), kept, string(whole))
			} else if err := os.WriteFile(p.SessionCarried(), codexFile(t, packed.SessionCapture()), 0o600); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(p.CodexSessions(), placed)
			if err := os.Remove(filepath.Dir(link)); err != nil { // empty since its file went
				t.Fatal(err)
			}
			if kept != "" && kept != codexOwnPath { // as an earlier launch linked it, to where the copy then was
				if err := errors.Join(os.Mkdir(filepath.Dir(link), 0o700), os.Symlink(filepath.Join(p.CodexSessions(), kept), link)); err != nil {
					t.Fatal(err)
				}
			}
			for _, launch := range []string{"first", "next"} {
				if err := os.WriteFile(p.CodexConfig(), []byte("the run's\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				if _, k, w, _ := codexGate(t, p, p.Home, Session{ID: codexThread, Continues: true}.by(codexCarryRelease), false); k != "yes" {
					t.Fatalf("%s launch: continued %q because %q", launch, k, w)
				}
				if to, err := os.Readlink(link); err != nil || to != at {
					t.Errorf("%s launch: %s links to %q (%v), want the session at %s", launch, placed, to, err, at)
				}
				if info, err := os.Lstat(at); err != nil || !info.Mode().IsRegular() {
					t.Errorf("%s launch: the path Codex gave the session holds no file of its own: %v", launch, err)
				}
				if err := errors.Join(os.Remove(link), os.Symlink("gone.jsonl", link)); err != nil {
					t.Fatal(err)
				}
			}
			for _, rel := range stray {
				if _, err := os.Lstat(filepath.Join(p.CodexSessions(), rel)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s was made of a line that is no path of the session: %v", rel, err)
				}
			}
		})
	}
}
