package outside

import (
	"net/url"
	"slices"
	"strings"
)

// Parse is the company's page that address, an engine-held link (a setup
// step's), opens: the deepest of v's pages built from values that address is
// at or under, false where it is under none. A `{param}` address still holds
// takes the company's one value, and a host held to a closed set (a Datadog
// site) stands for the company's own, so a step's link and a place match
// however each spells the page. The page answered is always a built one.
func (v Vendor) Parse(address string, values Values) (Link, bool) {
	u, err := url.Parse(v.filled(address, values))
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" {
		return Link{}, false
	}
	at := segments(u.Path)
	var (
		best  Link
		depth = -1
	)
	for _, page := range v.Built(values) {
		p, err := url.Parse(page.URL)
		if err != nil || !v.sameHost(u.Host, p.Host) || (u.RawQuery != "" && u.RawQuery != p.RawQuery) {
			continue
		}
		under := segments(p.Path)
		if len(under) > depth && len(under) <= len(at) && slices.Equal(under, at[:len(under)]) {
			best, depth = page, len(under)
		}
	}
	return best, depth >= 0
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
