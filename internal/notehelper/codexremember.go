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
// remembered thread's id on a line of its own, past a tab `placed` where the
// launch wrote its session file.
type rememberConfig struct {
	Socket  string `json:"socket"`
	Wait    int    `json:"wait_seconds"`
	Threads string `json:"threads"`
}

// rememberMaxBytes bounds the file of remembered threads: 1 MiB, over twenty
// thousand ids, where Codex keeps a memory of far fewer.
const rememberMaxBytes = 1 << 20

// rememberNamesMax bounds the refused threads named, the rest counted.
const rememberNamesMax = 64

// remembered is what codex-remember says on stdout, one line of JSON: how
// many threads the memory holds, how many Codex answered for and how many it
// refused, both over again for those of a file the launch placed, which the
// refused were and why the first was, what stopped the asking short, the days
// Codex's configuration keeps an unused thread, where it sets them, and Whole:
// that Codex was asked for every one, answered for at least one, and did not
// refuse every file the launch placed, which would be the files' form and no
// thread's own fault. NOT WHOLE IS A MEMORY CODEX MAY DROP THREADS OF THAT
// NOBODY REFUSED (internal/sandbox/executor's codexThreadsKept).
type remembered struct {
	Threads       int      `json:"threads"`
	Answered      int      `json:"answered"`
	Refused       int      `json:"refused"`
	Placed        int      `json:"placed"`
	PlacedRefused int      `json:"placed_refused"`
	Refusal       string   `json:"refusal,omitempty"`
	RefusedIDs    []string `json:"refused_ids,omitempty"`
	UnusedDays    *int64   `json:"unused_days,omitempty"`
	Stopped       string   `json:"stopped,omitempty"`
	Whole         bool     `json:"whole"`
}

// runCodexRemember is codex-remember: exit 0 where the memory is whole
// ([remembered]), 1 where it is not or cannot be told, saying why.
func runCodexRemember(ctx context.Context, f flags, _ io.Reader, stdout, stderr io.Writer, _ func(string) string) int {
	got, err := codexRemember(ctx, f.config)
	switch {
	case err != nil:
		got.Stopped = err.Error()
	case !got.Whole:
		err = errors.New("codex refused every one, or every file the launch wrote: " + got.Refusal)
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
// No code tells it from a Codex that has no such request, or reads no file of
// the launch's form, which refuse alike: whole tells ([remembered]).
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
	threads := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if threads[0] == "" {
		threads = nil
	}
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
	if got.UnusedDays, err = codexUnusedDays(ctx, a); err != nil {
		return got, err
	}
	for _, line := range threads {
		id, as, _ := strings.Cut(line, "\t")
		placed := as == "placed"
		if placed {
			got.Placed++
		}
		answer, err := a.call(ctx, "thread/read", map[string]any{"threadId": id, "includeTurns": false})
		if refusal := (*rpcError)(nil); errors.As(err, &refusal) {
			if got.Refused++; got.Refused == 1 {
				got.Refusal = refusal.Error()
			}
			if len(got.RefusedIDs) < rememberNamesMax {
				got.RefusedIDs = append(got.RefusedIDs, id)
			}
			if placed {
				got.PlacedRefused++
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
	got.Whole = got.Answered > 0 && (got.Placed == 0 || got.PlacedRefused < got.Placed)
	return got, nil
}

// codexUnusedDays is the memories.max_unused_days in force, nil where the
// configuration sets none or Codex refuses to say: then its default holds.
func codexUnusedDays(ctx context.Context, a *appServer) (*int64, error) {
	answer, err := a.call(ctx, "config/read", map[string]any{})
	if refusal := (*rpcError)(nil); errors.As(err, &refusal) {
		return nil, nil //nolint:nilnil // unset, which the caller has a default for
	}
	if err != nil {
		return nil, err
	}
	var read struct {
		Config struct {
			Memories struct {
				Days *int64 `json:"max_unused_days"`
			} `json:"memories"`
		} `json:"config"`
	}
	if err = json.Unmarshal(answer, &read); err != nil {
		return nil, fmt.Errorf("the answer to config/read: %w", err)
	}
	return read.Config.Memories.Days, nil
}
