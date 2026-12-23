package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// WHAT A RUN LEFT RUNNING IS ENDED BEFORE ITS SERVER GOES ON FOR THE MEMORY: its
// own commands and its sub-agents', of no other thread, and it is over once a
// look finds none, not as Codex answers. A sub-agent still at work is said, with
// nothing ended; a command Codex cannot end, or a refusal, is no answer at all.
//
// Mutations, each red: end the run's own alone; end another thread's; say over
// once Codex has answered; say over beside a sub-agent at work, or end the run's
// commands first; or take a refusal for none left.
func TestWhatARunLeftRunningIsEnded(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		child  string              // the sub-agent's status
		left   map[string][]string // each thread's commands
		stays  int                 // the looks a command outlives its end by, -1 for all
		refuse string              // a method refused
		want   string
		ended  []string // the threads whose commands were ended
	}{
		"nothing":                  {child: "idle", want: workOver},
		"the run's":                {child: "idle", left: map[string][]string{"run": {"a", "b"}}, want: workOver, ended: []string{"run"}},
		"a sub-agent's":            {child: "idle", left: map[string][]string{"grandchild": {"a"}}, want: workOver, ended: []string{"grandchild"}},
		"another thread's":         {child: "idle", left: map[string][]string{"other": {"a"}}, want: workOver},
		"one that goes on a while": {child: "idle", left: map[string][]string{"run": {"a"}}, stays: 2, want: workOver, ended: []string{"run"}},
		"one that never ends":      {child: "idle", left: map[string][]string{"run": {"a"}}, stays: -1, ended: []string{"run"}},
		"a sub-agent at work":      {child: "active", left: map[string][]string{"run": {"a"}, "child": {"b"}}, want: workActive},
		"no listing":               {child: "idle", refuse: "thread/backgroundTerminals/list"},
		"no end": {child: "idle", left: map[string][]string{"run": {"a"}}, refuse: "thread/backgroundTerminals/clean",
			ended: []string{"run"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			// The server may still be answering as the step ends.
			var mu sync.Mutex
			ended, looks := map[string]int{}, 0
			parents := map[string]string{"run": "", "child": "run", "grandchild": "child", "other": ""}
			socket := fakeCodex(t, func(method string, params json.RawMessage) (any, *rpcError) {
				mu.Lock()
				defer mu.Unlock()
				var asked struct {
					Thread string `json:"threadId"`
				}
				_ = json.Unmarshal(params, &asked)
				if method == "thread/backgroundTerminals/clean" {
					ended[asked.Thread]++
				}
				if method == c.refuse {
					return nil, &rpcError{Code: -32600, Message: "no such thing"}
				}
				switch method {
				case "thread/loaded/list":
					return map[string]any{"data": []string{"run", "child", "grandchild", "other"}}, nil
				case "thread/read":
					status := "idle"
					if asked.Thread == "child" {
						status = c.child
					}
					return map[string]any{"thread": map[string]any{"parentThreadId": parents[asked.Thread],
						"status": map[string]any{"type": status}}}, nil
				case "thread/backgroundTerminals/list":
					data := []map[string]any{}
					if n := ended[asked.Thread]; n == 0 || c.stays < 0 || n <= c.stays {
						for _, id := range c.left[asked.Thread] {
							data = append(data, map[string]any{"itemId": id, "command": "sleep 60"})
						}
					}
					if looks++; c.stays < 0 && looks > 12 {
						cancel()
					}
					return map[string]any{"data": data}, nil
				}
				return map[string]any{}, nil
			})
			conn, err := dialSocket(ctx, socket, quickPacing)
			if err != nil {
				t.Fatal(err)
			}
			a, err := openHoldSession(ctx, conn, quickPacing)
			if err != nil {
				t.Fatal(err)
			}
			defer a.close()
			got, err := endWork(ctx, a, "run", quickPacing)
			if got != c.want || (err == nil) != (c.want != "") {
				t.Errorf("the step says %q (%v), want %q", got, err, c.want)
			}
			a.close()
			mu.Lock()
			defer mu.Unlock()
			for id := range parents {
				if (ended[id] > 0) != slices.Contains(c.ended, id) {
					t.Errorf("the commands of %s were ended %d times, want those of %v", id, ended[id], c.ended)
				}
			}
		})
	}
}

// THE SCRIPT HOLDS ON ONE WORD, so a step that cannot tell says none and exits 1.
//
// Mutation: say it over where no server listens.
func TestEndingARunsWorkSaysOneWord(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	thread := filepath.Join(dir, "thread")
	writeThread(t, thread, "run")
	idle := fakeCodex(t, func(method string, _ json.RawMessage) (any, *rpcError) {
		if method == "thread/loaded/list" {
			return map[string]any{"data": []string{}}, nil
		}
		return map[string]any{}, nil
	})
	for _, c := range []struct {
		socket, thread, says string
		code                 int
	}{
		{idle, thread, "over\n", exitDone},
		{idle, filepath.Join(dir, "none"), "", exitError},
		{"", thread, "", exitUsage},
	} {
		var out, errs bytes.Buffer
		code, once := runOnce(t.Context(), []string{"-adapter", "codex-end-work", "-socket", c.socket, "-thread-file", c.thread},
			func(string) string { return "" }, strings.NewReader(""), &out, &errs)
		if !once || code != c.code || out.String() != c.says || (code == exitDone) != (errs.Len() == 0) {
			t.Errorf("on %q and %q it exits %d saying %q (%s), want %d and %q", c.socket, c.thread, code, out.String(),
				errs.String(), c.code, c.says)
		}
	}
}
