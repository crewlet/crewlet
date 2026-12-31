package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// requires is Codex's refusal of a thread over the servers it needs, which failed
// as why says.
func requires(why string) *rpcError {
	return &rpcError{Code: -32603, Message: "error resuming thread: Fatal error: Failed to initialize session: " + codexRequired + why}
}

// A CONTINUED CODEX THREAD IS LOADED ON THIS LAUNCH'S MODEL. Codex resumes one
// on the model and effort its last turn recorded, unless thread/resume names a
// model, an effort or a provider, which has it take them from its configuration
// (measured on 0.171.0): so the step names the provider in force and no model,
// and is done only once Codex took it and reads something of it. Anything else
// starts nothing, saying why; a question of what it reads that fails, however it
// does, decides nothing.
//
// A refusal over a server the thread needs says which and how it failed, in the
// helper's words.
//
// Mutation: name no provider, name a model, pass a refusal or an empty thread
// over, hand on Codex's words on a server, or end the run on a question refused,
// unanswered or answered in a form not known, and this goes red.
func TestAContinuedCodexThreadIsLoadedOnTheLaunchsModel(t *testing.T) {
	t.Parallel()
	const thread = "019a1f62-fbda-7aa2-af57-6c0abeb8e50b"
	for _, c := range []struct {
		name    string
		inForce string // the provider in force
		refused *rpcError
		items   any       // what thread/items/list answers
		unasked *rpcError // its refusal of the question
		silent  bool      // it never answers the question
		says    []string  // what the refusal holds, none where the thread is loaded
		unsaid  string    // what it doesn't
	}{
		{name: "taken as this launch configures it", inForce: "openai",
			items: map[string]any{"data": []any{map[string]any{"item": map[string]any{"type": "userMessage"}}}}},
		{name: "a thread Codex reads nothing of", inForce: "openai",
			items: map[string]any{"data": []any{}, "nextCursor": nil}, says: []string{"codex reads nothing of thread " + thread}},
		{name: "a thread Codex lists no items of", inForce: "openai",
			unasked: &rpcError{Code: -32601, Message: "thread/items/list is not supported yet"}},
		{name: "an answer that names no list", inForce: "openai", items: map[string]any{}},
		{name: "an answer of another form", inForce: "openai", items: map[string]any{"data": "none"}},
		{name: "a question never answered", inForce: "openai", silent: true},
		{name: "a thread Codex refuses", inForce: "openai",
			refused: &rpcError{Code: -32600, Message: "no rollout found"}, says: []string{thread, "no rollout found"}},
		{name: "a thread whose own server can't be reached", inForce: "openai",
			refused: requires("crewlet: " + codexUnreached("http://10.0.0.7:8000/mcp/placeholder-token")),
			says:    []string{thread, `its MCP server "crewlet" is required, and it could not be reached`}, unsaid: "placeholder"},
		{name: "a thread whose own server answers 500", inForce: "openai",
			refused: requires("crewlet: " + codexFailed("unexpected server response: HTTP 500: placeholder-body\n")),
			says:    []string{thread, `its MCP server "crewlet" is required, and it answered with HTTP 500`}, unsaid: "placeholder"},
		{name: "no provider in force", says: []string{"no model provider in force"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			resumes, lists := &record[json.RawMessage]{}, &record[json.RawMessage]{}
			socket := fakeCodex(t, func(method string, params json.RawMessage) (any, *rpcError) {
				switch method {
				case "modelProvider/list":
					return map[string]any{"defaultProviderId": c.inForce, "data": []any{}}, nil
				case "thread/resume":
					resumes.add(params)
					return map[string]any{}, c.refused
				case "thread/items/list":
					lists.add(params)
					if c.silent {
						<-t.Context().Done()
					}
					return c.items, c.unasked
				}
				return map[string]any{}, nil
			})
			wait := 30
			if c.silent {
				wait = 5 // what the case costs, and room for the answers before it
			}
			raw, _ := json.Marshal(resumeConfig{Socket: socket, Wait: wait, Thread: thread})
			config := filepath.Join(t.TempDir(), "resume.json")
			if err := os.WriteFile(config, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			var out, errs bytes.Buffer
			code, once := runOnce(context.Background(), []string{"-adapter", "codex-resume", "-config", config},
				func(string) string { return "" }, strings.NewReader(""), &out, &errs)
			want := exitDone
			if len(c.says) > 0 {
				want = exitError
			}
			if !once || code != want {
				t.Errorf("exit %d (one-shot %v), want %d; stderr %s", code, once, want, errs.String())
			}
			for _, words := range c.says {
				if !strings.Contains(errs.String(), words) {
					t.Errorf("stderr does not say %q: %s", words, errs.String())
				}
			}
			if c.unsaid != "" && strings.Contains(errs.String(), c.unsaid) {
				t.Errorf("stderr holds %q: %s", c.unsaid, errs.String())
			}
			var asked, loads []string
			for _, r := range resumes.all() {
				asked = append(asked, string(r))
			}
			if c.inForce != "" {
				loads = []string{`{"excludeTurns":true,"modelProvider":"` + c.inForce + `","threadId":"` + thread + `"}`}
			}
			if !slices.Equal(asked, loads) {
				t.Errorf("thread/resume was sent %q, want %q", asked, loads)
			}
			if c.silent && len(lists.all()) != 1 {
				t.Errorf("the thread's items were asked for %d times, want once", len(lists.all()))
			}
			for _, l := range lists.all() {
				if want := `{"limit":1,"threadId":"` + thread + `"}`; string(l) != want {
					t.Errorf("thread/items/list was sent %s, want %s", l, want)
				}
			}
		})
	}
}
