package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// WHEN CODEX'S MEMORY WORK IS OVER (codex-memories-due, codex-memories). Codex
// starts it beside each turn it is given and says its end nowhere: it learns
// from earlier threads, then opens a lock file beside the memory's directory and
// holds its flock until the memory is written, or lets it go where there is
// nothing to write or it may not yet (memories/write/src at rust-v0.171.0, and
// measured). So codex-memories-due removes the file before a turn, and
// codex-memories waits until it stands and is free. A lock goes with its
// process, so a file a killed Codex left holds nothing (measured).

// memoriesConfig is what -config names for both: the app-server's socket and
// its log; the memory's directories, each lock beside its own; the file
// codex-memories-due says in, a line a turn, how many locks stood free; and
// the bounds, in seconds, on the whole wait and on a log that says nothing.
type memoriesConfig struct {
	Socket string   `json:"socket"`
	Log    string   `json:"log"`
	Dirs   []string `json:"dirs"`
	Turns  string   `json:"turns"`
	Bound  int      `json:"bound_seconds"`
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
	if c.Socket == "" || c.Log == "" || len(c.Dirs) == 0 || c.Turns == "" || c.Bound <= 0 || c.Quiet <= 0 {
		return memoriesConfig{}, errors.New("the memories config names no socket, log, directory, file of turns or bound")
	}
	return c, nil
}

// lockState is how a memory's lock file stands.
type lockState string

const (
	lockAbsent lockState = "absent"
	lockHeld   lockState = "held"
	lockFree   lockState = "free"
)

// memoryLock is how the lock of the memory directory dir stands, removed under
// its own flock where remove and nobody holds it. A lock that cannot be tried
// is free: Codex cannot take it either, and ends its work there.
func memoryLock(dir string, remove bool) (lockState, error) {
	name := dir + ".lock"
	file, err := os.OpenFile(name, os.O_RDWR|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0) //nolint:gosec // the lock Codex keeps beside its memory
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return lockAbsent, nil
	case err != nil:
		return "", err
	}
	defer func() { _ = file.Close() }()
	if err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); errors.Is(err, syscall.EWOULDBLOCK) {
		return lockHeld, nil
	}
	if remove {
		return lockFree, os.Remove(name)
	}
	return lockFree, nil
}

// memoryLocks is how each lock of dirs stands.
func memoryLocks(dirs []string, remove bool) ([]lockState, error) {
	states := make([]lockState, len(dirs))
	for i, dir := range dirs {
		var err error
		if states[i], err = memoryLock(dir, remove); err != nil {
			return nil, err
		}
	}
	return states, nil
}

// freeLocks is how many of states are free, 0 where one is held.
func freeLocks(states []lockState) int {
	free := 0
	for _, s := range states {
		switch s {
		case lockHeld:
			return 0
		case lockFree:
			free++
		}
	}
	return free
}

// runCodexMemoriesDue is codex-memories-due, run before each turn: exit 0 with
// the turn's line written, 1 where it could not be, and the turn runs on.
func runCodexMemoriesDue(_ context.Context, f flags, _ io.Reader, _, stderr io.Writer, _ func(string) string) int {
	err := func() error {
		c, err := readMemoriesConfig(f.config)
		if err != nil {
			return err
		}
		states, err := memoryLocks(c.Dirs, true)
		if err != nil {
			return err
		}
		file, err := os.OpenFile(c.Turns, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600) //nolint:gosec // the run's own state
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(file, freeLocks(states))
		return errors.Join(err, file.Close())
	}()
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: readying the wait for Codex's memory: %v\n", err)
		return exitError
	}
	return exitDone
}

// What codex-memories says on stdout, one word: the work is over; it is as far
// as anything tells; it was still at work when the wait ended; its server went.
const (
	memoriesDone    = "done"
	memoriesUnsure  = "unsure"
	memoriesCut     = "cut"
	memoriesCrashed = "crashed"
)

// memoriesPoll is how often the wait looks: a next message waits out what is
// left of one, and a look is one open and one flock.
const memoriesPoll = 200 * time.Millisecond

// runCodexMemories is codex-memories: it waits until Codex's memory work is
// over and says how it ended. A signal is an end asked of the run, so what still
// runs is cut. Exit 1 where it cannot tell anything, saying why.
func runCodexMemories(ctx context.Context, f flags, _ io.Reader, stdout, stderr io.Writer, _ func(string) string) int {
	c, err := readMemoriesConfig(f.config)
	if err == nil {
		var said string
		if said, err = waitMemories(ctx, c, f.thread, f.once, logSize(c.Log)); err == nil {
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

// waitMemories is codex-memories' wait, one look of it where once, size its
// log's. A LATER TURN'S WORK TAKES THE LOCK WHILE AN EARLIER TURN'S STILL LEARNS
// (measured), and a free lock then proves only one of them over: where a later
// turn began before the earlier's was, the wait ends once the server's log is
// quiet too, unsure.
func waitMemories(ctx context.Context, c memoriesConfig, thread string, once bool, size func() int64) (string, error) {
	turns, err := readBounded(c.Turns, maxConfig)
	if err != nil {
		return "", err
	}
	began := strings.Fields(string(turns))
	if len(began) == 0 {
		return "", errors.New("no turn was readied")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(c.Bound)*time.Second)
	defer cancel()
	a, err := askAppServer(ctx, c.Socket, c.Bound)
	switch {
	case ctx.Err() != nil:
		return memoriesCut, nil
	case err != nil:
		return memoriesCrashed, nil //nolint:nilerr // a server that takes no dial has no memory work left
	}
	defer a.close()
	on, err := memoriesOn(ctx, a, thread)
	want := 0
	if err == nil && on {
		want, err = memoriesWanted(ctx, a, c.Dirs)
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
	if !on {
		return memoriesDone, nil
	}
	// AN EARLIER TURN'S WORK WAS OVER only where all its locks stood free.
	overlapped := slices.ContainsFunc(began[1:], func(free string) bool {
		n, err := strconv.Atoi(free)
		return err != nil || n < want
	})
	tick := time.NewTicker(memoriesPoll)
	defer tick.Stop()
	last := size()
	quiet := time.NewTimer(time.Duration(c.Quiet) * time.Second)
	defer quiet.Stop()
	silent := false
	for {
		states, err := memoryLocks(c.Dirs, false)
		if err != nil {
			return "", err
		}
		// THE LOG GROWS WITH EACH REQUEST, and nothing but the memory makes one
		// once the run's turns are over.
		if now := size(); now != last {
			last, silent = now, false
			quiet.Reset(time.Duration(c.Quiet) * time.Second)
		}
		switch {
		case freeLocks(states) >= want && !overlapped:
			return memoriesDone, nil
		case !slices.Contains(states, lockHeld) && silent:
			return memoriesUnsure, nil
		case once:
			return memoriesCut, nil
		}
		select {
		case <-ctx.Done():
			return memoriesCut, nil
		case <-a.gone():
			return memoriesCrashed, nil
		case <-quiet.C:
			silent = true
		case <-tick.C:
		}
	}
}

// memoriesOn is whether Codex keeps a memory in thread, "" for none known: its
// own answer, every layer of its configuration and each name of the feature
// counted. ONE THAT KEEPS NONE OPENS NO LOCK, and would be waited for until its
// log is quiet. A Codex that does not say is taken to keep one.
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

// memoriesWanted is how many memories Codex writes a turn: one, or both where a
// person has it write the newer beside the older they chose or still have.
func memoriesWanted(ctx context.Context, a *appServer, dirs []string) (int, error) {
	answer, err := a.call(ctx, "config/read", map[string]any{})
	if refusal := (*rpcError)(nil); errors.As(err, &refusal) {
		return 1, nil
	}
	if err != nil {
		return 0, err
	}
	var read struct {
		Config struct {
			Memories struct {
				Version string `json:"version"`
				Both    bool   `json:"dual_write"`
			} `json:"memories"`
		} `json:"config"`
	}
	if err = json.Unmarshal(answer, &read); err != nil {
		return 0, fmt.Errorf("the answer to config/read: %w", err)
	}
	m := read.Config.Memories
	if !m.Both || m.Version == "v2" {
		return 1, nil
	}
	if m.Version == "" {
		if _, err := os.Stat(dirs[0]); err != nil {
			return 1, nil //nolint:nilerr // no older memory to write beside
		}
	}
	return len(dirs), nil
}
