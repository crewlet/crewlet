// Package httpx is the one HTTP transport every outbound client in this
// engine shares, and the one rule for which addresses a dial to a host
// somebody else named may reach.
//
// It exists because leaving http.Client.Transport nil is not "the default
// settings" — it is http.DefaultTransport, whose MaxIdleConnsPerHost is 2,
// process-wide, across every client that shares it. Six third-party app
// clients did exactly that, so a company with more than two concurrent turns
// against one endpoint paid a fresh TCP and TLS handshake on every call past
// the second.
// A self-hosted GitLab is precisely the HTTP/1.1 endpoint where that costs a
// full round trip rather than a stream on an existing connection.
//
// It is also the worked example of ADR-0008: a rule more than one package
// needs gets exactly one implementation, because written twice it drifts and
// nothing compares the copies.
//
// ONE transport, not one per client. A per-client clone would be strictly
// worse than sharing the default: each would keep its own pool, so N clients
// against one host would hold N pools of idle connections and still reuse
// nothing between them. The whole value is that every caller to a host lands
// in the same pool.
//
// So EVERY outbound client is built here, including the ones whose own
// concurrency is one: the operator CLI holds a single call in flight and
// gains nothing from the pool, but a second way to build a client is a second
// place for the next one to be built wrong, and a nil Transport looks
// identical to a considered default. The rule is greppable — a bare
// &http.Client{} outside this package is the bug.
//
// A round tripper that WRAPS another is the shape that slips through, because
// it names no client at all: [Transport] is what such a wrapper's base must
// be, not http.DefaultTransport. internal/mcp's per-server identity tripper
// is the one in this tree.
//
// IN A TEST the base is neither of those: it is the httptest.Server's own
// transport, and [github.com/crewlet/crewlet/internal/httpx/httpxtest] is
// where that rule and its reason live. The reason is not performance —
// httptest.Server.Close ends by sweeping http.DefaultTransport's idle
// connections for every server in the binary rather than its own, so on the
// shared pool a parallel neighbour's cleanup can fail a request the server
// already answered.
//
// processpool_guard_test.go is what keeps all three halves true: written down
// and checked by nobody, this rule had four prose copies and seven packages
// violating it.
//
// A URL A REMOTE PARTY NAMED is the one request that does not ride [Client]:
// it goes through [Guarded], the same transport cloned with a dialer that
// connects to a public address and nothing else, and that judges the address
// the socket opens rather than the name, so a resolver answering twice cannot
// slip an internal address past it (ADR-0072). Who named the URL decides which
// client sends it, not which package: a page an agent wrote, a server's
// metadata and a redirect are remote parties; an address the operator
// configured is not, and stays on [Client], because a private or loopback
// address there is the deployment the operator chose.
//
// THE PUBLIC-ADDRESS RULE is here once for the ADR-0008 reason the transport
// is: the artifact CDN fetch and GitHub's reachability check each carried a
// copy, and the two had already drifted apart, the second admitting
// carrier-grade NAT and the documentation ranges. Which addresses are on the
// public internet is one rule, reached through three doors. [Guarded]'s
// dialer, which a proxy dials through by [DialOffHost], takes a [Rule] from
// [NewRule] once a dial and asks it of each address at the socket made for it,
// before the connect, so net.Dialer still resolves the name and races its
// addresses. A dialer that hands an address to another program to connect to
// (git, for an import or a mirror) takes it from [ResolvePublic], which returns
// a host's addresses only when every one is public. And a caller with an
// address and no dial asks [Public], the verdict on a network that names no
// NAT64 prefix of its own.
//
// The rule holds IPv4 to the blocks IANA's special-purpose registry reserves,
// and IPv6 to an ALLOWLIST: global unicast (2000::/3), less the blocks in it
// that are not on the internet. A list of reserved IPv6 blocks cannot be
// completed. IANA keeps reserving more of a space that is mostly unallocated,
// and the forms that carry an IPv4 address (NAT64, 6to4, Teredo,
// IPv4-compatible) are each a way to reach a private IPv4 address through an
// IPv6 one, which such a list calls public until somebody writes the row. IPv4
// has no unallocated remainder, so its registry is the complete answer there.
//
// An IPv6 address in a NAT64 prefix is judged by the IPv4 address it carries,
// where a translator delivers it, and by nothing else: the well-known prefix
// (64:ff9b::/96) on every network, and the network-specific ones the node's
// own resolver names when asked for ipv4only.arpa (RFC 7050). A host's own DNS
// records decide nothing, since every address they give is judged; which
// prefixes the network translates through, only the network can say. Its
// resolver's word is taken only where it cannot widen the rule into a network
// that is not on the internet: a prefix it names counts inside the allowlist,
// where judging an address by what it carries can only refuse more, or inside
// 64:ff9b:1::/48, the block RFC 8215 reserves for a network's own translation
// prefix, and is ignored anywhere else. So a DNS64 network translates through
// 64:ff9b::/96, a prefix in 64:ff9b:1::/48 or one in its own global unicast
// space, or a dialer reaches the host through a proxy its caller trusts
// ([Guarded] dials a proxy the process is configured with as itself): through
// a translator on a unique-local prefix, the rule reaches no host that has
// only an IPv4 address.
//
// The resolver is asked only for an address whose verdict its answer can
// change, an IPv6 one in those two places, at most once a dial or a resolve,
// and the answer is kept no longer. An IPv4 address, one in the well-known
// prefix and one the allowlist refuses elsewhere are judged without it, so a
// failed lookup refuses only an address that needed it, and an IPv4 host
// costs no lookup beyond its own. public.go holds the blocks and the reason
// for each, nat64.go the discovery, and guard.go the dialer.
//
// [RateLimit] is the one rule a vendor client waits out a 429 by, here for
// the same ADR-0008 reason; its doc holds the decisions.
package httpx

import (
	"crypto/tls"
	"net/http"
	"sync"
	"time"
)

// MaxIdleConnsPerHost is how many warm connections one host keeps.
//
// Anchored to node.DefaultMaxConcurrent (32), the per-node ceiling on
// simultaneous agent turns: that is the most callers that can plausibly be in
// flight against one endpoint at once, so it is the point past which another
// idle connection buys nothing. It costs at most 32 sockets per host, and the
// transport's own 90-second IdleConnTimeout still reaps them.
//
// It is NOT read from config. An operator has no way to know a better value
// than "as many as this node can have turns", and the two would then have to
// be kept in step by hand.
const MaxIdleConnsPerHost = 32

// Transport is the shared outbound transport.
//
// CLONED from http.DefaultTransport rather than built, so the proxy, TLS and
// HTTP/2 settings the process started with survive: a hand-built transport
// silently drops ProxyFromEnvironment, which is how a deployment behind a
// corporate proxy stops reaching anything with no error that says so.
//
// sync.OnceValue rather than a package var so the clone happens on first use
// rather than at init, and cannot be observed half-built.
var Transport = sync.OnceValue(func() http.RoundTripper {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		// Something replaced the default with a type this cannot clone —
		// a test harness, or an instrumented build. Using it as-is is the
		// honest answer: it is still the process's transport, and the
		// pool size is a tuning knob rather than a correctness property.
		return http.DefaultTransport
	}
	t := base.Clone()
	t.MaxIdleConnsPerHost = MaxIdleConnsPerHost
	return t
})

// Client builds a client on the shared transport with a whole-request
// timeout.
//
// The timeout is per CALLER because it is a property of what is being asked
// for, not of the network: a manifest push and a chat post do not deserve the
// same patience. Pass 0 for no client-level deadline, which is right only when
// the caller bounds each request some other way — a per-request context, or a
// stream whose own idle timeout is the real bound.
func Client(timeout time.Duration) *http.Client {
	return &http.Client{Transport: Transport(), Timeout: timeout}
}

// Customized is a client on a CLONE of [Transport] with opts applied — the one
// way to build an outbound client whose transport differs from the shared one.
//
// IT EXISTS FOR A CLIENT WHOSE TLS, PROTOCOL OR DIALER GENUINELY DIFFERS: the
// S3 bucket's (HTTP/1.1 alone, plus an operator's `AWS_CA_BUNDLE` root) and
// [Guarded]'s. Neither can ride the shared transport without changing every
// other client's protocol or trust. The clone keeps the proxy and pool
// settings and is a pool of its own, the cost [Transport]'s doc counts.
//
// WHERE THE DEFAULT TRANSPORT CANNOT BE CLONED (a test harness) the client is
// the shared one with opts unapplied; [Guarded] refuses every request
// ([ErrUnguarded]) rather than dial unguarded.
func Customized(timeout time.Duration, opts ...func(*http.Transport)) *http.Client {
	base, ok := Transport().(*http.Transport)
	if !ok {
		return Client(timeout)
	}
	t := base.Clone()
	for _, opt := range opts {
		opt(t)
	}
	return &http.Client{Transport: t, Timeout: timeout}
}

// HTTP1 has a transport of [Customized]'s speak HTTP/1.1 alone, for a client whose
// requests each need a connection to themselves: one watched at its socket, or
// one upgraded to another protocol.
//
// AND OFFER NOTHING ELSE in the TLS handshake: the clone carries the shared
// transport's TLS configuration, whose protocols list names `h2` once that
// transport has spoken HTTP/2 anywhere, and a gateway that takes the offer
// answers in HTTP/2, whose frames a transport held to HTTP/1.1 reads as a
// malformed answer.
func HTTP1(t *http.Transport) {
	t.Protocols = new(http.Protocols)
	t.Protocols.SetHTTP1(true)
	if t.TLSClientConfig == nil {
		t.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	t.TLSClientConfig.NextProtos = []string{"http/1.1"}
}
