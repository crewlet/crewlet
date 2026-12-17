package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"slices"
)

// runCodexHold is -adapter codex-hold: run by a run's script each time its turn
// is over, it reports what still runs to the hold route (-hold-env) as that
// changes and within every [holdBeat], until the engine says what to do, and
// prints `say <n>` (the note in -say, heard once its turn is over: -said), `end
// 0`, or `none 0` where nothing runs and nothing was asked. What runs is each
// sub-agent thread still active and the commands a thread not at work left
// running: a working sub-agent's are its own. Codex opens no turn at a
// sub-agent's end (0.171.0, measured), so `tells` is false. With -working it
// only says, within every beat, that the agent has a turn, until it ends or its
// script is gone.
func runCodexHold(ctx context.Context, f flags, _ io.Reader, stdout, stderr io.Writer,
	getenv func(string) string) int {
	fail := func(status int, err error) int {
		fmt.Fprintf(stderr, "notehelper: codex-hold: %v\n", err)
		return status
	}
	if f.holdEnv == "" || f.tries == "" || (!f.working && (f.socket == "" || f.threadFile == "" || f.say == "")) ||
		(f.limit > 0 && (f.rollout == "" || f.after < 0)) {
		return fail(exitUsage, errors.New("it takes -hold-env, the variable holding the hold route, and -tries, the "+
			"file keeping its tries; and but for -working -socket, -thread-file and -say, the file for what the "+
			"engine says; with -limit, also -rollout and -after"))
	}
	h, err := newHolder(f, getenv, stderr)
	if err != nil {
		return fail(exitUsage, err)
	}
	if f.working {
		h.working(ctx, os.Getppid)
		return exitDone
	}
	thread, err := readThread(f.threadFile)
	if err != nil {
		return fail(exitError, err)
	}
	conn, err := dialSocket(ctx, f.socket, h.pace)
	if err != nil {
		return fail(exitError, err)
	}
	a, err := openHoldSession(ctx, conn, h.pace)
	if err != nil {
		_ = conn.Close()
		return fail(exitError, err)
	}
	defer a.close()
	word, err := h.ask(ctx, func(ctx context.Context) ([]heldWork, *int, error) {
		return codexWork(ctx, a, thread, f)
	})
	if err != nil {
		return fail(exitError, err)
	}
	if err := handOver(word, f.say, stdout); err != nil {
		return fail(exitError, err)
	}
	return exitDone
}

// openHoldSession joins the app-server on conn with its experimental API, which
// alone lists a thread's background commands (0.171.0, measured).
func openHoldSession(ctx context.Context, conn net.Conn, pace pacing) (*appServer, error) {
	return openAppSession(ctx, conn, "", pace, events{}, skillSet{}, map[string]any{"experimentalApi": true})
}

// codexWork is what still runs of the run on thread, by id, and the requests left
// under its cap, nil with none.
func codexWork(ctx context.Context, a *appServer, thread string, f flags) ([]heldWork, *int, error) {
	threads, err := loadedThreads(ctx, a)
	if err != nil {
		return nil, nil, err
	}
	spawned, idle := map[string]loadedThread{}, []string{thread}
	var work []heldWork
	for _, id := range slices.Sorted(maps.Keys(threads)) {
		if id == thread || !descends(id, thread, threads) {
			continue
		}
		spawned[id] = threads[id]
		if threads[id].Status.Type == "active" {
			work = append(work, heldWork{ID: id, Kind: "subagent", Name: holdName(threads[id].Preview)})
			continue
		}
		idle = append(idle, id)
	}
	for _, id := range idle {
		shells, lerr := backgroundTerminals(ctx, a, id)
		if lerr != nil {
			return nil, nil, lerr
		}
		work = append(work, shells...)
	}
	if f.limit == 0 {
		return work, nil, nil
	}
	s, err := readSettled(thread, f.rollout, f.after, spawned)
	if err != nil {
		return nil, nil, err
	}
	// THE SAME COUNT THE SCRIPT STOPS ITS TURNS BY: the responses stated, or the
	// turns, each at least one request, where that is more.
	return work, new(max(f.limit-max(s.responses(), f.turns), 0)), nil
}

// backgroundTerminals is the commands thread left running, page by page.
func backgroundTerminals(ctx context.Context, a *appServer, thread string) ([]heldWork, error) {
	var shells []heldWork
	params := map[string]any{"threadId": thread}
	for {
		raw, err := a.call(ctx, "thread/backgroundTerminals/list", params)
		if err != nil {
			return nil, fmt.Errorf("listing what thread %s left running: %w", thread, err)
		}
		var page struct {
			Data []struct {
				Item    string `json:"itemId"`
				Command string `json:"command"`
			} `json:"data"`
			NextCursor string `json:"nextCursor"`
		}
		if err = json.Unmarshal(raw, &page); err != nil {
			return nil, fmt.Errorf("reading what thread %s left running: %w", thread, err)
		}
		for _, t := range page.Data {
			shells = append(shells, heldWork{ID: t.Item, Kind: "shell", Name: holdName(t.Command)})
		}
		if page.NextCursor == "" {
			return shells, nil
		}
		params["cursor"] = page.NextCursor
	}
}
