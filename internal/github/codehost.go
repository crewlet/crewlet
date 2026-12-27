package github

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/codehost"
	"github.com/crewlet/crewlet/internal/events/types"
)

// CodeHost is the company's GitHub as the engine reads any code host. What names an agent
// is asked as that agent's own app, and no other stands in where it can't
// ([SeatLookup.ClientFor]). What names none is asked as the first agent's app that
// answers ([SeatLookup.read]).
type CodeHost struct {
	lookup *SeatLookup
	owners []string
}

var _ codehost.Service = (*CodeHost)(nil)

// NewCodeHost is the GitHub that lookup's apps are at, for a company whose code is under
// owners there.
func NewCodeHost(lookup *SeatLookup, owners []string) *CodeHost {
	return &CodeHost{lookup: lookup, owners: owners}
}

// asHost is GitHub as the company knows it.
var asHost = codehost.Host{Connection: Backend, Title: "GitHub", Noun: "pull request", Tells: true}

// Host is GitHub as the company knows it.
func (h *CodeHost) Host() codehost.Host { return asHost }

// Owners are whose repositories are the company's.
func (h *CodeHost) Owners() []string { return h.owners }

// Agent is the agent whose app login is.
func (h *CodeHost) Agent(login string) (string, bool) { return h.lookup.Opts.SeatOfLogin(login) }

// Repository is the one whose page address is.
func (h *CodeHost) Repository(address string) (codehost.Repository, bool) {
	owner, repo, ok := ParseRepoURL(h.lookup.Opts.WebBase, address)
	if !ok {
		return codehost.Repository{}, false
	}
	return codehost.Repository{Host: asHost, Path: owner + "/" + repo}, true
}

// Change is the pull request that address is a page of.
func (h *CodeHost) Change(address string) (codehost.Change, bool) {
	owner, repo, number, ok := ParsePullURL(h.lookup.Opts.WebBase, address)
	if !ok {
		return codehost.Change{}, false
	}
	return h.ChangeOf(codehost.Repository{Host: asHost, Path: owner + "/" + repo}, number), true
}

// ChangeOf is pull request number of r.
func (h *CodeHost) ChangeOf(r codehost.Repository, number int) codehost.Change {
	owner, repo := parts(r)
	return codehost.Change{Repository: r, Number: number, Name: r.Path + "#" + strconv.Itoa(number),
		Address: pullPage(h.lookup.Opts.WebBase, owner, repo, number)}
}

// parts are r's owner and its name.
func parts(r codehost.Repository) (owner, repo string) {
	owner, repo, _ = strings.Cut(r.Path, "/")
	return owner, repo
}

// Settled is the pull request a delivery says was merged or closed.
func (h *CodeHost) Settled(w types.RawWebhook) (codehost.Settled, bool) {
	page, merged, at, ok := SettledPull(w)
	if !ok {
		return codehost.Settled{}, false
	}
	state := codehost.Closed
	if merged {
		state = codehost.Merged
	}
	return codehost.Settled{Address: page, State: state, At: at}, true
}

// Repositories are those that an agent's app covers, each once.
func (h *CodeHost) Repositories(ctx context.Context) ([]codehost.Listed, error) {
	repos, err := h.lookup.Repositories(ctx)
	if err != nil {
		return nil, said(err)
	}
	out := make([]codehost.Listed, 0, len(repos))
	for _, r := range repos {
		out = append(out, codehost.Listed{Path: r.FullName, Branch: r.DefaultBranch, Archived: r.Archived})
	}
	return out, nil
}

// Branches are r's, and whether GitHub holds more of them.
func (h *CodeHost) Branches(ctx context.Context, r codehost.Repository) ([]string, bool, error) {
	owner, repo := parts(r)
	names, more, err := h.lookup.Branches(ctx, owner, repo)
	return names, more, said(err)
}

// CheckNames are the checks reported on branch's newest commit that a rule can require.
func (h *CodeHost) CheckNames(ctx context.Context, r codehost.Repository, branch string) ([]string, error) {
	owner, repo := parts(r)
	names, err := h.lookup.CheckNames(ctx, owner, repo, branch)
	if forbidden(err) {
		return nil, &codehost.Forbidden{Remedy: "Give one Checks (Read-only)", Err: err}
	}
	return names, said(err)
}

// client is one that acts as agent, by its handle.
func (h *CodeHost) client(ctx context.Context, agent string) (*Client, error) {
	return h.lookup.ClientFor(ctx, agent)
}

// Read is change as agent's app reads it, or where agent is empty as the first that can.
func (h *CodeHost) Read(ctx context.Context, agent string, change codehost.Change, want codehost.Want) (
	codehost.Facts, error) {

	owner, repo := parts(change.Repository)
	var out codehost.Facts
	read := func(c *Client) (err error) {
		out, err = c.Change(ctx, owner, repo, change.Number, want)
		return err
	}
	if agent == "" {
		err := h.lookup.read(ctx, read)
		return out, said(err)
	}
	c, err := h.client(ctx, agent)
	if err == nil {
		err = read(c)
	}
	return out, said(err)
}

// Checks are what branch requires, and what was reported on commit. NOTHING TO JUDGE
// COSTS NO READ of the reports: declared says that the company's rule requires a check
// there itself.
func (h *CodeHost) Checks(ctx context.Context, agent string, r codehost.Repository, branch, commit string,
	declared bool) (codehost.Checks, error) {

	c, err := h.client(ctx, agent)
	if err != nil {
		return codehost.Checks{}, said(err)
	}
	owner, repo := parts(r)
	var out codehost.Checks
	if out.Required, err = c.RequiredChecks(ctx, owner, repo, branch); err != nil {
		return codehost.Checks{}, said(err)
	}
	if len(out.Required) == 0 && !declared {
		return out, nil
	}
	out.Reports, out.Unread, err = c.Reports(ctx, owner, repo, commit, out.Required, h.reporters())
	if err != nil {
		return codehost.Checks{}, said(err)
	}
	return out, nil
}

// reporters are the company's own agents' apps, whose report of a check counts for
// nothing: an agent whose app may write checks would otherwise report its own change as
// passing.
func (h *CodeHost) reporters() Reporters {
	var out Reporters
	for _, seat := range h.lookup.Opts.Seats {
		if seat.AppID != 0 {
			out.AppIDs = append(out.AppIDs, seat.AppID)
		}
		if login := BotLogin(seat.Slug); login != "" {
			out.Logins = append(out.Logins, login)
		}
	}
	return out
}

// Contains reports whether commit holds ancestor, both whole commit ids.
func (h *CodeHost) Contains(ctx context.Context, agent string, r codehost.Repository, commit, ancestor string) (
	bool, error) {

	c, err := h.client(ctx, agent)
	if err != nil {
		return false, said(err)
	}
	owner, repo := parts(r)
	held, err := c.Contains(ctx, owner, repo, commit, ancestor)
	return held, said(err)
}

// OnBranch reports whether branch holds commit now: its tip does.
func (h *CodeHost) OnBranch(ctx context.Context, agent string, r codehost.Repository, branch, commit string) (
	bool, error) {

	c, err := h.client(ctx, agent)
	if err != nil {
		return false, said(err)
	}
	owner, repo := parts(r)
	tip, err := c.BranchTip(ctx, owner, repo, branch)
	if err != nil {
		return false, said(err)
	}
	held, err := c.Contains(ctx, owner, repo, tip, commit)
	return held, said(err)
}

// Merge merges change at exactly head as agent's app, and answers the commit its base
// moved to.
func (h *CodeHost) Merge(ctx context.Context, agent string, change codehost.Change, head, method string) (
	string, error) {

	c, err := h.client(ctx, agent)
	if err != nil {
		return "", said(err)
	}
	owner, repo := parts(change.Repository)
	res, err := c.MergePull(ctx, owner, repo, change.Number, head, MergeMethod(method))
	switch {
	case errors.Is(err, ErrHeadMoved):
		return "", errors.Join(codehost.ErrMoved, err)
	case errors.Is(err, ErrNotMergeable), errors.Is(err, ErrMergeInvalid):
		return "", errors.Join(codehost.ErrHeld, err)
	case errors.Is(err, ErrMergeForbidden):
		return "", &codehost.Forbidden{Err: err,
			Remedy: "Give your app Contents write, and let the rules of the branch have it merge"}
	case err != nil:
		return "", said(err)
	}
	return strings.ToLower(res.SHA), nil
}

// said is err with what the engine does something about: a host that asks to wait, and a
// repository no agent's app reaches.
func said(err error) error {
	api, answered := errors.AsType[*APIError](err)
	switch {
	case answered && api.RateLimited:
		return errors.Join(codehost.ErrWait, err)
	case errors.Is(err, ErrNoSeatCanRead):
		return errors.Join(codehost.ErrUnreached, err)
	}
	return err
}
