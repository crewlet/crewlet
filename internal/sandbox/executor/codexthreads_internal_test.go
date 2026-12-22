package executor

import (
	"cmp"
	"fmt"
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
	return madeStore(t, codexOutputsTable, codexJobsTable, codexConsolidated(1796112100, ""),
		`INSERT INTO stage1_outputs (thread_id, source_updated_at, raw_memory, rollout_summary, generated_at)
		VALUES ('`+rememberedA+`', 1796112000, 'words', '', 1)`)
}

// A RUN WHOSE CODEX MAY HAVE DROPPED WHAT NOBODY REMOVED KEEPS NOTHING OF ITS
// MEMORY, no change and no removal, saying why and how many threads were read;
// one whose threads were read keeps it, naming each that was refused. Where
// Codex refused every one from files of its own, its answer for the run's own
// thread tells which: each thread's own loss, or a Codex with no such request.
// Where it refused every file the launch wrote, no answer makes it the threads'.
//
// Mutations, each red: keep a memory nobody was asked about, one whose asking
// stopped short, one of a Codex that refuses the run's own thread too, or every
// file the launch wrote; keep none where that thread was answered; or name no
// refused thread.
func TestARunWhoseThreadsWereNotReadKeepsNothingOfItsMemory(t *testing.T) {
	t.Parallel()
	body := threadsDatabase(t)
	const refusedAll = `{"threads":3,"answered":0,"refused":3,"placed":0,"refusal":"-32600 unknown variant","whole":false}`
	const placed = `{"threads":3,"answered":0,"refused":3,"placed":3,"placed_refused":3,"refusal":"no field","whole":false}`
	for name, c := range map[string]struct{ answer, control, why, unheard string }{
		"read": {answer: `{"threads":3,"answered":3,"whole":true}`},
		"one refused": {answer: `{"threads":3,"answered":2,"refused":1,"refusal":"gone","refused_ids":["t-2"],"whole":true}`,
			unheard: "refused 1 of the 3 threads the memory is of, and may drop what it learned there: t-2 (the first: gone)"},
		"every file the launch wrote refused": {answer: placed, control: `{"threads":1,"answered":1,"whole":true}`,
			why: "each of the 3 session files the launch wrote, no field"},
		"never asked": {why: "the run ended before it was asked"},
		"no report":   {answer: "words", why: "the run ended before it was asked"},
		"stopped short": {answer: `{"threads":3,"answered":1,"stopped":"no answer in time"}`,
			why: "1 of the 3 threads the memory is of (no answer in time)"},
		"none, its own answered": {answer: refusedAll, control: `{"threads":1,"answered":1,"whole":true}`,
			unheard: "refused 3 of the 3"},
		"none, its own refused": {answer: refusedAll, control: strings.ReplaceAll(refusedAll, "3,", "1,"), why: "unknown variant"},
		"none, its own unasked": {answer: refusedAll, why: "0 of the 3 threads"},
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
				if err != nil || len(take.Changes) != 2 || take.Together != codexMemoryDatabase {
					t.Errorf("the take came to %+v (%v), want the note's change and the summary's removal", take, err)
				}
				if !strings.Contains(take.Unheard, c.unheard) || (c.unheard == "") != (take.Unheard == "") {
					t.Errorf("the take says %q was not read, want %q", take.Unheard, c.unheard)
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
// the node, a database that is none, one that names every thread in a form
// this build does not read, or files of threads with no database beside them.
// A note with neither is of no thread, and is kept.
//
// Mutations, each red: fail such a launch, keep its run's memory, name no file
// for a memory of no thread, or take threads nobody can read for none.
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

	unread := madeStore(t, codexOutputsTable, codexJobsTable, `INSERT INTO stage1_outputs (thread_id, source_updated_at,
		raw_memory, rollout_summary, generated_at) VALUES ('`+rememberedA+`', 1796112000000, 'words', '', 1)`)
	for name, c := range map[string]struct {
		body, why string
		room      sandbox.MemoryRoom
	}{
		"threads in another form": {body: unread, room: (&storeRoom{}).memoryRoom(t.TempDir()),
			why: "names 1 in a form this build does not read"},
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
		Files: []sandbox.HarnessMemoryFile{{Path: codexSummariesDir + "/a.md", Content: "words\n"}}}}, noSetup,
		threadsRow); err != nil {
		t.Fatal(err)
	}
	if take, err := r.takeRow(t.Context(), box, nil, nil, threadsRow); err == nil ||
		!strings.Contains(err.Error(), "no database that names them") {
		t.Errorf("files of threads with no database came to %+v (%v), want nothing kept", take, err)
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

// A MEMORY CODEX EMPTIED IS NOT KEPT, WHATEVER KEPT IT FROM THE THREADS: where a
// consolidation that ended in this run chose none of those it was handed, the
// seat's memory stands. One that chose any is the run's, and so is one whose
// every thread is past the age Codex chooses to, or that failed, or ended
// before the run. A database the take cannot keep takes the rest with it, and
// so does one the run left missing.
//
// Mutations, each red: judge a consolidation of an earlier run, or a failed one;
// count a thread past its age, or by the default where a person set another;
// take a new thread's choice for a handed one's; or keep the files of a
// database that was not kept.
func TestAMemoryItsHarnessEmptiedIsNotKept(t *testing.T) {
	t.Parallel()
	const thread, ended = 1796112000, 1796112100 // the thread's last time, and the consolidation the launch restored
	const day = 24 * 60 * 60
	body := threadsDatabase(t)
	left := func(at int, failed string, chosen, others int) string {
		return madeStore(t, codexOutputsTable, codexJobsTable, codexConsolidated(at, failed), fmt.Sprintf(`INSERT INTO
			stage1_outputs (thread_id, source_updated_at, raw_memory, rollout_summary, generated_at, selected_for_phase2)
			VALUES ('%s', %d, 'words', '', 1, %d), ('%s', %d, 'new', '', 2, %d)`,
			rememberedA, thread, chosen, rememberedB, at, others))
	}
	for name, c := range map[string]struct {
		left, answer, why string
	}{
		"chosen":                       {left: left(thread+day, "", 1, 1)},
		"none chosen":                  {left: left(thread+day, "", 0, 0), why: "chose none of the 1 threads"},
		"a new one alone chosen":       {left: left(thread+day, "", 0, 1), why: "chose none of the 1 threads"},
		"no consolidation in this run": {left: left(ended, "", 0, 0)},
		"a failed one":                 {left: left(thread+day, "refused", 0, 0)},
		"past Codex's age":             {left: left(thread+31*day, "", 0, 1)},
		"within it":                    {left: left(thread+29*day, "", 0, 1), why: "chose none"},
		"past a person's age": {left: left(thread+8*day, "", 0, 1),
			answer: `{"threads":1,"answered":1,"unused_days":7,"whole":true}`},
		"a database not kept": {left: strings.Repeat("no store ", 200), why: "was not kept (store_refused)"},
		"no database left":    {why: "no database that names them"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, _ := memoryBox(t)
			paths := PathsFor(box)
			room := (&storeRoom{}).memoryRoom(t.TempDir())
			launchThreads(t, r, box, body, room)
			put(t, filepath.Dir(paths.codexRememberedAnswer()), filepath.Base(paths.codexRememberedAnswer()),
				cmp.Or(c.answer, `{"threads":1,"answered":1,"whole":true}`))
			put(t, paths.CodexHome(), threadsNote, "a changed note\n")
			if err := os.Remove(filepath.Join(paths.CodexHome(), codexMemoryDatabase)); err != nil {
				t.Fatal(err)
			}
			if c.left != "" {
				put(t, paths.CodexHome(), codexMemoryDatabase, c.left)
			}
			take, err := r.takeRow(t.Context(), box, nil, room, threadsRow)
			if c.why == "" {
				if err != nil || len(take.Changes) != 2 {
					t.Errorf("the take came to %+v (%v), want the note's change and the database's", take, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.why) || !take.Empty() {
				t.Errorf("the take came to %+v (%v), want nothing kept, saying %q", take, err, c.why)
			}
		})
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
// refused every other from a file the home held; a run handed no threads asks nothing, and one whose
// session files cannot be written says so.
//
// Mutations, each red: end the run where the asking fails, ask for its own
// thread always or never, or ask with no file written.
func TestARunsScriptHasCodexReadItsMemorysThreads(t *testing.T) {
	t.Parallel()
	row := rememberedA + "\t202612010800.00\tremembered/rollout-1-" + rememberedA + ".jsonl\t{}\n"
	for name, c := range map[string]struct {
		handed, helper, asked, answer string
		sealed, held                  bool
	}{
		"read": {handed: row, helper: `echo '{"threads":1,"answered":1,"refused":0,"whole":true}'`,
			asked: rememberedA + "\tplaced\n-\n", answer: `"whole":true`},
		"held, refused": {handed: row, held: true,
			helper: `echo '{"threads":1,"answered":0,"refused":1,"placed":0,"placed_refused":0,"refusal":"gone","whole":false}'; exit 1`,
			asked:  rememberedA + "\theld\n-\n" + rememberedD + "\n-\n", answer: `"refusal":"gone"`},
		"placed, refused": {handed: row,
			helper: `echo '{"threads":1,"answered":0,"refused":1,"placed":1,"placed_refused":1,"refusal":"gone","whole":false}'; exit 1`,
			asked:  rememberedA + "\tplaced\n-\n", answer: `"refusal":"gone"`},
		"stopped short": {handed: row, helper: `echo '{"threads":1,"answered":0,"refused":0,"stopped":"no answer","whole":false}'; exit 1`,
			asked: rememberedA + "\tplaced\n-\n", answer: "no answer"},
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
			if c.held {
				put(t, paths.CodexSessions(), "2026/rollout-1-"+rememberedA+".jsonl", "a session\nof two lines\n")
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
