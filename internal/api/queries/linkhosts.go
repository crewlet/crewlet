package queries

import (
	"context"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/envref"
)

// LinkHostKind names the third-party app a link host belongs to. A named
// string with a closed set, so the dashboard's mark for a host is chosen from
// values this file states rather than from whatever a row happens to say.
type LinkHostKind string

// The apps a link host can belong to: the code hosts, and the tracker and
// wiki on an Atlassian site, whose addresses the dashboard knows how to read,
// and an app that a module connects, whose row says it ([LinkHost.App]).
const (
	LinkHostGitHub     LinkHostKind = "github"
	LinkHostGitLab     LinkHostKind = "gitlab"
	LinkHostJira       LinkHostKind = "jira"
	LinkHostConfluence LinkHostKind = "confluence"
	LinkHostModule     LinkHostKind = "module"
)

// LinkHostKinds is every kind this answer sends, the closed set the
// dashboard's `LinkHostKind` declares.
var LinkHostKinds = []LinkHostKind{
	LinkHostGitHub, LinkHostGitLab, LinkHostJira, LinkHostConfluence, LinkHostModule,
}

// Valid reports whether k is one of the kinds this answer sends.
func (k LinkHostKind) Valid() bool { return slices.Contains(LinkHostKinds, k) }

// LinkHost is one configured app's browser address and, for a code host, the
// owners whose repositories the company works in.
type LinkHost struct {
	Kind LinkHostKind `json:"kind"`
	URL  string       `json:"url"`
	// Owners are a code host's organizations (GitHub) or top-level groups
	// (GitLab, and any a module connects), in small letters, sorted, each once.
	// Absent on every other kind. See [config.CodeOwners].
	Owners []string `json:"owners,omitempty"`
	// App is a module's app, on that kind alone.
	App *LinkApp `json:"app,omitempty"`
}

// LinkApp is an app that a module connects, as links to it are drawn: its name
// and logo, and how its addresses are written, which no reader of links knows.
// The module's definition publishes all of it to whoever reads the store.
type LinkApp struct {
	Title string `json:"title"`
	// Logo is an SVG file, the module's author's: shown as an image, never put
	// into the page. Empty where the module's package could not be read.
	Logo  string     `json:"logo"`
	Forms []LinkForm `json:"forms"`
}

// LinkForm is one kind of page at an app. Address has a name in braces where
// it varies, each alone between two slashes, and Shown is how its people write
// one, of the same names: `{owner}` and `{name}` are one part of the path each,
// `{repository}` two or more, or both of those where Address has them;
// `{number}` is an issue's or a change's and `{commit}` a commit's whole id.
type LinkForm struct {
	Address string `json:"address"`
	Shown   string `json:"shown"`
}

// linkHosts answers where the company's own apps live in a browser: the base
// a person opens a pull request, a channel or an issue at, per configured app.
// The `integrations` answer is an administrator's; THIS IS THE LEAST A READER
// NEEDS, AND IT IS EVERYBODY'S: a kind and a base address per app, a code
// host's OWNERS and what a module publishes of its app ([LinkApp]), no
// repository, credential or health.
//
// THE ADDRESS IS REDUCED TO WHERE A BROWSER GOES: scheme, host, port and path
// prefix, with user information, query and fragment dropped and a scheme other
// than http or https refused, so a credential an operator wrote into an
// instance URL is never published. RESOLVED through the serving node's chain
// ([Sources.Env]): a `${VAR}` host is the host the engine links to.
func (s Sources) linkHosts(ctx context.Context, _ Params) (any, error) {
	company, _ := s.Company()
	hosts := []LinkHost{}
	if company == nil {
		return map[string]any{"hosts": hosts}, nil
	}
	lookup, expand := s.resolvers()
	add := func(kind LinkHostKind, raw string, owners []string) {
		if base := browserBase(raw); base != "" {
			hosts = append(hosts, LinkHost{Kind: kind, URL: base, Owners: owners})
		}
	}
	in := company.Integrations
	if web, owners, ok := githubHost(company, lookup, expand); ok {
		add(LinkHostGitHub, web, owners)
	}
	if in.GitLab != nil {
		var groups, projects []string
		if p := in.GitLab.Provisioning; p != nil {
			groups, projects = []string{p.Group}, p.Projects
		}
		add(LinkHostGitLab, expand(in.GitLab.URL), config.CodeOwners(groups, projects, expand))
	}
	// THE SHAREABLE BASE, never the REST one: a cloud id's API gateway is
	// not a place a browser goes, and a cloud id with no site URL has no
	// shareable base at all, so it adds no host.
	if in.Jira != nil {
		add(LinkHostJira, (&config.Jira{URL: expand(in.Jira.URL), SiteURL: expand(in.Jira.SiteURL)}).ShareableBaseURL(), nil)
	}
	if in.Confluence != nil {
		add(LinkHostConfluence, (&config.Confluence{URL: expand(in.Confluence.URL), SiteURL: expand(in.Confluence.SiteURL)}).ShareableBaseURL(), nil)
	}
	if s.ModuleLinks != nil {
		for _, h := range s.ModuleLinks(ctx) {
			h.Owners = topOwners(h.Owners)
			hosts = append(hosts, h)
		}
	}
	return map[string]any{"hosts": hosts}, nil
}

// topOwners is each owner by the first part of its path alone. A module's settings may
// name repositories among the groups the company works in, and no path says which it is.
func topOwners(owners []string) []string {
	tops := make([]string, 0, len(owners))
	for _, owner := range owners {
		top, _, _ := strings.Cut(owner, "/")
		tops = append(tops, top)
	}
	return config.CodeOwners(tops, nil, func(v string) string { return v })
}

// resolvers are the serving node's chain ([Sources.Env], the process's own
// environment where none is wired) and the expansion of a `${VAR}` field
// through it, as every caller that builds a link from the company's
// integration fields resolves them.
func (s Sources) resolvers() (func(string) (string, bool), func(string) string) {
	lookup := s.Env
	if lookup == nil {
		lookup = os.LookupEnv
	}
	return lookup, func(value string) string {
		out, _ := envref.Expand(value, lookup)
		return strings.TrimSpace(out)
	}
}

// githubHost is the GitHub configuration's web base and the owners it names
// (its organization, and the owner of every repository a seat works in), for the
// link hosts a reader links references by.
func githubHost(company *config.Company, lookup func(string) (string, bool),
	expand func(string) string) (string, []string, bool) {

	gh := company.Integrations.GitHub
	if gh == nil {
		return "", nil, false
	}
	_, web := gh.Bases(lookup)
	return web, company.GitHubOwners(expand), true
}

// browserBase is raw as the address a browser opens, or "" when it is not an
// http or https URL with a host: scheme, host (with its port) and path, the
// path's trailing slash trimmed, and nothing else of it.
func browserBase(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	clean := url.URL{Scheme: u.Scheme, Host: strings.ToLower(u.Host), Path: strings.TrimRight(u.Path, "/")}
	return clean.String()
}
