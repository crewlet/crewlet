package httpx

import (
	"net/netip"
	"strings"
)

// PrivateHost reports whether host names a machine no public network routes
// to: an address [Public] does not route, or a name that resolves nowhere
// public: a one-label name (a container's or pod's service name), localhost, and
// the suffixes set aside for private use: `.localhost` (RFC 6761), `.local` (RFC
// 6762, Kubernetes `svc.cluster.local`), `.home.arpa` (RFC 8375) and `.internal`
// (ICANN). It is the engine's one reading of an address beside the dial.
//
// BY WHAT THE ADDRESS SAYS, not what it resolves to: a public name resolving to
// a private address today can resolve to anything tomorrow.
func PrivateHost(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return !Public(ip)
	}
	name := strings.TrimSuffix(strings.ToLower(host), ".")
	if name == "" {
		return false
	}
	if name == "localhost" || !strings.Contains(name, ".") {
		return true
	}
	for _, suffix := range []string{".localhost", ".local", ".home.arpa", ".internal"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}
