package check

import (
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/config"
)

// PublicHosts are the hosts a public_url check may read: the company's own,
// never one a model named, since an engine fetch of any address would carry
// what the model read to whoever runs it.
type PublicHosts struct {
	// Zones are the company's DNS zones: a zone and every name under it.
	Zones []string
	// Exact are single hosts: the public addresses of atlas entries and
	// `public_hosts`.
	Exact []string
}

// HostsOf are c's configured public hosts (its Cloudflare zones and
// `public_hosts`) with what the caller read from the atlas: the zones the
// Cloudflare account answers, and the entries' public addresses.
func HostsOf(c *config.Company, zones, addresses []string) PublicHosts {
	h := PublicHosts{Zones: slices.Clone(zones), Exact: slices.Clone(addresses)}
	if c != nil {
		if cf := c.Integrations.Cloudflare; cf != nil && cf.Provisioning != nil {
			h.Zones = append(h.Zones, cf.Provisioning.Zones...)
		}
		h.Exact = append(h.Exact, c.PublicHosts...)
	}
	return h
}

// Holds reports whether host is one of h's: compared exactly, case folded,
// never by a suffix that is not a whole label.
func (h PublicHosts) Holds(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" || strings.ContainsAny(host, ":/@[]") {
		return false
	}
	fold := func(s string) string { return strings.ToLower(strings.TrimSuffix(s, ".")) }
	if slices.ContainsFunc(h.Exact, func(e string) bool { return fold(e) == host }) {
		return true
	}
	return slices.ContainsFunc(h.Zones, func(z string) bool {
		z = fold(z)
		return z != "" && (host == z || strings.HasSuffix(host, "."+z))
	})
}
