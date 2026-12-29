package queries

import (
	"context"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/config"
)

// LinkHostKind names the third-party app a link host belongs to. A named
// string with a closed set, so the dashboard's mark for a host is chosen from
// values this file states rather than from whatever a row happens to say.
type LinkHostKind string

// LinkHostModule is an app that a module connects, whose row says how its
// addresses are read ([LinkHost.App]).
const LinkHostModule LinkHostKind = "module"

// LinkHostKinds is every kind this answer sends, the closed set the
// dashboard's `LinkHostKind` declares.
var LinkHostKinds = []LinkHostKind{LinkHostModule}

// Valid reports whether k is one of the kinds this answer sends.
func (k LinkHostKind) Valid() bool { return slices.Contains(LinkHostKinds, k) }

// LinkHost is one configured app's browser address and, for a code host, the
// owners whose repositories the company works in.
type LinkHost struct {
	Kind LinkHostKind `json:"kind"`
	URL  string       `json:"url"`
	// Owners are a code host's organizations or top-level groups, in small letters, sorted, each once. Absent on
	// every other kind. See [config.CodeOwners].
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
// `{number}` is an issue's or a change's and `{commit}` a commit's whole id. An item of an
// app that keeps work is `{key}` in both, one part of the path, and so are a page's
// `{space}` and `{id}` of one that keeps pages.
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
// NO CREDENTIAL IS IN THE ADDRESS: a module's own setting for one takes a scheme, a
// host and a path, and refuses a user, a query and a fragment (internal/module).
func (s Sources) linkHosts(ctx context.Context, _ Params) (any, error) {
	company, _ := s.Company()
	hosts := []LinkHost{}
	if company == nil {
		return map[string]any{"hosts": hosts}, nil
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
