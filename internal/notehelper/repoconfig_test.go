package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// repoConfig runs repo-config with args and the environment env, and returns
// its exit status, stdout and stderr.
func repoConfig(t *testing.T, env map[string]string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code, once := runOnce(context.Background(), append([]string{"-adapter", "repo-config"}, args...),
		func(k string) string { return env[k] }, strings.NewReader(""), &stdout, &stderr)
	if !once {
		t.Fatal("repo-config is not a one-shot adapter")
	}
	return code, stdout.String(), stderr.String()
}

// hexSHA is the hex SHA-256 of s.
func hexSHA(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// noopDesk is a store of trusts no case reaches: the tool is built only for
// its schema.
type noopDesk struct{}

func (noopDesk) Trust(context.Context, *turnctx.Turn, string,
	builtin.RepoConfigTrustRequest) (builtin.RepoConfigTrusted, error) {
	return builtin.RepoConfigTrusted{}, nil
}

func (noopDesk) Revoke(context.Context, *turnctx.Turn, string,
	builtin.RepoConfigRevokeRequest) (builtin.RepoConfigRevoked, error) {
	return builtin.RepoConfigRevoked{}, nil
}

// toolSchema is trust_repository_config's advertised schema, compiled.
func toolSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	raw, err := json.Marshal(builtin.NewTrustRepositoryConfig(noopDesk{}).Parameters())
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	const url = "https://crewlet.test/trust_repository_config.json"
	if err := c.AddResource(url, doc); err != nil {
		t.Fatal(err)
	}
	schema, err := c.Compile(url)
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

// WHAT REPO-CONFIG PRINTS IS THE TRUST ITS TOOL TAKES, with the seat's reason
// beside it: an object trust_repository_config's schema accepts, holding
// every argument but the reason and no per-file manifest; the digest
// repoconfig's over every file under the harness's roots and nothing outside
// them, an executable as exec and a link as its target text, from a manifest
// built here by hand; each root's files and bytes counted from that manifest,
// a root holding none left out; and the repository, commit and branch as the
// checkout's git records them, read from any directory of the checkout.
//
// Mutation: print a key the tool does not take, digest a non-root file, or
// count a root's bytes short, and this goes red.
func TestRepoConfigPrintsTheTrustItsToolTakes(t *testing.T) {
	t.Parallel()
	c := gittest.NewClient(t)
	top := c.Init(t)
	hooks := `{"hooks":{"PreInvocation":[{"command":".agents/bin/lint.sh"}]}}`
	const lint = "#!/bin/sh\nexit 0\n"
	writeTree(t, top, map[string]string{
		".agents/hooks.json":     hooks,
		".agents/bin/lint.sh":    lint,
		"_agent/rules/style.md":  "Use tabs.\n",
		"AGENTS.md":              "Instructions every run reads.\n",
		".gemini/settings.json":  "{}",
		"src/main.go":            "package main\n",
		"agents/not-a-root.json": "{}",
	})
	if err := os.Chmod(filepath.Join(top, ".agents", "bin", "lint.sh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("hooks.json", filepath.Join(top, ".agents", "current.json")); err != nil {
		t.Fatal(err)
	}
	c.Run(t, top, "checkout", "-q", "-b", "feature/lint")
	commit := c.Commit(t, top, nil, "config")
	c.Run(t, top, "remote", "add", "origin", "https://git.example.com/company/web.git")

	code, stdout, stderr := repoConfig(t, map[string]string{gitURLVar: "https://git.example.com/company/"},
		"-harness", string(repoconfig.AntigravityCLI), "-dir", filepath.Join(top, "src"))
	if code != exitDone {
		t.Fatalf("repo-config exited %d: %s", code, stderr)
	}

	var printed map[string]any
	if err := json.Unmarshal([]byte(stdout), &printed); err != nil {
		t.Fatalf("repo-config printed no JSON object: %v\n%s", err, stdout)
	}
	if want := []string{"branch", "commit", "digest", "harness", "repo", "roots"}; !slices.Equal(
		slices.Sorted(maps.Keys(printed)), want) {
		t.Errorf("repo-config printed %v, want every argument but the reason, %v", slices.Sorted(maps.Keys(printed)), want)
	}
	call := maps.Clone(printed)
	call["reason"] = "Read every file: one lint hook and a style rule."
	raw, err := json.Marshal(call)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err := toolSchema(t).Validate(inst); err != nil {
		t.Errorf("what repo-config printed, with a reason, is not a call %s takes: %v\n%s",
			builtin.TrustRepositoryConfigTool, err, stdout)
	}

	var args repoConfigArgs
	if err := json.Unmarshal([]byte(stdout), &args); err != nil {
		t.Fatal(err)
	}
	manifest := []repoconfig.File{
		{Path: ".agents/bin/lint.sh", Kind: repoconfig.KindExec, SHA256: hexSHA(lint), Bytes: int64(len(lint))},
		{Path: ".agents/current.json", Kind: repoconfig.KindLink, SHA256: hexSHA("hooks.json"), Bytes: 10},
		{Path: ".agents/hooks.json", Kind: repoconfig.KindFile, SHA256: hexSHA(hooks), Bytes: int64(len(hooks))},
		{Path: "_agent/rules/style.md", Kind: repoconfig.KindFile, SHA256: hexSHA("Use tabs.\n"), Bytes: 10},
	}
	digest, err := repoconfig.Digest(repoconfig.AntigravityCLI, manifest)
	if err != nil {
		t.Fatal(err)
	}
	if args.Digest != digest {
		t.Errorf("the digest is %s, want repoconfig's %s over the config's files", args.Digest, digest)
	}
	roots := []repoConfigRoot{
		{Path: ".agents", Files: 3, Bytes: int64(len(lint)) + 10 + int64(len(hooks))},
		{Path: "_agent", Files: 1, Bytes: 10},
	}
	if !slices.Equal(args.Roots, roots) {
		t.Errorf("the roots are %+v, want each root's files and bytes in repoconfig's order: %+v", args.Roots, roots)
	}
	if args.Repo != "web" || args.Harness != repoconfig.AntigravityCLI || args.Commit != commit ||
		args.Branch != "feature/lint" {
		t.Errorf("repo-config named %q, %q at %q on %q; want web, %s at %s on feature/lint", args.Repo,
			args.Harness, args.Commit, args.Branch, repoconfig.AntigravityCLI, commit)
	}
}

// A TRUST NAMES A CLONE OF THIS COMPANY'S GITLET BY ITS NAME, never its URL,
// and any other repository by its remote's host and path alone: the engine
// resolves the name to the repository's id through the run's grants (a Gitlet
// URL's trust would never load), and a URL's user part may carry a
// credential. A clone is on Gitlet however its URL spells the base (a user
// part, a host's case, a trailing slash), as the engine keys it; a path there
// naming no repository, and a remote no key names (a local path, file://),
// are refused. Every spelling printed keys as origin does.
//
// Mutation: print origin as it is, compare the base as text, or spell every
// remote https, and this goes red.
func TestRepoConfigNamesARepositoryWithoutItsCredential(t *testing.T) {
	t.Parallel()
	const gitlet = "https://box.example.com:8443/git"
	for _, c := range []struct {
		origin, gitlet, want string
	}{
		{gitlet + "/web.git", gitlet, "web"},
		{gitlet + "/web.git", gitlet + "/", "web"},
		{"https://x-access-token:SECRET@BOX.example.com:8443/git/web", gitlet, "web"},
		{gitlet + "/web.git", "", "https://box.example.com:8443/git/web"},
		{"https://x-access-token:ghs_SECRET@github.com/acme/web.git", gitlet, "https://github.com/acme/web"},
		{"ssh://git:SECRET@gitlab.example.com:2222/acme/web.git", "", "https://gitlab.example.com:2222/acme/web"},
		{"git@github.com:acme/web.git", gitlet, "https://github.com/acme/web"},
		{"ssh://SECRET@example.com:443/acme/web.git", "", "ssh://example.com:443/acme/web"},
		{"SECRET@example.com:acme/we?b.git", "", "example.com:acme/we?b"},
	} {
		got, err := repoNamed(c.origin, c.gitlet)
		if err != nil || got != c.want {
			t.Errorf("origin %q under %q is named %q, %v; want %q", c.origin, c.gitlet, got, err, c.want)
			continue
		}
		if strings.Contains(got, "SECRET") {
			t.Errorf("origin %q is named with its credential: %q", c.origin, got)
		}
		if c.want == "web" {
			continue
		}
		orig, _ := repoconfig.RemoteKey(c.origin)
		if named, err := repoconfig.RemoteKey(got); err != nil || named != orig {
			t.Errorf("origin %q is keyed %q, its name %q keyed %q, %v: a trust would file it elsewhere",
				c.origin, orig, got, named, err)
		}
	}
	for _, origin := range []string{"/srv/git/web.git", "file:///srv/git/web.git", "../web",
		gitlet + "/team/web.git", "https://user:SECRET@box.example.com:8443/git/Web_1.git"} {
		got, err := repoNamed(origin, gitlet)
		if err == nil {
			t.Errorf("origin %q, which names no repository a trust can, was named %q", origin, got)
		} else if strings.Contains(err.Error(), "SECRET") {
			t.Errorf("origin %q is refused quoting its credential: %v", origin, err)
		}
	}
}

// THE GITLET BASE REPO-CONFIG READS IS THE ONE A BOX'S CLONES COME FROM:
// sandbox's variable, which the helper spells itself rather than import the
// sandbox.
func TestRepoConfigReadsTheBaseBoxesCloneGitletFrom(t *testing.T) {
	t.Parallel()
	if gitURLVar != sandbox.GitURLVar {
		t.Errorf("repo-config reads Gitlet's base from %s, and a box's clones expand %s", gitURLVar,
			sandbox.GitURLVar)
	}
}

// REPO-CONFIG PRINTS A TRUST OR NOTHING: a command line it cannot run with
// exits 2, and a checkout it cannot name, one with no config, or one holding
// what no trust covers exits 1 saying why, with nothing on stdout for a seat
// to hand its tool.
func TestRepoConfigPrintsNothingItCannotStandFor(t *testing.T) {
	t.Parallel()
	agy := string(repoconfig.AntigravityCLI)
	checkout := func(t *testing.T, origin string, files map[string]string) string {
		t.Helper()
		dir := t.TempDir()
		writeTree(t, dir, map[string]string{".git/HEAD": "ref: refs/heads/main\n"})
		if origin != "" {
			writeTree(t, dir, map[string]string{".git/config": "[remote \"origin\"]\n\turl = " + origin + "\n"})
		}
		writeTree(t, dir, files)
		return dir
	}
	hooks := map[string]string{".agents/hooks.json": "{}", "src/main.go": "package main\n"}
	linked := func(target string) string {
		dir := checkout(t, "https://example.com/acme/web.git", hooks)
		if err := os.Symlink(target, filepath.Join(dir, ".agents", "leak")); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	for _, c := range []struct {
		name   string
		args   []string
		code   int
		stderr string
	}{
		{"no harness", []string{"-dir", t.TempDir()}, exitUsage, "takes -harness"},
		{"a harness it does not gate", []string{"-harness", "claude-code"}, exitUsage, "takes -harness"},
		{"a take config", []string{"-harness", agy, "-config", "x"}, exitUsage, "reads no -config"},
		{"an argument", []string{"-harness", agy, "extra"}, exitUsage, "no other arguments"},
		{"no checkout", []string{"-harness", agy, "-dir", t.TempDir()}, exitError, "not inside a git checkout"},
		{"no origin", []string{"-harness", agy, "-dir", checkout(t, "", hooks)}, exitError, "no origin remote"},
		{"a local origin", []string{"-harness", agy, "-dir", checkout(t, "/srv/web.git", hooks)}, exitError,
			"names no repository a trust can"},
		{"no config", []string{"-harness", agy, "-dir", checkout(t, "https://example.com/acme/web.git",
			map[string]string{"AGENTS.md": "x"})}, exitError, "nothing to trust"},
		{"a link out of the config", []string{"-harness", agy, "-dir", linked("../src/main.go")}, exitError,
			"outside the config directories"},
		{"a link out of the checkout", []string{"-harness", agy, "-dir", linked("../../etc/passwd")}, exitError,
			"leaves the checkout"},
	} {
		code, stdout, stderr := repoConfig(t, nil, c.args...)
		if code != c.code || stdout != "" || !strings.Contains(stderr, c.stderr) {
			t.Errorf("%s: exited %d printing %q, stderr %q; want %d, nothing printed, stderr naming %q",
				c.name, code, stdout, stderr, c.code, c.stderr)
		}
	}
}

// THE HELPER READS A CHECKOUT'S GIT FILES AS GIT DOES, never running git: a
// value as git-config(1) spells it (any case of section and key, the
// subsection exact, quotes, escapes and comments), and HEAD's commit and
// branch through a loose ref, a packed one or a worktree's common directory,
// each held to what git itself answers.
//
// Mutation: fold the subsection's case, or skip packed-refs, and this goes red.
func TestTheHelperReadsAsGitDoes(t *testing.T) {
	t.Parallel()
	c := gittest.NewClient(t)
	repo := c.Init(t)
	config := filepath.Join(repo, ".git", "config")
	raw, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	extra := "[Remote \"Origin\"]\n\turl = https://example.com/wrong.git\n" +
		"[REMOTE \"origin\"] URL = \"https://example.com/a b\\\"c.git\" ; a comment\n" +
		"[remote \"upstream\"]\n\turl = https://example.com/up.git # note\n\tmirror\n" +
		"[branch.main]\n\tremote = upstream\n"
	if err = os.WriteFile(config, append(raw, extra...), 0o600); err != nil {
		t.Fatal(err)
	}
	gitDir := filepath.Join(repo, ".git")
	for _, q := range []struct{ section, sub, key string }{
		{"remote", "origin", "url"}, {"remote", "Origin", "url"}, {"remote", "upstream", "url"},
		{"remote", "upstream", "mirror"}, {"branch", "main", "remote"}, {"core", "", "bare"},
	} {
		name := q.section + "." + q.key
		if q.sub != "" {
			name = q.section + "." + q.sub + "." + q.key
		}
		git := strings.TrimSpace(c.Run(t, repo, "config", "--get", name))
		if got, ok := gitConfig(gitDir, q.section, q.sub, q.key); !ok || got != git {
			t.Errorf("%s.%s.%s read %q (%v), git says %q", q.section, q.sub, q.key, got, ok, git)
		}
	}
	if got, ok := gitConfig(gitDir, "remote", "nowhere", "url"); ok {
		t.Errorf("a remote the config does not name read %q", got)
	}

	if commit, branch := headOf(gitDir); commit != "" || branch != "main" {
		t.Errorf("an unborn main read as %q on %q, want no commit on main", commit, branch)
	}
	first := c.Commit(t, repo, map[string]string{"a": "1"}, "first")
	if commit, branch := headOf(gitDir); commit != first || branch != "main" {
		t.Errorf("a loose main read as %q on %q, want %s on main", commit, branch, first)
	}
	c.Run(t, repo, "pack-refs", "--all")
	if _, err := os.Stat(filepath.Join(gitDir, "refs", "heads", "main")); err == nil {
		t.Fatal("pack-refs left main loose: the packed case reads nothing packed")
	}
	if commit, branch := headOf(gitDir); commit != first || branch != "main" {
		t.Errorf("a packed main read as %q on %q, want %s on main", commit, branch, first)
	}
	wt := filepath.Join(t.TempDir(), "wt")
	c.Run(t, repo, "worktree", "add", "-q", "-b", "side", wt)
	second := c.Commit(t, wt, map[string]string{"b": "2"}, "second")
	wtTop, wtGit, err := checkoutOf(filepath.Join(wt, "."))
	if err != nil || wtTop != wt {
		t.Fatalf("the worktree's checkout is %q, %v; want %s", wtTop, err, wt)
	}
	if commit, branch := headOf(wtGit); commit != second || branch != "side" {
		t.Errorf("a worktree read as %q on %q, want %s on side", commit, branch, second)
	}
	if got, _ := gitConfig(wtGit, "remote", "origin", "url"); got != `https://example.com/a b"c.git` {
		t.Errorf("a worktree's origin read %q, want its common directory's", got)
	}
	c.Run(t, repo, "checkout", "-q", "--detach", first)
	if commit, branch := headOf(gitDir); commit != first || branch != "" {
		t.Errorf("a detached HEAD read as %q on %q, want %s on no branch", commit, branch, first)
	}
}
