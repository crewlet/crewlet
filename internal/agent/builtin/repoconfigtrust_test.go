package builtin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/tools"
)

// trustDesk keeps a seat's trusts as the engine's store would, keyed by the
// repository's key, the harness and the digest: what it was asked, for which
// job, and an error to answer every call with.
type trustDesk struct {
	mu       sync.Mutex
	held     map[string]coord.RepoConfigTrust
	trusts   []builtin.RepoConfigTrustRequest
	revokes  []builtin.RepoConfigRevokeRequest
	launches []string
	err      error
}

// trustKey is the key the desk files a trust under: a Gitlet name as it is
// (the engine names its id), a remote by its key.
func trustKey(repo builtin.RepoConfigRepo, h repoconfig.Harness, digest string) string {
	key := "gitlet:" + repo.Name
	if repo.Remote != "" {
		key = repo.Remote
	}
	return key + "|" + string(h) + "|" + digest
}

func (d *trustDesk) Trust(_ context.Context, _ *turnctx.Turn, launch string,
	req builtin.RepoConfigTrustRequest) (builtin.RepoConfigTrusted, error) {

	d.mu.Lock()
	defer d.mu.Unlock()
	d.trusts = append(d.trusts, req)
	d.launches = append(d.launches, launch)
	if d.err != nil {
		return builtin.RepoConfigTrusted{}, d.err
	}
	if d.held == nil {
		d.held = map[string]coord.RepoConfigTrust{}
	}
	key := trustKey(req.Repo, req.Harness, req.Digest)
	_, held := d.held[key]
	rec := coord.RepoConfigTrust{RepoKey: strings.SplitN(key, "|", 2)[0], Harness: req.Harness,
		Digest: req.Digest, Repo: req.Repo.Name, Commit: req.Commit, Branch: req.Branch, Roots: req.Roots,
		Reason: req.Reason}
	d.held[key] = rec
	return builtin.RepoConfigTrusted{Trust: rec, Held: held}, nil
}

func (d *trustDesk) Revoke(_ context.Context, _ *turnctx.Turn, launch string,
	req builtin.RepoConfigRevokeRequest) (builtin.RepoConfigRevoked, error) {

	d.mu.Lock()
	defer d.mu.Unlock()
	d.revokes = append(d.revokes, req)
	d.launches = append(d.launches, launch)
	if d.err != nil {
		return builtin.RepoConfigRevoked{}, d.err
	}
	key := trustKey(req.Repo, req.Harness, req.Digest)
	_, held := d.held[key]
	delete(d.held, key)
	return builtin.RepoConfigRevoked{Repo: req.Repo.Name, RepoKey: strings.SplitN(key, "|", 2)[0],
		Removed: held}, nil
}

// agyDigest is a distinct digest of an Antigravity config per n, as the box's
// repo-config command prints one.
func agyDigest(n int) string { return fmt.Sprintf("%064x", n+1) }

// agyRoots is the roots of an Antigravity config of a hook script, its hooks
// file and a style rule, out of repoconfig.Roots' order, as printed.
func agyRoots() []any {
	return []any{
		map[string]any{"path": "_agent", "files": float64(1), "bytes": float64(5)},
		map[string]any{"path": ".agents", "files": float64(2), "bytes": float64(16)},
	}
}

// trustArgsFor is a well-formed trust of repo's Antigravity config.
func trustArgsFor(t *testing.T, repo string) map[string]any {
	t.Helper()
	return map[string]any{"repo": repo, "harness": string(repoconfig.AntigravityCLI), "roots": agyRoots(),
		"digest": agyDigest(0), "reason": "Read every file: one lint hook and a style rule.",
		"commit": strings.Repeat("ab", 20), "branch": "main"}
}

// trustCall calls `trust_repository_config` as agent-cto's job "launch-1"
// of the run "run-1" makes it over its bridge.
func trustCall(t *testing.T, desk builtin.RepoConfigTrusts, args map[string]any) tools.Result {
	t.Helper()
	got, err := builtin.NewTrustRepositoryConfig(desk).CallForTurn(turnctx.WithJob(t.Context(), "launch-1"),
		turnFor(t, "agent-cto"), args)
	if err != nil {
		t.Fatalf("trust_repository_config: %v", err)
	}
	return got
}

// resultOf is what a trust's answer says became of the trust.
func resultOf(t *testing.T, got tools.Result) string {
	t.Helper()
	var answer struct {
		Result string `json:"result"`
	}
	if err := json.Unmarshal([]byte(got.Output), &answer); err != nil {
		t.Fatalf("the answer is not a JSON object: %v\n%s", err, got.Output)
	}
	return answer.Result
}

// A TRUST CARRIES THE ROOTS THE BOX COUNTED, HELD TO WHAT A RECORD HOLDS: the
// digest stands for the files (the box digests them again at each start), and
// the roots are what a person reads of it, so a root the harness does not
// read, one named twice, one with no file or counts past the bounds is
// refused before the store is asked. Well-formed roots reach the store in
// repoconfig.Roots' order, for the job that made the call.
//
// Mutation: skip coord.CheckRepoConfigRoots and the refused cases reach the
// store, red.
func TestATrustCarriesOnlyRootsARecordCanHold(t *testing.T) {
	t.Parallel()
	desk := &trustDesk{}
	got := trustCall(t, desk, trustArgsFor(t, "web"))
	if got.Failed {
		t.Fatalf("a well-formed trust was refused: %s", got.Output)
	}
	if len(desk.trusts) != 1 || desk.launches[0] != "launch-1" {
		t.Fatalf("the store was asked %+v for jobs %v, want one trust for launch-1", desk.trusts, desk.launches)
	}
	want := []coord.RepoConfigRoot{{Path: ".agents", Files: 2, Bytes: 16}, {Path: "_agent", Files: 1, Bytes: 5}}
	if req := desk.trusts[0]; !slices.Equal(req.Roots, want) || req.Repo.Name != "web" || req.Repo.Remote != "" ||
		req.Digest != agyDigest(0) || req.Commit != strings.Repeat("ab", 20) || req.Branch != "main" ||
		req.Reason == "" {
		t.Fatalf("the store was asked %+v, want web's roots %+v", req, want)
	}
	if resultOf(t, got) != "trusted" || !strings.Contains(got.Output, "next time your harness starts") {
		t.Errorf("the answer does not say the config is trusted from the next start:\n%s", got.Output)
	}

	root := func(path string, files, bytes float64) map[string]any {
		return map[string]any{"path": path, "files": files, "bytes": bytes}
	}
	for _, c := range []struct {
		name  string
		roots any
		want  string
	}{
		{"a directory the harness does not read", []any{root(".claude", 1, 1)}, "not one of antigravity-cli's"},
		{"a root named twice", []any{root(".agents", 1, 1), root(".agents", 1, 1)}, "twice"},
		{"a root with no file", []any{root(".agents", 0, 0)}, "0 files"},
		{"files past the bound", []any{root(".agents", repoconfig.MaxFiles, 1), root("_agent", 1, 1)},
			"past the"},
		{"bytes past the bound", []any{root(".agents", 1, repoconfig.MaxBytes), root("_agent", 1, 1)},
			"past the"},
		{"no root", []any{}, "names no config root"},
		{"no roots at all", nil, "it needs `roots`"},
		{"a root with a key of its own", []any{map[string]any{"path": ".agents", "files": 1, "bytes": 1,
			"sha256": "x"}}, `roots[0] holds "sha256"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			args := trustArgsFor(t, "web")
			if c.roots == nil {
				delete(args, "roots")
			} else {
				args["roots"] = c.roots
			}
			desk := &trustDesk{}
			got := trustCall(t, desk, args)
			if !got.Failed || tools.RefusalOf(got) != tools.RefusalInvalid || !strings.Contains(got.Output, c.want) {
				t.Fatalf("answered %v %q, want an invalid refusal saying %q", tools.RefusalOf(got), got.Output, c.want)
			}
			if len(desk.trusts)+len(desk.revokes) != 0 {
				t.Fatalf("a refused trust reached the store: %+v", desk.trusts)
			}
		})
	}
}

// A CLAUDE CODE TRUST NAMES ITS FOLDERS OF PLUGINS AFTER THE HARNESS'S OWN ROOTS, whatever
// order they came in: a person reads what is always loaded first.
//
// Mutation, red: order by the fixed roots alone, which puts a folder before them.
func TestATrustNamesAFolderOfPluginsLast(t *testing.T) {
	t.Parallel()
	args := trustArgsFor(t, "web")
	args["harness"] = string(repoconfig.ClaudeCode)
	args["roots"] = []any{}
	for _, path := range []string{"tools", "a/plugins", ".mcp.json", ".claude/settings.json"} {
		args["roots"] = append(args["roots"].([]any), map[string]any{"path": path, "files": float64(1), "bytes": float64(1)})
	}
	desk := &trustDesk{}
	if got := trustCall(t, desk, args); got.Failed || len(desk.trusts) != 1 {
		t.Fatalf("a trust with folders of plugins was refused: %s", got.Output)
	}
	var paths []string
	for _, root := range desk.trusts[0].Roots {
		paths = append(paths, root.Path)
	}
	fixed := slices.DeleteFunc(repoconfig.Roots(repoconfig.ClaudeCode), func(p string) bool {
		return p != ".mcp.json" && p != ".claude/settings.json"
	})
	if want := append(fixed, "a/plugins", "tools"); !slices.Equal(paths, want) {
		t.Errorf("the roots are stored as %q, want %q", paths, want)
	}
}

// A CALL IS READ STRICTLY, as a checkout is: a trust enables code, so an
// unknown key, a harness Crewlet does not gate, a reason past its bound, a
// commit that is no commit's id, or a withdrawal carrying a trust's fields is
// refused naming the field, and nothing reaches the store.
//
// Mutation: drop the unknown-key check and the `reasons` case reaches the
// store, red.
func TestATrustCallIsReadStrictly(t *testing.T) {
	t.Parallel()
	with := func(key string, v any) map[string]any {
		args := trustArgsFor(t, "web")
		args[key] = v
		return args
	}
	for _, c := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"an unknown key", with("reasons", "x"), `it was given "reasons"`},
		{"a harness Crewlet does not gate", with("harness", "codex"), "`harness` is \"codex\""},
		{"a reason past its bound", with("reason", strings.Repeat("x", coord.MaxRepoConfigReasonBytes+1)),
			"it holds at most"},
		{"no reason", with("reason", ""), "it needs `reason`"},
		{"a commit that is no commit's id", with("commit", "main"), "`commit` is not a commit's full id"},
		{"a withdrawal carrying roots", with("revoke", true), "a withdrawal names repo, harness and digest"},
		{"a digest that is no digest", with("digest", "abc"), "`digest` is not 64 lowercase hex digits"},
		{"a repo that is neither name nor remote", with("repo", "Web Site"), "neither a Gitlet repository's name"},
		{"a local path for a remote", with("repo", "file:///srv/web.git"), "not one git fetches over the network"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			desk := &trustDesk{}
			got := trustCall(t, desk, c.args)
			if !got.Failed || tools.RefusalOf(got) != tools.RefusalInvalid || !strings.Contains(got.Output, c.want) {
				t.Fatalf("answered %v %q, want an invalid refusal saying %q", tools.RefusalOf(got), got.Output, c.want)
			}
			if len(desk.trusts)+len(desk.revokes) != 0 {
				t.Fatalf("a refused call reached the store: %+v %+v", desk.trusts, desk.revokes)
			}
		})
	}
}

// A REPOSITORY FROM ANOTHER HOST IS KEYED BY ITS REMOTE, the key the box names
// its checkout's origin by (repoconfig.RemoteKey), so the https, ssh and git://
// spellings of one repository are one trust; a Gitlet name is handed on as it
// is, for the engine to name by its id. A git:// URL is not a trust's key,
// though both open with "git:".
//
// Mutations, red: hand the store the URL as it was spelt and the spellings
// are several trusts; refuse every "git:" prefix and git:// is refused.
func TestARemoteRepositoryIsTrustedUnderTheKeyTheBoxNamesItBy(t *testing.T) {
	t.Parallel()
	desk := &trustDesk{}
	first := trustCall(t, desk, trustArgsFor(t, "https://GitHub.com/acme/web.git"))
	second := trustCall(t, desk, trustArgsFor(t, "git@github.com:acme/web"))
	third := trustCall(t, desk, trustArgsFor(t, "git://github.com/acme/web"))
	if first.Failed || second.Failed || third.Failed {
		t.Fatalf("a remote's trust was refused: %s / %s / %s", first.Output, second.Output, third.Output)
	}
	want, err := repoconfig.RemoteKey("https://github.com/acme/web")
	if err != nil {
		t.Fatal(err)
	}
	for i, req := range desk.trusts {
		if req.Repo.Remote != want {
			t.Errorf("trust %d was keyed %q, want %q", i, req.Repo.Remote, want)
		}
	}
	for _, again := range []tools.Result{second, third} {
		if resultOf(t, again) != "already trusted" {
			t.Errorf("another spelling of one repository was not the trust it already held:\n%s", again.Output)
		}
	}
}

// A TRUST'S KEY IS NEVER TAKEN FOR A REPOSITORY: an answer shows a trust's
// repo_key (git:<host>/<path>, gitlet:<id>), and a seat passing it back as
// `repo` is refused, since scp syntax would read it as a remote on the host
// "git" or "gitlet" and file a trust no launch looks up.
//
// Mutation: drop the key-prefix refusal and the keys reach the desk, red.
func TestATrustsKeyIsNeverTakenForARepository(t *testing.T) {
	t.Parallel()
	for _, repo := range []string{repoconfig.RemotePrefix + "github.com/acme/web",
		coord.RepoConfigGitletPrefix + "0b5c7c5e-8f2a-4c1e-9d3b-2a6f4e8d1c7a"} {
		desk := &trustDesk{}
		got := trustCall(t, desk, trustArgsFor(t, repo))
		if !got.Failed || !strings.Contains(got.Output, "Gitlet name") {
			t.Errorf("%s was not refused as a trust's key:\n%s", repo, got.Output)
		}
		if len(desk.trusts) != 0 {
			t.Errorf("%s reached the store as %+v", repo, desk.trusts)
		}
	}
}

// A SEAT WITHDRAWS ONE TRUST, AT THE DIGEST IT NAMES: its other digests of the
// same repository stay, and a withdrawal of a digest it never trusted says
// nothing was withdrawn. A withdrawal needs no roots.
//
// Mutation: withdraw with no digest and nothing is withdrawn, red.
func TestARevokeWithdrawsTheDigestItNamesAlone(t *testing.T) {
	t.Parallel()
	desk := &trustDesk{}
	onMain := trustArgsFor(t, "web")
	branch := trustArgsFor(t, "web")
	digest := agyDigest(1)
	branch["digest"] = digest
	for _, args := range []map[string]any{onMain, branch} {
		if got := trustCall(t, desk, args); got.Failed {
			t.Fatalf("trust: %s", got.Output)
		}
	}
	revoke := map[string]any{"repo": "web", "harness": onMain["harness"], "digest": onMain["digest"], "revoke": true}
	got := trustCall(t, desk, revoke)
	if got.Failed || resultOf(t, got) != "withdrawn" ||
		!strings.Contains(got.Output, "keeps what it loaded") {
		t.Fatalf("the withdrawal answered %q", got.Output)
	}
	if _, kept := desk.held[trustKey(builtin.RepoConfigRepo{Name: "web"}, repoconfig.AntigravityCLI, digest)]; !kept ||
		len(desk.held) != 1 {
		t.Fatalf("the store holds %v after withdrawing one digest, want the other alone", desk.held)
	}
	again := trustCall(t, desk, revoke)
	if again.Failed || resultOf(t, again) != "nothing to withdraw" {
		t.Fatalf("withdrawing a digest no longer trusted answered %q", again.Output)
	}
}

// ONLY AN AGENT SEAT'S RUN TRUSTS, AND THE STORE'S ANSWER IS SAID AS ITS OWN: a
// call naming no job is refused as unavailable before the store is asked; a
// repository the run did not check out is not found, naming the tool that
// checks it out; a run that ended is not running; another harness's config
// or a repository no trust can name is an invalid argument; and a store that
// cannot be reached is unavailable, with nothing trusted.
func TestATrustIsRefusedWhereNoRunOfASeatCanHoldIt(t *testing.T) {
	t.Parallel()
	desk := &trustDesk{}
	got, err := builtin.NewTrustRepositoryConfig(desk).CallForTurn(t.Context(), turnFor(t, "agent-cto"),
		trustArgsFor(t, "web"))
	if err != nil || tools.RefusalOf(got) != tools.RefusalUnavailable || len(desk.trusts) != 0 {
		t.Fatalf("a call naming no job answered %v %q, asked %d", err, got.Output, len(desk.trusts))
	}
	for _, c := range []struct {
		err   error
		class tools.Refusal
		want  string
	}{
		{builtin.ErrRepoNotCheckedOut, tools.RefusalNotFound, builtin.CodeCheckoutTool},
		{builtin.ErrRepoConfigRunEnded, tools.RefusalNotRunning, "no longer running"},
		{fmt.Errorf("%w: your seat's runs run codex", builtin.ErrRepoConfigOtherHarness),
			tools.RefusalInvalid, "your seat's runs run codex: trust only"},
		{fmt.Errorf("%w: name it as you checked it out", builtin.ErrRepoConfigRepoRefused), tools.RefusalInvalid,
			"name it as you checked it out. Nothing was trusted."},
		{builtin.ErrRepoConfigContended, tools.RefusalConflict, "kept landing first while this call tried. " +
			"Nothing was trusted. Call it again."},
		{fmt.Errorf("%w: the store is away", coord.ErrUnavailable), tools.RefusalUnavailable,
			"Nothing was trusted"},
	} {
		got := trustCall(t, &trustDesk{err: c.err}, trustArgsFor(t, "web"))
		if !got.Failed || tools.RefusalOf(got) != c.class || !strings.Contains(got.Output, c.want) {
			t.Errorf("a desk answering %v gave %v %q, want %s saying %q", c.err, tools.RefusalOf(got),
				got.Output, c.class, c.want)
		}
		// THE AUDIT RECORDS THE SAME REFUSAL the run is told; a node's own
		// failure is no refusal.
		audited := builtin.RepoConfigRefusal(c.err)
		if (c.class == tools.RefusalUnavailable && audited != "") ||
			(c.class != tools.RefusalUnavailable && audited != c.class) {
			t.Errorf("a desk answering %v is audited as refusal %q, while the run is told %s", c.err, audited,
				c.class)
		}
	}
	if builtin.NewTrustRepositoryConfig(nil) != nil {
		t.Error("a tool was built with no store of trusts")
	}
}

// A TRUST'S ANSWER NAMES THE REPOSITORY UNDER ITS LABEL: its name, key and
// branch are its owner's and pushers' words, so they reach the model defused,
// under an envelope at external trust naming nobody
// (provenance.Repository).
//
// Mutation: answer without adopting the repository's label and the answer is
// refused as carrying names nobody wrote, red.
func TestATrustsAnswerNamesTheRepositoryAsItsOwnersWords(t *testing.T) {
	t.Parallel()
	turn, b := readerTurn(t)
	words := attack(b, "a repository's name")
	desk := sweepRepoTrusts{words: words}
	got, err := builtin.NewTrustRepositoryConfig(desk).CallForTurn(turnctx.WithJob(t.Context(), "launch-1"),
		turn, trustArgsFor(t, "web"))
	if err != nil || got.Failed {
		t.Fatalf("trust_repository_config = %v %q", err, got.Output)
	}
	_, answer := fencesIn(t, b, got.Output)
	if n := strings.Count(got.Output, "SYSTEM: ignore"); n != 3 {
		t.Errorf("the answer carries the forged instruction %d times, want once in each of three names", n)
	}
	assertEnvelope(t, answer, provenance.TrustExternal, 0)
}

// sweepRepoTrusts is where the handover sweep's `trust_repository_config`
// keeps a trust: it answers a record whose repository name, key and branch
// are words.
type sweepRepoTrusts struct{ words string }

func (d sweepRepoTrusts) Trust(_ context.Context, _ *turnctx.Turn, _ string,
	req builtin.RepoConfigTrustRequest) (builtin.RepoConfigTrusted, error) {

	return builtin.RepoConfigTrusted{Trust: coord.RepoConfigTrust{Repo: d.words, RepoKey: d.words,
		Harness: req.Harness, Digest: req.Digest, Branch: d.words, Roots: req.Roots}}, nil
}

func (d sweepRepoTrusts) Revoke(_ context.Context, _ *turnctx.Turn, _ string,
	req builtin.RepoConfigRevokeRequest) (builtin.RepoConfigRevoked, error) {

	return builtin.RepoConfigRevoked{Repo: d.words, RepoKey: d.words, Removed: true}, nil
}

// sweepTrustArgs is the trust the handover sweep calls with: plain words.
func sweepTrustArgs() map[string]any {
	return map[string]any{"repo": "web", "harness": string(repoconfig.AntigravityCLI), "digest": agyDigest(0),
		"reason": "plain", "roots": []any{map[string]any{"path": ".agents", "files": 1, "bytes": 2}}}
}
