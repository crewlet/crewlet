package executor

import (
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/words"
)

// codexGitRun is a run given access to a Gitlet at base, its credential token
// in a file, over an operator's own git entries in both forms, and the paths
// of its box.
func codexGitRun(t *testing.T, base, token string) (sandbox.RunRequest, Paths) {
	t.Helper()
	env := map[string]string{"PATH": os.Getenv("PATH"), "HOME": t.TempDir(),
		sandbox.GitConfigCountVar: "1", "GIT_CONFIG_KEY_0": "http.extraHeader", "GIT_CONFIG_VALUE_0": "X-Counted: operators-own",
		sandbox.GitConfigParametersVar: "'http.extraHeader=X-Listed: operators-own' 'case.listed=kept'"}
	launch, err := sandbox.BoxGit{Base: base, User: "run", Token: token, Name: "Alice O'Neil",
		Email: "alice@example.com"}.Launch(env)
	if err != nil {
		t.Fatal(err)
	}
	maps.Copy(env, launch.Env)
	access := filepath.Join(t.TempDir(), "git-access")
	if err = os.WriteFile(access, []byte(launch.GitAccess), 0o600); err != nil {
		t.Fatal(err)
	}
	env[sandbox.GitAccessFileVar], env[sandbox.WorkspaceVar] = access, "/w"
	return sandbox.RunRequest{Env: env, GitOwn: launch.GitOwn}, Paths{Home: "/home/box"}
}

// A RUN'S GIT COMMITS AND PUSHES UNDER A POLICY THAT NEVER NAMED IT: with the
// suite's real git, under exactly what each policy leaves the model's commands,
// a commit is the seat's and a push presents the run's credential, whether the
// policy inherits less than everything or drops git's entries by a pattern for
// credentials and keeps their count, which git refuses every command for. The
// operator's own entries, which may hold a credential, are never written, and
// their parameters hold wherever the policy leaves them, as every other
// variable of the person's own does.
//
// Mutations, each red: hand nothing back; keep the count; hand the
// environment's own; leave the entries out; write the parameters over ones the
// policy left, or the policy's own `set`.
func TestARunsGitWorksUnderAShellPolicyThatNeverNamedIt(t *testing.T) {
	t.Parallel()
	const token = "box-token-placeholder"
	client, root := gittest.NewClient(t), t.TempDir()
	client.Run(t, root, "init", "-q", "--bare", "r.git")
	backend := client.Env("REMOTE_USER=run").HTTPBackend(root)
	var presented atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, password, ok := r.BasicAuth(); !ok || user != "run" || password != token {
			w.Header().Set("WWW-Authenticate", `Basic realm="gitlet"`)
			http.Error(w, "sign in", http.StatusUnauthorized)
			return
		}
		presented.Add(1)
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	for branch, policy := range map[string]string{
		"nothing":      ``,
		"core":         `inherit = "core"`,
		"none":         "inherit = \"none\"\nset = { PATH = \"PATHVALUE\" }",
		"no-keys":      `exclude = ["*KEY*"]`,
		"key-filter":   `filters = { "*key*" = "exclude" }`,
		"own-excludes": `ignore_default_excludes = false`,
		"no-values":    `exclude = ["GIT_CONFIG_VALUE_*"]`,
		"no-count":     `exclude = ["GIT_CONFIG_COUNT"]`,
	} {
		req, paths := codexGitRun(t, server.URL, token)
		home := codexPolicyText(strings.ReplaceAll(policy, "PATHVALUE", os.Getenv("PATH")))
		layers := codexConfigAnswer(codexAnswerOf(t, nil, home, nil)).layers()
		handed, lost := codexGitHanded(layers.commandPolicy(home), req, paths)
		if len(lost) > 0 {
			t.Errorf("%s: the commands are without %q", branch, lost)
		}
		config, err := codexConfigOver(home, codexConfigTOML(nil, ""), layers, handed)
		if err != nil {
			t.Fatalf("%s: %v", branch, err)
		}
		if strings.Contains(config, "operators-own") {
			t.Errorf("%s: the run's copy of the configuration holds an operator's git entry:\n%s", branch, config)
		}
		env := codexModelMerged(t, config).env(req.Env)
		for name, value := range codexModelMerged(t, home).env(req.Env) {
			if !strings.HasPrefix(name, "GIT_") && !slices.Contains(codexServerLogNames(), name) && env[name] != value {
				t.Errorf("%s: the commands start with %s=%q, want the person's %q", branch, name, env[name], value)
			}
		}
		// GIT'S OWN VARIABLES as the policy leaves them, over the client's
		// hermetic environment.
		var vars []string
		for name, value := range env {
			if strings.HasPrefix(name, "GIT_") || strings.HasPrefix(name, "CREWLET_") {
				vars = append(vars, name+"="+value)
			}
		}
		git, work := client.Env(vars...), client.Init(t)
		git.Commit(t, work, map[string]string{"a": branch}, "a commit")
		if got := strings.TrimSpace(git.Run(t, work, "log", "-1", "--format=%an <%ae>")); got != "Alice O'Neil <alice@example.com>" {
			t.Errorf("%s: the commit is by %q, want the seat", branch, got)
		}
		listed, _, _ := git.Try(t, work, nil, "config", "--get", "case.listed")
		if want := !strings.HasPrefix(policy, "inherit"); (strings.TrimSpace(listed) == "kept") != want {
			t.Errorf("%s: the operator's parameter holds: %q, want it kept %t", branch, listed, want)
		}
		before := presented.Load()
		git.Run(t, work, "push", "-q", server.URL+"/r.git", "HEAD:refs/heads/"+branch)
		if presented.Load() == before {
			t.Errorf("%s: the push presented no credential", branch)
		}
		client.Run(t, filepath.Join(root, "r.git"), "rev-parse", "--verify", "refs/heads/"+branch)
	}
}

// WHAT A PERSON'S PATTERN NAMES STAYS OUT, AND THE RUN SAYS SO: a policy that
// leaves out, or does not include, what a push authenticates by has nothing of
// it handed back, and the run's instructions correct the brief of each place that
// goes for; one that inherits less but names nothing corrects nothing; a value the
// person set stands; and a run whose git signs in nowhere is told nothing.
//
// Mutations, each red: hand back past an exclude, an include_only or a set;
// say it of every run, or of none; of Gitlet alone; of a host that only Gitlet's
// own variables were hidden from.
func TestAPatternThatNamesTheRunsGitHoldsAndIsSaid(t *testing.T) {
	t.Parallel()
	req, paths := codexGitRun(t, "https://git.example.com/box/git", "t")
	req.GitHosts = []string{"forge.example.com"}
	all := []words.Said{"Gitlet", "forge.example.com"}
	for name, tc := range map[string]struct {
		policy string
		lost   []string
		said   []words.Said
		zero   bool
	}{
		"inherits less":          {policy: `inherit = "core"`},
		"an exclude of git":      {policy: "inherit = \"core\"\nexclude = [\"GIT_*\"]", lost: append([]string{"GIT_CONFIG_PARAMETERS"}, codexGitEntries...), said: all},
		"an exclude over all":    {policy: `exclude = ["CREWLET_*"]`, lost: []string{"CREWLET_GIT_ACCESS_FILE", "CREWLET_GIT_URL", "CREWLET_WORKSPACE"}, said: all[:1]},
		"an include_only":        {policy: `include_only = ["PATH"]`, lost: slices.Concat(codexGitNames, codexGitEntries), said: all},
		"one that has the count": {policy: `include_only = ["GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS", "CREWLET_*"]`, lost: codexGitEntries, zero: true},
		"one that has them":      {policy: `include_only = ["PATH", "GIT_*", "CREWLET_*"]`},
		"the workspace alone":    {policy: `exclude = ["CREWLET_WORKSPACE"]`, lost: []string{"CREWLET_WORKSPACE"}},
		"a set of the count": {policy: "exclude = [\"*KEY*\"]\nset = { GIT_CONFIG_COUNT = \"1\", GIT_CONFIG_KEY_0 = \"http.proxy\", " +
			"GIT_CONFIG_VALUE_0 = \"http://proxy.example.com\" }", lost: codexGitEntries},
		"a set of the parameters": {policy: `set = { GIT_CONFIG_PARAMETERS = "'a.b=c'" }`, lost: []string{"GIT_CONFIG_PARAMETERS"}, said: all},
	} {
		home := codexPolicyText(tc.policy)
		policy := codexLayers{read: true}.commandPolicy(home)
		handed, lost := codexGitHanded(policy, req, paths)
		if !slices.Equal(lost, tc.lost) {
			t.Errorf("%s: the commands are without %q, want %q", name, lost, tc.lost)
		}
		for _, n := range tc.lost {
			if v, ok := handed[n]; ok && (!tc.zero || n != sandbox.GitConfigCountVar || v != "0") {
				t.Errorf("%s: %s was handed back", name, n)
			}
		}
		if got := handed[sandbox.GitConfigCountVar] == "0"; got != tc.zero {
			t.Errorf("%s: the count is zero: %t, want %t", name, got, tc.zero)
		}
		want := "Be brief."
		if len(tc.said) > 0 {
			want += "\n\n" + codexGitLostNote(tc.said)
		}
		if got := withCodexGitLost(t.Context(), req, lost, "Be brief."); got != want {
			t.Errorf("%s: the instructions are\n%s\nwant\n%s", name, got, want)
		}
	}
	if got := withCodexGitLost(t.Context(), sandbox.RunRequest{}, codexGitNames, "Be brief."); got != "Be brief." {
		t.Errorf("a run whose git signs in nowhere is told %q", got)
	}
	host := sandbox.RunRequest{GitHosts: req.GitHosts, GitOwn: map[string]string{sandbox.GitConfigParametersVar: "'a.b=c'"}}
	if got, want := withCodexGitLost(t.Context(), host, codexGitNames, ""), codexGitLostNote(all[1:]); got != want {
		t.Errorf("a run with a host and no access to Gitlet is told %q, want %q", got, want)
	}
}

// A PERSON HEARS OF THE GIT SETTINGS THEIR POLICY COSTS A RUN, by the names of
// the variables and never a value: the seat's identity or the commit credit
// hidden, with access to Gitlet or without, and an operator's entries the
// engine's own stand in for. A policy that costs nothing warns of nothing.
//
// Mutations, each red: warn of no run without Gitlet; take a count the person
// set for nothing lost; say nothing of the operator's, or of entries all the
// engine's own; name a value.
func TestAPolicyThatCostsARunsGitSettingsIsWarnedOf(t *testing.T) {
	out := &strings.Builder{}
	logging.Configure(slog.LevelInfo, logging.FormatJSON, out)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	gitlet, paths := codexGitRun(t, "https://git.example.com/box/git", "t")
	credited := sandbox.RunRequest{Attribution: &sandbox.CommitAttribution{}, Env: map[string]string{"PATH": "/bin"}}
	alone := sandbox.RunRequest{Env: maps.Clone(gitlet.GitOwn), GitOwn: gitlet.GitOwn}
	const hides, replaces = "executor_codex_shell_policy_hides_git", "executor_codex_shell_policy_replaces_git"
	for name, tc := range map[string]struct {
		req    sandbox.RunRequest
		policy string
		want   []string
		not    []string
	}{
		"nothing":               {gitlet, "", nil, []string{hides, replaces}},
		"the count set":         {gitlet, "set = { GIT_CONFIG_COUNT = \"0\" }", []string{hides, "GIT_CONFIG_COUNT"}, []string{replaces}},
		"the entries cut":       {gitlet, `exclude = ["*KEY*"]`, []string{replaces, "GIT_CONFIG_KEY_*"}, []string{hides, "GIT_CONFIG_PARAMETERS"}},
		"cut, none but ours":    {alone, `exclude = ["*KEY*"]`, nil, []string{hides, replaces}},
		"everything cut":        {gitlet, `inherit = "core"`, []string{replaces, "GIT_CONFIG_KEY_*", "GIT_CONFIG_PARAMETERS"}, []string{hides}},
		"no Gitlet, the credit": {credited, `exclude = ["GIT_*"]`, []string{hides, "GIT_CONFIG_PARAMETERS"}, []string{replaces, "GIT_CONFIG_COUNT"}},
		"no Gitlet, nothing":    {credited, `inherit = "core"`, nil, []string{hides, replaces}},
	} {
		out.Reset()
		handed, lost := codexGitHanded(codexLayers{read: true}.commandPolicy(codexPolicyText(tc.policy)), tc.req, paths)
		withCodexGitLost(t.Context(), tc.req, lost, "")
		logCodexGitReplaced(t.Context(), tc.req, handed)
		for _, want := range tc.want {
			if !strings.Contains(out.String(), want) {
				t.Errorf("%s: the log does not say %s:\n%s", name, want, out)
			}
		}
		for _, not := range append(tc.not, "operators-own", "alice@example.com") {
			if strings.Contains(out.String(), not) {
				t.Errorf("%s: the log says %s:\n%s", name, not, out)
			}
		}
	}
}
