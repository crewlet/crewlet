package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"time"
)

// runCodexSettle is -adapter codex-settle. Codex 0.171.0's `exec --remote`
// returns once the run's own turn completes, its sub-agents' threads still
// working on the app-server (measured), so the run's script runs this once it
// has: the run's thread off -thread-file, the app-server joined over -socket,
// and every thread it holds whose parent chain leads to the run's read until
// none is active, or once with -once. It prints `spawned <n> active <m>`: the
// run's sub-agent threads, and those still working as it ended. 0 once it
// printed; 1 where it cannot read them, or was ended before none was active.
func runCodexSettle(ctx context.Context, f flags, _ io.Reader, stdout, stderr io.Writer,
	_ func(string) string) int {
	if f.socket == "" || f.threadFile == "" {
		fmt.Fprintln(stderr, "notehelper: codex-settle takes -socket, the app-server's unix socket, and "+
			"-thread-file, the file holding the run's thread id")
		return exitUsage
	}
	thread, err := readThread(f.threadFile)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: %v\n", err)
		return exitError
	}
	conn, err := dialSocket(ctx, f.socket, defaultPacing)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: %v\n", err)
		return exitError
	}
	spawned, active, err := settle(ctx, conn, thread, f.once, defaultPacing)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: the run's sub-agents: %v\n", err)
		return exitError
	}
	fmt.Fprintf(stdout, "spawned %d active %d\n", spawned, active)
	return exitDone
}

// settle reads the run's sub-agent threads over conn until none is active, or
// once: how many the run spawned and how many are still active. A pause
// between two reads is the pacing's waitFirst, doubling to its waitMost, the
// thread file's own: a thread's status is the app-server's, and Codex 0.171.0
// keeps a finished one loaded, idle (measured).
func settle(ctx context.Context, conn net.Conn, thread string, once bool, p pacing) (spawned, active int, err error) {
	a, err := openAppSession(ctx, conn, "", p, events{}, skillSet{})
	if err != nil {
		_ = conn.Close()
		return 0, 0, err
	}
	defer a.close()
	seen := map[string]bool{}
	for wait := time.Duration(0); ; {
		threads, err := loadedThreads(ctx, a)
		if err != nil {
			return len(seen), 0, err
		}
		active = 0
		for id, t := range threads {
			if id != thread && descends(id, thread, threads) {
				seen[id] = true
				if t.Status.Type == "active" {
					active++
				}
			}
		}
		if once || active == 0 {
			return len(seen), active, nil
		}
		wait = next(wait, p.waitFirst, p.waitMost)
		if !sleep(ctx, wait) {
			return len(seen), active, fmt.Errorf("ended with %d of them still working: %w", active, ctx.Err())
		}
	}
}

// loadedThread is what thread/read says of a thread: its parent, and its
// status (`active`, `idle`, `notLoaded` or `systemError`).
type loadedThread struct {
	Parent string `json:"parentThreadId"`
	Status struct {
		Type string `json:"type"`
	} `json:"status"`
}

// loadedThreads is every thread the app-server holds, by id: thread/loaded/list
// page by page, then thread/read of each.
func loadedThreads(ctx context.Context, a *appServer) (map[string]loadedThread, error) {
	var ids []string
	cursor := ""
	for {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := a.call(ctx, "thread/loaded/list", params)
		if err != nil {
			return nil, fmt.Errorf("listing the app-server's threads: %w", err)
		}
		var page struct {
			Data       []string `json:"data"`
			NextCursor string   `json:"nextCursor"`
		}
		if err = json.Unmarshal(raw, &page); err != nil {
			return nil, fmt.Errorf("reading the app-server's threads: %w", err)
		}
		ids = append(ids, page.Data...)
		if cursor = page.NextCursor; cursor == "" {
			break
		}
	}
	threads := make(map[string]loadedThread, len(ids))
	for _, id := range ids {
		raw, err := a.call(ctx, "thread/read", map[string]any{"threadId": id})
		if err != nil {
			return nil, fmt.Errorf("reading thread %s: %w", id, err)
		}
		var read struct {
			Thread loadedThread `json:"thread"`
		}
		if err = json.Unmarshal(raw, &read); err != nil {
			return nil, fmt.Errorf("reading thread %s: %w", id, err)
		}
		threads[id] = read.Thread
	}
	return threads, nil
}

// descends reports whether id's parent chain in threads reaches root, a chain
// that loops or leaves threads never doing so.
func descends(id, root string, threads map[string]loadedThread) bool {
	for range len(threads) {
		t, ok := threads[id]
		if !ok || t.Parent == "" {
			return false
		}
		if t.Parent == root {
			return true
		}
		id = t.Parent
	}
	return false
}
