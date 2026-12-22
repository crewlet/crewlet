package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// memoryThreads is a harness that keeps its memory only of threads the box has
// a session of, so a launch has it read them ([memoryStore.Threads]).
type memoryThreads struct {
	// Store is the stored path of the database naming the threads, and File
	// where the launch leaves the run's script what Ready made of it.
	Store string
	File  func(Paths) string

	// Ready is File's content for the set mem, whose database a launch
	// restored: read in room.
	Ready func(ctx context.Context, paths Paths, mem *sandbox.HarnessMemory, room sandbox.MemoryRoom) (string, error)

	// Kept is why the harness may have dropped threads nobody removed, nil
	// where it read them: a take of such a run keeps nothing.
	Kept func(ctx context.Context, box sandbox.Sandbox, paths Paths) error
}

// ready writes File for a launch that restored mem as rec records, answering
// why the harness cannot be handed the threads, "" where it is. THE LAUNCH
// GOES ON EITHER WAY: the run reads its memory, and only its take keeps none
// ([memoryLaunch.Unready]). An error is the launch's own end.
func (m *memoryThreads) ready(ctx context.Context, box sandbox.Sandbox, paths Paths, req sandbox.RunRequest,
	rec memoryLaunch) (string, error) {
	var stored bool
	for _, f := range req.Memory.Files {
		stored = stored || f.Path == m.Store
	}
	content := ""
	switch _, restored := rec.Base[m.Store]; {
	case stored && !restored:
		return "the database that names them was not restored", nil
	case stored && req.MemoryRoom == nil:
		return "this launch was given no room to read them in", nil
	case stored:
		read, cancel := context.WithTimeout(ctx, memoryThreadsWait)
		defer cancel()
		var err error
		if content, err = m.Ready(read, paths, req.Memory, req.MemoryRoom); err != nil {
			return "they could not be read: " + err.Error(), ctx.Err()
		}
	}
	if err := box.WriteFile(ctx, m.File(paths), []byte(content)); err != nil {
		return "", fmt.Errorf("executor: naming the threads the seat's memory is of: %w", err)
	}
	return "", nil
}

// memoryThreadsWait bounds a launch's reading of those threads, its wait for
// this node's room included: 15 s, since a run waits for it to start, where the
// reading itself takes well under one and room others hold may take a minute
// to come back.
const memoryThreadsWait = 15 * time.Second

// codexMemoryThreads is Codex's ([codexRememberedThread]).
func codexMemoryThreads() *memoryThreads {
	return &memoryThreads{Store: codexMemoryDatabase, File: Paths.CodexRemembered, Ready: codexThreadsReady,
		Kept: codexThreadsKept}
}

// codexSummariesDir holds, under Codex's home, a summary of each thread its
// memory is of.
const codexSummariesDir = "memories_v2/rollout_summaries"

func codexThreadsReady(ctx context.Context, paths Paths, mem *sandbox.HarnessMemory, room sandbox.MemoryRoom) (string,
	error) {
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
		return "", errors.New("the seat's stored copy of the database is no store")
	}
	rows, err := readStore(ctx, database, room, codexRememberedQuery)
	if err != nil {
		return "", err
	}
	return codexRemembered(paths, codexRememberedThreads(rows), summaries), nil
}

// codexRememberedAnswer is what the note helper's codex-remember said of the
// threads, and codexRememberedControl what it said of the run's own.
func (p Paths) codexRememberedAnswer() string  { return p.WorkDir() + "/codex-remembered-answer" }
func (p Paths) codexRememberedControl() string { return p.WorkDir() + "/codex-remembered-control" }

// codexRememberIDs is the threads codex-remember is asked for, an id a line.
func (p Paths) codexRememberIDs() string { return p.WorkDir() + "/codex-remember-ids" }

// codexAnswered is codex-remember's report (internal/notehelper).
type codexAnswered struct {
	Threads  int    `json:"threads"`
	Answered int    `json:"answered"`
	Refused  int    `json:"refused"`
	Refusal  string `json:"refusal"`
	Stopped  string `json:"stopped"`
	Whole    bool   `json:"whole"`
}

// codexThreadsKept is [memoryThreads.Kept] for Codex. Whole is kept. SO IS ONE
// WHOSE EVERY THREAD CODEX REFUSED, where it then answered for the run's own:
// it has the request, so each refusal was that thread's own, and a memory of
// threads Codex cannot read must not stand unkept at every run.
func codexThreadsKept(ctx context.Context, box sandbox.Sandbox, paths Paths) error {
	said, err := readCodexAnswered(ctx, box, paths, paths.codexRememberedAnswer())
	if err != nil {
		return err
	}
	why := said.Stopped
	switch {
	case said.Whole:
		return nil
	case why == "" && said.Refused > 0 && said.Refused == said.Threads:
		own, err := readCodexAnswered(ctx, box, paths, paths.codexRememberedControl())
		if err != nil {
			return err
		}
		if own.Whole && own.Answered > 0 {
			return nil
		}
		why = "it refused every one, " + said.Refusal
	case why == "":
		why = "the run ended before it was asked"
	}
	return fmt.Errorf("codex answered for %d of the %d threads the memory is of (%s), so it may drop what "+
		"nobody removed", said.Answered, said.Threads, firstLine(why, transcriptDetailLimit))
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
cut -f 1 ` + shellword.Quote(paths.CodexRemembered()) + ` > ` + shellword.Quote(paths.codexRememberIDs()) + `
` + codexRememberAsk(paths, paths.codexRememberedAnswer(), "endbefore") + `fi
`
}

// codexAskOwnThread is the part that asks for the run's own thread once the
// run is over, where Codex refused every thread ([codexThreadsKept]).
func codexAskOwnThread(paths Paths) string {
	return `if [ -n "$cm" ] && [ -n "$tid" ] && [ -z "$endasked" ] && ` +
		`grep -q '"answered":0,"refused":[1-9].*"whole":false' ` + shellword.Quote(paths.codexRememberedAnswer()) + `; then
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
