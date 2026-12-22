package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// memoryThreads is a harness that keeps its memory only of threads the box has
// a session of, so a launch has it read them ([memoryStore.Threads]). ONE THAT
// DROPS A THREAD DROPS WHAT IT LEARNED THERE, which a take cannot tell from
// the run's own change, so a take keeps nothing it has reason to doubt.
type memoryThreads struct {
	// Store is the stored path of the database naming the threads, Texts the
	// stored directory holding a file of each, and File where the launch leaves
	// the run's script what Ready made of them.
	Store, Texts string
	File         func(Paths) string

	// Ready is File's content for the set mem, whose database a launch
	// restored, and what a take needs of it: read in room.
	Ready func(ctx context.Context, paths Paths, mem *sandbox.HarnessMemory, room sandbox.MemoryRoom) (string,
		memoryHanded, error)

	// Kept is why the harness may have dropped threads nobody removed, nil
	// where it read them, and what it did not read where it read the others:
	// words for the log, empty for none.
	Kept func(ctx context.Context, box sandbox.Sandbox, paths Paths, handed memoryHanded) (string, error)

	// Chosen is why the database the run left, read in room, shows that the
	// harness dropped the threads it was handed, nil where it does not.
	Chosen func(ctx context.Context, box sandbox.Sandbox, paths Paths, handed memoryHanded,
		database sandbox.HarnessMemoryFile, room sandbox.MemoryRoom) error
}

// memoryHanded is what a launch handed its run of a memory's threads, as its
// record keeps it for the take.
type memoryHanded struct {
	// Threads is each one's id, and Unread how many the database names in a
	// form this build does not read.
	Threads []string `json:"threads,omitempty"`
	Unread  int      `json:"unread,omitempty"`

	// Consolidated is when the harness had last consolidated the memory, in
	// the seconds its database states, 0 for never.
	Consolidated int64 `json:"consolidated,omitempty"`
}

// ready writes File for a launch that restored mem as rec records, answering
// why the harness cannot be handed the threads, "" where it is. THE LAUNCH
// GOES ON EITHER WAY: the run reads its memory, and only its take keeps none
// ([memoryLaunch.Unready]). An error is the launch's own end.
func (m *memoryThreads) ready(ctx context.Context, box sandbox.Sandbox, paths Paths, req sandbox.RunRequest,
	rec *memoryLaunch) (string, error) {
	var stored, texts bool
	for _, f := range req.Memory.Files {
		stored, texts = stored || f.Path == m.Store, texts || path.Dir(f.Path) == m.Texts
	}
	content := ""
	switch _, restored := rec.Base[m.Store]; {
	case !stored && texts:
		return "the seat's memory holds files of them and no database that names them", nil
	case stored && !restored:
		return "the database that names them was not restored", nil
	case stored && req.MemoryRoom == nil:
		return "this launch was given no room to read them in", nil
	case stored:
		read, cancel := context.WithTimeout(ctx, memoryThreadsWait)
		defer cancel()
		var err error
		if content, rec.Handed, err = m.Ready(read, paths, req.Memory, req.MemoryRoom); err != nil {
			return "they could not be read: " + err.Error(), ctx.Err()
		}
	}
	if err := box.WriteFile(ctx, m.File(paths), []byte(content)); err != nil {
		return "", fmt.Errorf("executor: naming the threads the seat's memory is of: %w", err)
	}
	return "", nil
}

// whole is why take, of the job rec launched, holds no memory to keep, nil
// where it does: a database it could not keep, whose files would name threads
// the next launch hands nobody, or one that shows them dropped ([memoryThreads.Chosen]).
func (m *memoryThreads) whole(ctx context.Context, box sandbox.Sandbox, paths Paths, rec memoryLaunch,
	take sandbox.MemoryTake, room sandbox.MemoryRoom) error {
	if room == nil {
		return nil // of a job that still runs, of which nothing is kept
	}
	for _, f := range take.LeftOut.Files {
		if f.Path == m.Store {
			return fmt.Errorf("executor: the database of the threads the memory is of was not kept (%s), so none "+
				"of the memory is", f.Why)
		}
	}
	_, had := rec.Base[m.Store]
	had = had && take.LeftOut.More == 0 // the database may be among those only counted
	texts, database := false, false
	for _, c := range take.Changes {
		switch {
		case c.Path == m.Store && c.Digest == "":
			had = false
		case c.Path == m.Store:
			database = true
		case path.Dir(c.Path) == m.Texts && c.Digest != "":
			texts = true
		}
	}
	for p := range rec.Base {
		texts = texts || path.Dir(p) == m.Texts
	}
	switch store := take.Stores[m.Store]; {
	case !had && !database && texts:
		return errors.New("executor: the run left files of the threads its memory is of and no database that " +
			"names them, so none of the memory is kept")
	case database && len(rec.Handed.Threads) > 0:
		if err := m.Chosen(ctx, box, paths, rec.Handed, sandbox.HarnessMemoryFile{Path: m.Store, Store: store},
			room); err != nil {
			return fmt.Errorf("executor: %w", err)
		}
	}
	return nil
}

// memoryThreadsWait bounds a launch's reading of those threads, its wait for
// this node's room included: 15 s, since a run waits for it to start, where the
// reading itself takes well under one and room others hold may take a minute
// to come back.
const memoryThreadsWait = 15 * time.Second

// codexMemoryThreads is Codex's ([codexRememberedThread]).
func codexMemoryThreads() *memoryThreads {
	return &memoryThreads{Store: codexMemoryDatabase, Texts: codexSummariesDir, File: Paths.CodexRemembered,
		Ready: codexThreadsReady, Kept: codexThreadsKept, Chosen: codexThreadsChosen}
}

// codexSummariesDir holds, under Codex's home, a summary of each thread its
// memory is of.
const codexSummariesDir = "memories_v2/rollout_summaries"

func codexThreadsReady(ctx context.Context, paths Paths, mem *sandbox.HarnessMemory, room sandbox.MemoryRoom) (string,
	memoryHanded, error) {
	var summaries []string
	var database sandbox.HarnessMemoryFile
	for _, f := range mem.Files {
		switch {
		case f.Path == codexMemoryDatabase:
			database = f
		case path.Dir(f.Path) == codexSummariesDir:
			summaries = append(summaries, f.Content)
		}
	}
	if database.Store == nil {
		return "", memoryHanded{}, errors.New("the seat's stored copy of the database is no store")
	}
	rows, err := readStore(ctx, database, room, codexRememberedQuery)
	if err != nil {
		return "", memoryHanded{}, err
	}
	threads, handed := codexRememberedThreads(rows), memoryHanded{}
	if handed.Unread = len(rows) - len(threads); handed.Unread > 0 && len(threads) == 0 {
		return "", memoryHanded{}, fmt.Errorf("the database names %d in a form this build does not read", len(rows))
	}
	for i, t := range threads {
		handed.Threads = append(handed.Threads, t.id)
		if i == 0 {
			handed.Consolidated = t.consolidated
		}
	}
	return codexRemembered(paths, threads, summaries), handed, nil
}

// codexRememberedAnswer is what the note helper's codex-remember said of the
// threads, and codexRememberedControl what it said of the run's own.
func (p Paths) codexRememberedAnswer() string  { return p.WorkDir() + "/codex-remembered-answer" }
func (p Paths) codexRememberedControl() string { return p.WorkDir() + "/codex-remembered-control" }

// codexRememberIDs is the threads codex-remember is asked for, a line each: its
// id, and past a tab whether the launch placed its file or the home held one.
func (p Paths) codexRememberIDs() string { return p.WorkDir() + "/codex-remember-ids" }

// codexAnswered is codex-remember's report (internal/notehelper).
type codexAnswered struct {
	Threads       int      `json:"threads"`
	Answered      int      `json:"answered"`
	Refused       int      `json:"refused"`
	Placed        int      `json:"placed"`
	PlacedRefused int      `json:"placed_refused"`
	Refusal       string   `json:"refusal"`
	RefusedIDs    []string `json:"refused_ids"`
	UnusedDays    *int64   `json:"unused_days"`
	Stopped       string   `json:"stopped"`
	Whole         bool     `json:"whole"`
}

// codexThreadsKept is [memoryThreads.Kept] for Codex. Whole is kept. SO IS ONE
// WHOSE EVERY THREAD CODEX REFUSED FROM A FILE OF ITS OWN, where it then
// answered for the run's own: it has the request, so each refusal was that
// thread's, and a memory of threads Codex cannot read must not stand unkept at
// every run. Never one that refused every file THE LAUNCH wrote: those are no
// thread's own fault, but a form this Codex does not read, or files gone since.
func codexThreadsKept(ctx context.Context, box sandbox.Sandbox, paths Paths, handed memoryHanded) (string, error) {
	said, err := readCodexAnswered(ctx, box, paths, paths.codexRememberedAnswer())
	if err != nil {
		return "", err
	}
	kept, why := said.Whole, said.Stopped
	switch {
	case kept || why != "":
	case said.Placed > 0 && said.PlacedRefused == said.Placed:
		why = fmt.Sprintf("it refused each of the %d session files the launch wrote, %s", said.Placed, said.Refusal)
	case said.Refused > 0 && said.Refused == said.Threads:
		own, err := readCodexAnswered(ctx, box, paths, paths.codexRememberedControl())
		if err != nil {
			return "", err
		}
		kept, why = own.Whole && own.Answered > 0, "it refused every one, "+said.Refusal
	default:
		why = "the run ended before it was asked"
	}
	if !kept {
		return "", fmt.Errorf("codex answered for %d of the %d threads the memory is of (%s), so it may drop what "+
			"nobody removed", said.Answered, said.Threads, firstLine(why, transcriptDetailLimit))
	}
	var lost []string
	if said.Refused > 0 {
		named := strings.Join(said.RefusedIDs, ", ")
		if more := said.Refused - len(said.RefusedIDs); more > 0 {
			named += fmt.Sprintf(" and %d more", more)
		}
		lost = append(lost, fmt.Sprintf("codex refused %d of the %d threads the memory is of, and may drop what it "+
			"learned there: %s (the first: %s)", said.Refused, said.Threads, named,
			firstLine(said.Refusal, transcriptDetailLimit)))
	}
	if handed.Unread > 0 {
		lost = append(lost, fmt.Sprintf("the seat's stored database names %d more in a form this build does not read",
			handed.Unread))
	}
	return strings.Join(lost, "; "), nil
}

// codexUnusedDays is Codex 0.171.0's default of memories.max_unused_days: how
// long since a thread was last used, or last went on, its consolidation still
// chooses it. codex-remember says what is in force where a person set another.
const codexUnusedDays = 30

// codexThreadsChosen is [memoryThreads.Chosen] for Codex: a consolidation that
// finished in this run and chose none of the threads it was handed, though one
// is recent enough for it. JUDGED BY WHAT CAME OUT, so it holds whatever kept
// Codex from choosing them. One whose every thread is past its age passes them
// over by right, and is kept: held, that memory would stand still for good.
func codexThreadsChosen(ctx context.Context, box sandbox.Sandbox, paths Paths, handed memoryHanded,
	database sandbox.HarnessMemoryFile, room sandbox.MemoryRoom) error {
	said, err := readCodexAnswered(ctx, box, paths, paths.codexRememberedAnswer())
	if err != nil {
		return err
	}
	days := int64(codexUnusedDays)
	if said.UnusedDays != nil {
		days = *said.UnusedDays
	}
	rows, err := readStore(ctx, database, room, codexChosenQuery(handed.Threads, days))
	if err != nil {
		return fmt.Errorf("whether codex kept the threads the memory is of could not be read: %w", err)
	}
	var n [3]int64 // when it last consolidated, the threads it could choose, and those it chose
	if len(rows) != 1 || len(rows[0]) != len(n) {
		return errors.New("whether codex kept the threads the memory is of could not be read")
	}
	for i, v := range rows[0] {
		if n[i], err = strconv.ParseInt(v, 10, 64); err != nil {
			return fmt.Errorf("whether codex kept the threads the memory is of could not be read: %w", err)
		}
	}
	if n[0] == 0 || n[0] == handed.Consolidated || n[1] == 0 || n[2] > 0 {
		return nil
	}
	return fmt.Errorf("codex consolidated the memory and chose none of the %d threads it is of, so it dropped what "+
		"nobody removed", n[1])
}

// readCodexAnswered reads a report the run's script left at p, an empty one
// where it left none or what stands there is no report.
func readCodexAnswered(ctx context.Context, box sandbox.Sandbox, paths Paths, p string) (codexAnswered, error) {
	raw, err := readIfAny(ctx, box, paths, p)
	if err != nil {
		return codexAnswered{}, err
	}
	var said codexAnswered
	if err = json.Unmarshal(raw, &said); err != nil {
		return codexAnswered{}, nil //nolint:nilerr // what a run left there that is no report says nothing was asked
	}
	return said, nil
}

// codexRememberWait bounds the whole of codex-remember, which a run waits for
// before its thread starts: 30 s, where the most threads a set's files allow
// took 2.4 s in a kept home (1,021 of them, 0.171.0). It grows with about their
// square, 4,093 taking 86.8 s, so their number is bounded too
// ([codexRememberedQuery]).
const codexRememberWait = 30 * time.Second

// codexPlaceThreads is the part of a run's script that places the files of the
// threads its memory is of, before the server starts, cm then set; a run whose
// files cannot be written says so in the answer's place and goes on.
func codexPlaceThreads(paths Paths) string {
	answer := shellword.Quote(paths.codexRememberedAnswer())
	return `cm=; if [ -f ` + shellword.Quote(paths.CodexRemembered()) + ` ]; then if
` + codexRemember(paths) + `then cm=1; else echo '{"stopped":"their session files could not be written in the box"}' > ` + answer + `; fi; fi
`
}

// codexAskThreads is the part that then has Codex read each, once it is signed
// in and before the run's thread starts, and never stops the run.
func codexAskThreads(paths Paths) string {
	return `if [ -n "$cm" ]; then
` + codexRememberAsk(paths, paths.codexRememberedAnswer(), "endbefore") + `fi
`
}

// codexAskOwnThread is the part that asks for the run's own thread once the
// run is over, where Codex refused every thread and the launch had written the
// file of none ([codexThreadsKept]).
func codexAskOwnThread(paths Paths) string {
	return `if [ -n "$cm" ] && [ -n "$tid" ] && [ -z "$endasked" ] && ` +
		`grep -q '"answered":0,"refused":[1-9][0-9]*,"placed":0,.*"whole":false' ` + shellword.Quote(paths.codexRememberedAnswer()) + `; then
printf '%s\n' "$tid" > ` + shellword.Quote(paths.codexRememberIDs()) + `
` + codexRememberAsk(paths, paths.codexRememberedControl(), "break") + `fi
`
}

// codexRememberAsk runs codex-remember over the threads the script named, its
// report at answer, in the background, so an end request is taken while it
// waits; then runs ended.
func codexRememberAsk(paths Paths, answer, ended string) string {
	raw, _ := json.Marshal(map[string]any{"socket": paths.CodexSocket(),
		"wait_seconds": waitSeconds(codexRememberWait), "threads": paths.codexRememberIDs()}) // strings and ints cannot fail to encode
	return `printf '%s\n' ` + shellword.Quote(string(raw)) + ` > "$rr/codex-remember.json"
"$rh" -adapter codex-remember -config "$rr/codex-remember.json" < /dev/null > ` + shellword.Quote(answer) + ` &
cpid=$!
while kill -0 "$cpid" 2> /dev/null; do [ -z "$endasked" ] || { end "$cpid"; ` + ended + `; }; sleep 0.1; done
wait "$cpid" || :
`
}
