package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// THE CODEX RESUME (codex-resume): run once by a continued run's script,
// before `codex exec --remote … resume`, it loads the session's thread on the
// model and effort this launch configures. Codex resumes a thread on the ones
// its last turn recorded, whatever its command line and config.toml now name,
// and exec's resume names neither. A thread/resume that names the provider in
// force has Codex take both from its configuration, as a new thread does, so no
// model is named here. The thread stays loaded: exec's resume joins it as it
// stands, and so do the run's later turns (measured on 0.171.0 and 0.179.0,
// against a stand-in model).
//
// A THREAD CODEX READS NOTHING OF IS NOT CONTINUED. Codex leaves out the lines of
// a rollout it does not know without a word, so a run would answer with no
// memory of its conversation ([holdsItems]).

// resumeConfig is what -config names for codex-resume: the app-server's
// socket, the bound on each of its answers in seconds (a load starts every
// MCP server of the thread), and the session's thread.
type resumeConfig struct {
	Socket string `json:"socket"`
	Wait   int    `json:"wait_seconds"`
	Thread string `json:"thread"`
}

// runCodexResume is codex-resume: exit 0 once the thread is loaded, 1 where
// Codex would not load it so.
func runCodexResume(ctx context.Context, f flags, _ io.Reader, _, stderr io.Writer, _ func(string) string) int {
	if err := codexResume(ctx, f.config); err != nil {
		fmt.Fprintf(stderr, "notehelper: resuming the Codex session on this launch's model: %v\n", err)
		return exitError
	}
	return exitDone
}

// codexResume loads config's thread as this launch configures it.
func codexResume(ctx context.Context, config string) error {
	raw, err := readBounded(config, maxConfig)
	if err != nil {
		return err
	}
	var c resumeConfig
	if err = json.Unmarshal(raw, &c); err != nil {
		return fmt.Errorf("the resume config: %w", err)
	}
	if c.Socket == "" || c.Wait <= 0 || c.Thread == "" {
		return errors.New("the resume config names no socket, no wait or no thread")
	}
	a, err := askAppServer(ctx, c.Socket, c.Wait)
	if err != nil {
		return err
	}
	defer a.close()
	answer, err := a.call(ctx, "modelProvider/list", map[string]any{})
	if err != nil {
		return fmt.Errorf("asking which model provider is in force: %w", err)
	}
	var providers struct {
		InForce string `json:"defaultProviderId"`
	}
	if err = json.Unmarshal(answer, &providers); err != nil {
		return fmt.Errorf("the answer to modelProvider/list: %w", err)
	}
	if providers.InForce == "" {
		return errors.New("codex names no model provider in force, so the thread would resume on its session's model")
	}
	if _, err = a.call(ctx, "thread/resume",
		map[string]any{"threadId": c.Thread, "excludeTurns": true, "modelProvider": providers.InForce}); err != nil {
		return fmt.Errorf("codex refused thread %s: %w", c.Thread, err)
	}
	return holdsItems(ctx, a, c.Thread)
}

// holdsItems is an error where Codex says the loaded thread holds no item at
// all. NONE, NEVER FEWER THAN EXPECTED: a compaction leaves fewer too. One is
// asked for, so a long history is not sent. Codex's own refusal of the question
// says nothing of the thread (it answers a session kept in its older form so),
// nor does an answer that names no list: the run goes on.
func holdsItems(ctx context.Context, a *appServer, thread string) error {
	answer, err := a.call(ctx, "thread/items/list", map[string]any{"threadId": thread, "limit": 1})
	if refused := (*rpcError)(nil); errors.As(err, &refused) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("asking what thread %s holds: %w", thread, err)
	}
	var page struct {
		Items []json.RawMessage `json:"data"`
	}
	if err = json.Unmarshal(answer, &page); err != nil {
		return fmt.Errorf("the answer to thread/items/list: %w", err)
	}
	if page.Items != nil && len(page.Items) == 0 {
		return fmt.Errorf("codex reads nothing of thread %s", thread)
	}
	return nil
}
