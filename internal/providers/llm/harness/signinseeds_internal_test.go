package harness

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A SUBSCRIPTION CALL IS TOLD TO USE ITS LOGIN, AND ONLY IT. A harness that
// picks its sign-in from its environment needs a variable naming the login a
// home holds ([harnessprofile.Profile.SubscriptionEnv]); set under api-key
// it would put a key call on a login it does not have. Part of the mode, so
// set over the operator's env, and only there.
//
// Mutation: apply subscription_env in every mode, or under the operator's env,
// and a case goes red.
func TestSubscriptionEnvIsSetUnderTheSubscriptionModeAlone(t *testing.T) {
	t.Parallel()
	p := fakeProvider(t, nil, map[string]any{"subscription_env": map[string]any{"VENDOR_USE_LOGIN": "true"}})
	for mode, want := range map[AuthMode]string{
		AuthSubscription: "true",
		AuthAPIKey:       "false",
		AuthInheritEnv:   "false",
	} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			env := childEnv(p.profile, &Checkout{Home: t.TempDir(), Cache: t.TempDir(), Work: t.TempDir()},
				map[string]string{"VENDOR_USE_LOGIN": "false"}, Auth{Mode: mode, APIKey: "sk-test-dummy"})
			if got := env["VENDOR_USE_LOGIN"]; got != want {
				t.Errorf("VENDOR_USE_LOGIN = %q, want %q", got, want)
			}
		})
	}
}

// A KEY HOME ALONE GETS THE KEY SEEDS. Settings that name a key sign-in
// ([harnessprofile.Profile.KeySeedFiles]) are written where a call signs in
// with its key; in a login home they would send a subscription call to a key
// it does not have.
//
// Mutation: drop the key seeds from the key home, or write them into every
// home as seed_files are, and this goes red.
func TestAKeyHomeAloneGetsTheKeySeeds(t *testing.T) {
	t.Parallel()
	const settings, content = ".vendor/settings.json", `{"auth":"key"}`
	seeds := []any{map[string]any{"path": settings, "content": content}}

	dir := t.TempDir()
	t.Cleanup(func() { forgetWorkspace(dir) })
	keyed, err := New(Config{
		Key: "metered", Harness: "custom", StateDir: dir,
		Overrides: map[string]any{
			"binary": os.Args[0], "complete_args": []any{"-test.run=TestFakeHarness"},
			"model_args": []any{}, "output": "text", "api_key_env": "VENDOR_API_KEY",
			"key_seed_files": seeds,
		},
		Timeout: 20 * time.Second, MaxConcurrent: 1, Env: fakeChildEnv(nil),
		Auth: Auth{Mode: AuthAPIKey, APIKey: "sk-test-dummy"},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	co, err := keyed.ws.AcquireForKey(t.Context(), "pm", keyed.key, "call-1", keyed)
	if err != nil {
		t.Fatalf("AcquireForKey: %v", err)
	}
	t.Cleanup(func() { _ = co.Release(t.Context()) })
	if got, err := os.ReadFile(filepath.Join(co.Home, settings)); err != nil || string(got) != content {
		t.Errorf("the key home's %s holds %q (%v), want the key seed %q", settings, got, err, content)
	}

	login := fakeProvider(t, nil, map[string]any{"key_seed_files": seeds})
	lc, err := login.ws.Acquire(t.Context(), "pm", "call-1", login)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	t.Cleanup(func() { _ = lc.Release(t.Context()) })
	if _, err := os.Stat(filepath.Join(lc.Home, settings)); !os.IsNotExist(err) {
		t.Errorf("the login home holds the key seed %s (%v): a subscription call would go to a key", settings, err)
	}
}
