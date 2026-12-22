package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// CODEX IS ASKED FOR EACH THREAD ITS MEMORY IS OF, one at a time and in order.
// A refusal costs its own thread and is named; a Codex that answers for none,
// answers with another thread, or gives no answer inside the step's bound
// leaves the memory not whole, saying how many had answered.
//
// Mutations, each red: stop at the first refusal, take an answer unread, call
// a memory whole that nobody answered for, bound each answer and not the step,
// or drop a refusal's reason.
func TestCodexIsAskedForEachThreadItsMemoryIsOf(t *testing.T) {
	t.Parallel()
	refused := &rpcError{Code: -32600, Message: "thread not loaded"}
	for _, c := range []struct {
		name    string
		threads string
		refuse  []string // the threads refused
		other   string   // the thread answered with another's id
		silent  string   // the thread never answered
		want    remembered
		asked   []string
	}{
		{name: "every one answered", threads: "a\nb\nc\n", asked: []string{"a", "b", "c"},
			want: remembered{Threads: 3, Answered: 3, Whole: true}},
		{name: "one refused", threads: "a\nb\nc\n", refuse: []string{"a"}, asked: []string{"a", "b", "c"},
			want: remembered{Threads: 3, Answered: 2, Whole: true,
				Refused: map[string]string{"a": "-32600 thread not loaded"}}},
		{name: "none answered", threads: "a\nb\n", refuse: []string{"a", "b"}, asked: []string{"a", "b"},
			want: remembered{Threads: 2, Refused: map[string]string{"a": "-32600 thread not loaded",
				"b": "-32600 thread not loaded"}}},
		{name: "another thread's answer", threads: "a\nb\nc\n", other: "b", asked: []string{"a", "b"},
			want: remembered{Threads: 3, Answered: 1}},
		{name: "no answer in time", threads: "a\nb\nc\n", silent: "b", asked: []string{"a", "b"},
			want: remembered{Threads: 3, Answered: 1}},
		{name: "a memory of no thread", want: remembered{Whole: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			asked, held := &record[string]{}, make(chan struct{})
			socket := fakeCodex(t, func(method string, params json.RawMessage) (any, *rpcError) {
				if method != "thread/read" {
					return map[string]any{}, nil
				}
				var p struct {
					ThreadID     string `json:"threadId"`
					IncludeTurns *bool  `json:"includeTurns"`
				}
				if err := json.Unmarshal(params, &p); err != nil || p.IncludeTurns == nil || *p.IncludeTurns {
					t.Errorf("thread/read was sent %s, want its turns left out", params)
				}
				asked.add(p.ThreadID)
				switch {
				case p.ThreadID == c.silent:
					<-held
				case slices.Contains(c.refuse, p.ThreadID):
					return nil, refused
				case p.ThreadID == c.other:
					return map[string]any{"thread": map[string]any{"id": "z"}}, nil
				}
				return map[string]any{"thread": map[string]any{"id": p.ThreadID}}, nil
			})
			t.Cleanup(func() { close(held) })
			dir := t.TempDir()
			threads, config := filepath.Join(dir, "threads"), filepath.Join(dir, "remember.json")
			wait := 30
			if c.silent != "" {
				wait = 5 // room for one answer on a starved machine
			}
			raw, _ := json.Marshal(rememberConfig{Socket: socket, Wait: wait, Threads: threads})
			for p, content := range map[string]string{threads: c.threads, config: string(raw)} {
				if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var out, errs bytes.Buffer
			code, once := runOnce(context.Background(), []string{"-adapter", "codex-remember", "-config", config},
				func(string) string { return "" }, strings.NewReader(""), &out, &errs)
			want := exitError
			if c.want.Whole {
				want = exitDone
			}
			if !once || code != want {
				t.Errorf("exit %d (one-shot %v), want %d; stderr %s", code, once, want, errs.String())
			}
			var got remembered
			if err := json.Unmarshal(out.Bytes(), &got); err != nil || !reflect.DeepEqual(got, c.want) {
				t.Errorf("it said %s (%v), want %+v", out.String(), err, c.want)
			}
			if !slices.Equal(asked.all(), c.asked) {
				t.Errorf("Codex was asked for %q, want %q", asked.all(), c.asked)
			}
			if said := errs.String(); c.want.Whole != (said == "") {
				t.Errorf("stderr holds %q for a memory whole %v", said, c.want.Whole)
			}
		})
	}
}
