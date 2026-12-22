package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// holdLock takes the flock of the lock beside the memory directory dir, as
// Codex does while it writes one, until the test ends or let is called.
func holdLock(t *testing.T, dir string) (let func()) {
	t.Helper()
	file, err := os.OpenFile(dir+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return func() { _ = file.Close() }
}

// CODEX'S MEMORY WORK IS OVER ONCE ITS LOCK STANDS AND IS FREE, and never
// before: none yet is work that still learns, a held one work that writes. A
// free one proves the last turn's work alone, so where a later turn began over
// an earlier's, or a second memory's lock never came, the wait ends once the
// server's log is quiet, unsure. A held lock is never quiet's to end, a log that
// grows is never quiet, a server gone or an end asked is said as that, and a Codex
// that keeps no memory in the run's thread is waited for not at all.
//
// Mutations, each red: take no lock, or a held one, for work that is over; ignore
// the turn begun over another's; want one lock of two; let quiet end a held wait;
// start no quiet again as the log grows; wait on a server gone, or a Codex that
// keeps none; ask of no thread, or of it alone; take one that says nothing for none.
func TestCodexsMemoryWorkIsOverOnceItsLockIsFree(t *testing.T) {
	t.Parallel()
	const v1, v2 = "memories", "memories_v2"
	both := map[string]any{"version": "v1", "dual_write": true}
	list := func(on bool) (any, *rpcError) {
		return map[string]any{"data": []map[string]any{{"name": "hooks", "enabled": !on}, {"name": "memories", "enabled": on}}}, nil
	}
	refused := func(string) (any, *rpcError) { return nil, &rpcError{Code: -32600, Message: "no such thing"} }
	for name, c := range map[string]struct {
		free, held []string
		let        bool // the held lock let go once the wait has begun
		turns      string
		memories   map[string]any
		grows      bool // the log is longer at every other look
		quiet      int
		bound      int
		gone       bool // no server listens
		ended      bool // an end is asked before the wait
		once       bool
		features   func(thread string) (any, *rpcError) // its list of features, nil for none of them
		want       string
	}{
		"free":                             {free: []string{v2}, turns: "0\n", want: memoriesDone},
		"held, then let go":                {held: []string{v2}, let: true, turns: "0\n", want: memoriesDone},
		"held to the bound":                {held: []string{v2}, turns: "0\n", quiet: 1, bound: 3, want: memoriesCut},
		"none yet, and a log that grows":   {turns: "0\n", grows: true, quiet: 2, bound: 5, want: memoriesCut},
		"none ever":                        {turns: "0\n", quiet: 1, want: memoriesUnsure},
		"a later turn after the earlier's": {free: []string{v2}, turns: "0\n1\n", want: memoriesDone},
		"a later turn over the earlier's":  {free: []string{v2}, turns: "0\n0\n", quiet: 1, want: memoriesUnsure},
		"both, one free":                   {free: []string{v1}, turns: "0\n", memories: both, quiet: 1, want: memoriesUnsure},
		"both free":                        {free: []string{v1, v2}, turns: "0\n", memories: both, want: memoriesDone},
		"both, a later turn over one": {free: []string{v1, v2}, turns: "0\n1\n", memories: both, quiet: 1,
			want: memoriesUnsure},
		"the newer alone, chosen": {free: []string{v2}, turns: "0\n",
			memories: map[string]any{"version": "v2", "dual_write": true}, want: memoriesDone},
		"no older memory to write beside": {free: []string{v2}, turns: "0\n",
			memories: map[string]any{"dual_write": true}, want: memoriesDone},
		"no server":      {held: []string{v2}, turns: "0\n", gone: true, want: memoriesCrashed},
		"one look, free": {free: []string{v2}, turns: "0\n", once: true, want: memoriesDone},
		"one look, held": {held: []string{v2}, turns: "0\n", once: true, want: memoriesCut},
		"an end asked":   {held: []string{v2}, turns: "0\n", ended: true, want: memoriesCut},
		"a Codex that keeps none": {turns: "0\n0\n", want: memoriesDone,
			features: func(string) (any, *rpcError) { return list(false) }},
		"none in this thread alone": {turns: "0\n", want: memoriesDone,
			features: func(thread string) (any, *rpcError) { return list(thread != "t-1") }},
		"none, in a thread it let go": {turns: "0\n", want: memoriesDone, features: func(thread string) (any, *rpcError) {
			if thread != "" {
				return refused(thread)
			}
			return list(false)
		}},
		"one kept, said": {turns: "0\n", quiet: 1, want: memoriesUnsure,
			features: func(string) (any, *rpcError) { return list(true) }},
		"one that lists no features": {turns: "0\n", quiet: 1, want: memoriesUnsure, features: refused},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			let := func() {}
			for _, dir := range c.free {
				holdLock(t, filepath.Join(home, dir))()
			}
			for _, dir := range c.held {
				let = holdLock(t, filepath.Join(home, dir))
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			socket := filepath.Join(home, "none")
			if !c.gone {
				socket = fakeCodex(t, func(method string, params json.RawMessage) (any, *rpcError) {
					switch {
					case method == "experimentalFeature/list" && c.features != nil:
						asked := struct{ ThreadID string }{}
						_ = json.Unmarshal(params, &asked)
						return c.features(asked.ThreadID)
					case method != "config/read":
						return map[string]any{}, nil
					}
					if c.let {
						let()
					}
					if c.ended {
						cancel()
					}
					return map[string]any{"config": map[string]any{"memories": c.memories}}, nil
				})
			}
			turns := filepath.Join(home, "turns")
			if err := os.WriteFile(turns, []byte(c.turns), 0o600); err != nil {
				t.Fatal(err)
			}
			looks := int64(0)
			got, err := waitMemories(ctx, memoriesConfig{Socket: socket, Log: "unread", Turns: turns,
				Dirs: []string{filepath.Join(home, v1), filepath.Join(home, v2)}, Quiet: cmp.Or(c.quiet, 60),
				Bound: cmp.Or(c.bound, 60)}, "t-1", c.once, func() int64 {
				if c.grows {
					looks++
				}
				return looks / 2
			})
			if err != nil || got != c.want {
				t.Errorf("the wait said %q (%v), want %q", got, err, c.want)
			}
		})
	}
}

// A TURN TAKES THE LAST ONE'S FREE LOCK AWAY, so the next is its own work's, and
// says how many it took; it leaves one that is held, which Codex must not lose
// from under itself, and says none.
//
// Mutations, each red: remove a held lock; leave a free one; say a held one free.
func TestATurnTakesTheLastOnesLockAway(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	one, two := filepath.Join(home, "memories"), filepath.Join(home, "memories_v2")
	turns, config := filepath.Join(home, "turns"), filepath.Join(home, "config.json")
	raw, _ := json.Marshal(memoriesConfig{Socket: "s", Log: "l", Dirs: []string{one, two}, Turns: turns, Bound: 1, Quiet: 1})
	if err := os.WriteFile(config, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	due := func() {
		t.Helper()
		var errs bytes.Buffer
		if code, once := runOnce(t.Context(), []string{"-adapter", "codex-memories-due", "-config", config},
			func(string) string { return "" }, strings.NewReader(""), &errs, &errs); !once || code != exitDone {
			t.Fatalf("exit %d: %s", code, errs.String())
		}
	}
	stands := func(dir string) bool {
		_, err := os.Lstat(dir + ".lock")
		return !errors.Is(err, fs.ErrNotExist)
	}
	due()
	holdLock(t, one)()
	holdLock(t, two)()
	due()
	if stands(one) || stands(two) {
		t.Error("a free lock was left standing")
	}
	holdLock(t, two)
	due()
	if !stands(two) {
		t.Error("a held lock was removed")
	}
	if said, err := os.ReadFile(turns); err != nil || string(said) != "0\n2\n0\n" {
		t.Errorf("the turns say %q (%v), want 0, 2 and 0 free", said, err)
	}
}
