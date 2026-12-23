package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/words"
)

// WHEN CODEX'S MEMORY WORK IS OVER (codex-memories). Codex starts it beside each
// turn it is given and says its end nowhere, but it keeps each job of it in a
// database of its own, with the thread whose turn claimed it: one for each
// earlier thread it learns from, then one for writing the memory, `done` once
// that is written (memories/write/src and state/src at rust-v0.171.0). So the
// wait reads those rows off the store as it stands ([quietCopy]). NEVER THE LOCK
// Codex holds as it writes: another Codex on the same home may hold it, or have
// left it, and nothing tells whose it is.

// memoriesConfig is what -config names: the app-server's socket and its log;
// Codex's home, its memory's directories there, oldest first, and each one's
// database; the file the run's script says each turn's start in, a line each in
// Unix seconds; the file a wait writes what it saw for the collection into
// ([memoriesSeen]); and the bounds, in seconds, on the whole wait, on a job
// not yet claimed, and on a log that says nothing.
type memoriesConfig struct {
	Socket string   `json:"socket"`
	Log    string   `json:"log"`
	Home   string   `json:"home"`
	Dirs   []string `json:"dirs"`
	Stores []string `json:"stores"`
	Turns  string   `json:"turns"`
	Seen   string   `json:"seen"`
	Bound  int      `json:"bound_seconds"`
	Settle int      `json:"settle_seconds"`
	Quiet  int      `json:"quiet_seconds"`
}

func readMemoriesConfig(config string) (memoriesConfig, error) {
	raw, err := readBounded(config, maxConfig)
	if err != nil {
		return memoriesConfig{}, err
	}
	var c memoriesConfig
	if err = json.Unmarshal(raw, &c); err != nil {
		return memoriesConfig{}, fmt.Errorf("the memories config: %w", err)
	}
	if c.Socket == "" || c.Log == "" || c.Home == "" || len(c.Dirs) == 0 || len(c.Stores) == 0 || c.Turns == "" || c.Seen == "" ||
		c.Bound <= 0 || c.Settle <= 0 || c.Quiet <= 0 {
		return memoriesConfig{}, errors.New("the memories config names no socket, log, home, directory, database, " +
			"file of turns, file of what it saw or bound")
	}
	return c, nil
}

// readTurns is when the run's first turn began and its last.
func readTurns(path string) (first, last time.Time, err error) {
	raw, err := readBounded(path, maxConfig)
	if err != nil {
		return first, last, err
	}
	began := strings.Fields(string(raw))
	if len(began) == 0 {
		return first, last, errors.New("no turn is said to have begun")
	}
	at := func(said string) (time.Time, error) {
		seconds, wrong := strconv.ParseInt(said, 10, 64)
		if wrong != nil {
			return time.Time{}, fmt.Errorf("a turn's start: %w", wrong)
		}
		return time.Unix(seconds, 0), nil
	}
	if first, err = at(began[0]); err == nil {
		last, err = at(began[len(began)-1])
	}
	return first, last, err
}

// memoryJob names a job of Codex's memory: its database, its kind and its key.
type memoryJob struct{ store, kind, key string }

// The kind of job that writes a memory, and the states of one Codex works on and
// of one it did.
const (
	memoryWritten  = "memory_consolidate_global"
	memoryAtWork   = "running"
	memoryOver     = "done"
	memoryJobTable = "jobs"
)

// memoryAtRest is the states of a job Codex is not at (state/src/runtime/memories.rs
// at rust-v0.171.0). ANY OTHER IS TAKEN FOR ONE AT WORK, so a state a newer Codex
// brings is waited out by its log and never told as done.
var memoryAtRest = []string{memoryOver, "error", "pending"}

// jobState is a job as its row states it.
type jobState struct {
	status         string
	started, ended int64 // Unix seconds, 0 for none
}

// readJobs is the jobs in stores that a turn of thread claimed since began: ONE
// AN EARLIER RUN WAS KILLED IN stays `running` under the same thread for an hour.
// A store not there holds none; none of them there is an error, Codex making
// the older before it listens.
func readJobs(ctx context.Context, files storeFiles, stores []string, thread string,
	began time.Time) (map[memoryJob]jobState, error) {

	jobs, there := map[memoryJob]jobState{}, false
	for _, store := range stores {
		head, err := files.read(store, 1)
		if err != nil {
			return nil, storeUnread(store, err)
		}
		if head == nil {
			continue
		}
		there = true
		plain, wal, err := quietCopy(ctx, files, store)
		if err != nil {
			return nil, err
		}
		if plain, err = foldStore(plain, wal); err != nil {
			return nil, fmt.Errorf("%s: %w", store, err)
		}
		rows, err := tableRows(plain, memoryJobTable, "kind", "job_key", "status", "worker_id", "started_at", "finished_at")
		if err != nil {
			return nil, fmt.Errorf("%s: %w", store, err)
		}
		for _, row := range rows {
			kind, _ := row[0].(string)
			key, _ := row[1].(string)
			status, _ := row[2].(string)
			started, _ := row[4].(int64)
			ended, _ := row[5].(int64)
			if row[3] == thread && started >= began.Unix() {
				jobs[memoryJob{store, kind, key}] = jobState{status, started, ended}
			}
		}
	}
	if !there {
		return nil, fmt.Errorf("no database of Codex's memory stands at %s", words.Or(stores))
	}
	return jobs, nil
}

// strangerStore is the name of a database of Codex's memory beside stores that is
// none of them, "" where there is none: A NEWER CODEX RENUMBERS ITS OWN
// (`memories_2.sqlite`), leaving the older, whose jobs then say nothing of its
// work. Its backups lie in a directory of their own (`db-backups`).
func strangerStore(stores []string) (string, error) {
	beside, err := os.ReadDir(filepath.Dir(stores[0]))
	if err != nil {
		return "", fmt.Errorf("the databases beside %s: %w", stores[0], err)
	}
	for _, at := range beside {
		name := at.Name()
		if !at.IsDir() && strings.HasPrefix(name, "memories_") && strings.HasSuffix(name, ".sqlite") &&
			!slices.ContainsFunc(stores, func(store string) bool { return filepath.Base(store) == name }) {
			return name, nil
		}
	}
	return "", nil
}

// memoriesSeen is what a wait found for the run's collection to name: work of the
// run's on the older memory, and what this helper knows nothing of, a database, by
// its file's name, or a job's state.
type memoriesSeen struct {
	Older bool   `json:"older,omitempty"`
	Store string `json:"store,omitempty"`
	State string `json:"state,omitempty"`
}

// What codex-memories says on stdout, one word: the work is over; it cannot be
// told whether it is; it was still at work when the wait ended; its server went.
const (
	memoriesDone    = "done"
	memoriesUnsure  = "unsure"
	memoriesCut     = "cut"
	memoriesCrashed = "crashed"
)

// memoriesPoll is how often the wait looks, each a read of a store of some
// megabytes at most; memoriesOnce bounds a single look, its dial and its calls,
// which the run's script waits out before it stops the server.
const (
	memoriesPoll = time.Second
	memoriesOnce = 30
)

// runCodexMemories is codex-memories: it waits until the memory work of the run
// on -thread is over and says how it ended. A signal is an end asked of the run,
// so what still runs is cut. Exit 1 where it cannot tell anything, saying why.
func runCodexMemories(ctx context.Context, f flags, _ io.Reader, stdout, stderr io.Writer,
	getenv func(string) string) int {
	c, err := readMemoriesConfig(f.config)
	if err == nil {
		var said string
		if said, err = codexMemories(ctx, c, f.thread, f.once, getenv); err == nil {
			_, err = fmt.Fprintln(stdout, said)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: waiting for Codex's memory: %v\n", err)
		return exitError
	}
	return exitDone
}

// logSize is the size of the log at path, 0 where it cannot be read.
func logSize(path string) func() int64 {
	return func() int64 {
		at, err := os.Stat(path)
		if err != nil {
			return 0
		}
		return at.Size()
	}
}

// codexMemories asks the app-server what the wait needs, then waits, one look of
// it where once.
func codexMemories(ctx context.Context, c memoriesConfig, thread string, once bool,
	getenv func(string) string) (string, error) {

	first, last, err := readTurns(c.Turns)
	if err != nil {
		return "", err
	}
	bound := c.Bound
	if once {
		bound = min(bound, memoriesOnce)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(bound)*time.Second)
	defer cancel()
	a, err := askAppServer(ctx, c.Socket, min(bound, memoriesOnce))
	switch {
	case ctx.Err() != nil:
		return memoriesCut, nil
	case err != nil:
		return memoriesCrashed, nil //nolint:nilerr // a server that takes no dial has no memory work left
	}
	defer a.close()
	w := memoryWait{last: last, settle: time.Duration(c.Settle) * time.Second,
		quiet: time.Duration(c.Quiet) * time.Second, size: logSize(c.Log), gone: a.gone()}
	var stores []string
	if w.keeps, err = memoriesOn(ctx, a, thread); err == nil {
		w.writes, stores, err = memoriesKept(ctx, a, c, getenv)
	}
	if err != nil {
		select {
		case <-ctx.Done():
			return memoriesCut, nil
		case <-a.gone():
			return memoriesCrashed, nil
		default:
			return "", err
		}
	}
	var seen memoriesSeen
	w.jobs = func(ctx context.Context) (map[memoryJob]jobState, error) {
		jobs, err := readJobs(ctx, osFiles{}, stores, thread, first)
		for job, state := range jobs {
			seen.Older = seen.Older || job.store == stores[0]
			if state.status != memoryAtWork && !slices.Contains(memoryAtRest, state.status) {
				seen.State = state.status
			}
		}
		return jobs, err
	}
	said, err := w.wait(ctx, once)
	// WHAT THE KNOWN DATABASES CALL OVER, or none of them there, says nothing of
	// one this helper does not know, so neither does it.
	if w.keeps && (said == memoriesDone || err != nil) {
		name, unread := strangerStore(stores)
		if unread != nil {
			return "", errors.Join(err, unread)
		}
		if name != "" {
			seen.Store, said, err = name, memoriesUnsure, nil
		}
	}
	if said == memoriesDone {
		seen.State = "" // the job has left it since
	}
	raw, _ := json.Marshal(seen) // strings cannot fail to encode
	if unsaid := os.WriteFile(c.Seen, raw, 0o600); unsaid != nil {
		return "", errors.Join(err, unsaid)
	}
	return said, err
}

// memoryWait is what a wait goes by: whether Codex keeps a memory in the run's
// thread, how many it writes a turn, its jobs, the size of its server's log, the
// server's end, the last turn's start, and the bounds on a job not yet claimed
// and on a log that says nothing.
type memoryWait struct {
	keeps         bool
	writes        int
	jobs          func(ctx context.Context) (map[memoryJob]jobState, error)
	size          func() int64
	gone          <-chan struct{}
	last          time.Time
	settle, quiet time.Duration
}

// wait waits until the memory's work is over, one look of it where once.
//
// A JOB CODEX SKIPS LEAVES NO ROW (its plan nearly spent, nothing to learn, the
// memory written hours ago, another Codex at it), so none at work is over only
// once none has been claimed for settle, since the last turn began or a job
// ended, or at once where each memory was written for that turn. A JOB THAT WAS
// THE RUN'S AND IS NOT ANY MORE went to another Codex past its lease, and what
// the run's still does for it nothing tells.
func (w memoryWait) wait(ctx context.Context, once bool) (string, error) {
	tick := time.NewTicker(memoriesPoll)
	defer tick.Stop()
	size := w.size()
	quiet := time.NewTimer(w.quiet)
	defer quiet.Stop()
	silent := false
	atWork, read := map[memoryJob]bool{}, time.Now()
	for {
		select {
		case <-w.gone:
			return memoriesCrashed, nil
		default:
		}
		jobs, err := w.jobs(ctx)
		if ctx.Err() != nil {
			return memoriesCut, nil
		}
		switch {
		case err == nil:
			read = time.Now()
		case !w.keeps: // so it need have no database
		case once || time.Since(read) >= w.settle:
			return "", err
		default: // one Codex is making now, or that changed under the read
			if !sleep(ctx, memoriesPoll) {
				return memoriesCut, nil
			}
			continue
		}
		for job := range atWork {
			if _, is := jobs[job]; !is {
				return memoriesUnsure, nil
			}
		}
		clear(atWork)
		since, written := w.last, 0
		for job, state := range jobs {
			if !slices.Contains(memoryAtRest, state.status) {
				atWork[job] = true
				continue
			}
			if job.kind == memoryWritten && state.status == memoryOver && state.started >= w.last.Unix() {
				written++
			}
			if ended := time.Unix(state.ended, 0); ended.After(since) {
				since = ended
			}
		}
		// THE LOG GROWS WITH EACH REQUEST, and nothing but the memory makes one
		// once the run's turns are over.
		if now := w.size(); now != size {
			size, silent = now, false
			quiet.Reset(w.quiet)
		}
		switch {
		case len(atWork) == 0 && (!w.keeps || written >= w.writes || time.Since(since) >= w.settle):
			return memoriesDone, nil
		case silent:
			return memoriesUnsure, nil
		case once:
			return memoriesCut, nil
		}
		select {
		case <-ctx.Done():
			return memoriesCut, nil
		case <-w.gone:
		case <-quiet.C:
			silent = true
		case <-tick.C:
		}
	}
}

// memoriesOn is whether Codex keeps a memory in thread, "" for none known: its
// own answer, every layer of its configuration and each name of the feature
// counted. ONE THAT KEEPS NONE CLAIMS NO JOB, and would be waited for as one
// that may yet. A Codex that does not say is taken to keep one.
func memoriesOn(ctx context.Context, a *appServer, thread string) (bool, error) {
	asks := []map[string]any{{}}
	if thread != "" {
		asks = []map[string]any{{"threadId": thread}, {}}
	}
	for _, params := range asks {
		answer, err := a.call(ctx, "experimentalFeature/list", params)
		if refusal := (*rpcError)(nil); errors.As(err, &refusal) {
			continue // no such request, or a thread it no longer holds
		}
		if err != nil {
			return false, err
		}
		var listed struct {
			Data []struct {
				Name    string `json:"name"`
				Enabled bool   `json:"enabled"`
			} `json:"data"`
		}
		if err = json.Unmarshal(answer, &listed); err != nil {
			return false, fmt.Errorf("the answer to experimentalFeature/list: %w", err)
		}
		for _, f := range listed.Data {
			if f.Name == "memories" {
				return f.Enabled, nil
			}
		}
	}
	return true, nil
}

// memoriesKept is how many memories Codex writes a turn and its databases of
// them. One, or both where a person has it write the newer beside the older they
// chose or still have; and where Codex keeps its databases, its configuration
// before its environment, before its home.
func memoriesKept(ctx context.Context, a *appServer, c memoriesConfig,
	getenv func(string) string) (int, []string, error) {

	var read struct {
		Config struct {
			SqliteHome string `json:"sqlite_home"`
			Memories   struct {
				Version string `json:"version"`
				Both    bool   `json:"dual_write"`
			} `json:"memories"`
		} `json:"config"`
	}
	answer, err := a.call(ctx, "config/read", map[string]any{})
	if refusal := (*rpcError)(nil); err != nil && !errors.As(err, &refusal) {
		return 0, nil, err
	}
	if err == nil {
		if err = json.Unmarshal(answer, &read); err != nil {
			return 0, nil, fmt.Errorf("the answer to config/read: %w", err)
		}
	}
	home := c.Home
	if env := strings.TrimSpace(getenv("CODEX_SQLITE_HOME")); env != "" {
		home = env
	}
	if read.Config.SqliteHome != "" {
		home = read.Config.SqliteHome
	}
	stores := make([]string, len(c.Stores))
	for i, store := range c.Stores {
		stores[i] = filepath.Join(home, store)
	}
	m := read.Config.Memories
	if !m.Both || m.Version == "v2" {
		return 1, stores, nil
	}
	if m.Version == "" {
		if _, err := os.Stat(filepath.Join(c.Home, c.Dirs[0])); err != nil {
			return 1, stores, nil //nolint:nilerr // no older memory to write beside
		}
	}
	return len(c.Dirs), stores, nil
}
