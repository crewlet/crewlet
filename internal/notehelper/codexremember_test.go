package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// CODEX IS ASKED FOR EACH THREAD ITS MEMORY IS OF, one at a time and in order.
// A refusal costs its own thread and is named; a Codex that answers for none,
// answers with another thread, or gives no answer inside the step's bound
// leaves the memory not whole, saying how many had answered. So does one that
// refuses every file the launch wrote, though it answers for one the home held:
// it does not read the launch's form.
//
// Mutations, each red: stop at the first refusal, take an answer unread, call
// a memory whole that nobody answered for or whose placed files were all
// refused, take a held file for a placed one, or drop a refusal's reason, any
// of its threads, what stopped the asking, or a limit in force; or stop at one of
// another form.
func TestCodexIsAskedForEachThreadItsMemoryIsOf(t *testing.T) {
	t.Parallel()
	refused := &rpcError{Code: -32600, Message: "thread not loaded"}
	many := make([]string, 100) // refused, and one answered after them
	for i := range many {
		many[i] = fmt.Sprintf("r%d", i)
	}
	for _, c := range []struct {
		name    string
		threads string
		refuse  []string // the threads refused
		other   string   // the thread answered with another's id
		silent  string   // the thread never answered
		stopped bool     // the asking stops short of the rest, saying why
		limits  string   // the [memories] in force as JSON, "" for a configuration without
		want    remembered
		asked   []string
	}{
		{name: "every one answered", threads: "a\nb\nc\n", asked: []string{"a", "b", "c"},
			want: remembered{Threads: 3, Answered: 3, Whole: true}},
		{name: "one refused", threads: "a\nb\nc\n", refuse: []string{"a"}, asked: []string{"a", "b", "c"},
			want: remembered{Threads: 3, Answered: 2, Refused: 1, Refusal: "-32600 thread not loaded",
				RefusedIDs: []string{"a"}, Whole: true}},
		{name: "a hundred refused", threads: strings.Join(many, "\n") + "\na\n", refuse: many,
			asked: append(slices.Clone(many), "a"), want: remembered{Threads: 101, Answered: 1, Refused: 100,
				Refusal: "-32600 thread not loaded", RefusedIDs: many, Whole: true}},
		{name: "one placed refused", threads: "a\tplaced\nb\tplaced\nc\theld\n", refuse: []string{"a"},
			asked: []string{"a", "b", "c"}, want: remembered{Threads: 3, Answered: 2, Refused: 1, Placed: 2,
				PlacedRefused: 1, Refusal: "-32600 thread not loaded", RefusedIDs: []string{"a"}, Whole: true}},
		{name: "every one placed refused", threads: "a\tplaced\nb\tplaced\nc\theld\n", refuse: []string{"a", "b"},
			asked: []string{"a", "b", "c"}, want: remembered{Threads: 3, Answered: 1, Refused: 2, Placed: 2,
				PlacedRefused: 2, Refusal: "-32600 thread not loaded", RefusedIDs: []string{"a", "b"}}},
		{name: "an age limit of a person's", threads: "a\n", limits: `{"max_unused_days":7,"version":"v2"}`, asked: []string{"a"},
			want: remembered{Threads: 1, Answered: 1, UnusedDays: new(int64(7)), Whole: true}},
		{name: "a person's most", threads: "a\n", limits: `{"max_unused_days":null,"max_raw_memories_for_consolidation":1}`,
			asked: []string{"a"}, want: remembered{Threads: 1, Answered: 1, Most: new(int64(1)), Whole: true}},
		{name: "limits of another form", threads: "a\n", asked: []string{"a"},
			limits: `{"max_unused_days":"seven","max_raw_memories_for_consolidation":2}`,
			want:   remembered{Threads: 1, Answered: 1, Most: new(int64(2)), Whole: true}},
		{name: "no table of limits", threads: "a\n", limits: `[7]`, asked: []string{"a"},
			want: remembered{Threads: 1, Answered: 1, Whole: true}},
		{name: "none answered", threads: "a\nb\n", refuse: []string{"a", "b"}, asked: []string{"a", "b"},
			want: remembered{Threads: 2, Refused: 2, Refusal: "-32600 thread not loaded",
				RefusedIDs: []string{"a", "b"}}},
		{name: "another thread's answer", threads: "a\nb\nc\n", other: "b", asked: []string{"a", "b"}, stopped: true,
			want: remembered{Threads: 3, Answered: 1}},
		{name: "no answer in time", threads: "a\nb\nc\n", silent: "b", asked: []string{"a", "b"}, stopped: true,
			want: remembered{Threads: 3, Answered: 1}},
		{name: "a memory of no thread", want: remembered{Whole: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			asked, held := &record[string]{}, make(chan struct{})
			socket := fakeCodex(t, func(method string, params json.RawMessage) (any, *rpcError) {
				if method == "config/read" && c.limits != "" {
					return map[string]any{"config": map[string]any{"memories": json.RawMessage(c.limits)}}, nil
				}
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
			err := json.Unmarshal(out.Bytes(), &got)
			stopped := got.Stopped
			if got.Stopped = ""; err != nil || !reflect.DeepEqual(got, c.want) || c.stopped != (stopped != "") {
				t.Errorf("it said %s (%v), want %+v, stopped short %v", out.String(), err, c.want, c.stopped)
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

// THE BOUND IS THE STEP'S, NOT AN ANSWER'S: a run waits for all of it before
// it starts, so a Codex slow for every thread is stopped once the step's time
// is up, however short of it each answer was.
//
// Mutation, red: bound each answer alone.
func TestTheStepIsBoundedHoweverManyThreadsAreAsked(t *testing.T) {
	t.Parallel()
	socket := fakeCodex(t, func(method string, params json.RawMessage) (any, *rpcError) {
		if method != "thread/read" {
			return map[string]any{}, nil
		}
		var p struct {
			ThreadID string `json:"threadId"`
		}
		_ = json.Unmarshal(params, &p)
		time.Sleep(time.Second) //fixedwait:simulated a Codex slow for every thread
		return map[string]any{"thread": map[string]any{"id": p.ThreadID}}, nil
	})
	dir := t.TempDir()
	threads, config := filepath.Join(dir, "threads"), filepath.Join(dir, "remember.json")
	raw, _ := json.Marshal(rememberConfig{Socket: socket, Wait: 3, Threads: threads})
	for p, content := range map[string]string{threads: "a\nb\nc\nd\ne\nf\n", config: string(raw)} {
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := codexRemember(t.Context(), config)
	if err == nil || got.Whole || got.Answered >= got.Threads {
		t.Errorf("a step past its bound came to %+v (%v), want it stopped short of its %d threads", got, err,
			got.Threads)
	}
}
