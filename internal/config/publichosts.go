package config

import (
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// MaxPublicHosts bounds `public_hosts`: a company's own sites outside its
// zones are a handful, and each is a host the engine may fetch.
const MaxPublicHosts = 64

// publicHostName is a DNS name of two or more labels, lower case.
var publicHostName = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)
})

// validatePublicHosts holds each `public_hosts` entry to a public DNS name: no
// scheme, port, path or address literal, and no name only a private network
// resolves, since a check fetches it from the engine.
func (c *Company) validatePublicHosts() error {
	var p problems
	if len(c.PublicHosts) > MaxPublicHosts {
		p.add(field("public_hosts"), ErrOutOfRange, "%d hosts; the most is %d", len(c.PublicHosts), MaxPublicHosts)
	}
	for i, host := range c.PublicHosts {
		at := idx(field("public_hosts"), i)
		_, isAddr := netip.ParseAddr(strings.Trim(host, "[]"))
		switch {
		case isAddr == nil:
			p.add(at, ErrShape, "%q is an address; name the host", host)
		case len(host) > 253 || !publicHostName().MatchString(host):
			p.add(at, ErrShape, "%q is not a lower-case host name such as www.acme.example (no scheme, "+
				"port or path)", host)
		case privateSuffix(host):
			p.add(at, ErrConflict, "%q is a name only a private network resolves; a check reads public "+
				"hosts only", host)
		case slices.Contains(c.PublicHosts[:i], host):
			p.add(at, ErrConflict, "%q is listed twice", host)
		}
	}
	return p.err()
}

// privateSuffix reports a name under a suffix only a private network
// resolves: localhost (RFC 6761), local (RFC 6762), home.arpa (RFC 8375) and
// internal.
func privateSuffix(host string) bool {
	for _, suffix := range []string{"localhost", "local", "internal", "home.arpa"} {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}
