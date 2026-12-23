package harness

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// claudeModels is what Claude Code 2.1.354 answered `initialize` with, signed in
// to nothing, cut to the keys a read could use, and after its five entries three
// no release is known to send: an id that names itself, a name with no words of
// its own and one with no model.
const claudeModels = `{"type":"system","subtype":"status"}
{"type":"control_response","response":{"subtype":"success","request_id":"models","response":{"commands":[],"models":[` +
	`{"value":"default","resolvedModel":"claude-opus-5-6","displayName":"Default (recommended)"},` +
	`{"value":"opus","resolvedModel":"claude-opus-5-6","displayName":"Opus"},` +
	`{"value":"fable","resolvedModel":"claude-fable-5-2","displayName":"Fable"},` +
	`{"value":"sonnet","resolvedModel":"claude-sonnet-5-6","displayName":"Sonnet"},` +
	`{"value":"haiku","resolvedModel":"claude-haiku-5-5","displayName":"Haiku"},` +
	`{"value":"claude-opus-4-8","resolvedModel":"claude-opus-4-8","displayName":"Opus 4.8"},` +
	`{"value":"best","resolvedModel":"claude-fable-5-2"},` +
	`{"value":"unresolved","displayName":"Names no model"}` +
	`],"account":{}}}}
`

// fakeModels plays a harness asked for its model names: say on stdout where the
// question reached it whole, else what did on stderr. A say starting with `!` is
// a harness that could not answer, and what it wrote about it.
func fakeModels(say string) {
	asked, _ := io.ReadAll(os.Stdin)
	if want := os.Getenv("FAKE_MODELS_ASKED"); string(asked) != want {
		fmt.Fprintf(os.Stderr, "asked %q, want %q", asked, want)
		os.Exit(3)
	}
	if why, failed := strings.CutPrefix(say, "!"); failed {
		fmt.Fprint(os.Stderr, why)
		os.Exit(1)
	}
	fmt.Print(say)
}

// modelReader is the shipped Claude Code profile run by the fake harness, which
// answers say, its environment recorded in the directory returned.
func modelReader(t *testing.T, say string) (harnessprofile.Profile, string) {
	t.Helper()
	p, ok := harnessprofile.Builtin("claude-code")
	if !ok || p.ModelRead == nil {
		t.Fatal("claude-code cannot be asked for its model names")
	}
	recorded := t.TempDir()
	p.Binary = harnessprofile.Binary(os.Args[0])
	p.Env = maps.Clone(p.Env)
	if p.Env == nil {
		p.Env = map[string]string{}
	}
	maps.Copy(p.Env, fakeChildEnv(map[string]string{"FAKE_MODELS": say,
		"FAKE_MODELS_ASKED": p.ModelRead.Stdin + "\n", "FAKE_RECORD_ENV": recorded}))
	return p, recorded
}

// A HARNESS IS ASKED WHAT ITS OWN NAMES RUN, and its answer is the only list
// there is: each name with the model it runs today, the default (which follows
// the account) and an id that names itself left out.
//
// Mutation: take every entry the harness lists, or one that says no model, and
// a page offers a name that runs no one model.
func TestAHarnessIsAskedWhatItsOwnNamesRun(t *testing.T) {
	t.Parallel()
	p, _ := modelReader(t, claudeModels)
	got, err := ReadModels(t.Context(), p)
	want := []NamedModel{
		{ID: "opus", Name: "Opus", Model: "claude-opus-5-6"},
		{ID: "fable", Name: "Fable", Model: "claude-fable-5-2"},
		{ID: "sonnet", Name: "Sonnet", Model: "claude-sonnet-5-6"},
		{ID: "haiku", Name: "Haiku", Model: "claude-haiku-5-5"},
		{ID: "best", Name: "best", Model: "claude-fable-5-2"},
	}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("ReadModels = %+v, %v, want %+v", got, err, want)
	}
}

// THE READ IS SIGNED IN TO NOTHING AND KEEPS ITS REQUESTS HERE: no credential of
// the engine's reaches it, its home is its own and gone after it, and the fence
// stands, so an answer costs no plan and depends on no entry.
//
// Mutation: hand it the host's home or environment, or drop the fence or the
// removal, and this is red.
func TestAModelReadIsSignedInToNothing(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "key-of-the-engine")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "token-of-the-engine")
	p, recorded := modelReader(t, claudeModels)
	if _, err := ReadModels(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	calls := recordedCalls(t, recorded)
	if len(calls) != 1 || !slices.Equal(calls[0].Argv, p.ModelRead.Args) {
		t.Fatalf("the harness ran as %+v, want once with %q", calls, p.ModelRead.Args)
	}
	env := map[string]string{}
	for _, pair := range calls[0].Env {
		name, value, _ := strings.Cut(pair, "=")
		env[name] = value
	}
	for _, name := range []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN"} {
		if value, set := env[name]; set {
			t.Errorf("the read was handed %s=%q", name, value)
		}
	}
	if len(p.ModelRead.Fence) == 0 {
		t.Error("the shipped read has no fence")
	}
	for name, value := range p.ModelRead.Fence {
		if env[name] != value {
			t.Errorf("%s = %q, want the fence's %q", name, env[name], value)
		}
	}
	host, _ := os.UserHomeDir()
	home := env["HOME"]
	if home == "" || home == host || !strings.HasPrefix(env["XDG_CONFIG_HOME"], home+string(filepath.Separator)) {
		t.Errorf("the read ran in home %q with its configuration in %q", home, env["XDG_CONFIG_HOME"])
	}
	if _, err := os.Stat(home); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the read's home %s is still there: %v", home, err)
	}
}

// A HARNESS THAT LISTED NOTHING SAYS WHY, in its own first line and no secret
// with it; one that answered an empty list has no names, which is no failure.
//
// Mutation: read a missing list as an empty one, and a harness too old to be
// asked is shown as one with no names.
func TestAHarnessThatCannotBeAskedSaysWhy(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ say, want string }{
		"a harness that refused its arguments": {
			say:  "!error: unknown option '--input-format'\nusage: ...",
			want: "exited 1: error: unknown option '--input-format'"},
		"a harness that said a secret": {
			say: "!refused sk-ant-api03-" + strings.Repeat("a", 40), want: "listed no models and exited 1"},
		"an answer with no list": {say: `{"response":{"response":{}}}`, want: "listed no models and exited 0"},
		"a list that is no list": {say: `{"response":{"response":{"models":"opus"}}}`, want: "listed no models"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, _ := modelReader(t, tc.say)
			got, err := ReadModels(t.Context(), p)
			if err == nil || len(got) != 0 || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ReadModels = %+v, %v, want an error saying %q", got, err, tc.want)
			}
			if strings.Contains(err.Error(), "aaaa") {
				t.Errorf("the error carries the secret the harness wrote: %v", err)
			}
		})
	}
	p, _ := modelReader(t, `{"response":{"response":{"models":[]}}}`)
	if got, err := ReadModels(t.Context(), p); err != nil || len(got) != 0 {
		t.Errorf("a harness with no names = %+v, %v, want none and no error", got, err)
	}
	codex, _ := harnessprofile.Builtin("codex")
	if _, err := ReadModels(t.Context(), codex); !errors.Is(err, ErrNoModelRead) {
		t.Errorf("a harness that cannot be asked = %v, want ErrNoModelRead", err)
	}
}
