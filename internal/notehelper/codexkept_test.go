package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hookThread is the run's thread in the cases below.
const hookThread = "t-1"

// hear hands a what Codex 0.180.0 tells a client of a thread (measured), a word each:
// `turn`; `<event>>`, a hook starts, and `<event>=<status>` or `<event>=<status>:<words>`, it
// ends; `item:<type>`; `counted`, a response's usage; `end` and `end:<status>`.
func hear(t *testing.T, a *appServer, script string) {
	t.Helper()
	tell := func(method string, params map[string]any) {
		params["threadId"], params["turnId"] = hookThread, "u-1"
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		a.notice(method, raw)
	}
	tokens := 0
	for _, word := range strings.Fields(script) {
		what, of, _ := strings.Cut(word, ":")
		event, status, ends := strings.Cut(what, "=")
		run := map[string]any{"eventName": strings.TrimSuffix(event, ">"), "handlerType": "command", "executionMode": "sync",
			"source": "user", "sourcePath": "/home/box/.codex/hooks.json", "status": "running", "entries": []any{}}
		switch {
		case strings.HasSuffix(what, ">"):
			tell("hook/started", map[string]any{"run": run})
		case ends:
			run["status"] = status
			if kind := map[string]string{"blocked": "feedback", "stopped": "stop", "failed": "error", "completed": "context"}[status]; of != "" {
				run["entries"] = []any{map[string]string{"kind": "warning", "text": "MIND"}, map[string]string{"kind": kind, "text": of}}
			}
			tell("hook/completed", map[string]any{"run": run})
		case what == "turn":
			tell("turn/started", map[string]any{"turn": map[string]string{"id": "u-1", "status": "inProgress"}})
		case what == "item":
			tell("item/started", map[string]any{"item": map[string]string{"id": "i", "type": of}})
		case what == "counted":
			tokens += 10
			tell("thread/tokenUsage/updated", map[string]any{"tokenUsage": map[string]any{"total": map[string]int{"totalTokens": tokens}}})
		case what == "end":
			if of == "" {
				of = "completed"
			}
			tell("turn/completed", map[string]any{"turn": map[string]string{"id": "u-1", "status": of}})
		default:
			t.Fatalf("the script says %q", word)
		}
	}
}

// WHAT A HOOK KEEPS FROM THE MODEL IS SAID AS ITS TURN ENDS, FOR WHAT IT WAS: the turn's own
// prompt, a person's note, or the run, with each hook that refused that one input; and a note's
// refusal is said to have cut the turn only where the turn completed with its agent still at work.
// The orders are Codex 0.180.0's own (measured). A turn that lost nothing says that it is over.
//
// Mutations, each red: take a note for the prompt; a hook that failed, or one that sees a tool, for
// a refusal; a compaction's refusal for a stop; two hooks on one note for two notes; a turn that
// went on for one cut; a turn's words for the next's; another thread's for the run's.
func TestWhatAHookKeepsFromTheModelIsSaidAsItsTurnEnds(t *testing.T) {
	t.Parallel()
	const (
		brief   = "turn sessionStart> sessionStart=completed userPromptSubmit> userPromptSubmit=completed item:userMessage "
		working = brief + "item:agentMessage item:commandExecution counted "
		note    = "userPromptSubmit> userPromptSubmit> userPromptSubmit=blocked:ONE userPromptSubmit=blocked:TWO "
		taken   = "userPromptSubmit> userPromptSubmit> userPromptSubmit=completed userPromptSubmit=completed item:userMessage "
	)
	said := func(kept string, cut bool, by ...string) string {
		k := hookKept{Type: hookKeptEvent, Kept: kept, Cut: cut}
		for _, b := range by {
			hook, words, _ := strings.Cut(b, ":")
			k.By = append(k.By, hookSaid{Hook: hook, File: "~/.codex/hooks.json", Said: words})
		}
		raw, _ := json.Marshal(k)
		return string(raw) + "\n"
	}
	both := []string{"UserPromptSubmit:ONE", "UserPromptSubmit:TWO"}
	for name, c := range map[string]struct{ heard, want string }{
		"nothing kept":            {working + taken + "item:agentMessage counted end", ""},
		"a brief refused":         {"turn userPromptSubmit> userPromptSubmit=blocked:NO end", said("prompt", false, "UserPromptSubmit:NO")},
		"a brief stopped":         {"turn userPromptSubmit> userPromptSubmit=stopped:HALT end", said("prompt", false, "UserPromptSubmit:HALT")},
		"a refusal with no words": {"turn userPromptSubmit> userPromptSubmit=stopped end", said("prompt", false, "UserPromptSubmit")},
		"a hook that only failed": {"turn userPromptSubmit> userPromptSubmit=failed:BROKE item:userMessage item:agentMessage counted end", ""},
		"a start stopped":         {"turn sessionStart> sessionStart> sessionStart=stopped:HALT sessionStart=completed end", said("run", false, "SessionStart:HALT")},
		"hooks that keep a tool": {working + "preToolUse> preToolUse=blocked:NO preToolUse> preToolUse=stopped:NO postToolUse> " +
			"postToolUse=stopped:HALT item:agentMessage counted end", ""},
		"a compaction stopped":           {working + "preCompact> preCompact=stopped:HALT end:interrupted", said("run", false, "PreCompact:HALT")},
		"a compaction refused":           {working + "preCompact> preCompact=blocked:NO item:contextCompaction item:agentMessage counted end", ""},
		"stopped after a compaction":     {working + "item:contextCompaction sessionStart> sessionStart=stopped:HALT end", said("run", false, "SessionStart:HALT")},
		"a note refused at work":         {working + note + "end", said("note", true, both...)},
		"a note refused with a fine one": {working + note + taken + "item:agentMessage counted end", said("note", false, both...)},
		"a fine note, then one refused":  {working + taken + note + "item:agentMessage counted end", said("note", false, both...)},
		"two notes refused":              {working + note + note + "end", said("note", true, both...) + said("note", true, both...)},
		"one in passing, then one that cut": {working + note + taken + "item:agentMessage item:commandExecution counted " + note + "end",
			said("note", false, both...) + said("note", true, both...)},
		"a note refused after the answer": {brief + "item:agentMessage counted " + note + "end", said("note", false, both...)},
		"a note, then an interrupt":       {working + note + "end:interrupted", said("note", false, both...)},
		"a start nobody heard":            {"turn userPromptSubmit=blocked:NO end", said("prompt", false, "UserPromptSubmit:NO")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			file := filepath.Join(t.TempDir(), "kept")
			a := &appServer{thread: hookThread, finished: map[string]bool{}, changed: make(chan struct{})}
			a.ev.over = func(kept []hookKept) {
				if err := sayKept(file, "/home/box", kept); err != nil {
					t.Error(err)
				}
			}
			hear(t, a, c.heard)
			a.thread = "t-2" // another thread's turn on the same connection
			hear(t, a, strings.ReplaceAll(c.heard, "turn ", ""))
			a.thread = hookThread
			hear(t, a, brief+"item:agentMessage counted end")
			raw, err := os.ReadFile(file)
			if want := c.want + "turn\nturn\n"; err != nil || string(raw) != want {
				t.Errorf("the turns say\n%s(%v), want\n%s", raw, err, want)
			}
		})
	}
}

// THE FILE -hooks-kept NAMES IS TOLD OF EACH TURN BY THE HELPER THAT SERVES THE RUN'S THREAD, for that
// alone where the run has no other use for it, a hook's words no longer than the stream reads.
//
// Mutations, each red: write whatever length a hook says; serve no thread for this alone.
func TestTheHelperTellsWhatHooksKeptAsEachTurnEnds(t *testing.T) {
	t.Parallel()
	bridge, app := newFakeBridge(t, testToken), newFakeAppServer(t, "turn-1", 0)
	dir := t.TempDir()
	thread, file := filepath.Join(dir, "thread"), filepath.Join(dir, "kept")
	writeThread(t, thread, hookThread)
	h := startHelperWith(t, bridge, app, thread, "-hooks-kept", file)
	app.joinedTurn()
	app.notify(t, "hook/completed", map[string]any{"threadId": hookThread, "turnId": "turn-1", "run": map[string]any{
		"eventName": "userPromptSubmit", "status": "blocked", "sourcePath": "/h/hooks.json",
		"entries": []any{map[string]string{"kind": "feedback", "text": "all of it " + strings.Repeat("é", maxHookSaid)}}}})
	app.completeTurn(t, hookThread, "turn-1")
	app.startTurn(t, hookThread, "turn-2")
	app.completeTurn(t, hookThread, "turn-2")
	app.hangUp()
	if code := <-h.code; code != exitDone {
		t.Errorf("the helper ended with %d, saying %s", code, h.stderr.String())
	} else {
		h.code <- code
	}
	raw, err := os.ReadFile(file) //nolint:gosec // the case's own file
	lines := strings.Split(string(raw), "\n")
	if err != nil || len(lines) != 4 || lines[1] != turnOver || lines[2] != turnOver {
		t.Fatalf("the file holds %.300q (%v), want a line of the first turn's and two turns over", raw, err)
	}
	var kept hookKept
	if err = json.Unmarshal([]byte(lines[0]), &kept); err != nil || kept.Kept != keptPrompt || len(kept.By) != 1 ||
		kept.By[0].Said != "all of it" || kept.By[0].File != "/h/hooks.json" {
		t.Errorf("the first turn says %.300q (%v)", lines[0], err)
	}
}

// A HOOK'S WORDS ARE CUT BETWEEN TWO OF THEM, since one of them may be a secret, which only the whole
// of it is known by.
//
// Mutations: keep the bytes alone; read no byte past the bound; say nothing where no word is whole.
func TestAHooksWordsAreCutBetweenTwoOfThem(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		text string
		most int
		want string
	}{
		{"one two", 7, "one two"},
		{"one two\nthree", 9, "one two"},
		{"one two\nthree", 7, "one two"},
		{"one two\nthree", 6, "one"},
		{"onetwo three", 4, "(cut at 4 bytes, with no whole word in them)"},
		{"onetwothree", 4, "(cut at 4 bytes, with no whole word in them)"},
	} {
		if got := openingWords(c.text, c.most); got != c.want {
			t.Errorf("%d bytes of %q are kept as %q, want %q", c.most, c.text, got, c.want)
		}
	}
}
