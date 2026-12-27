package harness

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/shellword"
)

// hostEntries makes providers of one state directory, each an entry with a login of
// Hermes's and an environment of its own, that answer with what their home holds.
func hostEntries(t *testing.T, dotenv string) func(key string, env map[string]string) *Provider {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(func() { forgetWorkspace(dir) })
	return func(key string, env map[string]string) *Provider {
		with := map[string]string{"FAKE_READ_UNDER_ENV": "HERMES_HOME:config.yaml"}
		for name, value := range env {
			with[name] = value
		}
		p, err := New(Config{Key: key, Harness: "hermes", StateDir: dir, Timeout: 20 * time.Second, MaxConcurrent: 2,
			Overrides: map[string]any{"binary": os.Args[0]}, Env: fakeChildEnv(with), Auth: Auth{Mode: AuthSubscription}})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if shared := p.Workspace().CredentialsDir(); dotenv != "" {
			if err := os.MkdirAll(shared, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(shared, ".env"), []byte(dotenv), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}
}

// statedIn is what the settings a call found say of the provider at `anthropic`, nil for
// nothing, and the whole file.
func statedIn(t *testing.T, comp *llm.Completion) (entry map[string]any, whole string) {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(envValue(comp.Content, "config.yaml"))
	if err != nil {
		t.Fatalf("the call found %q: %v", comp.Content, err)
	}
	var doc struct {
		Agent     map[string]any            `yaml:"agent"`
		Providers map[string]map[string]any `yaml:"providers"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil || doc.Agent["coding_context"] != "off" {
		t.Fatalf("the call found settings without the seeded ones (%v):\n%s", err, raw)
	}
	return doc.Providers["anthropic"], string(raw)
}

// A CALL ON THE ENGINE'S HOST STATES ITS SIGN-IN AS A RUN IN A BOX DOES, by the names of its
// variables, whether its entry brings them or its login; and the next call into the home,
// another entry's, finds nothing of it.
//
// Mutations, each red: state nothing; pass over the login's file; write a value; leave the
// last call's settings to the next one.
func TestACallOnTheHostStatesItsOwnSignInAlone(t *testing.T) {
	t.Parallel()
	const key, at = "sk-ant-test-not-a-key", "https://entry.example.com"
	signs := map[string]string{"ANTHROPIC_API_KEY": key, "ANTHROPIC_BASE_URL": at}
	for name, tc := range map[string]struct {
		login string
		env   map[string]string
	}{
		"the entry's":                       {env: signs},
		"the login's":                       {login: "ANTHROPIC_API_KEY=" + key + "\nANTHROPIC_BASE_URL=" + at + "\n"},
		"the login's, at the entry's place": {login: "ANTHROPIC_API_KEY=" + key + "\n", env: map[string]string{"ANTHROPIC_BASE_URL": at}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			entry := hostEntries(t, tc.login)
			first, other := entry("first", tc.env), entry("other", map[string]string{"DEEPSEEK_API_KEY": "sk-other"})
			for range 2 {
				comp, err := ask(t, first, llm.Request{})
				if err != nil {
					t.Fatalf("Complete: %v", err)
				}
				stated, whole := statedIn(t, comp)
				if stated["base_url"] != "${ANTHROPIC_BASE_URL}" || stated["key_env"] != "ANTHROPIC_API_KEY" {
					t.Errorf("the call's settings state %v, want its key's and its address's variables", stated)
				}
				if strings.Contains(whole, key) || strings.Contains(whole, at) {
					t.Errorf("the call's settings hold a value of its sign-in:\n%s", whole)
				}
				if tc.login != "" {
					continue // The home's login is every entry's.
				}
				if comp, err = ask(t, other, llm.Request{}); err != nil {
					t.Fatalf("Complete: %v", err)
				}
				if stated, _ := statedIn(t, comp); stated != nil {
					t.Errorf("another entry's call found %v of the last one's", stated)
				}
			}
		})
	}
}

// THE CALL'S PROVIDER IS NAMED to the harness where its sign-in is stated, and an entry's own
// word goes first.
//
// Mutation: leave the name out of the call's environment.
func TestACallOnTheHostNamesItsProvider(t *testing.T) {
	t.Parallel()
	for named, want := range map[string]string{"": "anthropic", "auto": "anthropic", "xai": "xai"} {
		env := map[string]string{"ANTHROPIC_API_KEY": "sk-ant-test-not-a-key", "ANTHROPIC_BASE_URL": "https://entry.example.com"}
		if named != "" {
			env["HERMES_INFERENCE_PROVIDER"] = named
		}
		p := hostEntries(t, "")("entry", env)
		checkout, err := p.ws.Acquire(t.Context(), "seat", "one", p)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.stateSignIn(t.Context(), checkout); err != nil {
			t.Fatal(err)
		}
		if got := childEnv(p.profile, checkout, p.callEnv(), p.auth)["HERMES_INFERENCE_PROVIDER"]; got != want {
			t.Errorf("with %q named by the entry the call's provider is %q, want %q", named, got, want)
		}
		if err := checkout.Release(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

// WHOSE A NAME IS THAT THIS BUILD DOESN'T KNOW, THE HARNESS IN THE CALL'S HOME SAYS, and the
// sign-in is stated under it too; where it says nothing the call goes on with nothing stated. A call
// that names no such one doesn't start the harness for it.
//
// Mutations, each red: ask every time; ask in another home; end a call that has no answer; state the
// sign-in without one; take words this build can't read for an answer.
func TestACallOnTheHostStatesItsSignInUnderTheNameItUses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		named, says   string
		asked, states bool
	}{
		{named: "claude", says: `echo 'crewlet-providers {"claude": "anthropic"}'`, asked: true, states: true},
		{named: "claude", says: "echo 'no such module' >&2; exit 1", asked: true},
		{named: "claude", says: "echo another answer", asked: true},
		{named: "anthropic", says: "exit 1"},
	} {
		log := filepath.Join(t.TempDir(), "log")
		made, _ := standInEntry(t, "hermes", `case "$*" in
'--run-module cProfile -o /dev/null '*'["claude"]') printf '%s\n' "$HERMES_HOME" >> `+shellword.Quote(log)+`; `+tc.says+` ;;
esac
`)
		made.env = map[string]string{"ANTHROPIC_API_KEY": "sk-ant-test-not-a-key", "ANTHROPIC_BASE_URL": "https://entry.example.com",
			"HERMES_INFERENCE_PROVIDER": tc.named}
		checkout, err := made.ws.Acquire(t.Context(), "seat", "one", made)
		if err != nil {
			t.Fatal(err)
		}
		if err = made.stateSignIn(t.Context(), checkout); err != nil {
			t.Errorf("named %s, answered by %q: %v, want the call to go on", tc.named, tc.says, err)
		}
		at, _ := os.ReadFile(log)
		if want := filepath.Join(checkout.Home, ".hermes") + "\n"; tc.asked != (string(at) == want) || !tc.asked && len(at) > 0 {
			t.Errorf("named %s: the harness was asked in %q, want it asked in the call's home: %v", tc.named, at, tc.asked)
		}
		raw, err := os.ReadFile(filepath.Join(checkout.Home, ".hermes", "config.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		if under := strings.Contains(string(raw), "claude:"); under != tc.states {
			t.Errorf("named %s: the sign-in is stated under that name: %v\n%s", tc.named, under, raw)
		}
		if _, err := made.providerNames(t.Context(), checkout, []string{"claude"}); tc.asked && (err == nil) != tc.states {
			t.Errorf("answered by %q, the question's own error is %v, want one: %v", tc.says, err, !tc.states)
		}
		if err := checkout.Release(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

// ONE CALL AT A TIME IS IN A HOME WHOSE SETTINGS STATE A SIGN-IN, so two entries' never meet
// there.
//
// Mutation: let a second call into a home that a daemon is kept for.
func TestAHomeThatStatesASignInTakesOneCall(t *testing.T) {
	t.Parallel()
	entry := hostEntries(t, "")
	first, second := entry("first", nil), entry("second", nil)
	held, err := first.ws.Acquire(t.Context(), "seat", "one", first)
	if err != nil {
		t.Fatal(err)
	}
	given, cancel := context.WithCancel(t.Context())
	cancel()
	if beside, err := second.ws.Acquire(given, "seat", "two", second); err == nil {
		_ = beside.Release(t.Context())
		t.Error("a second call was let into the home beside the first")
	}
	if err := held.Release(t.Context()); err != nil {
		t.Fatal(err)
	}
	next, err := second.ws.Acquire(t.Context(), "seat", "three", second)
	if err != nil {
		t.Fatalf("no call was let in after the first: %v", err)
	}
	if err := next.Release(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// A CALL WHOSE SIGN-IN IS STATED FOR SOMETHING BESIDE IT NAMES ITS OWN PROVIDER ON ITS COMMAND, and
// another names none there.
//
// Mutations, each red: leave the flag out of the call's command; pass it with the placeholder.
func TestACallOnTheHostSaysItsProviderOnItsCommand(t *testing.T) {
	t.Parallel()
	for named, want := range map[string]string{"xai": "xai", "anthropic": ""} {
		t.Run(named, func(t *testing.T) {
			t.Parallel()
			dir, argv := t.TempDir(), t.TempDir()
			t.Cleanup(func() { forgetWorkspace(dir) })
			p, err := New(Config{Key: "entry", Harness: "hermes", StateDir: dir, Timeout: 20 * time.Second, MaxConcurrent: 1,
				Overrides: map[string]any{"binary": os.Args[0], "seed_files": []any{map[string]any{"path": ".hermes/config.yaml",
					"content": "fallback_providers: [{provider: anthropic, model: m}]\n"}}},
				Env: fakeChildEnv(map[string]string{"ANTHROPIC_API_KEY": "sk-ant-test-not-a-key", "ANTHROPIC_BASE_URL": "https://entry.example.com",
					"HERMES_INFERENCE_PROVIDER": named, "FAKE_RECORD_ARGV": argv, "FAKE_STDOUT": "the answer"}),
				Auth: Auth{Mode: AuthSubscription}})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if _, err = ask(t, p, llm.Request{}); err != nil {
				t.Fatalf("Complete: %v", err)
			}
			said, calls := "", 0
			for _, call := range recordedArgv(t, argv) {
				calls++
				if at := slices.Index(call, "--provider"); at >= 0 {
					said = call[at+1]
				}
			}
			if calls == 0 || said != want {
				t.Errorf("of %d calls on %s, one says %q of its provider, want %q", calls, named, said, want)
			}
		})
	}
}
