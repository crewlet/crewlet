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

// A KEY SIGNS CODEX IN ONLY WHERE CODEX KEEPS IT IN MEMORY. The key goes from
// the helper's environment to the app-server, trimmed as `codex exec` trims it,
// once that server says its credential store is its own memory: any other store
// would write the key into the box's home. A server that keeps its sign-in
// elsewhere is sent nothing, a refusal is told in Codex's words, and no word the
// helper prints holds the key.
//
// Mutation: skip the store's check, send the key as it stands, pass a refusal
// over, or print what was sent, and this goes red.
func TestAKeySignsCodexInOnlyWhereItIsKeptInMemory(t *testing.T) {
	t.Parallel()
	const key = "sign-in-placeholder"
	for _, c := range []struct {
		name    string
		holds   string    // what the variable holds
		store   string    // the credential store in force, "" for none stated
		refused *rpcError // Codex's answer to the key
		sent    bool      // Codex is handed the key
		says    []string  // what the error holds, none where the server is signed in
	}{
		{name: "kept in memory", holds: " " + key + "\n", store: "ephemeral", sent: true},
		{name: "refused", holds: key, store: "ephemeral", sent: true,
			refused: &rpcError{Code: -32600, Message: "API key login is disabled. Use ChatGPT login instead."},
			says:    []string{"CODEX_API_KEY", "API key login is disabled. Use ChatGPT login instead."}},
		{name: "kept in a file", holds: key, store: "file",
			says: []string{"CODEX_API_KEY", `"file"`, "/etc/codex/requirements.toml", "cli_auth_credentials_store"}},
		{name: "kept somewhere unstated", holds: key, says: []string{"CODEX_API_KEY", `""`}},
		{name: "a blank key", holds: " \n", store: "ephemeral", says: []string{"CODEX_API_KEY holds no key"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			logins := &record[json.RawMessage]{}
			socket := fakeCodex(t, func(method string, params json.RawMessage) (any, *rpcError) {
				switch method {
				case "config/read":
					config := map[string]any{"model": "gpt-test"}
					if c.store != "" {
						config["cli_auth_credentials_store"] = c.store
					}
					return map[string]any{"config": config}, nil
				case "account/login/start":
					logins.add(params)
					return map[string]string{"type": "apiKey"}, c.refused
				}
				return map[string]any{}, nil
			})
			raw, _ := json.Marshal(signInConfig{Socket: socket, Wait: 30, KeyEnv: "CODEX_API_KEY"})
			config := filepath.Join(t.TempDir(), "sign-in.json")
			if err := os.WriteFile(config, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			var out, errs bytes.Buffer
			code, once := runOnce(context.Background(), []string{"-adapter", "codex-sign-in", "-config", config},
				func(name string) string { return map[string]string{"CODEX_API_KEY": c.holds}[name] },
				strings.NewReader(""), &out, &errs)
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
			if said := out.String() + errs.String(); strings.Contains(said, key) {
				t.Errorf("the helper printed the key: %s", said)
			}
			var got, sent []string
			for _, login := range logins.all() {
				got = append(got, string(login))
			}
			if c.sent {
				sent = []string{`{"apiKey":"` + key + `","type":"apiKey"}`}
			}
			if !slices.Equal(got, sent) {
				t.Errorf("account/login/start was sent %q, want %q", got, sent)
			}
		})
	}
}
