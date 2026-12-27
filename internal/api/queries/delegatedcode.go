package queries

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/codehost"
	"github.com/crewlet/crewlet/internal/gitref"
)

// The rule form's reads of the company's code hosts (ADR-0125): repositories, branches
// and check names. What could not be read is said in `unread`, never as an empty list.
//
// AN ADMINISTRATOR'S, as the company document a rule is written into is.

// DelegatedCode is the company's code hosts as the rule's form reads them, which the
// engine's satisfy ([codehost.Hosts]).
type DelegatedCode interface {
	// Connected are the company's code hosts.
	Connected() []codehost.Host

	// Repositories are the company's at each host, and none where it has no host.
	Repositories(ctx context.Context) []codehost.Listing

	// RepositoryAt is the repository that a path names: [codehost.ErrNone] where the
	// company has no host, and [codehost.ErrOutside] where no owner of its covers it.
	RepositoryAt(path string) (codehost.Repository, error)

	Branches(ctx context.Context, r codehost.Repository) ([]string, bool, error)
	CheckNames(ctx context.Context, r codehost.Repository, branch string) ([]string, error)
}

// DelegatedRepositoriesAnswer is `delegated_repositories`: the company's
// repositories that an agent's account covers.
type DelegatedRepositoriesAnswer struct {
	// Connected is false for a company without a code host.
	Connected bool                  `json:"connected"`
	Repos     []DelegatedRepository `json:"repos"`
	Unread    string                `json:"unread,omitempty"`
}

// DelegatedRepository is one repository, by its path, such as acme/api.
type DelegatedRepository struct {
	Repo          string `json:"repo"`
	DefaultBranch string `json:"default_branch"`
	Archived      bool   `json:"archived"`
}

// DelegatedBranchesAnswer is `delegated_branches`: one repository's branches.
type DelegatedBranchesAnswer struct {
	Repo     string   `json:"repo"`
	Branches []string `json:"branches"`
	// More is a host that has more branches than were read.
	More   bool   `json:"more"`
	Unread string `json:"unread,omitempty"`
}

// DelegatedChecksAnswer is `delegated_checks`: the check names on a branch's
// newest commit that a rule can require.
type DelegatedChecksAnswer struct {
	Repo   string   `json:"repo"`
	Branch string   `json:"branch"`
	Checks []string `json:"checks"`
	Unread string   `json:"unread,omitempty"`
}

// delegatedRepositories answers `delegated_repositories`.
func (s Sources) delegatedRepositories(ctx context.Context, _ Params) (any, error) {
	listings := s.DelegatedCode.Repositories(ctx)
	out := DelegatedRepositoriesAnswer{Connected: len(listings) > 0, Repos: []DelegatedRepository{}}
	var unread []string
	for _, l := range listings {
		if l.Err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			unread = append(unread, codeUnread(l.Err, l.Host.Title, "the company's repositories"))
		}
		for _, r := range l.Repositories {
			out.Repos = append(out.Repos, DelegatedRepository{Repo: r.Path, DefaultBranch: r.Branch,
				Archived: r.Archived})
		}
	}
	out.Unread = strings.Join(unread, " ")
	return out, nil
}

// delegatedBranches answers `delegated_branches`, `repo=` naming owner/name.
func (s Sources) delegatedBranches(ctx context.Context, p Params) (any, error) {
	repo, err := ruleRepo(p)
	if err != nil {
		return nil, err
	}
	out := DelegatedBranchesAnswer{Repo: repo, Branches: []string{}}
	at, err := s.DelegatedCode.RepositoryAt(repo)
	var branches []string
	if err == nil {
		branches, out.More, err = s.DelegatedCode.Branches(ctx, at)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		out.Unread = codeUnread(err, at.Host.Title, repo+"'s branches")
		return out, nil
	}
	out.Branches = append(out.Branches, branches...)
	return out, nil
}

// delegatedChecks answers `delegated_checks`, `repo=` naming owner/name and
// `branch=` one of its branches.
func (s Sources) delegatedChecks(ctx context.Context, p Params) (any, error) {
	repo, err := ruleRepo(p)
	if err != nil {
		return nil, err
	}
	branch := strings.TrimSpace(p.String("branch"))
	if !gitref.ValidBranch(branch) {
		return nil, fmt.Errorf("%w: branch is a branch name such as main, and %q isn't", ErrBadParams, branch)
	}
	out := DelegatedChecksAnswer{Repo: repo, Branch: branch, Checks: []string{}}
	at, err := s.DelegatedCode.RepositoryAt(repo)
	var checks []string
	if err == nil {
		checks, err = s.DelegatedCode.CheckNames(ctx, at, branch)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		out.Unread = codeUnread(err, at.Host.Title, "the checks on "+repo+"'s "+branch)
		return out, nil
	}
	out.Checks = append(out.Checks, checks...)
	return out, nil
}

// ruleRepo is `repo=`, a repository as owner/name, or with groups between the two.
func ruleRepo(p Params) (string, error) {
	raw := strings.TrimSpace(p.String("repo"))
	if parts := strings.Split(raw, "/"); len(parts) < 2 || slices.Contains(parts, "") {
		return "", fmt.Errorf("%w: repo is a repository as owner/name, such as acme/api, and %q isn't", ErrBadParams, raw)
	}
	return raw, nil
}

// codeUnread is why what could not be read at host, a person's sentence naming it.
func codeUnread(err error, host, what string) string {
	if no, ok := errors.AsType[*codehost.Forbidden](err); ok {
		says := "No agent may read " + what + " at " + host
		if no.Said != "" {
			says += ": " + no.Said
		}
		return says + ". " + cmp.Or(no.Remedy, "Give an agent's account access there") + ", or type the name."
	}
	switch {
	case errors.Is(err, codehost.ErrNone):
		return "The company has no code host connected, so " + what + " cannot be read. Type the name instead."
	case errors.Is(err, codehost.ErrOutside):
		return "Its owner is not one the company names at its code host, so " + what +
			" cannot be read and a rule's checks there are never read."
	case errors.Is(err, codehost.ErrUnreached):
		return "No agent could read " + what + " at " + host + ": give an agent's account access there, or type the name."
	}
	return host + " did not answer for " + what + " just now. Try again, or type the name."
}
