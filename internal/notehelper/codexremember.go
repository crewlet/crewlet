package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// THE CODEX REMEMBERED THREADS (codex-remember): run once by a run's script,
// before its thread starts, where the launch restored a memory. Codex keeps a
// memory only of threads its own database has a row for, and drops the rest
// as it next consolidates; the box's database has none of the seat's earlier
// ones. One `thread/read` a thread, of the session file the launch wrote for
// it, makes the row (measured on 0.171.0 and 0.179.0), one at a time: sixteen
// at once took no less.

// rememberConfig is what -config names for codex-remember: the app-server's
// socket, the bound on the whole step in seconds, and the file naming each
// remembered thread's id on a line of its own.
type rememberConfig struct {
	Socket  string `json:"socket"`
	Wait    int    `json:"wait_seconds"`
	Threads string `json:"threads"`
}

// rememberMaxBytes bounds the file of remembered threads: 1 MiB, over twenty
// thousand ids, where Codex keeps a memory of far fewer.
const rememberMaxBytes = 1 << 20

// remembered is what codex-remember says on stdout, one line of JSON: how
// many threads the memory holds, how many Codex answered for and how many it
// refused, why the first was, what stopped the asking short, and Whole, that
// Codex was asked for every one and answered for at least one. NOT WHOLE IS A
// MEMORY CODEX MAY DROP THREADS OF THAT NOBODY REFUSED, so the run's take
// keeps nothing of it (internal/sandbox/executor's codexThreadsKept).
type remembered struct {
	Threads  int    `json:"threads"`
	Answered int    `json:"answered"`
	Refused  int    `json:"refused"`
	Refusal  string `json:"refusal,omitempty"`
	Stopped  string `json:"stopped,omitempty"`
	Whole    bool   `json:"whole"`
}

// runCodexRemember is codex-remember: exit 0 where the memory is whole
// ([remembered]), 1 where it is not or cannot be told, saying why.
func runCodexRemember(ctx context.Context, f flags, _ io.Reader, stdout, stderr io.Writer, _ func(string) string) int {
	got, err := codexRemember(ctx, f.config)
	switch {
	case err != nil:
		got.Stopped = err.Error()
	case !got.Whole:
		err = errors.New("codex refused every one: " + got.Refusal)
	}
	if werr := json.NewEncoder(stdout).Encode(got); err == nil {
		err = werr
	}
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: having Codex read the %d threads its memory is of, %d answered: %v\n",
			got.Threads, got.Answered, err)
		return exitError
	}
	return exitDone
}

// codexRemember asks config's app-server for each remembered thread. A REFUSAL
// COSTS ITS OWN THREAD: its file is missing or broken, and the rest are asked.
// No code tells it from a Codex that has no such request, which refuses alike,
// so one that answered for none is taken for that.
func codexRemember(ctx context.Context, config string) (remembered, error) {
	raw, err := readBounded(config, maxConfig)
	if err != nil {
		return remembered{}, err
	}
	var c rememberConfig
	if err = json.Unmarshal(raw, &c); err != nil {
		return remembered{}, fmt.Errorf("the remember config: %w", err)
	}
	if c.Socket == "" || c.Wait <= 0 || c.Threads == "" {
		return remembered{}, errors.New("the remember config names no socket, no wait or no file of threads")
	}
	if raw, err = readBounded(c.Threads, rememberMaxBytes); err != nil {
		return remembered{}, err
	}
	threads := strings.Fields(string(raw))
	got := remembered{Threads: len(threads), Whole: len(threads) == 0}
	if got.Whole {
		return got, nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(c.Wait)*time.Second)
	defer cancel()
	a, err := askAppServer(ctx, c.Socket, c.Wait)
	if err != nil {
		return got, err
	}
	defer a.close()
	for _, id := range threads {
		answer, err := a.call(ctx, "thread/read", map[string]any{"threadId": id, "includeTurns": false})
		if refusal := (*rpcError)(nil); errors.As(err, &refusal) {
			if got.Refused++; got.Refusal == "" {
				got.Refusal = refusal.Error()
			}
			continue
		}
		if err != nil {
			return got, err
		}
		var read struct {
			Thread struct {
				ID string `json:"id"`
			} `json:"thread"`
		}
		if err = json.Unmarshal(answer, &read); err != nil || read.Thread.ID != id {
			return got, fmt.Errorf("thread/read of %s answered with thread %q", id, read.Thread.ID)
		}
		got.Answered++
	}
	got.Whole = got.Answered > 0
	return got, nil
}
