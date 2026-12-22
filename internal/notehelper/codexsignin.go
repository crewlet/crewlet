package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// THE CODEX SIGN-IN (codex-sign-in): run once by the script of a run whose
// environment holds an API key, as soon as its app-server listens, it signs
// that server in with the key. `codex exec` reads the variable, but under
// --remote the server makes the requests, and it does not: they went out
// unsigned or, where the home holds a ChatGPT login, signed with that (measured
// on 0.171.0 and 0.179.0). The key goes only to a server that keeps it in
// memory, as the run starts its own: any other store would write it into the
// box's home, over a login there. Every launch signs its own server in.

// signInConfig is what -config names for codex-sign-in: the app-server's
// socket, the bound on each of its answers in seconds, and the variable the
// key is in, never the key.
type signInConfig struct {
	Socket string `json:"socket"`
	Wait   int    `json:"wait_seconds"`
	KeyEnv string `json:"key_env"`
}

// codexMemoryStore is the credential store that is the server's own memory.
const codexMemoryStore = "ephemeral"

// runCodexSignIn is codex-sign-in: exit 0 once the server is signed in with
// the key, 1 where it is not.
func runCodexSignIn(ctx context.Context, f flags, _ io.Reader, _, stderr io.Writer, getenv func(string) string) int {
	if err := codexSignIn(ctx, f.config, getenv); err != nil {
		fmt.Fprintf(stderr, "notehelper: signing Codex in with an API key: %v\n", err)
		return exitError
	}
	return exitDone
}

// codexSignIn signs config's app-server in with the key its variable holds,
// trimmed as `codex exec` trims it.
func codexSignIn(ctx context.Context, config string, getenv func(string) string) error {
	raw, err := readBounded(config, maxConfig)
	if err != nil {
		return err
	}
	var c signInConfig
	if err = json.Unmarshal(raw, &c); err != nil {
		return fmt.Errorf("the sign-in config: %w", err)
	}
	if c.Socket == "" || c.Wait <= 0 || c.KeyEnv == "" {
		return errors.New("the sign-in config names no socket, no wait or no variable")
	}
	key := strings.TrimSpace(getenv(c.KeyEnv))
	if key == "" {
		return fmt.Errorf("%s holds no key", c.KeyEnv)
	}
	a, err := askAppServer(ctx, c.Socket, c.Wait)
	if err != nil {
		return err
	}
	defer a.close()
	answer, err := a.call(ctx, "config/read", map[string]any{})
	if err != nil {
		return fmt.Errorf("reading which credential store is in force: %w", err)
	}
	var read struct {
		Config struct {
			Store string `json:"cli_auth_credentials_store"`
		} `json:"config"`
	}
	if err = json.Unmarshal(answer, &read); err != nil {
		return fmt.Errorf("the answer to config/read: %w", err)
	}
	if read.Config.Store != codexMemoryStore {
		return fmt.Errorf("the key in %s was not used: Codex would keep it in its %q store, not in memory as the run asks, "+
			"so this machine's managed Codex configuration sets cli_auth_credentials_store "+
			"(/etc/codex/requirements.toml or managed_config.toml): remove it there, or give the entry a ChatGPT login",
			c.KeyEnv, read.Config.Store)
	}
	if _, err = a.call(ctx, "account/login/start", map[string]any{"type": "apiKey", "apiKey": key}); err != nil {
		return fmt.Errorf("codex refused the key in %s: %w", c.KeyEnv, err)
	}
	return nil
}
