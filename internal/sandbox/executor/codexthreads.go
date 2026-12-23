package executor

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// memoryThreads is a harness that keeps its memory only of threads the box has
// a session of, so a launch has it read them ([memoryStore.Threads]). ONE THAT
// DROPS A THREAD DROPS WHAT IT LEARNED THERE, which a take cannot tell from
// the run's own change, so where a take has reason to doubt it keeps neither the
// database nor what is made from it, and every other file as it would.
type memoryThreads struct {
	// Formats is each form the harness keeps such a memory in, a database and
	// the files made from it, apart from every other's.
	Formats []threadsFormat

	// File is where the launch leaves the run's script what Ready made of the
	// threads.
	File func(Paths) string

	// Ready is File's content for the set mem, whose databases of formats a
	// launch restored, and what a take needs of each, by its Store: read in room.
	Ready func(ctx context.Context, paths Paths, mem *sandbox.HarnessMemory, formats []threadsFormat,
		room sandbox.MemoryRoom) (string, map[string]memoryHanded, error)

	// Kept is why the harness may have dropped threads nobody removed, nil
	// where it read them, and what it did not read where it read the others:
	// words for the log, empty for none.
	Kept func(ctx context.Context, box sandbox.Sandbox, paths Paths, rec memoryLaunch) (string, error)

	// Chosen is why what the run left of one format, its database read in room,
	// shows that the harness dropped the threads it was handed, nil where it does
	// not, and the ones it dropped where it kept others: words for the log, empty
	// for none.
	Chosen func(ctx context.Context, box sandbox.Sandbox, paths Paths, handed memoryHanded, left memoryLeft,
		room sandbox.MemoryRoom) (string, error)
}

// threadsFormat is one form of a memory of threads.
type threadsFormat struct {
	// Store is the stored path of the database naming the threads, and Texts the
	// stored directory holding a file of each.
	Store, Texts string

	// With is what of the memory means nothing without Store, Texts within it:
	// each a file or a directory, stored ([executorkeep.Together]), which the
	// harness makes from Store, and never one that holds words from elsewhere.
	// Texts it writes again.
	With []string
}

// usedIn is each format the launch rec records restored and takes.
func (m *memoryThreads) usedIn(rec memoryLaunch) []threadsFormat {
	return slices.DeleteFunc(slices.Clone(m.Formats), func(f threadsFormat) bool {
		return slices.Contains(rec.Unused, f.Store)
	})
}

// MemoryGoesWith is what of harness's memory means nothing without the file at
// path, none for most, each a file or a directory: all made from the database
// that names the threads. A PERSON WHO DELETES THE ONE DELETES ALL OF IT: the
// next run would still be told what they deleted by the files left, or with a
// thread's left alone be handed no threads ([memoryThreads.ready]) and have
// none of them kept. A note they asked for is not made from it, and stays.
func MemoryGoesWith(harness, path string) []string {
	row, _ := memoryOf(harness)
	return row.goesWith(path)
}

func (row memoryStore) goesWith(path string) []string {
	if row.Threads == nil {
		return nil
	}
	for _, f := range row.Threads.Formats {
		if f.Store == path {
			return f.With
		}
	}
	return nil
}

// together is each database files of row's memory mean nothing without, for a take
// of the launch rec that makes changes: none for most.
func (row memoryStore) together(rec memoryLaunch, changes []executorkeep.FileChange) []executorkeep.Together {
	if row.Threads == nil {
		return nil
	}
	var out []executorkeep.Together
	for _, f := range row.Threads.usedIn(rec) {
		digest := rec.Base[f.Store].Digest
		for _, c := range changes {
			if c.Path == f.Store {
				digest = c.Digest
			}
		}
		out = append(out, executorkeep.Together{Path: f.Store, Digest: digest, With: f.With, Again: []string{f.Texts}})
	}
	return out
}

// memoryHanded is what a launch handed its run of a memory's threads, as its
// record keeps it for the take.
type memoryHanded struct {
	// Threads is each one handed, and Unread how many the database names in a
	// form this build does not read.
	Threads []handedThread `json:"threads,omitempty"`
	Unread  int            `json:"unread,omitempty"`

	// Consolidated is when the harness had last consolidated the memory, in
	// the seconds its database states, 0 for never.
	Consolidated int64 `json:"consolidated,omitempty"`
}

// handedThread is one thread handed: its id, the time the harness told its age
// by AS THE LAUNCH READ IT, in seconds, since a run that uses the memory makes an
// old thread new; and its file under [threadsFormat.Texts], stored, "" for none.
type handedThread struct {
	ID   string `json:"id"`
	Used int64  `json:"used"`
	Text string `json:"text,omitempty"`
}

// memoryLeft is what a run left of a memory of threads: its database, and each
// file standing under [threadsFormat.Texts] by its stored path, its content
// where the run wrote it, nil where it is the launch's own.
type memoryLeft struct {
	database sandbox.HarnessMemoryFile
	texts    map[string]*string
}

// ready writes File for a launch that restored mem as rec records, answering
// why the harness cannot be handed the threads, "" where it is. THE LAUNCH
// GOES ON EITHER WAY: the run reads its memory, and only its take keeps none of
// what is made from them ([memoryLaunch.Unready]). An error is the launch's own end.
func (m *memoryThreads) ready(ctx context.Context, box sandbox.Sandbox, paths Paths, req sandbox.RunRequest,
	rec *memoryLaunch) (string, error) {
	var stored []threadsFormat
	for _, format := range m.usedIn(*rec) {
		var database, texts bool
		for _, f := range req.Memory.Files {
			database, texts = database || f.Path == format.Store, texts || path.Dir(f.Path) == format.Texts
		}
		switch _, restored := rec.Base[format.Store]; {
		case !database && texts:
			return "the seat's memory holds files of them and no database that names them", nil
		case database && !restored:
			return "the database that names them was not restored", nil
		case database:
			stored = append(stored, format)
		}
	}
	content := ""
	if len(stored) > 0 {
		if req.MemoryRoom == nil {
			return "this launch was given no room to read them in", nil
		}
		read, cancel := context.WithTimeout(ctx, memoryThreadsWait)
		defer cancel()
		var err error
		if content, rec.Handed, err = m.Ready(read, paths, req.Memory, stored, req.MemoryRoom); err != nil {
			return "they could not be read: " + err.Error(), ctx.Err()
		}
	}
	if err := box.WriteFile(ctx, m.File(paths), []byte(content)); err != nil {
		return "", fmt.Errorf("executor: naming the threads the seat's memory is of: %w", err)
	}
	return "", nil
}

// check is [sandbox.MemoryTake]'s Check for take, of the job rec launched:
// whether it was handed the threads, what it said it read, then what the run
// left of each format it was given. ONE ANSWER FOR ALL OF THEM: the harness was
// asked for their threads together.
func (m *memoryThreads) check(ctx context.Context, box sandbox.Sandbox, paths Paths, rec memoryLaunch,
	take sandbox.MemoryTake, came map[string]executorkeep.LeftOutReason, room sandbox.MemoryRoom) (string, error) {
	if rec.Unready != "" {
		return "", fmt.Errorf("executor: the launch could not hand the harness the threads its memory is of: %s",
			rec.Unready)
	}
	unread, err := m.Kept(ctx, box, paths, rec)
	if err != nil {
		return "", fmt.Errorf("executor: %w", err)
	}
	said := []string{unread}
	for _, f := range m.usedIn(rec) {
		dropped, err := m.checkFormat(ctx, box, paths, rec, f, take, came, room)
		if err != nil {
			return "", err
		}
		said = append(said, dropped)
	}
	return strings.Join(slices.DeleteFunc(said, func(s string) bool { return s == "" }), "; "), nil
}

// checkFormat is check of one format. A database the take did not keep, for why
// in came, would leave files naming threads the next launch hands nobody.
func (m *memoryThreads) checkFormat(ctx context.Context, box sandbox.Sandbox, paths Paths, rec memoryLaunch,
	format threadsFormat, take sandbox.MemoryTake, came map[string]executorkeep.LeftOutReason,
	room sandbox.MemoryRoom) (string, error) {
	left := memoryLeft{database: sandbox.HarnessMemoryFile{Path: format.Store, Store: take.Stores[format.Store]},
		texts: map[string]*string{}}
	for p := range rec.Base {
		if path.Dir(p) == format.Texts {
			left.texts[p] = nil
		}
	}
	_, had := rec.Base[format.Store]
	for _, c := range take.Changes {
		switch {
		case c.Path == format.Store:
			had = c.Digest != ""
		case path.Dir(c.Path) != format.Texts:
		case c.Digest == "":
			delete(left.texts, c.Path)
		default:
			left.texts[c.Path] = c.Captured
		}
	}
	why, lost := came[format.Store]
	for _, f := range take.LeftOut.Files {
		if f.Path == format.Store {
			why, lost = f.Why, true
		}
	}
	switch {
	case left.database.Store != nil:
	case lost && why != "" || !lost && had:
		return "", fmt.Errorf("executor: the database of the threads the memory is of was not kept (%s), so nothing "+
			"made from it is", cmp.Or(why, executorkeep.LeftUntaken))
	case lost:
		return "", nil // it stands as the launch restored it, so the harness consolidated nothing
	case len(left.texts) > 0:
		return "", errors.New("executor: the run left files of the threads its memory is of and no database that " +
			"names them, so none of those is kept")
	}
	handed := rec.Handed[format.Store]
	if left.database.Store == nil || len(handed.Threads) == 0 {
		return "", nil
	}
	dropped, err := m.Chosen(ctx, box, paths, handed, left, room)
	if err != nil {
		return "", fmt.Errorf("executor: %w", err)
	}
	return dropped, nil
}

// memoryThreadsWait bounds a launch's reading of those threads, its wait for
// this node's room included: 15 s, since a run waits for it to start, where the
// reading itself takes well under one and room others hold may take a minute
// to come back.
const memoryThreadsWait = 15 * time.Second

// codexMemoryThreads is Codex's ([codexRememberedThread]). With is what its
// consolidation makes, as 0.171.0's source has it: what its agent writes, each
// thread's own summary, and the baseline it tells changes by; in the first format
// the agent's notes and skills and the threads' raw notes too. Not the notes a
// person asked for (extensions/ad_hoc/notes), which it only reads, and all a run
// is told to write.
func codexMemoryThreads() *memoryThreads {
	return &memoryThreads{Formats: []threadsFormat{
		{Store: codexMemoryDatabase, Texts: codexSummariesDir,
			With: []string{codexMemoryDir + "/memory_summary.md", codexSummariesDir, codexBaselineFile}},
		{Store: codexFirstDatabase, Texts: codexFirstSummariesDir,
			With: []string{codexFirstMemoryDir + "/memory_summary.md", codexFirstMemoryDir + "/MEMORY.md",
				codexFirstMemoryDir + "/raw_memories.md", codexFirstMemoryDir + "/skills", codexFirstSummariesDir,
				codexFirstBaselineFile}},
	}, File: Paths.CodexRemembered, Ready: codexThreadsReady, Kept: codexThreadsKept, Chosen: codexThreadsChosen}
}

// codexSummariesDir holds, under Codex's home, a summary of each thread its
// memory is of, and codexFirstSummariesDir those of its first format.
const (
	codexSummariesDir      = codexMemoryDir + "/rollout_summaries"
	codexFirstSummariesDir = codexFirstMemoryDir + "/rollout_summaries"
)

func codexThreadsReady(ctx context.Context, paths Paths, mem *sandbox.HarnessMemory, formats []threadsFormat,
	room sandbox.MemoryRoom) (string, map[string]memoryHanded, error) {
	var summaries []string
	var all []codexRememberedThread
	at, out := map[string]int{}, map[string]memoryHanded{}
	for _, format := range formats {
		texts := map[string]string{} // each thread's summary, by its stored path
		var database sandbox.HarnessMemoryFile
		for _, f := range mem.Files {
			switch {
			case f.Path == format.Store:
				database = f
			case path.Dir(f.Path) == format.Texts:
				summaries = append(summaries, f.Content)
				texts[readCodexSummaryHead(f.Content).thread] = f.Path
			}
		}
		if database.Store == nil {
			return "", nil, errors.New("the seat's stored copy of the database is no store")
		}
		rows, err := readStore(ctx, database, room, codexRememberedQuery)
		if err != nil {
			return "", nil, err
		}
		threads, handed := codexRememberedThreads(rows), memoryHanded{}
		if handed.Unread = len(rows) - len(threads); handed.Unread > 0 && len(threads) == 0 {
			return "", nil, fmt.Errorf("the database names %d in a form this build does not read", len(rows))
		}
		for i, t := range threads {
			handed.Threads = append(handed.Threads, handedThread{ID: t.id, Used: t.used, Text: texts[t.id]})
			if i == 0 {
				handed.Consolidated = t.consolidated
			}
			// A THREAD OF BOTH FORMATS GETS ONE FILE, of the older of the two times:
			// Codex summarises a thread again whose file is newer than its row, and
			// the file has nothing to summarise.
			if j, both := at[t.id]; !both {
				at[t.id], all = len(all), append(all, t)
			} else if t.last.Before(all[j].last) {
				all[j].last = t.last
			}
		}
		out[format.Store] = handed
	}
	return codexRemembered(paths, all, summaries), out, nil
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
	Most          *int64   `json:"most"`
	Stopped       string   `json:"stopped"`
	Whole         bool     `json:"whole"`
}

// codexSeen is what a run's wait for Codex's memory found that its take keeps
// nothing of ([codexMemoriesWait]), in words: work on a memory in Codex's first
// format, by the jobs Codex recorded of it, where the launch had that one unused, or
// what it knew nothing of, which is
// why the run's spend is marked. A run torn down before that is marked cut instead.
// WORDS FOR THE LOG ALONE, so a box that does not answer costs the memory nothing.
func codexSeen(ctx context.Context, box sandbox.Sandbox, paths Paths, unused []string) []string {
	raw, err := readIfAny(ctx, box, paths, paths.codexMemorySeen())
	if err != nil {
		return []string{"what else codex's memory did in the box could not be read: " + firstLine(err.Error(), transcriptDetailLimit)}
	}
	var seen struct {
		Older bool   `json:"older"`
		Store string `json:"store"`
		State string `json:"state"`
	}
	_ = json.Unmarshal(raw, &seen) // what a run left there that is no report says nothing
	const cannot = "so the end of codex's memory work could not be told, and the run's spend is marked"
	var said []string
	if seen.Older && slices.Contains(unused, codexFirstMemoryDir) {
		said = append(said, "the run kept memory in codex's first format, in "+codexFirstMemoryDir+"/, which its launch "+
			"had not found it to use, so that stays in its box")
	}
	switch {
	case seen.Store != "":
		said = append(said, fmt.Sprintf("codex's home holds a memory database this build does not know, %q, %s",
			firstLine(seen.Store, transcriptDetailLimit), cannot))
	case seen.State != "":
		said = append(said, fmt.Sprintf("codex says a job of its memory is in a state this build does not know, %q, %s",
			firstLine(seen.State, transcriptDetailLimit), cannot))
	}
	return said
}

// codexThreadsKept is [memoryThreads.Kept] for Codex. Whole is kept. SO IS ONE
// WHOSE EVERY THREAD CODEX REFUSED FROM A FILE OF ITS OWN, where it then
// answered for the run's own: it has the request, so each refusal was that
// thread's, and a memory of threads Codex cannot read must not stand unkept at
// every run. Never one that refused every file THE LAUNCH wrote: those are no
// thread's own fault, but a form this Codex does not read, or files gone since.
func codexThreadsKept(ctx context.Context, box sandbox.Sandbox, paths Paths, rec memoryLaunch) (string, error) {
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
		lost = append(lost, fmt.Sprintf("codex refused %d of the %d threads the memory is of, and may drop what it "+
			"learned there: %s (the first: %s)", said.Refused, said.Threads, namedThreads(said.RefusedIDs, said.Refused),
			firstLine(said.Refusal, transcriptDetailLimit)))
	}
	unread := 0
	for _, handed := range rec.Handed {
		unread += handed.Unread
	}
	if unread > 0 {
		lost = append(lost, fmt.Sprintf("the seat's stored database names %d more in a form this build does not read",
			unread))
	}
	return strings.Join(append(lost, codexSeen(ctx, box, paths, rec.Unused)...), "; "), nil
}

// namedThreads is the first of ids, of many in all, as words.
func namedThreads(ids []string, many int) string {
	const most = 64
	named := ids[:min(len(ids), most)]
	words := strings.Join(named, ", ")
	if more := many - len(named); more > 0 {
		words += fmt.Sprintf(" and %d more", more)
	}
	return words
}

// Codex 0.171.0's defaults of memories.max_unused_days, how long since a thread
// was last used, or last went on, its consolidation still chooses it, and of
// memories.max_raw_memories_for_consolidation, how many it chooses at most; and
// the bounds it holds each to. codex-remember says what a person set.
const (
	codexUnusedDays    = 30
	codexUnusedDaysMax = 365
	codexMost          = 256
	codexMostMax       = 4096
)

// codexThreadIDs is the ids a launch's record names, each checked again here,
// where it comes back out of the box and becomes part of a query.
func codexThreadIDs(threads []handedThread) ([]string, error) {
	ids := make([]string, len(threads))
	for i, t := range threads {
		id, err := uuid.Parse(t.ID)
		if err != nil || id.String() != t.ID {
			return nil, errors.New("the box's record names a thread the memory is of by no id")
		}
		ids[i] = t.ID
	}
	return ids, nil
}

// codexHeldThreads is what a Codex database says of the threads a launch handed
// ([codexHeldQuery]).
type codexHeldThreads struct {
	chosen                    map[string]bool // each it holds, and whether it was chosen
	total, consolidated, last int64
}

// readCodexHeld is database read for ids in room.
func readCodexHeld(ctx context.Context, database sandbox.HarnessMemoryFile, room sandbox.MemoryRoom,
	ids []string) (codexHeldThreads, error) {
	rows, err := readStore(ctx, database, room, codexHeldQuery(ids))
	var refused *storeRefusal
	switch {
	case errors.As(err, &refused):
		return codexHeldThreads{}, err
	case err != nil:
		return codexHeldThreads{}, fmt.Errorf("%w: %w", sandbox.ErrMemoryUnanswered, err)
	}
	held := codexHeldThreads{chosen: map[string]bool{}}
	for _, row := range rows {
		if len(row) != 5 {
			return codexHeldThreads{}, errors.New("its answer is of another form")
		}
		held.chosen[row[0]] = row[1] == "1"
		for i, into := range []*int64{&held.total, &held.consolidated, &held.last} {
			if *into, err = strconv.ParseInt(row[2+i], 10, 64); err != nil {
				return codexHeldThreads{}, err
			}
		}
	}
	return held, nil
}

// codexThreadsChosen is [memoryThreads.Chosen] for Codex, JUDGED BY WHAT CAME
// OUT, so it holds whatever kept Codex from choosing a thread. One it could
// choose, by the age it had at the launch, and did not is one it dropped: past
// its own limit alone may it pass one over. A consolidation that ended chose
// what the database marks; ONE THAT WAS CUT OR FAILED HAD REMOVED THE SUMMARIES
// ALREADY, before it changed a word of the memory, and is told by those. Where
// none it was handed is left, nothing is kept; where some are, the others are
// named, and those the database holds no more are counted beside either. A
// memory whose every thread is past its age is emptied by right: held, it would
// stand still for good. So is one of threads Codex refused each.
func codexThreadsChosen(ctx context.Context, box sandbox.Sandbox, paths Paths, handed memoryHanded, left memoryLeft,
	room sandbox.MemoryRoom) (string, error) {
	ids, err := codexThreadIDs(handed.Threads)
	if err != nil {
		return "", err
	}
	said, err := readCodexAnswered(ctx, box, paths, paths.codexRememberedAnswer())
	if err != nil {
		return "", err
	}
	held, err := readCodexHeld(ctx, left.database, room, ids)
	if err != nil {
		return "", fmt.Errorf("whether codex kept the threads the memory is of could not be read: %w", err)
	}
	days, most := int64(codexUnusedDays), int64(codexMost)
	if said.UnusedDays != nil {
		days = min(max(*said.UnusedDays, 0), codexUnusedDaysMax)
	}
	if said.Most != nil {
		most = min(max(*said.Most, 1), codexMostMax)
	}
	ended := held.consolidated != 0 && held.consolidated != handed.Consolidated
	total, summarised := held.total, map[string]bool{}
	if !ended {
		total = int64(len(left.texts))
		for _, content := range left.texts {
			if content != nil {
				summarised[readCodexSummaryHead(*content).thread] = true
			}
		}
	}
	oldest := max(held.consolidated, held.last) - days*24*60*60
	kept, gone, dropped := 0, 0, []string(nil)
	for _, t := range handed.Threads {
		chosen, holds := held.chosen[t.ID]
		if !holds {
			gone++
		}
		if !ended {
			_, stands := left.texts[t.Text]
			chosen, holds = stands || summarised[t.ID], holds && t.Text != ""
		}
		switch {
		case chosen:
			kept++
		case holds && t.Used >= oldest && !slices.Contains(said.RefusedIDs, t.ID):
			dropped = append(dropped, t.ID)
		}
	}
	also := ""
	if gone > 0 {
		also = fmt.Sprintf("; codex's database no longer holds %d of the %d the launch handed it", gone, len(handed.Threads))
	}
	switch {
	case len(dropped) == 0 || total >= most:
		return "", nil
	case kept > 0:
		return fmt.Sprintf("codex kept %d of the %d threads the memory is of and dropped what it learned in %d it "+
			"could have kept: %s%s", kept, len(handed.Threads), len(dropped), namedThreads(dropped, len(dropped)), also), nil
	case ended:
		return "", fmt.Errorf("codex consolidated the memory and chose none of the %d threads it is of, so it dropped "+
			"what nobody removed%s", len(dropped), also)
	}
	return "", fmt.Errorf("the run left no summary of the %d threads the memory is of, which codex's database still "+
		"holds, so codex dropped what nobody removed%s", len(dropped), also)
}

// readCodexAnswered reads a report the run's script left at p, an empty one
// where it left none or what stands there is no report. A box that does not
// answer is no report's absence ([sandbox.ErrMemoryUnanswered]).
func readCodexAnswered(ctx context.Context, box sandbox.Sandbox, paths Paths, p string) (codexAnswered, error) {
	raw, err := readIfAny(ctx, box, paths, p)
	if err != nil {
		return codexAnswered{}, fmt.Errorf("%w: %w", sandbox.ErrMemoryUnanswered, err)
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
` + codexRememberAsk(paths, paths.codexRememberIDs(), paths.codexRememberedAnswer(), "endbefore") + `fi
`
}

// codexAskOwnThread is the part that asks for the run's own thread once the
// run is over, where Codex refused every thread and the launch had written the
// file of none ([codexThreadsKept]).
func codexAskOwnThread(paths Paths) string {
	return `if [ -n "$cm" ] && [ -n "$tid" ] && [ -z "$endasked" ] && ` +
		`grep -q '"answered":0,"refused":[1-9][0-9]*,"placed":0,.*"whole":false' ` + shellword.Quote(paths.codexRememberedAnswer()) + `; then
printf '%s\n' "$tid" > ` + shellword.Quote(paths.codexRememberIDs()) + `
` + codexRememberAsk(paths, paths.codexRememberIDs(), paths.codexRememberedControl(), "break") + `fi
`
}

// codexRememberAsk runs codex-remember over the threads named at ids, its
// report at answer, in the background, so an end request is taken while it
// waits; then runs ended.
func codexRememberAsk(paths Paths, ids, answer, ended string) string {
	raw, _ := json.Marshal(map[string]any{"socket": paths.CodexSocket(),
		"wait_seconds": waitSeconds(codexRememberWait), "threads": ids}) // strings and ints cannot fail to encode
	return `printf '%s\n' ` + shellword.Quote(string(raw)) + ` > "$rr/codex-remember.json"
"$rh" -adapter codex-remember -config "$rr/codex-remember.json" < /dev/null > ` + shellword.Quote(answer) + ` &
cpid=$!
while kill -0 "$cpid" 2> /dev/null; do [ -z "$endasked" ] || { end "$cpid"; ` + ended + `; }; sleep 0.1; done
wait "$cpid" || :
`
}
