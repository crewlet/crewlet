package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"time"
)

// runCodexSettle is -adapter codex-settle. Codex 0.171.0's `exec --remote`
// returns once the run's own turn completes, its sub-agents' threads still
// working on the app-server (measured), so the run's script runs this once it
// has: the run's thread off -thread-file, the app-server joined over -socket,
// and every thread it holds whose parent chain leads to the run's read until
// none is active, or once with -once. It prints `spawned <n> active <m>
// undelivered <u> responses <r>`: the run's sub-agent threads, those still
// working, those whose result the run's rollout (-rollout, past its first
// -after lines) holds no request after ([undelivered]), and the run's model
// responses, its own and its sub-agents'. 0 once it printed; 1 where it
// cannot read them, or was ended before none was active.
func runCodexSettle(ctx context.Context, f flags, _ io.Reader, stdout, stderr io.Writer,
	_ func(string) string) int {
	if f.socket == "" || f.threadFile == "" || f.rollout == "" || f.after < 0 {
		fmt.Fprintln(stderr, "notehelper: codex-settle takes -socket, the app-server's unix socket, "+
			"-thread-file, the file holding the run's thread id, -rollout, its rollout, and -after, the lines "+
			"of it an earlier run wrote")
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
	run, err := readRollout(f.rollout, f.after)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: the run's rollout -rollout %s: %v\n", f.rollout, err)
		return exitError
	}
	responses := run.responses
	for _, t := range spawned {
		sub, err := readRollout(t.Path, 0)
		if errors.Is(err, os.ErrNotExist) || t.Path == "" {
			continue // a sub-agent not yet started has written none
		}
		if err != nil {
			fmt.Fprintf(stderr, "notehelper: a sub-agent's rollout %s: %v\n", t.Path, err)
			return exitError
		}
		responses += sub.responses
	}
	fmt.Fprintf(stdout, "spawned %d active %d undelivered %d responses %d\n", len(spawned), active,
		run.undelivered(spawned), responses)
	return exitDone
}

// settle reads the run's sub-agent threads over conn until none is active, or
// once: each the run spawned, by id, and how many are still active. A pause
// between two reads is the pacing's waitFirst, doubling to its waitMost, the
// thread file's own: a thread's status is the app-server's, and Codex 0.171.0
// keeps a finished one loaded, idle (measured).
func settle(ctx context.Context, conn net.Conn, thread string, once bool, p pacing) (map[string]loadedThread, int, error) {
	a, err := openAppSession(ctx, conn, "", p, events{}, skillSet{})
	if err != nil {
		_ = conn.Close()
		return nil, 0, err
	}
	defer a.close()
	seen := map[string]loadedThread{}
	for wait := time.Duration(0); ; {
		threads, err := loadedThreads(ctx, a)
		if err != nil {
			return seen, 0, err
		}
		active := 0
		for id, t := range threads {
			if id != thread && descends(id, thread, threads) {
				seen[id] = t
				if t.Status.Type == "active" {
					active++
				}
			}
		}
		if once || active == 0 {
			return seen, active, nil
		}
		wait = next(wait, p.waitFirst, p.waitMost)
		if !sleep(ctx, wait) {
			return seen, active, fmt.Errorf("ended with %d of them still working: %w", active, ctx.Err())
		}
	}
}

// loadedThread is what thread/read says of a thread: its parent, its rollout,
// and its status (`active`, `idle`, `notLoaded` or `systemError`).
type loadedThread struct {
	Parent string `json:"parentThreadId"`
	Path   string `json:"path"`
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

// rolloutRead is what a rollout's lines say: its model responses (each a
// token_usage_record line), and the place of the last one and of each
// sub-agent's newest result notification, by the sub-agent's thread.
type rolloutRead struct {
	responses, lastResponse int
	notified                map[string]int
}

// undelivered is how many of spawned have a result the rollout holds no
// response after. Codex 0.171.0 writes a finished sub-agent's result into its
// parent's rollout, a user message `<subagent_notification>` naming the
// thread as agent_path, as it puts it in front of the model: inside a turn,
// before that turn's next request; between turns, before the next turn's
// first (measured). So one with no response after it reached no model request.
func (r rolloutRead) undelivered(spawned map[string]loadedThread) int {
	n := 0
	for id := range spawned {
		if at, ok := r.notified[id]; !ok || at > r.lastResponse {
			n++
		}
	}
	return n
}

// rolloutHead is how much of a rollout line is read: a line's type and a
// notification's agent_path come first, and a result past it is never read.
const rolloutHead = 64 << 10

var (
	rolloutResponse  = []byte(`"type":"token_usage_record"`)
	rolloutNotified  = []byte(`<subagent_notification>`)
	rolloutAgentPath = regexp.MustCompile(`\\"agent_path\\":\\"([0-9A-Za-z-]+)\\"`)
)

// readRollout reads the rollout at path past its first after lines, each to
// [rolloutHead].
func readRollout(path string, after int) (rolloutRead, error) {
	read := rolloutRead{lastResponse: -1, notified: map[string]int{}}
	f, err := os.Open(path) //nolint:gosec // a rollout the run's app-server named, in the box's own home
	if err != nil {
		return read, err
	}
	defer func() { _ = f.Close() }()
	r := bufio.NewReaderSize(f, 64<<10)
	for i := 0; ; i++ {
		head, err := readHead(r)
		switch {
		case errors.Is(err, io.EOF):
			// A LAST LINE WITH NO END is one Codex is still writing, or one a
			// kill left torn: neither a response nor a result yet.
			return read, nil
		case err != nil:
			return read, err
		case i < after:
			continue
		case bytes.Contains(head, rolloutResponse):
			read.responses++
			read.lastResponse = i
		case bytes.Contains(head, rolloutNotified):
			if m := rolloutAgentPath.FindSubmatch(head); m != nil {
				read.notified[string(m[1])] = i
			}
		}
	}
}

// readHead reads one line of r, keeping its first [rolloutHead] bytes; io.EOF
// with what it read where the line has no end.
func readHead(r *bufio.Reader) ([]byte, error) {
	var head []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(head) < rolloutHead {
			head = append(head, chunk[:min(len(chunk), rolloutHead-len(head))]...)
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return head, err
		}
	}
}
