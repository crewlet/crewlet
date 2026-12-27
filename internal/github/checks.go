package github

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/codehost"
)

// What a branch requires to pass before a merge, and what was reported on one
// commit, read as GitHub judges it. How a check stands is the engine's rule
// ([codehost.Checks.Judge]).
//
// GitHub enforces the union of a branch's classic protection and every active
// ruleset targeting it, so [Client.RequiredChecks] reads both: either alone
// answers "none" for a branch the other protects. A requirement passes only
// when every source reporting it passed (the newest check run of each app,
// and the commit status); one bound to an App counts only that app's report.
// AN AGENT NEVER REPORTS ITS OWN CHANGE AS PASSING: its app may post any check
// or status on its own head, so a report from a company agent's app
// ([Reporters]) is left out.

// The reports a credential may not read, by the permission GitHub names: Checks as
// the Agents tab offers it, and Commit statuses, which no agent's app is
// offered, so a status a private repository's CI reports reads unread. A status
// names no app the API reports, so it can't meet a check bound to one.
var (
	unreadChecks   = codehost.Unread{Needs: catalogueName(PermissionChecks)}
	unreadStatuses = codehost.Unread{Needs: "Commit statuses", Unnamed: true}
)

// Reporters are the sources whose report of a check counts for nothing: the
// company's own agents' apps, by app id for a check run and by bot login for
// a commit status.
type Reporters struct {
	AppIDs []int64
	Logins []string
}

// app reports whether a check run by app id is one of r's.
func (r Reporters) app(id int64) bool { return id != 0 && slices.Contains(r.AppIDs, id) }

// login reports whether a status its creator login posted is one of r's.
func (r Reporters) login(login string) bool {
	login = NormalizeLogin(login)
	return login != "" && slices.ContainsFunc(r.Logins, func(l string) bool { return NormalizeLogin(l) == login })
}

// catalogueName is one catalogue permission's GitHub name.
func catalogueName(key string) string {
	perm, _ := LookupPermission(key)
	return perm.Name
}

// factPageSize is GitHub's per_page maximum for every list a merge decision
// reads.
const factPageSize = 100

// factPageLimit bounds those lists, in pages.
//
// A thousand rows, and past it the read is REFUSED rather than cut: a partial
// list of reviews could miss a later change request, and a partial list of
// check runs a failure, so a short answer would be a wrong one. GitHub's own
// check-run listing stops at the thousand most recent check suites, and a
// pull request with a thousand reviews is not one a delegate should decide
// on.
const factPageLimit = 10

// ErrListTooLong reports a list a merge decision reads that runs past
// [factPageLimit] pages.
var ErrListTooLong = errors.New(
	"github: GitHub lists more here than this engine reads, and part of the list " +
		"is not an answer about all of it")

// getter reads one GitHub path: a [Client] with its credential, or an
// installation under a token minted for the read ([installationReader]).
type getter interface {
	get(ctx context.Context, path string, params url.Values, out any) error
}

// walk reads a paginated list until a page comes back short, as
// [Client.listWebhooks] does, decoding each page as P and taking its rows.
//
// A list still going after [factPageLimit] pages is refused with
// [ErrListTooLong]. One more page is read to tell a list of exactly that many
// full pages from a longer one, for the reason [hookWalkCeiling] compares
// with >: refusing the first would say "more than" of a list that is not.
func walk[P, R any](
	ctx context.Context, c getter, path string, params url.Values, rows func(P) []R,
) ([]R, error) {
	out := []R{}
	for page := 1; ; page++ {
		query := maps.Clone(params)
		if query == nil {
			query = url.Values{}
		}
		query.Set("per_page", strconv.Itoa(factPageSize))
		query.Set("page", strconv.Itoa(page))
		var got P
		if err := c.get(ctx, path, query, &got); err != nil {
			return nil, err
		}
		batch := rows(got)
		if page > factPageLimit {
			if len(batch) == 0 {
				return out, nil
			}
			return nil, fmt.Errorf("%w: %s lists more than %d", ErrListTooLong, path,
				factPageLimit*factPageSize)
		}
		out = append(out, batch...)
		if len(batch) < factPageSize {
			return out, nil
		}
	}
}

// repoPath is a repository's REST path.
func repoPath(owner, repo string) string {
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
}

// branchWire is what a branch read decodes: its classic protection's
// required checks, which GitHub shows to any reader of the repository.
type branchWire struct {
	Commit struct {
		SHA string `json:"sha"`
	} `json:"commit"`
	Protected  bool `json:"protected"`
	Protection *struct {
		RequiredStatusChecks *struct {
			EnforcementLevel string   `json:"enforcement_level"`
			Contexts         []string `json:"contexts"`
			Checks           []struct {
				Context string `json:"context"`
				AppID   *int64 `json:"app_id"`
			} `json:"checks"`
		} `json:"required_status_checks"`
	} `json:"protection"`
}

// ruleWire is one active rule on a branch. Parameters are decoded per type.
type ruleWire struct {
	Type       string          `json:"type"`
	Parameters json.RawMessage `json:"parameters"`
}

// BranchTip is the commit branch points at now, a full SHA.
func (c *Client) BranchTip(ctx context.Context, owner, repo, branch string) (string, error) {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return "", errors.New("github: no branch to read the tip of")
	}
	var b branchWire
	if err := c.get(ctx, repoPath(owner, repo)+"/branches/"+url.PathEscape(branch), nil, &b); err != nil {
		return "", fmt.Errorf("github: read %s/%s's %s: %w", owner, repo, branch, err)
	}
	if !fullSHA(b.Commit.SHA) {
		return "", fmt.Errorf("github: %s/%s's %s answered no commit", owner, repo, branch)
	}
	return strings.ToLower(b.Commit.SHA), nil
}

// RequiredChecks is every status check branch requires before a merge: the
// union of its classic protection and the active rulesets targeting it,
// sorted. Empty, with no error, is a branch that requires none.
func (c *Client) RequiredChecks(ctx context.Context, owner, repo, branch string) ([]codehost.Required, error) {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return nil, errors.New("github: no branch to read the required checks of")
	}
	base := repoPath(owner, repo)
	var b branchWire
	switch err := c.get(ctx, base+"/branches/"+url.PathEscape(branch), nil, &b); {
	case planLacks(err):
		// NO PROTECTION ON THIS PLAN, so none to enforce: b stays unprotected.
	case err != nil:
		return nil, fmt.Errorf("github: read the protection of %s/%s's %s: %w", owner, repo, branch, err)
	}
	var out []codehost.Required
	if b.Protected {
		if b.Protection == nil {
			// NOT "NONE". GitHub shows a protected branch's protection to
			// every reader, so a protected branch without one is a shape
			// nothing documents, and reading it as unprotected would pass
			// every check it requires.
			return nil, fmt.Errorf("github: %s/%s's %s is protected and GitHub did not say "+
				"what its protection requires", owner, repo, branch)
		}
		// "off" IS GITHUB SAYING THE CHECKS ARE NOT ENFORCED, which is the
		// shape of a protected branch that requires reviews alone.
		if req := b.Protection.RequiredStatusChecks; req != nil && req.EnforcementLevel != "off" {
			bound := map[string]bool{}
			for _, check := range req.Checks {
				out = append(out, codehost.Required{Name: check.Context, By: reporter(check.AppID)})
				bound[check.Context] = true
			}
			// contexts is the older spelling of the same list; a name it
			// has that checks does not is required from any source.
			for _, name := range req.Contexts {
				if !bound[name] {
					out = append(out, codehost.Required{Name: name})
				}
			}
		}
	}

	rules, err := walk(ctx, c, base+"/rules/branches/"+url.PathEscape(branch), nil,
		func(rows []ruleWire) []ruleWire { return rows })
	switch {
	case notFound(err):
		// NO RULES ENDPOINT, so no rulesets. GitHub answers a repository
		// without rulesets with an empty list, and the branch read above
		// proved this credential sees the repository, so a 404 here is not
		// GitHub hiding it: it is a GitHub Enterprise Server from before
		// rulesets, which has none to enforce.
	case planLacks(err):
		// NO RULESETS ON THIS PLAN for a private repository, so none to
		// enforce. Any other 403 is the credential's, and fails the read.
	case err != nil:
		return nil, fmt.Errorf("github: read the rules on %s/%s's %s: %w", owner, repo, branch, err)
	}
	for _, rule := range rules {
		if rule.Type != "required_status_checks" {
			continue
		}
		var params struct {
			RequiredStatusChecks []struct {
				Context       string `json:"context"`
				IntegrationID *int64 `json:"integration_id"`
			} `json:"required_status_checks"`
		}
		if decodeErr := json.Unmarshal(rule.Parameters, &params); decodeErr != nil {
			return nil, fmt.Errorf("github: decode a required-checks rule on %s/%s's %s: %w",
				owner, repo, branch, decodeErr)
		}
		for _, check := range params.RequiredStatusChecks {
			out = append(out, codehost.Required{Name: check.Context, By: reporter(check.IntegrationID)})
		}
	}
	return unionChecks(out), nil
}

// reporter is the app a requirement is bound to, as a report names it: null is
// any source, and so is -1, which is how protection is told to accept any app
// explicitly.
func reporter(id *int64) string {
	if id == nil {
		return ""
	}
	return appName(*id)
}

// appName is an app as a report names who made it, and empty for none.
func appName(id int64) string {
	if id <= 0 {
		return ""
	}
	return strconv.FormatInt(id, 10)
}

// unionChecks drops blank and repeated requirements and sorts the rest.
//
// One context bound to an app and also required from any source stays TWO
// requirements, because GitHub enforces each rule that names it. A context is
// kept exactly as GitHub spells it, since a report matches it exactly.
func unionChecks(in []codehost.Required) []codehost.Required {
	out := slices.DeleteFunc(in, func(r codehost.Required) bool { return strings.TrimSpace(r.Name) == "" })
	slices.SortFunc(out, func(a, b codehost.Required) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.By, b.By))
	})
	return slices.Compact(out)
}

// checkRunsWire is one page of a commit's check runs.
type checkRunsWire struct {
	CheckRuns []checkRunWire `json:"check_runs"`
}

// checkRunWire is one check run on a commit.
type checkRunWire struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	HeadSHA    string `json:"head_sha"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	App        *struct {
		ID int64 `json:"id"`
	} `json:"app"`
}

func (r checkRunWire) appID() int64 {
	if r.App == nil {
		return 0
	}
	return r.App.ID
}

// result is a check run as a report: neutral and skipped decide nothing.
func (r checkRunWire) result() codehost.Result {
	if r.Status != "completed" {
		return codehost.Pending
	}
	switch r.Conclusion {
	case "success":
		return codehost.Passed
	case "neutral", "skipped":
		return codehost.Skipped
	}
	return codehost.Failed
}

// statusWire is one commit status, as the list of a commit's statuses gives
// it, newest first, with who posted it.
type statusWire struct {
	Context string `json:"context"`
	State   string `json:"state"`
	Creator *struct {
		Login string `json:"login"`
	} `json:"creator"`
}

// statusResult is a commit status as a report: error and failure fail, pending
// waits, success passes.
func statusResult(state string) codehost.Result {
	switch state {
	case "success":
		return codehost.Passed
	case "pending":
		return codehost.Pending
	}
	return codehost.Failed
}

// Reports are the check runs reported on the commit sha, and its commit statuses
// where one can meet a check of required, none that untrusted made. What the
// credential may not read of them is said rather than left out. sha is a full
// commit id, never a branch: a fact about a ref is about whatever it points at
// by the time anyone acts on it.
//
// STATUSES ONLY WHERE ONE CAN COUNT. A status names no app the API reports, so a
// check bound to one is never met by it, nor is one the company declares itself.
// That is stricter than GitHub where the bound app itself posts a status rather
// than a check run: the check reads missing, which keeps a decision from standing
// on an unproven source.
func (c *Client) Reports(ctx context.Context, owner, repo, sha string, required []codehost.Required,
	untrusted Reporters) ([]codehost.Report, []codehost.Unread, error) {

	if !fullSHA(sha) {
		return nil, nil, fmt.Errorf("github: %q is not a full commit id, so there is no one "+
			"commit to read the checks of", sha)
	}
	var reports []codehost.Report
	var unread []codehost.Unread
	runs, err := checkRuns(ctx, c, owner, repo, sha, untrusted)
	switch {
	case forbidden(err):
		unread = append(unread, unreadChecks)
	case err != nil:
		return nil, nil, fmt.Errorf("github: read the check runs on %s/%s@%s: %w", owner, repo, sha, err)
	}
	for _, run := range newestPerApp(runs) {
		reports = append(reports, codehost.Report{Name: run.Name, By: appName(run.appID()), Result: run.result()})
	}
	if !slices.ContainsFunc(required, func(r codehost.Required) bool { return r.By == "" }) {
		return reports, unread, nil
	}
	rows, err := walk(ctx, c, repoPath(owner, repo)+"/commits/"+url.PathEscape(sha)+"/statuses", nil,
		func(page []statusWire) []statusWire { return page })
	switch {
	case forbidden(err):
		unread = append(unread, unreadStatuses)
	case err != nil:
		return nil, nil, fmt.Errorf("github: read the commit statuses on %s/%s@%s: %w", owner, repo, sha, err)
	}
	// THE NEWEST OF EACH CONTEXT a trusted source posted, the list being newest first.
	seen := map[string]bool{}
	for _, row := range rows {
		if seen[row.Context] || row.Creator != nil && untrusted.login(row.Creator.Login) {
			continue
		}
		seen[row.Context] = true
		reports = append(reports, codehost.Report{Name: row.Context, Result: statusResult(row.State)})
	}
	return reports, unread, nil
}

// checkRuns is the newest run of each check on ref (a commit id, a branch or a
// tag), leaving out every run untrusted reported and, where ref is a full
// commit id, every run of another commit.
func checkRuns(ctx context.Context, c getter, owner, repo, ref string, untrusted Reporters) ([]checkRunWire, error) {
	runs, err := walk(ctx, c, repoPath(owner, repo)+"/commits/"+refPath(ref)+"/check-runs",
		url.Values{"filter": {"latest"}}, func(page checkRunsWire) []checkRunWire { return page.CheckRuns })
	if err != nil {
		return nil, err
	}
	// A RUN OF ANOTHER COMMIT says nothing of this one, whatever list it came in.
	sha := fullSHA(ref)
	return slices.DeleteFunc(runs, func(r checkRunWire) bool {
		return untrusted.app(r.appID()) || (sha && !strings.EqualFold(r.HeadSHA, ref))
	}), nil
}

// newestPerApp is the newest run of each app on each check.
func newestPerApp(runs []checkRunWire) []checkRunWire {
	type source struct {
		name string
		app  int64
	}
	newest := map[source]checkRunWire{}
	for _, run := range runs {
		// THE NEWEST PER APP, by id, which GitHub allocates in order: a
		// re-run supersedes the run it repeats, and another app's run is
		// another source rather than a newer answer.
		of := source{run.Name, run.appID()}
		if held, ok := newest[of]; !ok || run.ID > held.ID {
			newest[of] = run
		}
	}
	return slices.Collect(maps.Values(newest))
}

// forbidden reports GitHub refusing this credential, as opposed to its rate
// limit ([APIError.Forbidden]).
func forbidden(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Forbidden()
}

// planLacks reports GitHub refusing a feature the repository's plan does not
// include ([APIError.PlanLacks]). A private repository on a plan without
// protection or rulesets is refused with a 403 naming the plan: GitHub
// enforces no check there, so [Client.RequiredChecks] reads none from that
// source, and any other refusal still fails the read.
func planLacks(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.PlanLacks()
}

// fullSHA reports a full commit id: forty hex digits, the only length GitHub
// names a commit with.
func fullSHA(sha string) bool {
	if len(sha) != 40 {
		return false
	}
	for _, r := range sha {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return false
		}
	}
	return true
}
