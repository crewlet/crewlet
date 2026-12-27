package github

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/atlas/collect"
	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/codehost"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/integration"
)

// The reads a check makes at GitHub (internal/check's vendor probes). Each
// run reads as the first agent installation, in handle order, that holds the
// probe's permission and covers the repository, under a token minted for the
// run with Read-only of that one permission (and Metadata, which every token
// carries), narrowed to the repository and revoked when the run ends: the
// atlas's way of reading (atlas.go), never an agent's own token.

// runCompleted is the one status of a run that has finished.
const runCompleted = "completed"

// The probes' names.
const (
	probeWorkflowRun    = "workflow_run"
	probeRunLogContains = "run_log_contains"
	probeChecks         = "checks"
	probeDeployment     = "deployment"
)

// The patterns a probe's unbound parameters are held to, each compiled at
// first use rather than at init.
var (
	// workflowFile is a workflow's file name under .github/workflows.
	workflowFile = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*\.ya?ml$`)
	})
	// gitRef is a branch, a tag or a commit id: segments that start with a
	// letter, digit or underscore, and never "..".
	gitRef = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_+-]*(?:\.[A-Za-z0-9_+-]+)*` +
			`(?:/[A-Za-z0-9_][A-Za-z0-9_+-]*(?:\.[A-Za-z0-9_+-]+)*)*$`)
	})
	// environmentName is a deployment environment's name: words separated by
	// single spaces.
	environmentName = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[A-Za-z0-9._+/-]+(?: [A-Za-z0-9._+/-]+)*$`)
	})
	// logLiteral is what a log search finds: one line, no control character.
	logLiteral = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[^\x00-\x1f\x7f]+$`) })
)

// probeCredential is every probe's credential, in GitHub's words.
const probeCredential = "an installation token of an agent's GitHub App, minted read-only for the run " +
	"and revoked after"

// Probes are GitHub's probes, built at first use rather than at init. Calls
// counts a run made as the first installation tried: its read, the token, the
// reads, the revoke.
var Probes = sync.OnceValue(func() check.Probes {
	return check.Probes{
		{
			Integration: string(integration.KindGitHub), Name: probeWorkflowRun,
			Params: []check.ProbeParam{
				{Name: "repo", Bound: true},
				{Name: "workflow", Pattern: workflowFile()},
				{Name: "branch", Pattern: gitRef(), Optional: true},
			},
			Fields:     []string{"conclusion", "status", "head_sha", "updated_at"},
			Credential: probeCredential, Permission: readOnly(PermissionActions), Calls: 4,
			Said: "The latest run of a workflow, on a branch where one is named: its conclusion, status, " +
				"commit and when it last changed.",
		},
		{
			Integration: string(integration.KindGitHub), Name: probeRunLogContains,
			Params: []check.ProbeParam{
				{Name: "repo", Bound: true},
				{Name: "workflow", Pattern: workflowFile()},
				{Name: "text", Pattern: logLiteral()},
			},
			Fields:     []string{"found", "run_id"},
			Credential: probeCredential, Permission: readOnly(PermissionActions), Calls: 7,
			Said: "Whether the logs of a workflow's latest completed run contain a literal, searched in the " +
				"engine up to an 8 MiB archive; the logs are never shown. A miss while a newer run is still " +
				"going is pending.",
		},
		{
			Integration: string(integration.KindGitHub), Name: probeChecks,
			Params: []check.ProbeParam{
				{Name: "repo", Bound: true},
				{Name: "ref", Pattern: gitRef()},
			},
			Fields:     []string{"conclusion", "total"},
			Credential: probeCredential, Permission: readOnly(PermissionChecks), Calls: 4,
			Said: "The combined conclusion of the newest check runs on a branch, tag or commit, and how " +
				"many there are; an agent's own app's runs count for nothing.",
		},
		{
			Integration: string(integration.KindGitHub), Name: probeDeployment,
			Params: []check.ProbeParam{
				{Name: "repo", Bound: true},
				{Name: "environment", Pattern: environmentName()},
			},
			Fields:     []string{"state", "updated_at", "sha"},
			Credential: probeCredential, Permission: readOnly(PermissionDeployments), Calls: 5,
			Said: "The newest status of a repository's latest deployment to an environment: its state, " +
				"when it was set, and the commit deployed.",
		},
	}
})

// readOnly is a permission at Read-only, as GitHub's settings page names it.
func readOnly(key string) string { return catalogueName(key) + " (" + LevelLabel(LevelRead) + ")" }

// Prober runs [Probes] through the agents' installations, as the atlas
// reads GitHub.
type Prober struct {
	access atlasAccess
	// fetch downloads a run's log archive from where GitHub redirects; nil
	// is a guarded client per download.
	fetch *http.Client
}

var _ check.Prober = (*Prober)(nil)

// NewProber reads GitHub through every agent seat of c whose app is switched
// on, its key resolved through env, as the atlas does. hc is nil in
// production, which takes the client's own transport and the guarded one
// for a log archive; a test hands one that reaches a fake GitHub. Where the
// company reads no GitHub it answers [integration.ErrNotConfigured].
func NewProber(c *config.Company, env *config.Resolver, hc *http.Client) (*Prober, error) {
	access, err := openAtlas(collect.Input{Config: c, Env: env, HTTP: hc})
	if err != nil {
		return nil, err
	}
	return &Prober{access: access, fetch: hc}, nil
}

// permissionOf is the one installation permission probe's token carries.
func permissionOf(probe string) (string, error) {
	switch probe {
	case probeWorkflowRun, probeRunLogContains:
		return PermissionActions, nil
	case probeChecks:
		return PermissionChecks, nil
	case probeDeployment:
		return PermissionDeployments, nil
	}
	return "", fmt.Errorf("%w: GitHub has no probe %q", check.ErrInvalid, probe)
}

// Holds reports whether an agent's installation holds probe's permission at
// Read-only or above, as GitHub reports the installation's grants.
func (p *Prober) Holds(ctx context.Context, probe string) (bool, error) {
	key, err := permissionOf(probe)
	if err != nil {
		return false, err
	}
	for _, seat := range p.access.seats {
		_, inst, err := installationOf(ctx, p.access.http, p.access.apiBase, p.access.org, seat)
		if err != nil {
			return false, err
		}
		if inst != nil && reads(inst.Permissions, key) {
			return true, nil
		}
	}
	return false, nil
}

// Run reads probe once for target. GitHub's rate limit is answered as its
// [APIError], wrapped, so a watch can back off.
func (p *Prober) Run(ctx context.Context, probe string, target map[string]string) (check.Observation, error) {
	key, err := permissionOf(probe)
	if err != nil {
		return check.Observation{}, err
	}
	decl, _ := Probes().Lookup(string(integration.KindGitHub), probe)
	if err = targetOf(decl, target); err != nil {
		return check.Observation{}, err
	}
	repo := target["repo"]
	owner, name, _ := strings.Cut(repo, "/")
	if !strings.EqualFold(owner, p.access.org) {
		return check.Observation{}, fmt.Errorf("%w: %s is not a repository of the organization %s",
			check.ErrNotBound, repo, p.access.org)
	}
	in, err := p.open(ctx, key, name)
	if err != nil {
		return check.Observation{}, err
	}
	if in == nil {
		return check.Observation{}, fmt.Errorf("github: no agent's GitHub App that covers %s holds %s: give "+
			"an agent that works in it %[2]s", repo, readOnly(key))
	}
	defer revokeRun(ctx, in.reader)
	r := probeRun{as: in.reader, repo: repo, owner: owner, name: name, target: target,
		fetch: p.fetch, untrusted: p.reporters()}
	switch probe {
	case probeWorkflowRun:
		return r.workflowRun(ctx)
	case probeRunLogContains:
		return r.runLogContains(ctx)
	case probeChecks:
		return r.checks(ctx)
	default:
		return r.deployment(ctx)
	}
}

// targetOf holds target to decl's parameters, as [check.Spec.Validate] does
// before a run: a run builds its requests from these values.
func targetOf(decl check.Probe, target map[string]string) error {
	for _, param := range decl.Params {
		value, given := target[param.Name]
		switch {
		case !given && param.Optional:
		case value == "":
			return fmt.Errorf("%w: target.%s is required by github.%s", check.ErrInvalid, param.Name, decl.Name)
		case param.Pattern != nil && !param.Pattern.MatchString(value):
			return fmt.Errorf("%w: target.%s %q does not match %s", check.ErrInvalid, param.Name, value,
				param.Pattern)
		}
	}
	owner, name, ok := strings.Cut(target["repo"], "/")
	if !ok || !isName(owner) || !isName(name) || strings.Contains(name, "/") {
		return fmt.Errorf("%w: target.repo %q is not owner/name", check.ErrInvalid, target["repo"])
	}
	return nil
}

// open mints the run's token from the first agent installation, in handle
// order, that holds key and covers the repository named name. Nil is none.
func (p *Prober) open(ctx context.Context, key, name string) (*atlasInstall, error) {
	for _, seat := range p.access.seats {
		in, err := openInstallation(ctx, p.access.http, p.access.apiBase, p.access.org, seat,
			func(held map[string]string) (map[string]string, bool) {
				// THE ONE PERMISSION, READ-ONLY, whatever the installation may write.
				return Permissions{key: LevelRead}.Token(), reads(held, key)
			}, name)
		if err != nil || in != nil {
			return in, err
		}
	}
	return nil, nil
}

// revokeRun withdraws a run's token however the run ended, the cancellation
// that ended it included.
func revokeRun(ctx context.Context, as installationReader) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ClientTimeout)
	defer cancel()
	if err := as.app.revoke(ctx, as.token); err != nil {
		log.WarnContext(ctx, "github_check_token_not_revoked", "error", err,
			"detail", "a read-only token minted for a check lives until it expires, within the hour")
	}
}

// reporters are the agents' own apps, whose check runs count for nothing, as
// in [Client.Reports]: an agent's app may post a passing run on its head.
func (p *Prober) reporters() Reporters {
	var out Reporters
	for _, seat := range p.access.seats {
		out.AppIDs = append(out.AppIDs, seat.AppID)
	}
	return out
}

// probeRun is one run's reads, as the installation its token was minted from.
type probeRun struct {
	as                installationReader
	repo, owner, name string
	target            map[string]string
	fetch             *http.Client
	untrusted         Reporters
}

func (r probeRun) workflowRun(ctx context.Context) (check.Observation, error) {
	file, branch := r.target["workflow"], r.target["branch"]
	run, ok, err := r.as.latestRun(ctx, r.repo, file, branch, false)
	if err != nil {
		return check.Observation{}, fmt.Errorf("github: read the runs of %s in %s: %w", file, r.repo, err)
	}
	on := ""
	if branch != "" {
		on = " on " + branch
	}
	v := values{}
	if !ok {
		return check.Observation{Values: v, Said: file + on + " in " + r.repo + " has no run."}, nil
	}
	v.set("conclusion", run.Conclusion)
	v.set("status", run.Status)
	v.set("head_sha", run.HeadSHA)
	v.set("updated_at", instant(run.UpdatedAt))
	state := run.Status
	if run.Conclusion != "" {
		state = run.Conclusion
	}
	return check.Observation{Values: v, Said: "The latest run of " + file + on + " in " + r.repo + " " +
		verb(state) + ".", Pending: run.Status != runCompleted}, nil
}

func (r probeRun) runLogContains(ctx context.Context) (check.Observation, error) {
	file := r.target["workflow"]
	run, ok, err := r.as.latestRun(ctx, r.repo, file, "", true)
	if err != nil {
		return check.Observation{}, fmt.Errorf("github: read the runs of %s in %s: %w", file, r.repo, err)
	}
	v := values{}
	unfinished := "The latest run of " + file + " in " + r.repo + " has not finished yet"
	if !ok {
		var running bool
		if running, err = r.newerRunning(ctx, file, 0); err != nil {
			return check.Observation{}, err
		}
		if running {
			return check.Observation{Values: v, Said: unfinished + ".", Pending: true}, nil
		}
		return check.Observation{Values: v, Said: file + " in " + r.repo + " has no completed run."}, nil
	}
	fetch := r.fetch
	if fetch == nil {
		// GUARDED: the archive's address is GitHub's to name (ADR-0072).
		fetch = httpx.Guarded(runLogsTimeout)
		defer fetch.CloseIdleConnections()
	}
	id := strconv.FormatInt(run.ID, 10)
	archive, err := r.as.runLogs(ctx, r.repo, run.ID, fetch)
	if err != nil {
		return check.Observation{}, fmt.Errorf("github: read the logs of run %s in %s: %w", id, r.repo, err)
	}
	found, err := logsContain(archive, r.target["text"], maxRunLogText)
	if err != nil {
		return check.Observation{}, fmt.Errorf("github: search the logs of run %s in %s: %w", id, r.repo, err)
	}
	v.set("found", strconv.FormatBool(found))
	v.set("run_id", id)
	if found {
		return check.Observation{Values: v, Said: "The logs of run " + id + ", the latest completed run of " +
			file + " in " + r.repo + ", contain the text."}, nil
	}
	// A MISS IS SETTLED ONLY WHEN NO NEWER RUN IS STILL GOING, which may yet
	// write the text.
	running, err := r.newerRunning(ctx, file, run.ID)
	if err != nil {
		return check.Observation{}, err
	}
	if running {
		return check.Observation{Values: v, Pending: true,
			Said: unfinished + "; the logs of run " + id + " before it do not contain the text."}, nil
	}
	return check.Observation{Values: v, Said: "The logs of run " + id + ", the latest completed run of " +
		file + " in " + r.repo + ", do not contain the text."}, nil
}

// newerRunning reports whether file's newest run, on any branch, is one other
// than the completed run read (0 for none) and has not finished.
func (r probeRun) newerRunning(ctx context.Context, file string, read int64) (bool, error) {
	newest, ok, err := r.as.latestRun(ctx, r.repo, file, "", false)
	if err != nil {
		return false, fmt.Errorf("github: read the runs of %s in %s: %w", file, r.repo, err)
	}
	return ok && newest.ID != read && newest.Status != runCompleted, nil
}

func (r probeRun) checks(ctx context.Context) (check.Observation, error) {
	ref := r.target["ref"]
	runs, err := checkRuns(ctx, r.as, r.owner, r.name, ref, r.untrusted)
	if err != nil {
		return check.Observation{}, fmt.Errorf("github: read the check runs on %s in %s: %w", ref, r.repo, err)
	}
	failed, pending := 0, 0
	for _, run := range runs {
		switch run.result() {
		case codehost.Failed:
			failed++
		case codehost.Pending:
			pending++
		}
	}
	v := values{}
	v.set("total", strconv.Itoa(len(runs)))
	where := " on " + ref + " in " + r.repo
	var said string
	switch {
	case len(runs) == 0:
		said = "No check run has reported" + where + "."
	case failed > 0:
		v.set("conclusion", "failure")
		said = fmt.Sprintf("The check runs%s failed: %d of %d did not pass.", where, failed, len(runs))
	case pending > 0:
		said = fmt.Sprintf("The check runs%s have not all finished: %d of %d are running.", where, pending,
			len(runs))
	default:
		v.set("conclusion", "success")
		said = fmt.Sprintf("The check runs%s passed: %d of %[2]d.", where, len(runs))
	}
	// A FAILED RUN SETTLES THE WHOLE: the combined conclusion is failure
	// whatever the rest come to.
	return check.Observation{Values: v, Said: said, Pending: failed == 0 && pending > 0}, nil
}

func (r probeRun) deployment(ctx context.Context) (check.Observation, error) {
	env := r.target["environment"]
	d, ok, err := r.as.latestDeployment(ctx, r.repo, env)
	if err != nil {
		return check.Observation{}, fmt.Errorf("github: read the deployments of %s to %s: %w", r.repo, env, err)
	}
	v := values{}
	if !ok {
		return check.Observation{Values: v, Said: r.repo + " has no deployment to " + env + "."}, nil
	}
	v.set("sha", d.SHA)
	status, reported, err := r.as.deploymentStatus(ctx, r.repo, d.ID)
	if err != nil {
		return check.Observation{}, fmt.Errorf("github: read the status of %s's deployment to %s: %w", r.repo,
			env, err)
	}
	where := "The latest deployment of " + r.repo + " to " + env
	if !reported {
		return check.Observation{Values: v, Said: where + " has no status yet.", Pending: true}, nil
	}
	v.set("state", status.State)
	v.set("updated_at", instant(status.UpdatedAt))
	result := deploymentResult(status.State)
	return check.Observation{Values: v, Said: where + " " + verb(status.State) + ".",
		Pending: result == atlas.ResultQueued || result == atlas.ResultRunning}, nil
}

// values are a run's observed fields: a value that is not typed is left out.
type values map[string]string

func (v values) set(field, value string) {
	if check.Typed(value) {
		v[field] = value
	}
}

// instant is a GitHub timestamp in RFC 3339, UTC; "" for one that is not.
func instant(s string) string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// verb says a state GitHub reported: how a run, a check or a deployment
// ended in the engine's words, another typed word as it stands, and never a
// word that is not typed.
func verb(state string) string {
	switch state {
	case "success":
		return "succeeded"
	case "failure":
		return "failed"
	case "error":
		return "errored"
	case "cancelled":
		return "was cancelled"
	case "timed_out":
		return "timed out"
	case "skipped":
		return "was skipped"
	case "neutral":
		return "ended neutral"
	case "stale":
		return "went stale"
	case "action_required":
		return "needs an action"
	case "startup_failure":
		return "failed to start"
	}
	if check.Typed(state) {
		return "is " + strings.ReplaceAll(state, "_", " ")
	}
	return "is in a state this engine does not show"
}
