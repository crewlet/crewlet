package harnessprofile_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// hermesAsked is what the script reads of Hermes's own modules: which provider the environment
// names decides what a model's prefix means, and the provider picked where none is named.
var hermesAsked = map[string]string{
	"hermes_cli/__init__.py": "",
	"hermes_cli/auth.py": `PROVIDER_REGISTRY = {}
def _plugin_aliases():
    return {"claude": "anthropic"}
def is_runtime_provider_routable(name):
    return name in ("anthropic", "claude", "openrouter")
`,
	"providers.py":                   "def get_provider_profile(name):\n    return None\n",
	"hermes_cli/config.py":           "def load_config():\n    return {}\n",
	"hermes_cli/runtime_provider.py": "import os\ndef resolve_runtime_provider():\n    return {'provider': os.environ.get('HERMES_INFERENCE_PROVIDER', 'openrouter')}\n",
	"hermes_cli/model_switch.py": `from types import SimpleNamespace
def resolve_startup_model_route(raw_model, *, current_provider="", user_providers=None, custom_providers=None, alias_config=None):
    provider, _, model = raw_model.partition("/")
    return None if current_provider == "openrouter" else SimpleNamespace(provider=provider, model=model)
`,
	"hermes_cli/env_loader.py": `import os
def load_hermes_dotenv(*, hermes_home=None, project_env=None, load_external_secrets=True):
    assert not load_external_secrets
    for line in open(os.path.join(os.environ["HERMES_HOME"], ".env")):
        name, _, value = line.strip().partition("=")
        os.environ[name] = value
`,
}

// A CALL'S HERMES IS ASKED UNDER THE HOME'S .env, as the call itself runs: the provider named there goes
// before the environment's, for what a model's prefix means and for the one the call goes to.
//
// Mutation: ask under the environment alone, and it goes red.
func TestHermesIsAskedUnderTheHomesEnv(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case runs the script that asks Hermes", "install python3")
	dir := t.TempDir()
	script := filepath.Join(dir, "names.py")
	files := map[string]string{script: string(harnessprofile.ProviderNamesScript)}
	for name, src := range hermesAsked {
		files[filepath.Join(dir, "py", name)] = src
	}
	for path, src := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		dotenv, env string
		picks       string
		chosen      string // What the model's prefix names, "" where it names nothing.
	}{
		"in the file":              {dotenv: "HERMES_INFERENCE_PROVIDER=openrouter", env: "anthropic", picks: "openrouter"},
		"in the file, another":     {dotenv: "HERMES_INFERENCE_PROVIDER=anthropic", env: "openrouter", picks: "anthropic", chosen: "anthropic m"},
		"in the environment alone": {dotenv: "OTHER=1", env: "anthropic", picks: "anthropic", chosen: "anthropic m"},
	} {
		home := t.TempDir()
		if err := os.WriteFile(filepath.Join(home, ".env"), []byte(tc.dotenv+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(python, script, `["", "-m anthropic/m"]`)
		cmd.Env = append(os.Environ(), "PYTHONPATH="+filepath.Join(dir, "py"), "PYTHONDONTWRITEBYTECODE=1", "HERMES_HOME="+home, "HERMES_INFERENCE_PROVIDER="+tc.env)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		ids, ok := harnessprofile.ProviderNamesSaid(string(out))
		if !ok || ids[""] != tc.picks || ids["-m anthropic/m"] != tc.chosen {
			t.Errorf("%s: it says %v, want the call on %q and the model choosing %q", name, ids, tc.picks, tc.chosen)
		}
	}
}
