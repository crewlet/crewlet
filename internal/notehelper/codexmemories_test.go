package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// memorySpan is a job of the run as it stands from one time after the last turn
// began to another, at work, then as it ended.
type memorySpan struct {
	kind     string
	from, to time.Duration // to 0 for one that never ends
	ends     string        // its status then, "" for done, "gone" for another's
}

// CODEX'S MEMORY WORK IS OVER ONCE NO JOB OF THE RUN'S IS AT WORK AND NONE CAN
// STILL BE CLAIMED: at once where each memory kept was written for the last turn,
// else half a minute after that turn began or a job of the run's ended. A job at
// work is held for while the log grows; one that is another Codex's now, or that
// runs beside a silent log, is not told.
//
// Mutations, each red: count from the turn alone; take a job at work for over, or
// one in a state it does not know, or a memory written before the last turn, one
// that failed or one of two for that turn's; let a log that grows end the wait, or
// a silent one not; miss a job taken over; wait on a server gone, or a Codex that
// keeps none; end on one read that failed, or never.
func TestCodexsMemoryWorkIsOverOnceNoJobIsLeft(t *testing.T) {
	t.Parallel()
	const learn, settle, quiet, bound = "memory_stage1", 30 * time.Second, 6 * time.Minute, time.Hour
	none := errors.New("no store")
	for name, c := range map[string]struct {
		jobs   []memorySpan
		writes int
		off    bool // Codex keeps no memory in the run's thread
		silent bool // the log says nothing
		unread func(at time.Duration) bool
		gone   time.Duration
		ended  time.Duration
		once   bool
		began  time.Duration // the last turn's start before the wait
		want   string
		at     time.Duration
	}{
		"nothing to do":            {want: memoriesDone, at: settle},
		"nothing, a turn long ago": {began: time.Minute, want: memoriesDone},
		"learned, then written": {jobs: []memorySpan{{kind: learn, from: 2 * time.Second, to: 20 * time.Minute},
			{kind: memoryWritten, from: 20*time.Minute + 20*time.Second, to: 25 * time.Minute}}, want: memoriesDone, at: 25 * time.Minute},
		"learned, nothing written": {jobs: []memorySpan{{kind: learn, from: 2 * time.Second, to: 20 * time.Minute}},
			want: memoriesDone, at: 20*time.Minute + settle},
		"written before the last turn": {jobs: []memorySpan{{kind: memoryWritten, from: -5 * time.Second, to: 4 * time.Second}},
			want: memoriesDone, at: 4*time.Second + settle},
		"a writing that failed": {jobs: []memorySpan{{kind: memoryWritten, from: 0, to: 4 * time.Second, ends: "error"}},
			want: memoriesDone, at: 4*time.Second + settle},
		"both kept, one written": {writes: 2, jobs: []memorySpan{{kind: memoryWritten, from: 0, to: 4 * time.Second}},
			want: memoriesDone, at: 4*time.Second + settle},
		"both kept and written": {writes: 2, jobs: []memorySpan{{kind: memoryWritten, from: 0, to: 4 * time.Second},
			{kind: memoryWritten, from: 5 * time.Second, to: 9 * time.Second}}, want: memoriesDone, at: 9 * time.Second},
		"at work to the bound": {jobs: []memorySpan{{kind: learn}}, want: memoriesCut, at: bound},
		"left in a state unknown": {jobs: []memorySpan{{kind: learn, to: time.Minute, ends: "held"}}, silent: true,
			want: memoriesUnsure, at: quiet},
		"at work, a silent log": {jobs: []memorySpan{{kind: learn}}, silent: true, want: memoriesUnsure, at: quiet},
		"taken over": {jobs: []memorySpan{{kind: learn, to: 10 * time.Minute, ends: "gone"}}, want: memoriesUnsure,
			at: 10 * time.Minute},
		"no memory kept":      {off: true, want: memoriesDone},
		"none kept, no store": {off: true, unread: func(time.Duration) bool { return true }, want: memoriesDone},
		"none kept now, a job at work": {off: true, jobs: []memorySpan{{kind: learn, to: time.Minute}}, want: memoriesDone,
			at: time.Minute},
		"its server gone":     {jobs: []memorySpan{{kind: learn}}, gone: time.Minute, want: memoriesCrashed, at: time.Minute},
		"an end asked":        {jobs: []memorySpan{{kind: learn}}, ended: time.Minute, want: memoriesCut, at: time.Minute},
		"one look, at work":   {jobs: []memorySpan{{kind: learn}}, once: true, began: time.Hour, want: memoriesCut},
		"one look, too early": {once: true, want: memoriesCut},
		"one look, over":      {once: true, began: time.Hour, want: memoriesDone},
		"a store not read once": {unread: func(at time.Duration) bool { return at < 5*time.Second }, want: memoriesDone,
			at: settle},
		"a store never read":     {unread: func(time.Duration) bool { return true }, at: settle},
		"one look, no such read": {once: true, unread: func(time.Duration) bool { return true }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				last := start.Add(-c.began)
				ctx, cancel := context.WithTimeout(t.Context(), cmp.Or(c.ended, bound))
				defer cancel()
				gone := make(chan struct{})
				if c.gone > 0 {
					left := time.AfterFunc(c.gone, func() { close(gone) })
					defer left.Stop()
				}
				seen := map[int]bool{}
				w := memoryWait{keeps: !c.off, writes: max(c.writes, 1), gone: gone, last: last, settle: settle, quiet: quiet,
					size: func() int64 {
						if c.silent {
							return 0
						}
						return int64(time.Since(start))
					},
					jobs: func(context.Context) (map[memoryJob]jobState, error) {
						at := time.Since(start)
						if c.unread != nil && c.unread(at) {
							return nil, none
						}
						jobs := map[memoryJob]jobState{}
						for i, s := range c.jobs {
							job, state := memoryJob{kind: s.kind, key: string(rune('a' + i))}, jobState{status: memoryAtWork,
								started: start.Add(s.from).Unix()}
							switch over := s.to != 0 && at >= s.to; {
							case at < s.from || over && s.ends == "gone":
								continue
							case over:
								state.status, state.ended = cmp.Or(s.ends, memoryOver), start.Add(s.to).Unix()
							default:
								seen[i] = true
							}
							jobs[job] = state
						}
						return jobs, nil
					}}
				got, err := w.wait(ctx, c.once)
				if at := time.Since(start); got != c.want || (err == nil) != (c.want != "") || at != c.at {
					t.Errorf("the wait said %q (%v) after %v, want %q after %v", got, err, at, c.want, c.at)
				}
				if len(seen) != len(c.jobs) {
					t.Errorf("the wait saw %d of its %d jobs at work", len(seen), len(c.jobs))
				}
			})
		})
	}
}

// memoriesHome is a home whose databases, by their place in it, are fixtures of
// testdata/codexjobs, each beside its log.
func memoriesHome(t *testing.T, stores map[string]string) string {
	t.Helper()
	home := t.TempDir()
	for at, name := range stores {
		for from, to := range map[string]string{".store": "", ".wal": "-wal"} {
			raw, err := os.ReadFile(filepath.Join("testdata", "codexjobs", name+from))
			if err == nil {
				err = os.MkdirAll(filepath.Dir(filepath.Join(home, at)), 0o700)
			}
			if err == nil {
				err = os.WriteFile(filepath.Join(home, at+to), raw, 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	return home
}

// THE RUN'S JOBS ARE THOSE ITS OWN THREAD CLAIMED SINCE IT BEGAN, read of each
// store as its log has it: never one another Codex is at on the same home, nor
// one an earlier run of the thread was killed in. A store Codex has not made
// holds none; none made, or one of another form, is an error.
//
// Mutations, each red: count another thread's; or an earlier run's; read the
// store without its log; take no store, or one that does not read, for no jobs.
func TestARunsMemoryJobsAreItsOwnThreads(t *testing.T) {
	t.Parallel()
	home := memoriesHome(t, map[string]string{"v2.sqlite": "run"})
	if err := os.WriteFile(filepath.Join(home, "torn.sqlite"), []byte("SQLite"), 0o600); err != nil {
		t.Fatal(err)
	}
	at := func(names ...string) (paths []string) {
		for _, name := range names {
			paths = append(paths, filepath.Join(home, name))
		}
		return paths
	}
	two := map[string]jobState{"t-a": {"done", 1000, 1040}, "t-b": {"running", 1005, 0}}
	for name, c := range map[string]struct {
		stores []string
		thread string
		began  int64
		want   map[string]jobState // by key, nil for an error
	}{
		"the run's":        {stores: at("v1.sqlite", "v2.sqlite"), thread: "t-1", began: 1000, want: two},
		"a later turn's":   {stores: at("v2.sqlite"), thread: "t-1", began: 1001, want: map[string]jobState{"t-b": two["t-b"]}},
		"another thread's": {stores: at("v2.sqlite"), thread: "t-3", began: 1000, want: map[string]jobState{}},
		"no store":         {stores: at("v1.sqlite"), thread: "t-1", began: 1000},
		"another form":     {stores: at("v2.sqlite", "torn.sqlite"), thread: "t-1", began: 1000},
	} {
		jobs, err := readJobs(t.Context(), osFiles{}, c.stores, c.thread, time.Unix(c.began, 0))
		got := map[string]jobState{}
		for job, state := range jobs {
			got[job.key] = state
		}
		if (err != nil) != (c.want == nil) || !maps.Equal(got, c.want) {
			t.Errorf("%s: the jobs read as %v (%v), want %v", name, got, err, c.want)
		}
	}
}

// CODEX SAYS WHERE ITS DATABASES ARE AND HOW MANY MEMORIES A TURN WRITES: its
// configuration's directory before its environment's, before its home; and both
// memories where a person has it write the newer beside the older they chose or
// still have.
//
// Mutations, each red: put the environment first, or read neither; count both
// with no older one there, or with the newer chosen, or one of two.
func TestCodexSaysWhereItsMemoriesJobsAre(t *testing.T) {
	t.Parallel()
	both := func(version string) map[string]any { return map[string]any{"version": version, "dual_write": true} }
	for name, c := range map[string]struct {
		config, env string
		memories    map[string]any
		older       bool // the older memory's directory stands
		refused     bool
		home        string
		writes      int
	}{
		"its home":                  {home: "home", writes: 1},
		"its environment's":         {env: "env", home: "env", writes: 1},
		"its configuration's":       {config: "config", env: "env", home: "config", writes: 1},
		"a refusal":                 {refused: true, home: "home", writes: 1},
		"both, the older chosen":    {memories: both("v1"), home: "home", writes: 2},
		"both, the newer chosen":    {memories: both("v2"), older: true, home: "home", writes: 1},
		"both, the older there":     {memories: both(""), older: true, home: "home", writes: 2},
		"both, no older one":        {memories: both(""), home: "home", writes: 1},
		"one, the older one chosen": {memories: map[string]any{"version": "v1"}, older: true, home: "home", writes: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			if c.older {
				if err := os.MkdirAll(filepath.Join(root, "home", "memories"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			in := func(dir string) string {
				if dir == "" {
					return ""
				}
				return filepath.Join(root, dir)
			}
			socket := fakeCodex(t, func(method string, _ json.RawMessage) (any, *rpcError) {
				switch {
				case method != "config/read":
					return map[string]any{}, nil
				case c.refused:
					return nil, &rpcError{Code: -32600, Message: "no such thing"}
				}
				config := map[string]any{"memories": c.memories}
				if c.config != "" {
					config["sqlite_home"] = in(c.config)
				}
				return map[string]any{"config": config}, nil
			})
			a, err := askAppServer(t.Context(), socket, 30)
			if err != nil {
				t.Fatal(err)
			}
			defer a.close()
			writes, stores, err := memoriesKept(t.Context(), a, memoriesConfig{Home: in("home"),
				Dirs: []string{"memories", "memories_v2"}, Stores: []string{"1.sqlite", "2.sqlite"}},
				func(string) string { return in(c.env) })
			want := []string{filepath.Join(in(c.home), "1.sqlite"), filepath.Join(in(c.home), "2.sqlite")}
			if err != nil || writes != c.writes || !slices.Equal(stores, want) {
				t.Errorf("it writes %d memories, their jobs in %v (%v), want %d in %v", writes, stores, err, c.writes, want)
			}
		})
	}
}

// THE STEP ASKS CODEX, READS ITS JOBS AND SAYS ONE WORD of the run its script
// names: a job at work, whatever the thread's memory is switched to since; none
// kept in the thread, told by the thread or, where Codex let it go, by its
// settings; or no server. One it cannot tell is exit 1 and no word. BESIDE A
// DATABASE IT DOES NOT KNOW no work is over, nor is a job in such a state, and it
// says which: never of an older database it does know, left beside the newer.
//
// Mutations, each red: ask of no thread, or of it alone; take a Codex that says
// nothing for one that keeps none; take a store that is not there for no work; pass
// over a database or a state it does not know, or name a known one or none; say work
// on the older memory where the newer alone has some, or never.
func TestAWaitForCodexsMemorySaysOneWord(t *testing.T) {
	t.Parallel()
	const older, newer = "memories_1.sqlite", "memories_v2_1.sqlite"
	list := func(on bool) (any, *rpcError) {
		return map[string]any{"data": []map[string]any{{"name": "hooks", "enabled": !on}, {"name": "memories", "enabled": on}}}, nil
	}
	refused := func(string) (any, *rpcError) { return nil, &rpcError{Code: -32600, Message: "no such thing"} }
	all := func(on bool) func(string) (any, *rpcError) { return func(string) (any, *rpcError) { return list(on) } }
	for name, c := range map[string]struct {
		stores   map[string]string
		features func(thread string) (any, *rpcError)
		turns    string
		gone     bool
		beside   string // a database's name past those of stores
		resting  bool   // each job at work is in a state no Codex known has
		says     string
		code     int
		seen     memoriesSeen
	}{
		"at work":                   {stores: map[string]string{newer: "run"}, features: all(true), says: "cut\n"},
		"at work, switched off":     {stores: map[string]string{newer: "run"}, features: all(false), says: "cut\n"},
		"over, a later run's":       {stores: map[string]string{newer: "run"}, features: all(true), turns: "2000\n", says: "done\n"},
		"no store, a memory kept":   {features: all(true), code: exitError},
		"no store, nothing listed":  {features: refused, code: exitError},
		"no store, none kept":       {features: all(false), says: "done\n"},
		"none in this thread alone": {features: func(thread string) (any, *rpcError) { return list(thread != "t-1") }, says: "done\n"},
		"none, in a thread it let go": {says: "done\n", features: func(thread string) (any, *rpcError) {
			if thread != "" {
				return refused(thread)
			}
			return list(false)
		}},
		"an older one beside, both known": {stores: map[string]string{older: "run", newer: "run"}, features: all(true),
			turns: "2000\n", says: "done\n"},
		"at work on the older": {stores: map[string]string{older: "run"}, features: all(true), says: "cut\n",
			seen: memoriesSeen{Older: true}},
		"over, a stranger beside": {stores: map[string]string{newer: "run"}, features: all(true), turns: "2000\n",
			beside: "memories_v2_2.sqlite", says: "unsure\n", seen: memoriesSeen{Store: "memories_v2_2.sqlite"}},
		"a stranger alone": {features: all(true), beside: "memories_2.sqlite", says: "unsure\n",
			seen: memoriesSeen{Store: "memories_2.sqlite"}},
		"none kept, a stranger": {features: all(false), beside: "memories_2.sqlite", says: "done\n"},
		"another database beside": {stores: map[string]string{newer: "run"}, features: all(true), turns: "2000\n",
			beside: "state_5.sqlite", says: "done\n"},
		"in a state unknown": {stores: map[string]string{newer: "run"}, features: all(true), resting: true, says: "cut\n",
			seen: memoriesSeen{State: "resting"}},
		"no server":     {gone: true, says: "crashed\n"},
		"no turn begun": {turns: "\n", features: all(true), code: exitError},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := memoriesHome(t, c.stores)
			if c.beside != "" {
				if err := os.WriteFile(filepath.Join(home, c.beside), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if c.resting {
				at := filepath.Join(home, newer)
				err := errors.Join(os.Remove(at+"-wal"), os.WriteFile(at,
					bytes.ReplaceAll(jobsStore(t, "run"), []byte(memoryAtWork), []byte("resting")), 0o600))
				if err != nil {
					t.Fatal(err)
				}
			}
			socket := filepath.Join(home, "none")
			if !c.gone {
				socket = fakeCodex(t, func(method string, params json.RawMessage) (any, *rpcError) {
					if method != "experimentalFeature/list" {
						return map[string]any{}, nil
					}
					asked := struct{ ThreadID string }{}
					_ = json.Unmarshal(params, &asked)
					return c.features(asked.ThreadID)
				})
			}
			config, turns := filepath.Join(home, "config.json"), filepath.Join(home, "turns")
			raw, _ := json.Marshal(memoriesConfig{Socket: socket, Log: filepath.Join(home, "log"), Home: home,
				Dirs: []string{"memories", "memories_v2"}, Stores: []string{older, newer}, Turns: turns,
				Seen: filepath.Join(home, "seen"), Bound: 3600, Settle: 30, Quiet: 360})
			for path, held := range map[string]string{config: string(raw), turns: cmp.Or(c.turns, "1000\n1002\n")} {
				if err := os.WriteFile(path, []byte(held), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var out, errs bytes.Buffer
			code, once := runOnce(t.Context(), []string{"-adapter", "codex-memories", "-config", config, "-thread", "t-1", "-once"},
				func(string) string { return "" }, strings.NewReader(""), &out, &errs)
			if !once || code != c.code || out.String() != c.says || (code == exitDone) != (errs.Len() == 0) {
				t.Errorf("it exits %d saying %q (%s), want %d and %q", code, out.String(), errs.String(), c.code, c.says)
			}
			var seen memoriesSeen
			if raw, err := os.ReadFile(filepath.Join(home, "seen")); err == nil {
				err = json.Unmarshal(raw, &seen)
				if err != nil {
					t.Error(err)
				}
			}
			if seen != c.seen {
				t.Errorf("it says it saw %+v, want %+v", seen, c.seen)
			}
		})
	}
}
