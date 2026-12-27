package config

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/envref"
)

// CodeOwners is the owners a code host's configuration names: each of owners
// and the owner of each `owner/repository` path, expanded, lower-cased and
// sorted. A segment no code host allows as an owner is dropped.
func CodeOwners(owners, paths []string, expand func(string) string) []string {
	var out []string
	keep := func(owner string) {
		owner = strings.ToLower(owner)
		if ownerName().MatchString(owner) && !slices.Contains(out, owner) {
			out = append(out, owner)
		}
	}
	for _, owner := range owners {
		keep(expand(owner))
	}
	for _, path := range paths {
		if owner, _, ok := strings.Cut(expand(path), "/"); ok {
			keep(owner)
		}
	}
	slices.Sort(out)
	return out
}

// HasCodeHost reports whether the company runs a code host whose changes the engine
// reads (internal/codehost): GitHub, or a connection to a module that does that job.
func (c *Company) HasCodeHost() bool {
	if c.Integrations.GitHub != nil && c.Integrations.GitHub.Enabled {
		return true
	}
	return slices.ContainsFunc(c.Connections(), func(name string) bool {
		d, read := c.Connected(name)
		return read && d.Jobs.CodeHost != nil
	})
}

// writtenOwners are the owners whose code is the company's at its code hosts, and whether
// all of them are known here: one behind a ${VAR}, or that a module's program finds, is
// known only where it is read, and so is whether a module nobody has read hosts code.
func (c *Company) writtenOwners() ([]string, bool) {
	written := func(v string) string { return v }
	var out []string
	if gh := c.Integrations.GitHub; gh != nil && gh.Enabled {
		if !c.namesGitHubOwners() {
			return nil, false
		}
		out = c.GitHubOwners(written)
	}
	for _, name := range c.Connections() {
		d, read := c.Connected(name)
		switch {
		case !read:
			return nil, false
		case d.Jobs.CodeHost == nil:
			continue
		}
		all, answers := true, c.Integrations.Connections[name].Settings
		out = append(out, d.Jobs.CodeHost.Owners(func(place string) (any, bool, error) {
			v, ok, err := d.Value(place, func(place string) (any, bool, error) {
				v, ok := answers[strings.TrimPrefix(place, "company.")]
				return v, ok, nil
			})
			all = all && ok && err == nil && !envref.Has(fmt.Sprint(v))
			return v, ok, err
		})...)
		if !all {
			return nil, false
		}
	}
	slices.Sort(out)
	return slices.Compact(out), true
}

// GitHubOwners is the owners the company's GitHub configuration names: its
// organization and the owner of every repository a seat works in. The one
// reading of which code on GitHub is the company's.
func (c *Company) GitHubOwners(expand func(string) string) []string {
	gh := c.Integrations.GitHub
	if gh == nil {
		return nil
	}
	var orgs, repos []string
	if p := gh.Provisioning; p != nil {
		orgs, repos = []string{p.Org}, p.Repos
	}
	for role := range c.EachRole() {
		if rg := role.Integrations.GitHub; rg != nil {
			repos = append(repos, rg.Repos...)
		}
	}
	return CodeOwners(orgs, repos, expand)
}

// ownerName is a GitHub organization's or a GitLab group's path: letters,
// digits, `.`, `_` and `-`, starting with a letter or a digit. Compiled at
// first use, since Gitlet's push hook is this binary and pays every init.
var ownerName = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,99}$`)
})
