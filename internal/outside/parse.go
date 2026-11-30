package outside

import (
	"net/url"
	"slices"
	"strings"
)

// Parse is the company's page that address, an engine-held link (a setup
// step's), opens: a shortcut it is, else the page under the deepest root the
// company's values build that it extends by a path the tail grammar admits,
// else the deepest built page or root it is at or under; false where it is
// under none. A `{param}` address still holds takes the company's one value,
// a host held to a closed set (a Datadog site) stands for the company's own,
// and an address without a query matches a root's declared one. The page
// answered is always a built one.
func (v Vendor) Parse(address string, values Values) (Link, bool) {
	values = merged(v.Values(nil, nil), values)
	u, err := url.Parse(v.filled(address, values))
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" {
		return Link{}, false
	}
	at := segments(u.Path)
	pages, roots := v.Built(values), v.builtRoots(values)
	for _, page := range pages {
		if p, ok := v.at(u, page); ok && slices.Equal(segments(p.Path), at) && u.RawQuery == p.RawQuery {
			return page, true
		}
	}
	// A ROOT AND A PATH: the deepest root the address extends, its rest a path
	// the vendor admits there.
	best, depth := Link{}, -1
	for _, root := range roots {
		under, ok := v.prefix(u, at, root)
		if !ok || len(under) <= depth {
			continue
		}
		tail := strings.Join(at[len(under):], "/")
		if l, err := v.Resolve(Target{Root: root.Root, Which: root.Which, Path: tail}, values); err == nil {
			best, depth = l, len(under)
		}
	}
	if depth >= 0 {
		return best, true
	}
	// THE NEAREST PAGE: the deepest built page or root the address is under.
	for _, page := range append(pages, roots...) {
		if under, ok := v.prefix(u, at, page); ok && len(under) > depth {
			best, depth = page, len(under)
		}
	}
	return best, depth >= 0
}

// at is page's address where it is on u's host and its query, if u has one,
// is u's.
func (v Vendor) at(u *url.URL, page Link) (*url.URL, bool) {
	p, err := url.Parse(page.URL)
	if err != nil || !v.sameHost(u.Host, p.Host) || (u.RawQuery != "" && u.RawQuery != p.RawQuery) {
		return nil, false
	}
	return p, true
}

// prefix is page's path segments where at starts with them.
func (v Vendor) prefix(u *url.URL, at []string, page Link) ([]string, bool) {
	p, ok := v.at(u, page)
	if !ok {
		return nil, false
	}
	under := segments(p.Path)
	return under, len(under) <= len(at) && slices.Equal(under, at[:len(under)])
}

// builtRoots are v's roots the company's values build, one per value of a
// root's Which.
func (v Vendor) builtRoots(values Values) []Link {
	var out []Link
	for _, r := range v.Roots {
		picks := []string{""}
		if r.Which != "" {
			picks = values[r.Which]
		}
		for _, which := range picks {
			if l, err := v.Resolve(Target{Root: r.ID, Which: which}, values); err == nil {
				out = append(out, l)
			}
		}
	}
	return out
}

// filled is address with each `{param}` the company holds one valid value of
// filled in; any other stays, and matches no page.
func (v Vendor) filled(address string, values Values) string {
	return placeholder().ReplaceAllStringFunc(address, func(m string) string {
		param := m[1 : len(m)-1]
		have := values[param]
		if len(have) != 1 || v.Params[param].check(have[0]) != nil {
			return m
		}
		return have[0]
	})
}

// sameHost reports whether a and b are one host of v's, or two values of a
// parameter whose closed set of hosts names one site per value.
func (v Vendor) sameHost(a, b string) bool {
	if a == b {
		return true
	}
	for _, g := range v.Params {
		if slices.Contains(g.Hosts, a) && slices.Contains(g.Hosts, b) {
			return true
		}
	}
	return false
}

// segments are path's segments, none for the root.
func segments(path string) []string {
	if path = strings.Trim(path, "/"); path == "" {
		return nil
	}
	return strings.Split(path, "/")
}
