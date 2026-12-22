package executor

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// codexCommandEnv is what a command starts with under config's shell policy
// and set, over a server holding vars, in the order Codex 0.171.0 applies it
// (read, protocol/src/shell_environment.rs), a table Codex refuses failing t.
func codexCommandEnv(t *testing.T, config string, set, vars map[string]string) map[string]string {
	t.Helper()
	var loaded struct {
		Policy struct {
			Inherit     string            `toml:"inherit"`
			Exclude     []string          `toml:"exclude"`
			IncludeOnly []string          `toml:"include_only"`
			Filters     map[string]string `toml:"filters"`
			Set         map[string]string `toml:"set"`
		} `toml:"shell_environment_policy"`
	}
	if _, err := toml.Decode(config, &loaded); err != nil {
		t.Fatalf("the configuration does not read: %v\n%s", err, config)
	}
	p := loaded.Policy
	if p.Filters != nil && (p.Exclude != nil || p.IncludeOnly != nil) {
		t.Fatalf("Codex refuses a policy of both forms:\n%s", config)
	}
	seen := map[string]bool{}
	for pattern, action := range p.Filters {
		if seen[strings.ToLower(pattern)] {
			t.Fatalf("Codex refuses two filters of one name, case aside:\n%s", config)
		}
		seen[strings.ToLower(pattern)] = true
		if action == "include" {
			p.IncludeOnly = append(p.IncludeOnly, pattern)
		} else {
			p.Exclude = append(p.Exclude, pattern)
		}
	}
	matches := func(patterns []string, name string) bool {
		return slices.ContainsFunc(patterns, func(pattern string) bool { return codexEnvPatternMatches(pattern, name) })
	}
	env := maps.Clone(vars)
	maps.DeleteFunc(env, func(name, _ string) bool {
		return p.Inherit == "none" || p.Inherit == "core" && name != "PATH" || matches(p.Exclude, name)
	})
	maps.Copy(env, p.Set)
	maps.Copy(env, set)
	maps.DeleteFunc(env, func(name, _ string) bool { return len(p.IncludeOnly) > 0 && !matches(p.IncludeOnly, name) })
	return env
}

// A HOME'S SHELL POLICY HOLDS IN A RUN: the commands its model runs start with
// what a person's own session in that box gives them, whatever the policy and
// whether or not the box sets a log filter, and never with the filter the
// run's server logs by. Nothing on the command line names the policy.
//
// Mutations, each red: pass `inherit` or `exclude` on the command line; put
// the exclusion in the other form; hand back a name the policy hides or sets;
// write over a person's own entry for one.
func TestAHomesShellPolicyHoldsInACodexRun(t *testing.T) {
	t.Parallel()
	for name, home := range map[string]string{
		"none":                          "",
		"another table alone":           "model = \"gpt-test\"\n",
		"inherit core":                  "inherit = \"core\"",
		"inherit none, a set":           "inherit = \"none\"\nset = { X = \"1\" }",
		"an exclude":                    "exclude = [\"AWS_*\"]",
		"an empty exclude":              "exclude = []",
		"an exclude of the filter":      "exclude = [\"rust_lo?\"]",
		"an include_only without it":    "include_only = [\"PATH\"]",
		"an include_only with it":       "include_only = [\"PATH\", \"RUST_*\"]",
		"a set of the filter":           "set = { RUST_LOG = \"warn\" }",
		"a set of what it excludes":     "exclude = [\"RUST_LOG\"]\nset = { RUST_LOG = \"warn\" }",
		"filters":                       "filters = { \"AWS_*\" = \"exclude\" }",
		"filters excluding the filter":  "filters = { rust_log = \"exclude\" }",
		"filters including the filter":  "filters = { rust_log = \"include\", PATH = \"include\" }",
		"filters including PATH alone":  "filters = { PATH = \"include\" }",
		"a bracket, no class to Codex":  "exclude = [\"RUST_LO[G]\"]",
		"a widened inherit, said aloud": "inherit = \"all\"\nexclude = [\"LOG_*\"]",
	} {
		if home != "" && !strings.HasPrefix(home, "model") {
			home = "[shell_environment_policy]\n" + home + "\n"
		}
		config, err := codexConfigOver(home, codexConfigTOML(nil, ""))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, own := range []map[string]string{{}, {"RUST_LOG": "debug", "LOG_FORMAT": "pretty"}} {
			box := map[string]string{"PATH": "/bin", "AWS_KEY": "k"}
			maps.Copy(box, own)
			server, back := maps.Clone(box), map[string]string{}
			server["RUST_LOG"], server["LOG_FORMAT"] = "error,codex_core=warn", "json"
			for _, n := range codexLogHandedBack(home) {
				if v, ok := own[n]; ok {
					back[n] = v
				}
			}
			want := codexCommandEnv(t, home, nil, box)
			if got := codexCommandEnv(t, config, back, server); !maps.Equal(got, want) {
				t.Errorf("%s, a box setting %v: the model's commands start with %v, want a person's own %v",
					name, own, got, want)
			}
		}
	}
	if argv := strings.Join(codexPosture(sandbox.RunRequest{}), " "); strings.Contains(argv, codexShellPolicyKey) {
		t.Errorf("the command line, above the home, sets a shell policy: %s", argv)
	}
}

// A SHELL POLICY CODEX WOULD REFUSE IS LEFT FOR IT TO REFUSE, and one that is
// no table refuses the launch, naming the key.
//
// Mutation: write the run's exclusion over either.
func TestAShellPolicyOfAnotherShapeIsNotWrittenOver(t *testing.T) {
	t.Parallel()
	for _, home := range []string{"exclude = \"AWS_*\"", "filters = [\"AWS_*\"]"} {
		config, err := codexConfigOver("[shell_environment_policy]\n"+home+"\n", codexConfigTOML(nil, ""))
		if err != nil || !strings.Contains(config, home) || strings.Contains(config, "RUST_LOG") {
			t.Errorf("%s became %v\n%s", home, err, config)
		}
	}
	if _, err := codexConfigOver("shell_environment_policy = \"all\"\n", codexConfigTOML(nil, "")); err == nil ||
		!strings.Contains(err.Error(), codexShellPolicyKey) {
		t.Errorf("a policy that is no table: %v, want it named", err)
	}
}
