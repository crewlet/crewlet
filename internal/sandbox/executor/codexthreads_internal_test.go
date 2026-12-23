package executor

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// threadsRow is a harness that keeps a note, and Codex's database of what its
// memory is of, under its root, in either of Codex's formats: a launch that says
// nothing of the first is one whose box does not use it.
var threadsRow = memoryStore{State: memoryOn, Root: Paths.CodexHome,
	Scopes: []memoryScope{{Dir: "memories_v2", Kind: executorkeep.FileMemory},
		{Dir: codexMemoryDatabase, File: true, Kind: executorkeep.FileMemory},
		{Dir: codexFirstMemoryDir, Kind: executorkeep.FileMemory, Optional: true},
		{Dir: codexFirstDatabase, File: true, Kind: executorkeep.FileMemory, Optional: true}},
	Stores: []string{codexMemoryDatabase, codexFirstDatabase}, Threads: codexMemoryThreads(), Uses: codexFirstUsed}

// threadsNote is a note a person asked for, in no database.
const threadsNote = "memories_v2/extensions/ad_hoc/notes/a.md"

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

// takeThreads is threadsRow's take of box as its reader makes it, the run's
// harness asked ([sandbox.MemoryTake.Asked]).
func takeThreads(t *testing.T, r *Runner, box sandbox.Sandbox, room sandbox.MemoryRoom) sandbox.MemoryTake {
	t.Helper()
	take, err := r.takeRow(t.Context(), box, nil, room, threadsRow)
	if err != nil || take.Check == nil {
		t.Fatalf("the take came to %+v (%v), want one with its harness to ask", take, err)
	}
	if take, err = take.Asked(t.Context()); err != nil {
		t.Fatalf("asking the take's harness: %v", err)
	}
	return take
}

// threadsRefused fails t unless take keeps the note it changed and nothing made
// from the database, saying why, with exactly left named, by path and reason.
func threadsRefused(t *testing.T, take sandbox.MemoryTake, why string, left map[string]executorkeep.LeftOutReason) {
	t.Helper()
	if len(take.Changes) != 1 || take.Changes[0].Path != threadsNote || len(take.Stores) != 0 ||
		!strings.Contains(take.Unheard, why) {
		t.Errorf("the take came to %+v, want the note alone, saying %q", take, why)
	}
	if got := leftByPath(take); !maps.Equal(got, left) {
		t.Errorf("the take names %v left out, want %v", got, left)
	}
}

// threadsDatabase is a memory database of rememberedA.
func threadsDatabase(t *testing.T) string {
	t.Helper()
	return madeStore(t, codexOutputsTable, codexJobsTable, codexConsolidated(1796112100, ""),
		`INSERT INTO stage1_outputs (thread_id, source_updated_at, raw_memory, rollout_summary, generated_at)
		VALUES ('`+rememberedA+`', 1796112000, 'words', '', 1)`)
}

// A RUN WHOSE CODEX MAY HAVE DROPPED WHAT NOBODY REMOVED KEEPS NOTHING MADE FROM
// ITS DATABASE, no change and no removal, each named with why, and keeps its note
// all the same; one whose threads were read keeps it, naming each refused. Where
// Codex refused every one from files of its own, its answer for the run's own
// thread tells which: each thread's own loss, or a Codex with no such request.
//
// Mutations, each red: keep a memory nobody was asked about, one whose asking
// stopped short, one of a Codex that refuses the run's own thread too, or every
// file the launch wrote; keep none where that thread was answered; name no refused
// thread, unknown database or state, or work in a first format nobody took up; or leave the
// note out with the rest.
func TestARunWhoseThreadsWereNotReadKeepsNothingMadeFromThem(t *testing.T) {
	t.Parallel()
	body := threadsDatabase(t)
	const refusedAll = `{"threads":3,"answered":0,"refused":3,"placed":0,"refusal":"-32600 unknown variant","whole":false}`
	const placed = `{"threads":3,"answered":0,"refused":3,"placed":3,"placed_refused":3,"refusal":"no field","whole":false}`
	const whole = `{"threads":3,"answered":3,"whole":true}`
	for name, c := range map[string]struct{ answer, control, seen, why, unheard string }{
		"read": {answer: whole, seen: "{}"},
		"beside a database unknown": {answer: whole, seen: `{"store":"memories_2.sqlite"}`,
			unheard: `a memory database this build does not know, "memories_2.sqlite", so the end of codex's memory work`},
		"a job's state unknown": {answer: whole, seen: `{"state":"resting"}`,
			unheard: `in a state this build does not know, "resting", so the end of codex's memory work`},
		"read, beside a memory in the first format": {answer: whole, seen: `{"older":true}`,
			unheard: "in codex's first format, in memories/, which its launch had not found it to use"},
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
				paths.codexRememberedControl(): c.control, paths.codexMemorySeen(): c.seen} {
				if said != "" {
					put(t, filepath.Dir(p), filepath.Base(p), said)
				}
			}
			put(t, paths.CodexHome(), threadsNote, "a changed note\n")
			if err := os.Remove(filepath.Join(paths.CodexHome(), codexSummariesDir, "a.md")); err != nil {
				t.Fatal(err)
			}
			take := takeThreads(t, r, box, room)
			wantTogether := []executorkeep.Together{{Path: codexMemoryDatabase, Digest: executorkeep.FileDigest(body),
				With: []string{"memories_v2/memory_summary.md", "memories_v2/rollout_summaries",
					"crewlet-memories_v2-baseline"},
				Again: []string{"memories_v2/rollout_summaries"}}}
			if c.why == "" {
				if len(take.Changes) != 2 || !reflect.DeepEqual(take.Together, wantTogether) {
					t.Errorf("the take came to %+v, want the note's change and the summary's removal, "+
						"with the database the run left alone", take)
				}
				if !strings.Contains(take.Unheard, c.unheard) || (c.unheard == "") != (take.Unheard == "") {
					t.Errorf("the take says %q was not read, want %q", take.Unheard, c.unheard)
				}
				return
			}
			threadsRefused(t, take, c.why, map[string]executorkeep.LeftOutReason{
				codexSummariesDir + "/a.md": executorkeep.LeftUntaken})
		})
	}
}

// mutedBox is a box that, once muted, answers no command naming of.
type mutedBox struct {
	sandbox.Sandbox
	muted bool
	of    string
}

func (b *mutedBox) Exec(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if b.muted && strings.Contains(cmd, b.of) {
		return sandbox.ExecResult{}, errors.New("the box did not answer")
	}
	return b.Sandbox.Exec(ctx, cmd, opts)
}

// WHAT NOTHING ANSWERED IS NEITHER KEPT NOR REFUSED: a box that stops answering
// once its files were taken, or a node with no room left to read the run's database
// in, leaves it unanswered, and asked again it is kept. One silent only on what else
// Codex's memory did there costs the log its words, never the memory.
//
// Mutations, each red: take either for Codex's refusal; refuse the memory for the words.
func TestAMemoryNothingAnsweredForIsAskedAgain(t *testing.T) {
	t.Parallel()
	body := threadsDatabase(t)
	for _, silent := range []string{"box", "room"} {
		t.Run(silent, func(t *testing.T) {
			t.Parallel()
			r, inner, _ := memoryBox(t)
			box, paths := &mutedBox{Sandbox: inner}, PathsFor(inner)
			free, full := (&storeRoom{}).memoryRoom(t.TempDir()), false
			room := func(ctx context.Context) (sandbox.SessionSpool, error) {
				if full {
					return sandbox.SessionSpool{}, errors.New("the node's spools are full")
				}
				return free(ctx)
			}
			launchThreads(t, r, inner, body, room)
			put(t, filepath.Dir(paths.codexRememberedAnswer()), filepath.Base(paths.codexRememberedAnswer()),
				`{"threads":1,"answered":1,"whole":true}`)
			put(t, paths.CodexHome(), codexMemoryDatabase, madeStore(t, codexOutputsTable, codexJobsTable,
				codexConsolidated(1796198500, ""), `INSERT INTO stage1_outputs
				(thread_id, source_updated_at, raw_memory, rollout_summary, generated_at, selected_for_phase2)
				VALUES ('`+rememberedA+`', 1796112000, 'words', '', 1, 1)`))
			take, err := r.takeRow(t.Context(), box, nil, room, threadsRow)
			if err != nil || len(take.Stores) != 1 {
				t.Fatalf("the take came to %+v (%v), want one that changed the database", take, err)
			}
			box.muted, full = silent == "box", silent == "room"
			if asked, err := take.Asked(t.Context()); !errors.Is(err, sandbox.ErrMemoryUnanswered) {
				t.Errorf("asked while the %s does not answer, the take came to %+v (%v), want no answer", silent, asked, err)
			}
			box.muted, full = false, false
			if asked, err := take.Asked(t.Context()); err != nil || len(asked.Stores) != 1 {
				t.Errorf("asked again, the take came to %+v (%v), want its database kept", asked, err)
			}
			box.muted, box.of = true, paths.codexMemorySeen()
			if asked, err := take.Asked(t.Context()); err != nil || len(asked.Stores) != 1 ||
				!strings.Contains(asked.Unheard, "could not be read: ") {
				t.Errorf("with what else it did unread, the take came to %+v (%v), want its database kept, saying so", asked, err)
			}
		})
	}
}

// A LAUNCH HANDS ITS RUN THE THREADS ITS MEMORY IS OF, and one that cannot
// read them still starts, its take keeping its note alone and saying why: no room on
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
			put(t, PathsFor(box).CodexHome(), codexSummariesDir+"/a.md", "a changed summary\n")
			threadsRefused(t, takeThreads(t, r, box, (&storeRoom{}).memoryRoom(t.TempDir())), c.why,
				map[string]executorkeep.LeftOutReason{codexSummariesDir + "/a.md": executorkeep.LeftUntaken})
		})
	}

	r, box, _ = memoryBox(t)
	if _, err = r.restoreRow(t.Context(), box, PathsFor(box), sandbox.RunRequest{Memory: &sandbox.HarnessMemory{
		Files: []sandbox.HarnessMemoryFile{{Path: codexSummariesDir + "/a.md", Content: "words\n"}}}}, noSetup,
		threadsRow); err != nil {
		t.Fatal(err)
	}
	put(t, PathsFor(box).CodexHome(), threadsNote, "a note\n")
	put(t, PathsFor(box).CodexHome(), codexSummariesDir+"/a.md", "a changed summary\n")
	threadsRefused(t, takeThreads(t, r, box, nil), "no database that names them",
		map[string]executorkeep.LeftOutReason{codexSummariesDir + "/a.md": executorkeep.LeftUntaken})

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
// consolidation of this run chose none it was handed, or a cut or failed one had
// removed the summary of each, the seat's memory stands. One that chose any is the
// run's, as is one whose threads were all past the age Codex chooses to AS THE RUN
// BEGAN; made way for as many as Codex keeps; that ended before the run; or that
// Codex's own reset emptied, no thread's row left. A database not kept, or missing,
// takes what is made from it, never the note.
//
// Mutations, each red: judge an earlier run's consolidation, or pass over one cut
// or failed; count a thread past its age, by the run's own use of it, by a limit not
// in force, past Codex's most or with no row; take a new one's choice for a handed
// one's; or keep a lost database's files.
func TestAMemoryItsHarnessEmptiedIsNotKept(t *testing.T) {
	t.Parallel()
	const thread, ended = 1796112000, 1796112100 // the thread's last time, and the consolidation the launch restored
	const day = 24 * 60 * 60
	body := threadsDatabase(t)
	left := func(job string, at, used, chosen, others int) string {
		return madeStore(t, codexOutputsTable, codexJobsTable, job, fmt.Sprintf(`INSERT INTO stage1_outputs
			(thread_id, source_updated_at, raw_memory, rollout_summary, generated_at, last_usage, selected_for_phase2)
			VALUES ('%s', %d, 'words', '', 1, NULLIF(%d, 0), %d), ('%s', %d, 'new', '', 2, NULL, %d)`,
			rememberedA, thread, used, chosen, rememberedB, at, others))
	}
	ran := func(at, chosen, others int) string { return left(codexConsolidated(at, ""), at, 0, chosen, others) }
	limits := func(said string) string { return `{"threads":1,"answered":1,` + said + `,"whole":true}` }
	const lost, none = "no summary of the 1 threads", "chose none of the 1 threads"
	for name, c := range map[string]struct {
		left, answer, why string
		gone              bool                       // the run left no summary of the thread
		named             executorkeep.LeftOutReason // why the database is left out, where not for the check's own
	}{
		"chosen":                           {left: ran(thread+day, 1, 1)},
		"none chosen":                      {left: ran(thread+day, 0, 0), why: none},
		"none chosen, its summary gone":    {left: ran(thread+day, 0, 0), gone: true, why: none},
		"a new one alone chosen":           {left: ran(thread+day, 0, 1), why: none},
		"no consolidation in this run":     {left: ran(ended, 0, 0)},
		"a failed one":                     {left: left(codexConsolidated(thread+day, "refused"), thread+day, 0, 0, 0)},
		"a failed one, its summary gone":   {left: left(codexConsolidated(thread+day, "refused"), thread+day, 0, 0, 0), gone: true, why: lost},
		"a cut one":                        {left: left(codexClaimed(thread+day), thread+day, 0, 0, 0)},
		"a cut one, its summary gone":      {left: left(codexClaimed(thread+day), thread+day, 0, 0, 0), gone: true, why: lost},
		"a cut one, past its age":          {left: left(codexClaimed(thread+31*day), thread+31*day, 0, 0, 0), gone: true},
		"past Codex's age":                 {left: ran(thread+31*day, 0, 1)},
		"past it, used by the run":         {left: left(codexConsolidated(thread+31*day, ""), thread+31*day, thread+31*day, 0, 1)},
		"within it":                        {left: ran(thread+29*day, 0, 1), why: none},
		"past a person's age":              {left: ran(thread+8*day, 0, 1), answer: limits(`"unused_days":7`)},
		"past Codex's bound on a person's": {left: ran(thread+400*day, 0, 1), answer: limits(`"unused_days":900`)},
		"past a person's most":             {left: ran(thread+day, 0, 1), answer: limits(`"most":1`)},
		"past Codex's bound on their most": {left: ran(thread+day, 0, 1), answer: limits(`"most":0`)},
		"within a person's most":           {left: ran(thread+day, 0, 1), answer: limits(`"most":2`), why: none},
		"a database not kept": {left: strings.Repeat("no store ", 200), why: "was not kept (store_refused)",
			named: executorkeep.LeftStoreRefused},
		"emptied by Codex's own reset":       {left: madeStore(t, codexOutputsTable, codexJobsTable), gone: true},
		"no database left":                   {why: "no database that names them"},
		"no database, and no summary either": {gone: true},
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
			gone, changes := []string{codexMemoryDatabase}, 2
			if c.gone {
				gone, changes = append(gone, codexSummariesDir+"/a.md"), 3
			}
			for _, p := range gone {
				if err := os.Remove(filepath.Join(paths.CodexHome(), p)); err != nil {
					t.Fatal(err)
				}
			}
			if c.left != "" {
				put(t, paths.CodexHome(), codexMemoryDatabase, c.left)
			}
			take := takeThreads(t, r, box, room)
			if c.why == "" {
				if len(take.Changes) != changes || take.Unheard != "" {
					t.Errorf("the take came to %+v, want the run's %d changes", take, changes)
				}
				for _, f := range take.Changes {
					if f.Path == codexMemoryDatabase && take.Together[0].Digest != f.Digest {
						t.Errorf("the take is kept with a database of digest %q, want the one it carries, %q",
							take.Together[0].Digest, f.Digest)
					}
				}
				return
			}
			left := map[string]executorkeep.LeftOutReason{codexMemoryDatabase: cmp.Or(c.named, executorkeep.LeftUntaken)}
			if c.gone {
				left[codexSummariesDir+"/a.md"] = executorkeep.LeftUntaken
			}
			threadsRefused(t, take, c.why, left)
		})
	}
}

// A THREAD CODEX DROPPED BESIDE OTHERS IT KEPT IS NAMED: one of the memory's own,
// young enough as the run began and that it did not refuse, though the rest is
// kept. A summary written anew under another name is its thread's still. Those
// the database holds no more are counted beside it.
//
// Mutations, each red: name none; name one Codex refused, or one past its age;
// tell a thread's summary by its path alone; or leave the deleted uncounted.
func TestAThreadCodexDroppedBesideOthersIsNamed(t *testing.T) {
	t.Parallel()
	const thread, day = 1796112000, 24 * 60 * 60
	handed := memoryHanded{Consolidated: thread, Threads: []handedThread{
		{ID: rememberedA, Used: thread, Text: codexSummariesDir + "/a.md"},
		{ID: rememberedB, Used: thread, Text: codexSummariesDir + "/b.md"},
		{ID: rememberedC, Used: thread - 40*day, Text: codexSummariesDir + "/c.md"}, {ID: rememberedD, Used: thread},
		{ID: codexThread, Used: thread}}}
	anew := "thread_id: " + rememberedB + "\n\nwords\n"
	of := func(job string, chosen ...string) string {
		rows := make([]string, len(handed.Threads)-1) // the last one deleted
		for i, h := range handed.Threads[:len(rows)] {
			rows[i] = fmt.Sprintf("('%s', %d, 'words', '', 1, %d)", h.ID, thread, strings.Count(strings.Join(chosen, " "), h.ID))
		}
		return madeStore(t, codexOutputsTable, codexJobsTable, job, `INSERT INTO stage1_outputs (thread_id,
			source_updated_at, raw_memory, rollout_summary, generated_at, selected_for_phase2) VALUES `+strings.Join(rows, ", "))
	}
	done, cut := codexConsolidated(thread+day, ""), codexClaimed(thread+day)
	for name, c := range map[string]struct {
		body, refused string
		texts         map[string]*string
		named         []string
	}{
		"every one young enough chosen": {body: of(done, rememberedA, rememberedB, rememberedD)},
		"two passed over":               {body: of(done, rememberedA), named: []string{rememberedB, rememberedD}},
		"one of them refused": {body: of(done, rememberedA), refused: rememberedB,
			named: []string{rememberedD}},
		"cut, one summary gone": {body: of(cut), texts: map[string]*string{codexSummariesDir + "/a.md": nil},
			named: []string{rememberedB}},
		"cut, one written anew": {body: of(cut), texts: map[string]*string{codexSummariesDir + "/a.md": nil,
			codexSummariesDir + "/b-anew.md": &anew}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, box, _ := memoryBox(t)
			paths := PathsFor(box)
			put(t, filepath.Dir(paths.codexRememberedAnswer()), filepath.Base(paths.codexRememberedAnswer()),
				`{"threads":4,"answered":3,"refused":1,"refused_ids":["`+c.refused+`"],"whole":true}`)
			said, err := codexThreadsChosen(t.Context(), box, paths, handed, memoryLeft{database: storedStore(c.body),
				texts: c.texts}, (&storeRoom{}).memoryRoom(t.TempDir()))
			if err != nil || (said != "") != (len(c.named) > 0) {
				t.Fatalf("the take is told %q (%v), want %v named", said, err, c.named)
			}
			if strings.Contains(said, "no longer holds 1 of the 5 the launch handed it") != (said != "") {
				t.Errorf("the take is told %q, want the one deleted counted", said)
			}
			for _, h := range handed.Threads {
				if strings.Contains(said, h.ID) != slices.Contains(c.named, h.ID) {
					t.Errorf("the take is told %q, want exactly %v named", said, c.named)
				}
			}
		})
	}
}

// A DATABASE THAT STANDS AS THE LAUNCH RESTORED IT IS KEPT, however many other
// files the take only counted: what became of it is the take's own word, never
// guessed from those. One that was not kept is refused for the take's own reason.
//
// Mutations, each red: take a database for lost where files were only counted;
// or give no reason but that it was not taken.
func TestADatabaseThatStandsIsNotTakenForLost(t *testing.T) {
	t.Parallel()
	_, box, _ := memoryBox(t)
	paths := PathsFor(box)
	put(t, filepath.Dir(paths.codexRememberedAnswer()), filepath.Base(paths.codexRememberedAnswer()),
		`{"threads":1,"answered":1,"whole":true}`)
	rec := memoryLaunch{Base: map[string]executorkeep.FileBase{codexMemoryDatabase: {}, codexSummariesDir + "/a.md": {}}}
	for became, c := range map[string]struct {
		came    map[string]executorkeep.LeftOutReason
		leftOut []executorkeep.LeftOut
		why     string // the reason the refusal gives, "" for none
	}{
		"stands":  {came: map[string]executorkeep.LeftOutReason{codexMemoryDatabase: ""}},
		"refused": {came: map[string]executorkeep.LeftOutReason{codexMemoryDatabase: executorkeep.LeftStoreRefused}, why: "store_refused"},
		"left out of the set": {leftOut: []executorkeep.LeftOut{{Path: codexMemoryDatabase, Why: executorkeep.LeftOverSet}},
			why: "over_set"},
		"never read": {why: "untaken"},
	} {
		take := sandbox.MemoryTake{LeftOut: executorkeep.LeftOuts{Files: c.leftOut, More: 3}}
		said, err := threadsRow.Threads.check(t.Context(), box, paths, rec, take, c.came, nil)
		if (err == nil) != (c.why == "") || err != nil && !strings.Contains(err.Error(), "("+c.why+")") || said != "" {
			t.Errorf("a database that was %s came to %q (%v), want it refused for %q", became, said, err, c.why)
		}
	}
}

// A LAUNCH AFTER A PERSON DELETED THE DATABASE IS READY: none of its threads are
// handed over, and what is left of the memory is kept as any. A set that holds
// files of threads and no database that names them, or whose database the launch
// did not put back, is not, and says which.
//
// Mutations, each red: take a set with no database for one that is not ready; or
// one whose threads nothing names for one that is.
func TestALaunchAfterItsDatabaseWasDeletedIsReady(t *testing.T) {
	t.Parallel()
	database, note := sandbox.HarnessMemoryFile{Path: codexMemoryDatabase}, sandbox.HarnessMemoryFile{Path: codexMemoryDir + "/MEMORY.md"}
	for name, c := range map[string]struct {
		files []sandbox.HarnessMemoryFile
		why   string
	}{
		"all of it deleted":          {},
		"the database and its files": {files: []sandbox.HarnessMemoryFile{note}},
		"a summary nothing names":    {files: []sandbox.HarnessMemoryFile{note, {Path: codexSummariesDir + "/a.md"}}, why: "no database that names them"},
		"a database never put back":  {files: []sandbox.HarnessMemoryFile{note, database}, why: "was not restored"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, box, _ := memoryBox(t)
			paths := PathsFor(box)
			why, err := codexMemoryThreads().ready(t.Context(), box, paths,
				sandbox.RunRequest{Memory: &sandbox.HarnessMemory{Files: c.files}}, &memoryLaunch{})
			if err != nil || (why == "") != (c.why == "") || !strings.Contains(why, c.why) {
				t.Fatalf("the launch is not ready for %q (%v), want %q", why, err, c.why)
			}
			if _, err = os.Stat(paths.CodexRemembered()); (err == nil) != (c.why == "") {
				t.Errorf("the threads are named to Codex: %v, want that where the launch is ready alone", err)
			}
		})
	}
}

// THE IDS A LAUNCH RECORDED ARE CHECKED AGAIN WHERE THEY ARE READ BACK.
//
// Mutation, red: use one as it stands.
func TestTheIDsALaunchRecordedAreCheckedWhereTheyAreReadBack(t *testing.T) {
	t.Parallel()
	for id, ok := range map[string]bool{rememberedA: true, strings.ToUpper(rememberedA): false, "": false,
		"{" + rememberedA + "}": false, rememberedA + "\n": false, "words": false} {
		ids, err := codexThreadIDs([]handedThread{{ID: rememberedB}, {ID: id}})
		if (err == nil) != ok || ok && !slices.Equal(ids, []string{rememberedB, id}) {
			t.Errorf("the id %q was read back as %v (%v)", id, ids, err)
		}
	}
}

// A DATABASE'S DELETE TAKES ALL THAT WAS MADE FROM IT, so no run is told again what
// a person deleted, and never a note they asked for, nor the index another format
// keeps; any other file's takes its own alone.
//
// Mutations, each red: name nothing; name the threads' own files alone; or name
// the memory's whole directory.
func TestADeletedDatabaseNamesTheFilesThatGoWithIt(t *testing.T) {
	t.Parallel()
	for path, want := range map[string][]string{codexMemoryDatabase: {"memories_v2/memory_summary.md",
		"memories_v2/rollout_summaries", "crewlet-memories_v2-baseline"}, codexFirstDatabase: {"memories/memory_summary.md",
		"memories/MEMORY.md", "memories/raw_memories.md", "memories/skills", "memories/rollout_summaries",
		"crewlet-memories-baseline"}, threadsNote: nil} {
		if got := threadsRow.goesWith(path); !slices.Equal(got, want) {
			t.Errorf("with %s goes %q, want %q", path, got, want)
		}
	}
	for _, path := range []string{threadsNote, "memories_v2/MEMORY.md"} {
		if threadsRow.together(memoryLaunch{}, nil)[0].Holds(path) {
			t.Errorf("%s is kept with the database, want it kept for itself", path)
		}
	}
	if got := (memoryStore{}).goesWith(codexMemoryDatabase); got != nil {
		t.Errorf("a memory of no thread names %q", got)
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
	row := rememberedA + "\t202612010800.00\t2026/12/02/rollout-2026-12-02T09-10-11-" + rememberedA + ".jsonl\t{}\n"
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
				put(t, paths.CodexSessions(), "2026", "a file where the directory goes")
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
