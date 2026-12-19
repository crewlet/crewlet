package builtin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/gitref"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/toolname"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/tools/argval"
	"github.com/crewlet/crewlet/internal/words"
)

// TrustRepositoryConfigTool is the tool a seat's executor trusts, or stops
// trusting, a checkout's own harness config through. Like `ask_and_wait` the
// executor run's surface offers it and no authority-table row names it: a
// seat decides only its own trust, which its harness's config runs under.
const TrustRepositoryConfigTool = toolname.TrustRepositoryConfig

// RepoConfigTrusts is where `trust_repository_config` keeps a seat's trusts:
// the engine names the repository for the turn's seat (a Gitlet repository
// the run checked out by its id, a remote by [RepoConfigRepo.Remote]), writes
// or deletes the seat's record in the coordination store and audits the act.
// An error [RepoConfigRefusal] classes is a refusal the tool words; any other
// error is the node's.
type RepoConfigTrusts interface {
	Trust(ctx context.Context, turn *turnctx.Turn, launch string,
		req RepoConfigTrustRequest) (RepoConfigTrusted, error)
	Revoke(ctx context.Context, turn *turnctx.Turn, launch string,
		req RepoConfigRevokeRequest) (RepoConfigRevoked, error)
}

var (
	// ErrRepoNotCheckedOut is a Gitlet repository's name this run did not
	// check out, so no repository id keys the trust.
	ErrRepoNotCheckedOut = errors.New("builtin: the run did not check the repository out")
	// ErrRepoConfigRunEnded is a call from a run that is no longer running.
	ErrRepoConfigRunEnded = errors.New("builtin: the run is no longer running")
	// ErrRepoConfigOtherHarness is a trust for a harness the run does not
	// run, whose config its box never loads.
	ErrRepoConfigOtherHarness = errors.New("builtin: the run does not run that harness")
	// ErrRepoConfigRepoRefused is a repository no trust can be keyed by, the
	// wrapping error saying why: a URL of this company's own Gitlet, whose
	// checkouts are keyed by their id, or a key past the store's bound.
	ErrRepoConfigRepoRefused = errors.New("builtin: no trust can name that repository")
)

// RepoConfigRefusal is the refusal a desk's error is, "" for the node's own
// failure: what the tool answers and the act's audit records alike.
func RepoConfigRefusal(err error) tools.Refusal {
	switch {
	case errors.Is(err, ErrRepoNotCheckedOut):
		return tools.RefusalNotFound
	case errors.Is(err, ErrRepoConfigRunEnded):
		return tools.RefusalNotRunning
	case errors.Is(err, ErrRepoConfigOtherHarness), errors.Is(err, ErrRepoConfigRepoRefused):
		return tools.RefusalInvalid
	}
	return ""
}

// RepoConfigRepo is the repository a call names: Name as the call spelt it,
// and Remote its key ([repoconfig.RemoteKey]) where Name is a remote rather
// than a Gitlet repository's name, "" otherwise.
type RepoConfigRepo struct {
	Name   string
	Remote string
}

// RepoConfigTrustRequest is a trust a seat asks for, its manifest checked
// against its digest: the roots it holds, what it was read at, and why.
type RepoConfigTrustRequest struct {
	Repo    RepoConfigRepo
	Harness repoconfig.Harness
	Digest  string
	Roots   []coord.RepoConfigRoot
	Commit  string
	Branch  string
	Reason  string
}

// RepoConfigRevokeRequest is a trust a seat withdraws.
type RepoConfigRevokeRequest struct {
	Repo    RepoConfigRepo
	Harness repoconfig.Harness
	Digest  string
}

// RepoConfigTrusted is a trust as the store holds it: Held where the seat
// trusted that digest already, and Dropped the older digests removed to keep
// within [coord.MaxRepoConfigTrustsPerRepo].
type RepoConfigTrusted struct {
	Trust   coord.RepoConfigTrust
	Held    bool
	Dropped []string
}

// RepoConfigRevoked is a withdrawal: the repository's name and key as the
// store keys it, and whether a trust at that digest was there to remove.
type RepoConfigRevoked struct {
	Repo    string
	RepoKey string
	Removed bool
}

// NewTrustRepositoryConfig is the tool a seat's executor trusts a checkout's
// harness config through, or nil without the engine's store of trusts.
//
// A checkout's own config (hooks, servers, agents, rules, skills) loads in a
// seat's box only at a digest that seat trusted (internal/repoconfig); the
// run reads the files with its own tools and hands over their manifest, which
// is recomputed here, so the trust names exactly what was read. Only the
// executor run's surface offers it: no other phase has a checkout to trust.
func NewTrustRepositoryConfig(desk RepoConfigTrusts) *TrustRepositoryConfig {
	if desk == nil {
		return nil
	}
	return &TrustRepositoryConfig{desk: desk}
}

// TrustRepositoryConfig is the `trust_repository_config` tool
// ([NewTrustRepositoryConfig]).
type TrustRepositoryConfig struct{ desk RepoConfigTrusts }

var _ tools.SeatCallable = (*TrustRepositoryConfig)(nil)

// Name is the tool's wire name, [TrustRepositoryConfigTool].
func (t *TrustRepositoryConfig) Name() string { return TrustRepositoryConfigTool }

// Description is what the run is told the tool is for and when to use it,
// each harness's config directories read off internal/repoconfig.
func (t *TrustRepositoryConfig) Description() string {
	var dirs []string
	for _, h := range repoconfig.Harnesses {
		dirs = append(dirs, string(h)+": "+words.And(repoconfig.Roots(h)))
	}
	return "Trust, or stop trusting, a repository's own config for your harness: the files under its config " +
		"directories (" + strings.Join(dirs, "; ") + "), which make your harness run hooks, start servers " +
		"and load agents, plugins, rules and skills from the repository. Your runs load a checkout's config " +
		"only at a digest you trusted, from the next time your harness starts; until then it does not load. Read the files " +
		"first and trust only config you would run yourself, as a person trusts a folder; when unsure (a " +
		"fork, an outsider's branch) ask with " + AskAndWaitTool + " first. Pass the manifest and digest " +
		"exactly as the repo-config command your instructions name printed them, with why you trust it: " +
		"the digest is computed again and a mismatch is refused. With revoke: true it withdraws a trust " +
		"you gave, named by repo, harness and digest; a harness already running keeps what it loaded."
}

// Parameters is a trust's schema: the repository, its harness, the manifest
// and digest the box printed, and why; or a withdrawal.
func (t *TrustRepositoryConfig) Parameters() map[string]any {
	var harnesses []any
	for _, h := range harnessNames() {
		harnesses = append(harnesses, h)
	}
	return map[string]any{
		"type":                 "object",
		"required":             []any{"repo", "harness", "digest"},
		"additionalProperties": false,
		"properties": map[string]any{
			"repo": map[string]any{"type": "string",
				"description": "The repository: its name on Gitlet, as you checked it out with " + CodeCheckoutTool +
					", or its remote URL (https://<host>/<path> or <user>@<host>:<path>) for one cloned " +
					"from another host."},
			"harness": map[string]any{"type": "string", "enum": harnesses,
				"description": "The harness whose config it is."},
			"digest": map[string]any{"type": "string",
				"description": "The config's digest as printed: 64 lowercase hex digits."},
			"manifest": map[string]any{"type": "array", "maxItems": repoconfig.MaxFiles,
				"description": "Every file of the config, as printed. Not with revoke.",
				"items": map[string]any{"type": "object", "additionalProperties": false,
					"required": []any{"path", "kind", "sha256", "bytes"},
					"properties": map[string]any{
						"path":   map[string]any{"type": "string"},
						"kind":   map[string]any{"type": "string", "enum": manifestKinds()},
						"sha256": map[string]any{"type": "string"},
						"bytes":  map[string]any{"type": "integer", "minimum": 0},
					}}},
			"commit": map[string]any{"type": "string",
				"description": "The commit the config was read at, as printed. Not with revoke."},
			"branch": map[string]any{"type": "string",
				"description": "The branch it was read on, as printed. Not with revoke."},
			"reason": map[string]any{"type": "string",
				"description": fmt.Sprintf("Why you trust it, in at most %d bytes: what you read and why it "+
					"is safe to run. Not with revoke.", coord.MaxRepoConfigReasonBytes)},
			"revoke": map[string]any{"type": "boolean",
				"description": "true to withdraw your trust at digest instead."},
		},
	}
}

// harnessNames is every harness whose config a seat may trust, as spelt.
func harnessNames() []string {
	out := make([]string, 0, len(repoconfig.Harnesses))
	for _, h := range repoconfig.Harnesses {
		out = append(out, string(h))
	}
	return out
}

// manifestKinds is the manifest's kinds as the schema's enum.
func manifestKinds() []any {
	return []any{string(repoconfig.KindFile), string(repoconfig.KindExec), string(repoconfig.KindLink)}
}

// Call is [TrustRepositoryConfig.CallForTurn] with no turn, which no run
// makes.
func (t *TrustRepositoryConfig) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

// CallForTurn records or withdraws one trust of the turn's seat, or refuses
// it naming why. Nothing is written for a call refused here.
func (t *TrustRepositoryConfig) CallForTurn(ctx context.Context, turn *turnctx.Turn,
	args map[string]any) (tools.Result, error) {

	const tool = TrustRepositoryConfigTool
	launch := turnctx.JobOf(ctx)
	if turn == nil || turn.RunID == "" || turn.AgentID() == "" || launch == "" {
		// NOT AN AGENT SEAT'S RUN'S CALL: no seat's box loads the config. Only
		// an executor run's surface offers the tool, so this is a wiring fault.
		return refusedBy(tools.RefusalUnavailable, waitless(), tool+" is unavailable here: it trusts a "+
			"repository's config for a seat's executor run, and this call was not made by one."), nil
	}
	call, refusal := trustArgs(args)
	if refusal != nil {
		return *refusal, nil
	}
	if call.revoke {
		got, err := t.desk.Revoke(ctx, turn, launch, call.revokeRequest())
		if err != nil {
			return t.refusal(ctx, call.repo, err, "Nothing was withdrawn."), nil
		}
		return revokeAnswer(ctx, turn, call, got)
	}
	got, err := t.desk.Trust(ctx, turn, launch, call.trust)
	if err != nil {
		return t.refusal(ctx, call.repo, err, "Nothing was trusted."), nil
	}
	return trustAnswer(ctx, turn, got)
}

// refusal is the answer to a desk's error: a repository the run did not
// check out, a run that ended, or the node's failure.
func (t *TrustRepositoryConfig) refusal(ctx context.Context, repo RepoConfigRepo, err error,
	nothing string) tools.Result {

	const tool = TrustRepositoryConfigTool
	switch {
	case errors.Is(err, ErrRepoNotCheckedOut):
		return refusedBy(tools.RefusalNotFound, err, fmt.Sprintf("%s: this run did not check out %q, so "+
			"no repository is named by it. Check it out with %s first, or name a repository from another "+
			"host by its remote URL. %s", tool, clip(repo.Name), CodeCheckoutTool, nothing))
	case errors.Is(err, ErrRepoConfigRunEnded):
		return refusedBy(tools.RefusalNotRunning, err, tool+": this run is no longer running. "+nothing+
			" End your turn.")
	case errors.Is(err, ErrRepoConfigOtherHarness):
		return failedArg("harness", tool+": "+deskWhy(err, ErrRepoConfigOtherHarness)+": trust only the "+
			"config of the harness your run runs, the one its box loads. "+nothing)
	case errors.Is(err, ErrRepoConfigRepoRefused):
		return failedArg("repo", tool+": "+deskWhy(err, ErrRepoConfigRepoRefused)+". "+nothing)
	}
	return nodeFailure(ctx, tool, err, tool+" could not reach the store of your trusts", nothing+
		" Call it again.")
}

// deskWhy is what a desk's err says beyond sentinel, which it wraps as
// "<sentinel>: <why>"; the sentinel's own words where it says nothing more.
func deskWhy(err, sentinel error) string {
	text, cut := strings.CutPrefix(err.Error(), sentinel.Error()+": ")
	if !cut {
		return strings.TrimPrefix(sentinel.Error(), "builtin: ")
	}
	return text
}

// trustRecord is what the run is told of a trust or a withdrawal. The
// repository's name and key, and the branch, are words its owner and pushers
// chose.
type trustRecord struct {
	Trust   string                 `json:"trust"`
	Repo    string                 `json:"repo" untrusted:"name"`
	RepoKey string                 `json:"repo_key" untrusted:"name"`
	Harness string                 `json:"harness"`
	Digest  string                 `json:"digest"`
	Commit  string                 `json:"commit,omitempty"`
	Branch  string                 `json:"branch,omitempty" untrusted:"name"`
	Roots   []coord.RepoConfigRoot `json:"roots,omitempty"`
	Dropped []string               `json:"dropped,omitempty"`
	Note    string                 `json:"note"`
}

// What a trust's answer says became of the trust.
const (
	trustTrusted    = "trusted"
	trustHeld       = "already_trusted"
	trustRevoked    = "revoked"
	trustNotRevoked = "not_trusted"
)

// trustAnswer is a trust as the store holds it, labelled as a repository's
// words ([provenance.Repository]).
func trustAnswer(ctx context.Context, turn *turnctx.Turn, got RepoConfigTrusted) (tools.Result, error) {
	rec := got.Trust
	out := trustRecord{Trust: trustTrusted, Repo: rec.Repo, RepoKey: rec.RepoKey, Harness: string(rec.Harness),
		Digest: rec.Digest, Commit: rec.Commit, Branch: rec.Branch, Roots: rec.Roots, Dropped: got.Dropped,
		Note: "Your runs load this config from the next time your harness starts, while its files match " +
			"the digest."}
	if got.Held {
		out.Trust = trustHeld
	}
	if len(got.Dropped) > 0 {
		out.Note += fmt.Sprintf(" You hold at most %d trusts of one repository's config, so the oldest were "+
			"withdrawn: dropped names their digests.", coord.MaxRepoConfigTrustsPerRepo)
	}
	return repositoryAnswer(ctx, turn, out)
}

// revokeAnswer is a withdrawal, labelled as a trust's answer is.
func revokeAnswer(ctx context.Context, turn *turnctx.Turn, call trustCall,
	got RepoConfigRevoked) (tools.Result, error) {

	out := trustRecord{Trust: trustRevoked, Repo: got.Repo, RepoKey: got.RepoKey,
		Harness: string(call.trust.Harness), Digest: call.trust.Digest,
		Note: "Your runs stop loading this config from the next time your harness starts; a harness " +
			"already running keeps what it loaded."}
	if !got.Removed {
		out.Trust = trustNotRevoked
		out.Note = "You held no trust of this repository's config at that digest, so nothing was withdrawn."
	}
	return repositoryAnswer(ctx, turn, out)
}

// repositoryAnswer renders out under a repository's label: the names in it
// are its owner's and pushers' words, never a colleague's record.
func repositoryAnswer(ctx context.Context, turn *turnctx.Turn, out trustRecord) (tools.Result, error) {
	read := newForeignRead(turn, turn.Seat.Handle())
	read.adopt(provenance.Repository(provenance.SourceRepoFile))
	return read.answer(ctx, TrustRepositoryConfigTool, out, "")
}

// trustCall is a call read: the trust it asks for, or the withdrawal.
type trustCall struct {
	repo   RepoConfigRepo
	revoke bool
	trust  RepoConfigTrustRequest
}

func (c trustCall) revokeRequest() RepoConfigRevokeRequest {
	return RepoConfigRevokeRequest{Repo: c.repo, Harness: c.trust.Harness, Digest: c.trust.Digest}
}

// trustKeys are the keys a call may hold, revokeKeys those a withdrawal may,
// and manifestKeys those each manifest entry must.
var (
	trustKeys    = []string{"repo", "harness", "digest", "manifest", "commit", "branch", "reason", "revoke"}
	revokeKeys   = []string{"repo", "harness", "digest", "revoke"}
	manifestKeys = []string{"path", "kind", "sha256", "bytes"}
)

// trustArgs is the call read STRICTLY, as a checkout is and for its reason:
// a trust enables code, so an unknown key, a value in the wrong shape, a
// manifest whose digest is not the one named, or a withdrawal carrying a
// trust's fields is refused naming the field before the engine is asked.
func trustArgs(args map[string]any) (trustCall, *tools.Result) {
	refuse := func(field, format string, a ...any) (trustCall, *tools.Result) {
		r := failedArg(field, TrustRepositoryConfigTool+": "+fmt.Sprintf(format, a...)+" Nothing was changed.")
		return trustCall{}, &r
	}
	for key := range args {
		if !slices.Contains(trustKeys, key) {
			return refuse(key, "it was given %q, which is not one of %s.", clip(key), words.Or(trustKeys))
		}
	}
	text := map[string]string{}
	for _, key := range []string{"repo", "harness", "digest", "commit", "branch", "reason"} {
		v, ok := argval.String(args[key])
		if !ok {
			return refuse(key, "`%s` is not a string: write it as one.", key)
		}
		text[key] = strings.TrimSpace(v)
	}
	var call trustCall
	if raw := args["revoke"]; raw != nil {
		revoke, ok := argval.Bool(raw)
		if !ok {
			return refuse("revoke", "`revoke` is not true or false.")
		}
		call.revoke = revoke
	}
	repo, refusal := trustRepoArg(text["repo"])
	if refusal != nil {
		return trustCall{}, refusal
	}
	call.repo = repo
	harness := repoconfig.Harness(text["harness"])
	if !harness.Valid() {
		return refuse("harness", "`harness` is %q: it is %s.", clip(text["harness"]), words.Or(harnessNames()))
	}
	digest := text["digest"]
	if len(digest) != 64 || strings.Trim(digest, "0123456789abcdef") != "" {
		return refuse("digest", "`digest` is not 64 lowercase hex digits: pass it as printed.")
	}
	call.trust = RepoConfigTrustRequest{Repo: repo, Harness: harness, Digest: digest}
	if call.revoke {
		for key, v := range args {
			if v != nil && !slices.Contains(revokeKeys, key) {
				return refuse(key, "a withdrawal names repo, harness and digest only, and it was given `%s`.", key)
			}
		}
		return call, nil
	}
	files, refusal := manifestArg(args["manifest"])
	if refusal != nil {
		return trustCall{}, refusal
	}
	computed, err := repoconfig.Digest(harness, files)
	switch {
	case err != nil:
		return refuse("manifest", "the manifest cannot be trusted: %s.",
			strings.TrimPrefix(err.Error(), "repoconfig: "))
	case computed != digest:
		return refuse("digest", "the manifest's digest is %s, not the %s it was given with: pass the "+
			"manifest and digest exactly as one run of the repo-config command printed them.", computed, digest)
	}
	commit := text["commit"]
	if commit != "" && !isCommitID(commit) {
		return refuse("commit", "`commit` is not a commit's full id: pass it as printed, or leave it out.")
	}
	reason := text["reason"]
	switch {
	case reason == "":
		return refuse("reason", "it needs `reason`: what you read of the config and why it is safe to run.")
	case len(reason) > coord.MaxRepoConfigReasonBytes:
		return refuse("reason", "`reason` is %d bytes; it holds at most %d.", len(reason),
			coord.MaxRepoConfigReasonBytes)
	}
	call.trust.Roots = rootsOf(harness, files)
	call.trust.Commit, call.trust.Branch, call.trust.Reason = commit, text["branch"], reason
	return call, nil
}

// trustRepoArg is the repository a call names: a Gitlet repository's name as
// it is, or a remote by its key. Gitlet's names hold no colon and every remote
// a seat clones from does, so neither reading is ever taken for the other.
func trustRepoArg(repo string) (RepoConfigRepo, *tools.Result) {
	refuse := func(format string, a ...any) (RepoConfigRepo, *tools.Result) {
		r := failedArg("repo", TrustRepositoryConfigTool+": "+fmt.Sprintf(format, a...)+" Nothing was changed.")
		return RepoConfigRepo{}, &r
	}
	switch {
	case repo == "":
		return refuse("it needs `repo`: a repository's name on Gitlet, or its remote URL.")
	case gitref.ValidRepoName(repo):
		return RepoConfigRepo{Name: repo}, nil
	}
	key, err := repoconfig.RemoteKey(repo)
	if err != nil {
		return refuse("`repo` is %q, neither a Gitlet repository's name nor a remote: %s.", clip(repo),
			strings.TrimPrefix(err.Error(), repoconfig.ErrRemote.Error()+": "))
	}
	return RepoConfigRepo{Name: repo, Remote: key}, nil
}

// manifestArg is the manifest read entry by entry, each entry an object of
// exactly its four keys, refused naming the entry otherwise.
func manifestArg(raw any) ([]repoconfig.File, *tools.Result) {
	refuse := func(format string, a ...any) ([]repoconfig.File, *tools.Result) {
		r := failedArg("manifest", TrustRepositoryConfigTool+": "+fmt.Sprintf(format, a...)+
			" Nothing was changed.")
		return nil, &r
	}
	list, ok := argval.List(raw)
	switch {
	case raw == nil:
		return refuse("it needs `manifest`: every file of the config, as printed.")
	case !ok:
		return refuse("`manifest` is not a list of files.")
	case len(list) == 0:
		return refuse("`manifest` lists no file: a config with no files has nothing to trust.")
	}
	files := make([]repoconfig.File, 0, len(list))
	for i, item := range list {
		entry, ok := argval.Object(item)
		if !ok {
			return refuse("manifest[%d] is not an object of %s.", i, words.And(manifestKeys))
		}
		for key := range entry {
			if !slices.Contains(manifestKeys, key) {
				return refuse("manifest[%d] holds %q, which is not one of %s.", i, clip(key), words.Or(manifestKeys))
			}
		}
		var f repoconfig.File
		var kind string
		for _, field := range []struct {
			key  string
			into *string
		}{{"path", &f.Path}, {"kind", &kind}, {"sha256", &f.SHA256}} {
			v, isText := argval.String(entry[field.key])
			if !isText || entry[field.key] == nil {
				return refuse("manifest[%d].%s is not a string.", i, field.key)
			}
			*field.into = v
		}
		f.Kind = repoconfig.Kind(kind)
		size, ok := argval.Whole(entry["bytes"])
		if !ok || entry["bytes"] == nil {
			return refuse("manifest[%d].bytes is not a whole number.", i)
		}
		f.Bytes = int64(size)
		files = append(files, f)
	}
	return files, nil
}

// isCommitID reports whether s is a commit's full id: 40 lowercase hex
// digits, or 64 in a repository of SHA-256 objects.
func isCommitID(s string) bool {
	return (len(s) == 40 || len(s) == 64) && strings.Trim(s, "0123456789abcdef") == ""
}

// rootsOf is each of h's roots files holds, with its file and byte counts, in
// [repoconfig.Roots]'s order. The manifest's digest was checked, so every
// path lies under exactly one root.
func rootsOf(h repoconfig.Harness, files []repoconfig.File) []coord.RepoConfigRoot {
	var out []coord.RepoConfigRoot
	for _, root := range repoconfig.Roots(h) {
		held := coord.RepoConfigRoot{Path: root}
		for _, f := range files {
			if f.Path == root || strings.HasPrefix(f.Path, root+"/") {
				held.Files++
				held.Bytes += f.Bytes
			}
		}
		if held.Files > 0 {
			out = append(out, held)
		}
	}
	return out
}
