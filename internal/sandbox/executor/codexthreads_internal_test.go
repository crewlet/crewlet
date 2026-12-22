package executor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// threadsRow is a harness that keeps a note, and Codex's database of what its
// memory is of, under its root.
var threadsRow = memoryStore{State: memoryOn, Root: Paths.CodexHome,
	Scopes: []memoryScope{{Dir: "memories_v2", Kind: executorkeep.FileMemory},
		{Dir: codexMemoryDatabase, File: true, Kind: executorkeep.FileMemory}},
	Stores: []string{codexMemoryDatabase}, Threads: codexMemoryThreads()}

const threadsNote = "memories_v2/MEMORY.md"

// launchThreads launches threadsRow's harness in box over a memory of
// rememberedA, body its database.
func launchThreads(t *testing.T, r *Runner, box sandbox.Sandbox, body string, room sandbox.MemoryRoom) {
	t.Helper()
	summary := "thread_id: " + rememberedA + "\ncwd: /work\n\nwords\n"
	if _, err := r.restoreRow(t.Context(), box, PathsFor(box), sandbox.RunRequest{MemoryRoom: room,
		Memory: &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{storedStore(body),
			{Path: threadsNote, Content: "a note\n"}, {Path: codexSummariesDir + "/a.md", Content: summary}}}},
		noSetup, threadsRow); err != nil {
		t.Fatalf("a launch that carries a memory of threads: %v", err)
	}
}

// threadsDatabase is a memory database of rememberedA.
func threadsDatabase(t *testing.T) string {
	t.Helper()
	return madeStore(t, codexOutputsTable, `INSERT INTO stage1_outputs (thread_id, source_updated_at, raw_memory,
		rollout_summary, generated_at) VALUES ('`+rememberedA+`', 1796112000, 'words', '', 1)`)
}

// A RUN WHOSE CODEX MAY HAVE DROPPED WHAT NOBODY REMOVED KEEPS NOTHING OF ITS
// MEMORY, no change and no removal, saying why and how many threads were read;
// one whose threads were read keeps it. Where Codex refused every one, its
// answer for the run's own thread tells which: each thread's own loss, or a
// Codex with no such request.
//
// Mutations, each red: keep a memory nobody was asked about, one whose asking
// stopped short, one of a Codex that refuses the run's own thread too; or keep
// none where that thread was answered.
func TestARunWhoseThreadsWereNotReadKeepsNothingOfItsMemory(t *testing.T) {
	t.Parallel()
	body := threadsDatabase(t)
	const refusedAll = `{"threads":3,"answered":0,"refused":3,"refusal":"-32600 unknown variant","whole":false}`
	for name, c := range map[string]struct{ answer, control, why string }{
		"read":        {answer: `{"threads":3,"answered":2,"refused":1,"refusal":"gone","whole":true}`},
		"never asked": {why: "the run ended before it was asked"},
		"no report":   {answer: "words", why: "the run ended before it was asked"},
		"stopped short": {answer: `{"threads":3,"answered":1,"stopped":"no answer in time"}`,
			why: "1 of the 3 threads the memory is of (no answer in time)"},
		"none, its own answered": {answer: refusedAll, control: `{"threads":1,"answered":1,"whole":true}`},
		"none, its own refused":  {answer: refusedAll, control: strings.ReplaceAll(refusedAll, "3,", "1,"), why: "unknown variant"},
		"none, its own unasked":  {answer: refusedAll, why: "0 of the 3 threads"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, _ := memoryBox(t)
			paths := PathsFor(box)
			room := (&storeRoom{}).memoryRoom(t.TempDir())
			launchThreads(t, r, box, body, room)
			for p, said := range map[string]string{paths.codexRememberedAnswer(): c.answer,
				paths.codexRememberedControl(): c.control} {
				if said != "" {
					put(t, filepath.Dir(p), filepath.Base(p), said)
				}
			}
			put(t, paths.CodexHome(), threadsNote, "a changed note\n")
			if err := os.Remove(filepath.Join(paths.CodexHome(), codexSummariesDir, "a.md")); err != nil {
				t.Fatal(err)
			}
			take, err := r.takeRow(t.Context(), box, nil, room, threadsRow)
			if c.why == "" {
				if err != nil || len(take.Changes) != 2 {
					t.Errorf("the take came to %+v (%v), want the note's change and the summary's removal", take, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.why) || !take.Empty() {
				t.Errorf("the take came to %+v (%v), want nothing kept, saying %q", take, err, c.why)
			}
		})
	}
}

// A LAUNCH HANDS ITS RUN THE THREADS ITS MEMORY IS OF, and one that cannot
// read them still starts, its take keeping nothing and saying why: no room on
// the node, or a database that is none. A memory with no database is of no
// thread, and is kept.
//
// Mutations, each red: fail such a launch, keep its run's memory, or name no
// file for a memory of no thread.
func TestALaunchHandsItsRunTheThreadsItsMemoryIsOf(t *testing.T) {
	t.Parallel()
	body := threadsDatabase(t)
	r, box, _ := memoryBox(t)
	paths := PathsFor(box)
	launchThreads(t, r, box, body, (&storeRoom{}).memoryRoom(t.TempDir()))
	raw, err := os.ReadFile(paths.CodexRemembered())
	if fields := strings.Split(string(raw), "\t"); err != nil || len(fields) != 4 || fields[0] != rememberedA ||
		!strings.Contains(fields[3], `"cwd":"/work"`) {
		t.Errorf("the run was handed %q (%v), want thread %s of /work", raw, err, rememberedA)
	}

	for name, c := range map[string]struct {
		body, why string
		room      sandbox.MemoryRoom
	}{
		"no room":     {body: body, why: "no room"},
		"no database": {body: strings.Repeat("no store ", 200), room: (&storeRoom{}).memoryRoom(t.TempDir()), why: "no SQLite file"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, _ := memoryBox(t)
			launchThreads(t, r, box, c.body, c.room)
			put(t, PathsFor(box).CodexHome(), threadsNote, "a changed note\n")
			take, err := r.takeRow(t.Context(), box, nil, nil, threadsRow)
			if err == nil || !strings.Contains(err.Error(), c.why) || !take.Empty() {
				t.Errorf("the take came to %+v (%v), want nothing kept, saying %q", take, err, c.why)
			}
		})
	}

	r, box, _ = memoryBox(t)
	if _, err = r.restoreRow(t.Context(), box, PathsFor(box), sandbox.RunRequest{Memory: &sandbox.HarnessMemory{
		Files: []sandbox.HarnessMemoryFile{{Path: threadsNote, Content: "a note\n"}}}}, noSetup, threadsRow); err != nil {
		t.Fatal(err)
	}
	if raw, err = os.ReadFile(PathsFor(box).CodexRemembered()); err != nil || len(raw) != 0 {
		t.Errorf("a memory of no thread hands its run %q (%v), want an empty file", raw, err)
	}
}

// codexThreadsShell runs a run's steps over its memory's threads as its script
// does, helper the stand-in note helper, answering the threads each asking was
// for, and what it said.
func codexThreadsShell(t *testing.T, paths Paths, helper string) string {
	t.Helper()
	put(t, paths.Home, "rr/helper", "#!/bin/sh\ncat "+paths.codexRememberIDs()+" >> \"$0.asked\"; echo - >> \"$0.asked\"\n"+
		helper+"\n")
	if err := os.Chmod(paths.Home+"/rr/helper", 0o700); err != nil { //nolint:gosec // a stand-in program
		t.Fatal(err)
	}
	script := `endasked= tid=` + rememberedD + ` rr=` + paths.Home + `/rr; rh=$rr/helper; end() { kill "$1"; }; endbefore() { exit 143; }
` + codexPlaceThreads(paths) + codexAskThreads(paths) + "echo the thread runs\n" + codexAskOwnThread(paths)
	out, said, code := codexShell(t, paths.Home, script)
	if code != 0 || out != "the thread runs\n" {
		t.Fatalf("the steps ended %d, saying %q %s; want the run neither stopped nor written to", code, out, said)
	}
	asked, _ := os.ReadFile(paths.Home + "/rr/helper.asked")
	return string(asked)
}

// THE RUN'S SCRIPT HAS CODEX READ THE THREADS BEFORE ITS OWN STARTS, and never
// stops for it. Its own thread is asked for once it is over, only where Codex
// refused every other; a run handed no threads asks nothing, and one whose
// session files cannot be written says so.
//
// Mutations, each red: end the run where the asking fails, ask for its own
// thread always or never, or ask with no file written.
func TestARunsScriptHasCodexReadItsMemorysThreads(t *testing.T) {
	t.Parallel()
	row := rememberedA + "\t202612010800.00\tremembered/rollout-1-" + rememberedA + ".jsonl\t{}\n"
	for name, c := range map[string]struct {
		handed, helper, asked, answer string
		sealed                        bool
	}{
		"read": {handed: row, helper: `echo '{"threads":1,"answered":1,"refused":0,"whole":true}'`,
			asked: rememberedA + "\n-\n", answer: `"whole":true`},
		"refused": {handed: row, helper: `echo '{"threads":1,"answered":0,"refused":1,"refusal":"gone","whole":false}'; exit 1`,
			asked: rememberedA + "\n-\n" + rememberedD + "\n-\n", answer: `"refusal":"gone"`},
		"stopped short": {handed: row, helper: `echo '{"threads":1,"answered":0,"refused":0,"stopped":"no answer","whole":false}'; exit 1`,
			asked: rememberedA + "\n-\n", answer: "no answer"},
		"no threads handed": {},
		"not written":       {handed: row, sealed: true, answer: "could not be written"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, box, _ := memoryBox(t)
			paths := PathsFor(box)
			put(t, paths.CodexSessions(), "keep", "")
			put(t, paths.WorkDir(), "keep", "")
			if c.handed != "" {
				put(t, filepath.Dir(paths.CodexRemembered()), filepath.Base(paths.CodexRemembered()), c.handed)
			}
			if c.sealed {
				put(t, paths.CodexSessions(), "remembered", "a file where the directory goes")
			}
			if asked := codexThreadsShell(t, paths, c.helper); asked != c.asked {
				t.Errorf("Codex was asked for %q, want %q", asked, c.asked)
			}
			answer, _ := os.ReadFile(paths.codexRememberedAnswer())
			if !strings.Contains(string(answer), c.answer) || (c.answer == "") != (len(answer) == 0) {
				t.Errorf("the answer kept is %q, want %q", answer, c.answer)
			}
		})
	}
}
