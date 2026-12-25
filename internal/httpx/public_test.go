package httpx_test

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/httpx"
)

// network is a resolver answering from a table, and reaching nothing: a name
// it holds no address for (of the family asked) answers as Go's resolver
// answers NODATA and NXDOMAIN, a not-found error. So ipv4only.arpa has no AAAA
// record unless a case gives it some, as on a network with no DNS64.
type network struct {
	answers map[string][]string
	fail    map[string]error

	mu    sync.Mutex
	asked []string
}

func (n *network) LookupNetIP(_ context.Context, family, host string) ([]netip.Addr, error) {
	n.mu.Lock()
	n.asked = append(n.asked, family+" "+host)
	n.mu.Unlock()
	if err := n.fail[host]; err != nil {
		return nil, err
	}
	var addrs []netip.Addr
	for _, raw := range n.answers[host] {
		addr := netip.MustParseAddr(raw)
		if family == "ip" || (family == "ip6") == (addr.Is6() && !addr.Is4In6()) {
			addrs = append(addrs, addr)
		}
	}
	if len(addrs) == 0 {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return addrs, nil
}

// dns64 is a network whose resolver synthesizes AAAA records, answering
// ipv4only.arpa with answers: each an address a DNS64 resolver writes for one
// of the name's A records (192.0.0.170, 192.0.0.171) under a prefix it
// translates through. Every case spells them out by hand, at the position RFC
// 6052 section 2.2 fixes, rather than building them with the code they test.
func dns64(answers ...string) *network {
	return &network{answers: map[string][]string{"ipv4only.arpa.": answers}}
}

// public is the rule's verdict on one address, written as a host, on a
// network with no DNS64: the one call the cases holding the blocks make.
func public(t *testing.T, addr netip.Addr) bool {
	t.Helper()
	return publicOn(t, &network{}, addr)
}

// publicOn is the rule's verdict on addr, written as a host, on network n.
func publicOn(t *testing.T, n *network, addr netip.Addr) bool {
	t.Helper()
	judged, err := httpx.ResolvePublic(t.Context(), n, addr.String())
	switch {
	case errors.Is(err, httpx.ErrNotPublic):
		return false
	case err != nil:
		t.Fatalf("judging %s: %v", addr, err)
	case len(judged) != 1 || judged[0] != addr.Unmap():
		t.Fatalf("judging %s answered %v, want the address unmapped", addr, judged)
	}
	return true
}

// ends is the first and the last address of a block, each judged by a case
// that holds the whole block: a row whose prefix is cut too short, or names
// the wrong block, leaves one of the two outside it.
func ends(p netip.Prefix) []netip.Addr {
	first := p.Masked().Addr()
	if p.IsSingleIP() {
		return []netip.Addr{first}
	}
	last := first.AsSlice()
	for bit := p.Bits(); bit < len(last)*8; bit++ {
		last[bit/8] |= 1 << (7 - bit%8)
	}
	end, _ := netip.AddrFromSlice(last)
	return []netip.Addr{first, end}
}

// AN ADDRESS THAT IS NOT PUBLIC IS NEVER JUDGED PUBLIC, so no dialer holding
// the rule dials it: the cloud metadata address and an IPv4 address written as
// IPv6 among them. And an IPv4 address written as IPv6 is judged as itself
// both ways: judged before it is unmapped, a public one would fall outside
// global unicast and be refused, which only its row here shows.
func TestOnlyPublicAddressesArePublic(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1",
		"169.254.169.254", "100.64.0.1", "0.0.0.0", "::1", "fd00::1", "fe80::1",
		"::ffff:127.0.0.1", "224.0.0.1", "255.255.255.255", "198.18.0.1"} {
		if public(t, netip.MustParseAddr(raw)) {
			t.Errorf("%s is judged public", raw)
		}
	}
	for _, raw := range []string{"104.16.0.1", "151.101.1.1", "2606:4700::1", "::ffff:104.16.0.1"} {
		if !public(t, netip.MustParseAddr(raw)) {
			t.Errorf("%s is judged not public", raw)
		}
	}
}

// EVERY BLOCK IANA RESERVES IS NOT PUBLIC, from its first address to its last,
// and neither is any IPv6 address outside global unicast (2000::/3), the one
// block IANA allocates IPv6 unicast from.
//
// The IPv4 and IPv6 rows are IANA's two Special-Purpose Address Registries
// (both last updated 2025-10-09, read 2026-10-26), copied row by row: every
// block marked not globally reachable, and the globally reachable entries the
// rule refuses anyway, each with its reason. A block IANA reserves later is
// added here and to the rule together. Every IPv4 block is judged in IPv6 form
// too (::ffff:a.b.c.d), which a dial sends to the IPv4 address it carries.
func TestEveryReservedRangeIsNotPublic(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ block, what string }{
		{"0.0.0.0/8", `"this network" (RFC 791)`},
		{"0.0.0.0/32", `"this host on this network" (RFC 1122)`},
		{"10.0.0.0/8", "private use (RFC 1918)"},
		{"100.64.0.0/10", "shared address space, carrier-grade NAT (RFC 6598)"},
		{"127.0.0.0/8", "loopback (RFC 1122)"},
		{"169.254.0.0/16", "link local (RFC 3927), the cloud metadata address among it"},
		{"172.16.0.0/12", "private use (RFC 1918)"},
		{"192.0.0.0/24", "IETF protocol assignments (RFC 6890)"},
		{"192.0.0.0/29", "IPv4 service continuity prefix (RFC 7335)"},
		{"192.0.0.8/32", "IPv4 dummy address (RFC 7600)"},
		{"192.0.0.170/32", "NAT64/DNS64 discovery (RFC 8880)"},
		{"192.0.0.171/32", "NAT64/DNS64 discovery (RFC 8880)"},
		{"192.0.2.0/24", "documentation, TEST-NET-1 (RFC 5737)"},
		{"192.88.99.2/32", "6a44 relay anycast (RFC 6751)"},
		{"192.168.0.0/16", "private use (RFC 1918)"},
		{"198.18.0.0/15", "benchmarking (RFC 2544)"},
		{"198.51.100.0/24", "documentation, TEST-NET-2 (RFC 5737)"},
		{"203.0.113.0/24", "documentation, TEST-NET-3 (RFC 5737)"},
		{"240.0.0.0/4", "reserved (RFC 1112)"},
		{"255.255.255.255/32", "limited broadcast (RFC 919)"},
		// Globally reachable, and refused with the 192.0.0.0/24 they sit in:
		// each is an anycast service, never a host a dial here means to reach.
		{"192.0.0.9/32", "port control protocol anycast (RFC 7723)"},
		{"192.0.0.10/32", "TURN anycast (RFC 8155)"},
		// The registry's terminated row, which carries no flags any more: a
		// relay still answering it delivers to the IPv4 address a 6to4 packet
		// carries.
		{"192.88.99.0/24", "6to4 relay anycast, deprecated (RFC 7526)"},
		// Not in the special-purpose registry, which leaves multicast to a
		// registry of its own: no connection is made to a group.
		{"224.0.0.0/4", "multicast (RFC 5771)"},
		// In no registry of reserved blocks: a cloud numbered its inside from
		// them, and answers there only its own machines.
		{"168.63.129.16/32", "Azure's platform, under every machine of it"},
		{"161.26.0.0/16", "IBM Cloud's service network"},
		{"166.8.0.0/14", "IBM Cloud's service endpoints"},

		{"::1/128", "loopback (RFC 4291)"},
		{"::/128", "unspecified (RFC 4291)"},
		{"64:ff9b:1::/48", "local-use IPv4/IPv6 translation (RFC 8215)"},
		{"100::/64", "discard-only (RFC 6666)"},
		{"100:0:0:1::/64", "dummy prefix (RFC 9780)"},
		{"2001::/23", "IETF protocol assignments (RFC 2928)"},
		{"2001::/32", "Teredo (RFC 4380), which carries an IPv4 address"},
		{"2001:2::/48", "benchmarking (RFC 5180)"},
		{"2001:10::/28", "ORCHID, deprecated (RFC 4843)"},
		{"2001:db8::/32", "documentation (RFC 3849)"},
		{"2002::/16", "6to4 (RFC 3056), which carries an IPv4 address"},
		{"3fff::/20", "documentation (RFC 9637)"},
		{"5f00::/16", "segment routing SIDs (RFC 9602)"},
		{"fc00::/7", "unique local (RFC 4193)"},
		{"fe80::/10", "link-local unicast (RFC 4291)"},
		// Globally reachable, and refused with the 2001::/23 they sit in: each
		// is an anycast service or an identifier, never a host a dial here
		// means to reach.
		{"2001:1::1/128", "port control protocol anycast (RFC 7723)"},
		{"2001:1::2/128", "TURN anycast (RFC 8155)"},
		{"2001:1::3/128", "DNS-SD service registration anycast (RFC 9665)"},
		{"2001:3::/32", "AMT relay anycast (RFC 7450)"},
		{"2001:4:112::/48", "AS112-v6 anycast (RFC 7535)"},
		{"2001:20::/28", "ORCHIDv2 identifiers (RFC 7343)"},
		{"2001:30::/28", "drone remote ID entity tags (RFC 9374)"},
		// Outside global unicast, and in neither registry's rows.
		{"::/96", "IPv4-compatible, deprecated (RFC 4291 section 2.5.5.1)"},
		{"fec0::/10", "site-local, deprecated (RFC 3879)"},
		{"ff00::/8", "multicast (RFC 4291)"},
		{"4000::/3", "reserved by the IETF, never allocated"},
	} {
		block := netip.MustParsePrefix(c.block)
		for _, addr := range ends(block) {
			if public(t, addr) {
				t.Errorf("%s, in %s (%s), is judged public", addr, c.block, c.what)
			}
			if addr.Is4() {
				if mapped := netip.AddrFrom16(addr.As16()); public(t, mapped) {
					t.Errorf("%s, in %s (%s) written in IPv6 form, is judged public", mapped, c.block, c.what)
				}
			}
		}
	}
	// The addresses the probe that found the old rule's gaps called public,
	// verbatim, and the forms that carry an IPv4 address beside them.
	for _, c := range []struct{ addr, what string }{
		{"64:ff9b::a00:5", "NAT64 (RFC 6052) carrying 10.0.0.5"},
		{"64:ff9b::a9fe:a9fe", "NAT64 carrying 169.254.169.254"},
		{"64:ff9b::7f00:1", "NAT64 carrying 127.0.0.1"},
		{"64:ff9b:1::a00:5", "local-use NAT64 (RFC 8215) carrying 10.0.0.5"},
		{"2002:a00:5::1", "6to4 carrying 10.0.0.5"},
		{"2002:7f00:1::1", "6to4 carrying 127.0.0.1"},
		{"2001:0:4136:e378:8000:63bf:f5ff:fffa", "Teredo"},
		{"::a00:5", "IPv4-compatible carrying 10.0.0.5"},
		{"::7f00:1", "IPv4-compatible carrying 127.0.0.1"},
		{"2001:2::1", "benchmarking"},
		{"2001:10::1", "ORCHID"},
		{"3fff::1", "documentation"},
		{"5f00::1", "an SRv6 SID"},
		{"192.88.99.1", "6to4 relay anycast"},
		{"2606:4700::1%eth0", "a global address scoped to one link"},
	} {
		if public(t, netip.MustParseAddr(c.addr)) {
			t.Errorf("%s (%s) is judged public", c.addr, c.what)
		}
	}
}

// AN IPv6 ADDRESS THAT CARRIES A ZONE IS NEVER PUBLIC, whatever block it is in
// and whatever it carries. No host on the internet is named with a zone, and
// netip's own predicates judge a zoned address as if it had none, so a rule
// that judged one by its bits alone would step around every block it lists.
// The rows sit in listed IPv6 blocks (a numeric zone among them), in the
// NAT64 and 6to4 forms of 10.0.0.5, and on three addresses that are public
// but for their zone: a global one, 104.16.0.1 under the well-known NAT64
// prefix, and 104.16.0.1 under a prefix the network names. Each is judged on a
// network with no DNS64 and on one naming that prefix. An IPv4 address in IPv6
// form loses its zone with the form, and is judged as the IPv4 address it is.
func TestAnIPv6AddressWithAZoneIsNeverPublic(t *testing.T) {
	t.Parallel()
	networks := []*network{{}, dns64("3ffe:64:64:96::c000:aa", "3ffe:64:64:96::c000:ab")}
	for _, c := range []struct{ addr, what string }{
		{"2001:db8::1%eth0", "documentation"},
		{"2001:db8::1%1", "documentation, a numeric zone"},
		{"100::1%eth0", "discard"},
		{"64:ff9b:1::a00:5%eth0", "local-use IPv4/IPv6 translation"},
		{"64:ff9b::a00:5%eth0", "10.0.0.5 through NAT64's well-known prefix"},
		{"2002:a00:5::1%eth0", "10.0.0.5 through 6to4"},
		{"2606:4700::1%eth0", "public but for its zone"},
		{"64:ff9b::6810:1%eth0", "104.16.0.1 through NAT64's well-known prefix, public but for its zone"},
		{"3ffe:64:64:96::6810:1%eth0", "104.16.0.1 under the named prefix, public there but for its zone"},
		{"::ffff:100.64.0.1%eth0", "carrier-grade NAT, in IPv6 form"},
	} {
		for _, n := range networks {
			if publicOn(t, n, netip.MustParseAddr(c.addr)) {
				t.Errorf("%s (%s) is judged public (prefixes named: %v)", c.addr, c.what, n.answers)
			}
		}
	}
}

// A BLOCK IANA MARKS GLOBALLY REACHABLE IS PUBLIC, from its first address to
// its last, unless it sits inside a block the rule refuses whole (the rows
// above give each one's reason): the rule refuses what is special-purpose,
// never the internet's own anycast services, nor what lies beside a cloud's
// inside or is only another way to its public API. The one other such block, the
// NAT64 well-known prefix, is judged address by address, by the IPv4 address
// each carries (TestANAT64AddressIsJudgedByTheIPv4AddressItCarries).
func TestAGloballyReachableBlockIsPublic(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ block, why string }{
		{"192.31.196.0/24", "AS112-v4 (RFC 7535): the internet's anycast sink for reverse lookups of private space"},
		{"192.52.193.0/24", "AMT (RFC 7450): multicast relays reached across the internet"},
		{"192.175.48.0/24", "AS112 direct delegation (RFC 7534): the same sink, delegated to directly"},
		{"2620:4f:8000::/48", "AS112 direct delegation (RFC 7534), in global unicast"},
		{"168.63.129.14/31", "Azure's public space, beside its platform's address"},
		{"168.63.129.17/32", "Azure's public space, beside its platform's address"},
		{"199.36.153.4/30", "Google's public APIs, where a network points their names at it"},
		{"199.36.153.8/30", "Google's public APIs, where a network points their names at it"},
	} {
		for _, addr := range ends(netip.MustParsePrefix(c.block)) {
			if !public(t, addr) {
				t.Errorf("%s, in %s, is judged not public: %s", addr, c.block, c.why)
			}
		}
	}
}

// AN ADDRESS IN A NAT64 PREFIX IS JUDGED BY THE IPv4 ADDRESS IT CARRIES, and by
// nothing else, read at the position RFC 6052 section 2.2 fixes for the
// prefix's length (past the u octet, for the lengths whose IPv4 address
// straddles it).
//
// The well-known prefix counts on every network; a network-specific one where
// the resolver names it. Each 3ffe row's prefix lies inside 2000::/3 (the
// 6bone's, returned to IANA in 2006), where, unnamed, the allowlist calls the
// address carrying 10.0.0.5 public: why discovery is part of the rule. The
// last two rows are in RFC 8215's local-use block, refused whole where no
// prefix is named in it.
func TestANAT64AddressIsJudgedByTheIPv4AddressItCarries(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		addr string
		want bool
	}{
		{"64:ff9b::6810:1", true},     // 104.16.0.1
		{"64:ff9b::a00:5", false},     // 10.0.0.5
		{"64:ff9b::a9fe:a9fe", false}, // 169.254.169.254, the cloud metadata address
		{"64:ff9b::7f00:1", false},    // 127.0.0.1
		{"64:ff9b::", false},          // 0.0.0.0, the prefix's first address
		{"64:ff9b::ffff:ffff", false}, // 255.255.255.255, its last
	} {
		for _, n := range []*network{{}, dns64("64:ff9b::c000:aa", "64:ff9b::c000:ab")} {
			if got := publicOn(t, n, netip.MustParseAddr(c.addr)); got != c.want {
				t.Errorf("%s is judged public=%v, want %v (prefixes named: %v)", c.addr, got, c.want, n.answers)
			}
		}
	}
	for _, c := range []struct {
		prefix      string
		synthesized [2]string // what a DNS64 resolver answers ipv4only.arpa with under prefix
		public      string    // 104.16.0.1 under prefix
		private     string    // 10.0.0.5 under prefix
		unnamed     bool      // the allowlist's verdict on both where nothing names prefix
	}{
		{"3ffe:64::/32", [2]string{"3ffe:64:c000:aa::", "3ffe:64:c000:ab::"},
			"3ffe:64:6810:1::", "3ffe:64:a00:5::", true},
		{"3ffe:64:6400::/40", [2]string{"3ffe:64:64c0:0:aa::", "3ffe:64:64c0:0:ab::"},
			"3ffe:64:6468:1000:1::", "3ffe:64:640a:0:5::", true},
		{"3ffe:64:64::/48", [2]string{"3ffe:64:64:c000:0:aa00::", "3ffe:64:64:c000:0:ab00::"},
			"3ffe:64:64:6810:0:100::", "3ffe:64:64:a00:0:500::", true},
		{"3ffe:64:64:6400::/56", [2]string{"3ffe:64:64:64c0:0:aa::", "3ffe:64:64:64c0:0:ab::"},
			"3ffe:64:64:6468:10:1::", "3ffe:64:64:640a:0:5::", true},
		{"3ffe:64:64:64::/64", [2]string{"3ffe:64:64:64:c0:0:aa00:0", "3ffe:64:64:64:c0:0:ab00:0"},
			"3ffe:64:64:64:68:1000:100:0", "3ffe:64:64:64:a:0:500:0", true},
		{"3ffe:64:64:96::/96", [2]string{"3ffe:64:64:96::c000:aa", "3ffe:64:64:96::c000:ab"},
			"3ffe:64:64:96::6810:1", "3ffe:64:64:96::a00:5", true},
		{"64:ff9b:1::/48", [2]string{"64:ff9b:1:c000:0:aa00::", "64:ff9b:1:c000:0:ab00::"},
			"64:ff9b:1:6810:0:100::", "64:ff9b:1:a00:0:500::", false},
		{"64:ff9b:1::/96", [2]string{"64:ff9b:1::c000:aa", "64:ff9b:1::c000:ab"},
			"64:ff9b:1::6810:1", "64:ff9b:1::a00:5", false},
	} {
		named := dns64(c.synthesized[0], c.synthesized[1])
		pub, priv := netip.MustParseAddr(c.public), netip.MustParseAddr(c.private)
		if !publicOn(t, named, pub) {
			t.Errorf("%s, carrying 104.16.0.1 under the named %s, is judged not public", pub, c.prefix)
		}
		if publicOn(t, named, priv) {
			t.Errorf("%s, carrying 10.0.0.5 under the named %s, is judged public", priv, c.prefix)
		}
		for _, addr := range []netip.Addr{pub, priv} {
			if got := publicOn(t, &network{}, addr); got != c.unnamed {
				t.Errorf("%s, under %s with nothing naming it, is judged public=%v, want the allowlist's %v",
					addr, c.prefix, got, c.unnamed)
			}
		}
	}
	// An address two named prefixes hold is public only when the address it
	// carries is public read at both positions.
	both := dns64("3ffe:64:64:64:c0:0:aa00:0", "3ffe:64:64:64:c0:0:ab00:0",
		"3ffe:64:64:64::c000:aa", "3ffe:64:64:64::c000:ab")
	if addr := netip.MustParseAddr("3ffe:64:64:64::6810:1"); publicOn(t, both, addr) {
		t.Errorf("%s, carrying 104.16.0.1 under the /96 and 0.0.0.104 under the /64, is judged public", addr)
	}
	if addr := netip.MustParseAddr("3ffe:64:64:64:68:1000:100:0"); !publicOn(t, both, addr) {
		t.Errorf("%s, carrying 104.16.0.1 under the /64 alone, is judged not public", addr)
	}
}

// A PREFIX THE NETWORK'S RESOLVER NAMES COUNTS ONLY WHERE ITS WORD CANNOT
// WIDEN THE RULE: inside the allowlist, where judging an address by what it
// carries can only refuse more, or inside RFC 8215's local-use block and no
// wider than it (TestANAT64AddressIsJudgedByTheIPv4AddressItCarries holds
// both). Named anywhere else, a prefix is ignored, and an address under it
// stays refused although the IPv4 address it carries is public: a resolver
// answering ipv4only.arpa falsely cannot open a network that is not on the
// internet to a dial. Each row is a prefix a DNS64 resolver could claim, with
// an address under it carrying a public IPv4 address (1.1.1.1 where the
// address lies inside the local-use block, which a /40 is wider than).
func TestAPrefixTheResolverNamesCountsOnlyWhereItCannotWidenTheRule(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		prefix      string
		synthesized [2]string // what a DNS64 resolver answers ipv4only.arpa with under prefix
		public      string    // a public IPv4 address under prefix
		where       string
	}{
		{"fd00:64::/96", [2]string{"fd00:64::c000:aa", "fd00:64::c000:ab"},
			"fd00:64::6810:1", "unique local (RFC 4193)"},
		{"fd00:0:0:64::/64", [2]string{"fd00::64:c0:0:aa00:0", "fd00::64:c0:0:ab00:0"},
			"fd00::64:68:1000:100:0", "unique local, read past the u octet"},
		{"fe80::/96", [2]string{"fe80::c000:aa", "fe80::c000:ab"},
			"fe80::6810:1", "link-local (RFC 4291)"},
		{"::/96", [2]string{"::c000:aa", "::c000:ab"},
			"::6810:1", "IPv4-compatible, deprecated (RFC 4291)"},
		{"64:ff9b:2::/96", [2]string{"64:ff9b:2::c000:aa", "64:ff9b:2::c000:ab"},
			"64:ff9b:2::6810:1", "beside the local-use block, outside it"},
		{"64:ff9b::/40", [2]string{"64:ff9b:c0:0:aa::", "64:ff9b:c0:0:ab::"},
			"64:ff9b:1:101:1::", "wider than the local-use block, which holds the address"},
		{"2001:db8:64::/96", [2]string{"2001:db8:64::c000:aa", "2001:db8:64::c000:ab"},
			"2001:db8:64::6810:1", "documentation (RFC 3849), inside 2000::/3"},
		{"3fff:64::/96", [2]string{"3fff:64::c000:aa", "3fff:64::c000:ab"},
			"3fff:64::6810:1", "documentation (RFC 9637), inside 2000::/3"},
		{"2001:0:64::/96", [2]string{"2001:0:64::c000:aa", "2001:0:64::c000:ab"},
			"2001:0:64::6810:1", "Teredo's IETF protocol assignments (RFC 2928), inside 2000::/3"},
		{"2002:64::/96", [2]string{"2002:64::c000:aa", "2002:64::c000:ab"},
			"2002:64::6810:1", "6to4 (RFC 3056), inside 2000::/3"},
	} {
		named := dns64(c.synthesized[0], c.synthesized[1])
		if addr := netip.MustParseAddr(c.public); publicOn(t, named, addr) {
			t.Errorf("%s, carrying a public IPv4 address under %s (%s), which the network's resolver names, "+
				"is judged public", addr, c.prefix, c.where)
		}
	}
}

// THE NETWORK'S OWN PREFIXES ARE READ FROM ITS RESOLVER'S ANSWER FOR
// ipv4only.arpa (RFC 7050), and nothing else names one: no record is no
// DNS64, an answer carrying neither of the name's two addresses was not
// synthesized, and a prefix whose own bits hold 192.0.0.170 is read from the
// answer for 192.0.0.171, in either order. A lookup that fails, rather than
// finding no record, is
// TestTheNetworksPrefixesAreAskedForOnlyWhereTheyCanChangeAVerdict's.
func TestTheNetworksPrefixesAreReadFromIpv4onlyArpa(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		n     *network
		probe string // an address the answer's prefix holds, carrying 10.0.0.5
		want  bool   // the verdict on probe: public only where nothing names its prefix
	}{
		{"the well-known prefix names no other",
			dns64("64:ff9b::c000:aa", "64:ff9b::c000:ab"), "3ffe:64:64:96::a00:5", true},
		{"a /96", dns64("3ffe:64:64:96::c000:aa", "3ffe:64:64:96::c000:ab"), "3ffe:64:64:96::a00:5", false},
		{"a /64, read past the u octet",
			dns64("3ffe:64:64:64:c0:0:aa00:0", "3ffe:64:64:64:c0:0:ab00:0"), "3ffe:64:64:64:a:0:500:0", false},
		{"no record names none", &network{}, "3ffe:64:64:96::a00:5", true},
		{"an answer carrying neither address names none",
			dns64("3ffe:64:64:96::c000:ac", "3ffe:64:64:96::c0a8:aa"), "3ffe:64:64:96::a00:5", true},
		{"an answer carrying 192.0.0.171 alone names its prefix",
			dns64("3ffe:64:64:96::c000:ab"), "3ffe:64:64:96::a00:5", false},
		{"a prefix holding 192.0.0.170 is read from 192.0.0.171's answer",
			dns64("3ffe:64:c000:aa::c000:aa", "3ffe:64:c000:aa::c000:ab"), "3ffe:64:c000:aa::a00:5", false},
		{"and its own bits name no /32",
			dns64("3ffe:64:c000:aa::c000:aa", "3ffe:64:c000:aa::c000:ab"), "3ffe:64:a00:5::", true},
		{"in either order",
			dns64("3ffe:64:c000:aa::c000:ab", "3ffe:64:c000:aa::c000:aa"), "3ffe:64:a00:5::", true},
	} {
		if got := publicOn(t, c.n, netip.MustParseAddr(c.probe)); got != c.want {
			t.Errorf("%s: %s is judged public=%v, want %v", c.name, c.probe, got, c.want)
		}
	}
}

// THE NETWORK'S PREFIXES ARE ASKED FOR ONLY WHERE THEY CAN CHANGE A VERDICT:
// for an IPv6 address that a prefix the network names could hold where it
// counts, in global unicast or in 64:ff9b:1::/48. Every other address is
// judged as on a network that names none, which is its verdict whatever the
// network names, and the resolver is not asked: so one that fails
// ipv4only.arpa refuses no IPv4 host, literal or name, nor an address in the
// well-known prefix, and an address the allowlist refuses outside those places
// is refused as not public. An address that needs the answer is refused with
// the resolver's own failure, naming the lookup and the address. A name with
// an address that is not public beside one that cannot be judged is refused
// as not public, whichever its resolver answers first. And one resolve asks
// once, however many of its addresses need the answer.
func TestTheNetworksPrefixesAreAskedForOnlyWhereTheyCanChangeAVerdict(t *testing.T) {
	t.Parallel()
	misbehaving := &net.DNSError{Err: "server misbehaving", Name: "ipv4only.arpa.", Server: "192.0.2.53:53",
		IsTemporary: true}
	names := map[string][]string{
		"v4.example":     {"104.16.0.1", "151.101.1.1"},
		"dns64.example":  {"151.101.1.1", "64:ff9b::6810:1"},
		"ula.example":    {"fd00::5"},
		"v6.example":     {"104.16.0.1", "2606:4700::1"},
		"split.example":  {"2606:4700::1", "10.0.0.5"},
		"split2.example": {"10.0.0.5", "2606:4700::1"},
		"three.example":  {"2606:4700::1", "2606:4700::2", "3ffe:64:64:96::6810:1"},
	}
	failing := func() *network {
		return &network{answers: names, fail: map[string]error{"ipv4only.arpa.": misbehaving}}
	}
	asks := func(n *network) int {
		n.mu.Lock()
		defer n.mu.Unlock()
		count := 0
		for _, q := range n.asked {
			if q == "ip6 ipv4only.arpa." {
				count++
			}
		}
		return count
	}

	for _, c := range []struct {
		host   string
		public bool
	}{
		{"104.16.0.1", true},
		{"10.0.0.5", false},
		{"::ffff:104.16.0.1", true},
		{"64:ff9b::6810:1", true}, // 104.16.0.1 under the well-known prefix, which no named prefix overlaps
		{"64:ff9b::a00:5", false}, // 10.0.0.5 under it
		{"fd00::5", false},
		{"fe80::1%eth0", false},
		{"2001:db8::1", false},
		{"v4.example", true},
		{"dns64.example", true},
		{"ula.example", false},
	} {
		n := failing()
		judged, err := httpx.ResolvePublic(t.Context(), n, c.host)
		switch {
		case c.public && err != nil, !c.public && !errors.Is(err, httpx.ErrNotPublic):
			t.Errorf("%s, with the resolver failing ipv4only.arpa, answered %v and %v, want public=%v", c.host,
				judged, err, c.public)
		case asks(n) != 0:
			t.Errorf("%s, whose verdict no prefix the network names can change, asked for them: %v", c.host, n.asked)
		}
	}

	for _, c := range []struct{ host, addr string }{
		{"2606:4700::1", "2606:4700::1"},
		{"3ffe:64:64:96::6810:1", "3ffe:64:64:96::6810:1"},
		{"64:ff9b:1::6810:1", "64:ff9b:1::6810:1"},
		{"v6.example", "2606:4700::1"},
	} {
		judged, err := httpx.ResolvePublic(t.Context(), failing(), c.host)
		if err == nil || errors.Is(err, httpx.ErrNotPublic) || !errors.Is(err, misbehaving) ||
			!strings.Contains(err.Error(), "ipv4only.arpa.") || !strings.Contains(err.Error(), c.addr) {
			t.Errorf("%s, with the resolver failing ipv4only.arpa, answered %v and %v, want the failure, naming "+
				"the lookup and %s", c.host, judged, err, c.addr)
		}
	}

	for _, host := range []string{"split.example", "split2.example"} {
		if _, err := httpx.ResolvePublic(t.Context(), failing(), host); !errors.Is(err, httpx.ErrNotPublic) ||
			!strings.Contains(err.Error(), host+" resolves to 10.0.0.5") {
			t.Errorf("%s, one of whose addresses is 10.0.0.5, answered %v with the resolver failing "+
				"ipv4only.arpa, want it refused as not public", host, err)
		}
	}

	for _, n := range []*network{failing(), {answers: names}} {
		_, err := httpx.ResolvePublic(t.Context(), n, "three.example")
		if got := asks(n); got != 1 {
			t.Errorf("three.example, whose three addresses each need the prefixes, asked for them %d times "+
				"(and answered %v), want once", got, err)
		}
	}
}

// A NAME IS PUBLIC ONLY WHEN EVERY ADDRESS IT RESOLVES TO IS, and comes back as
// the addresses to dial, an IPv4 one written in IPv6 form unmapped. One that
// is not refuses the name, naming the address. A name that resolves to no
// address, or not at all, is refused by its own lookup, never judged. And the
// network's prefixes are asked of the resolver the name is resolved with.
func TestANameIsPublicOnlyWhenEveryAddressItResolvesToIs(t *testing.T) {
	t.Parallel()
	n := &network{answers: map[string][]string{
		"cdn.example":   {"104.16.0.1", "::ffff:151.101.1.1", "2606:4700::1"},
		"split.example": {"104.16.0.1", "64:ff9b::a00:5"},
	}}
	judged, err := httpx.ResolvePublic(t.Context(), n, "cdn.example")
	want := []netip.Addr{netip.MustParseAddr("104.16.0.1"), netip.MustParseAddr("151.101.1.1"),
		netip.MustParseAddr("2606:4700::1")}
	if err != nil || !slices.Equal(judged, want) {
		t.Errorf("cdn.example answered %v and %v, want %v", judged, err, want)
	}
	if !slices.Contains(n.asked, "ip6 ipv4only.arpa.") {
		t.Errorf("the network's prefixes were not asked of the name's own resolver: it was asked %v", n.asked)
	}
	if _, err := httpx.ResolvePublic(t.Context(), n, "split.example"); !errors.Is(err, httpx.ErrNotPublic) ||
		!strings.Contains(err.Error(), "split.example resolves to 64:ff9b::a00:5") {
		t.Errorf("split.example, one of whose addresses carries 10.0.0.5, answered %v", err)
	}
	if _, err := httpx.ResolvePublic(t.Context(), n, "missing.example"); err == nil ||
		errors.Is(err, httpx.ErrNotPublic) {
		t.Errorf("missing.example, which does not resolve, answered %v, want its lookup's error", err)
	}
	var none resolverFunc = func(context.Context, string, string) ([]netip.Addr, error) { return nil, nil }
	if judged, err := httpx.ResolvePublic(t.Context(), none, "empty.example"); err == nil {
		t.Errorf("empty.example, which resolves to no address, answered %v", judged)
	}
}

// A RULE IS HAD ONLY FROM THE NETWORK IT JUDGES ON. NewRule's rule asks the
// network's resolver for its NAT64 prefixes and judges each address with them,
// as ResolvePublic does, asking once however many addresses it judges. Where
// the resolver fails that lookup, an address whose verdict needs it is refused
// with the resolver's own error, and one whose verdict does not is judged. The
// zero Rule, and a nil one, name no network and call no address public, so a
// dialer that was never handed the network's resolver dials nothing rather
// than judging without its prefixes.
func TestARuleJudgesWithTheNetworksOwnPrefixes(t *testing.T) {
	t.Parallel()
	n := dns64("3ffe:64:64:96::c000:aa", "3ffe:64:64:96::c000:ab")
	ruled := dns64("3ffe:64:64:96::c000:aa", "3ffe:64:64:96::c000:ab") // the same network, asked by rule alone
	rule := httpx.NewRule(ruled)
	var none *httpx.Rule
	for _, c := range []struct {
		addr string
		want bool
	}{
		{"104.16.0.1", true},
		{"::ffff:104.16.0.1", true},
		{"2606:4700::1", true},
		{"64:ff9b::6810:1", true},       // 104.16.0.1 under the well-known prefix
		{"3ffe:64:64:96::6810:1", true}, // 104.16.0.1 under the network's own
		{"3ffe:64:64:96::a00:5", false}, // 10.0.0.5 under it, which the allowlist alone calls public
		{"10.0.0.5", false},
		{"2606:4700::1%eth0", false},
	} {
		addr := netip.MustParseAddr(c.addr)
		if got, err := rule.Public(t.Context(), addr); got != c.want || err != nil {
			t.Errorf("the network's rule judges %s public=%v (%v), want %v", addr, got, err, c.want)
		}
		if got := publicOn(t, n, addr); got != c.want {
			t.Errorf("ResolvePublic on the same network judges %s public=%v, want %v", addr, got, c.want)
		}
		for _, zero := range []*httpx.Rule{{}, none} {
			if got, err := zero.Public(t.Context(), addr); got || err != nil {
				t.Errorf("a Rule that names no network judges %s public=%v (%v), want it refused", addr, got, err)
			}
		}
	}
	ruled.mu.Lock()
	asked := slices.Clone(ruled.asked)
	ruled.mu.Unlock()
	if want := []string{"ip6 ipv4only.arpa."}; !slices.Equal(asked, want) {
		t.Errorf("the rule, judging eight addresses, asked its resolver %v, want %v", asked, want)
	}

	misbehaving := &net.DNSError{Err: "server misbehaving", Name: "ipv4only.arpa.", Server: "192.0.2.53:53",
		IsTemporary: true}
	failing := httpx.NewRule(&network{fail: map[string]error{"ipv4only.arpa.": misbehaving}})
	if got, err := failing.Public(t.Context(), netip.MustParseAddr("104.16.0.1")); !got || err != nil {
		t.Errorf("a rule whose resolver fails ipv4only.arpa judges 104.16.0.1 public=%v (%v), want public: "+
			"no prefix the network names can change an IPv4 address's verdict", got, err)
	}
	if got, err := failing.Public(t.Context(), netip.MustParseAddr("2606:4700::1")); got ||
		!errors.Is(err, misbehaving) || errors.Is(err, httpx.ErrNotPublic) {
		t.Errorf("a rule whose resolver fails ipv4only.arpa judges 2606:4700::1 public=%v (%v), want the "+
			"failure", got, err)
	}
}

// resolverFunc is a resolver written as one function.
type resolverFunc func(ctx context.Context, network, host string) ([]netip.Addr, error)

func (f resolverFunc) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	return f(ctx, network, host)
}

// A SERVER THE OPERATOR REGISTERED MAY BE PRIVATE, NEVER THIS HOST: private and
// public addresses are reachable, and loopback, unspecified, link-local (the
// metadata address among them), multicast and zoned addresses are not, in
// either family and in IPv6 form.
func TestAServerAddressIsNeverThisHostOrLinkLocal(t *testing.T) {
	t.Parallel()
	for addr, want := range map[string]bool{
		"10.0.0.5": true, "192.168.1.20": true, "203.0.113.7": true, "2001:db8::1": true, "fd00::1": true,
		"127.0.0.1": false, "::1": false, "0.0.0.0": false, "::": false, "169.254.169.254": false,
		"fe80::1": false, "224.0.0.1": false, "ff02::1": false, "::ffff:127.0.0.1": false, "fe80::1%eth0": false,
	} {
		if got := httpx.ServerAddress(netip.MustParseAddr(addr)); got != want {
			t.Errorf("%s: %v, want %v", addr, got, want)
		}
	}
}

// WHERE A CLOUD ANSWERS FOR A MACHINE is link-local, and AWS's and Google's own
// addresses in IPv6, in any form; loopback and a private network are not it.
func TestAMetadataAddressIsLinkLocalOrACloudsOwn(t *testing.T) {
	t.Parallel()
	for addr, want := range map[string]bool{
		"169.254.169.254": true, "169.254.170.23": true, "::ffff:169.254.169.254": true, "fe80::1%eth0": true,
		"fd00:ec2::254": true, "fd20:ce::254": true, "fd20:ce::253": false, "fd00::1": false, "127.0.0.1": false,
		"10.0.0.5": false, "8.8.8.8": false,
	} {
		if got := httpx.Metadata(netip.MustParseAddr(addr)); got != want {
			t.Errorf("%s: %v, want %v", addr, got, want)
		}
	}
}

// A LOOPBACK URL IS ONE NO OTHER MACHINE CAN DIAL: an absolute URL whose host
// is localhost, a name under it or a loopback address in either family, and
// nothing else, so a box off the engine host is never handed one.
//
// Mutation: read a URL with no host, or a private address, as loopback, and
// this fails.
func TestALoopbackURLIsOneNoOtherMachineCanDial(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]bool{
		"http://127.0.0.1:8000/box/git":     true,
		"http://localhost:8000/box/git":     true,
		"https://git.localhost/box/git":     true,
		"http://[::1]:8000/box/git":         true,
		" http://127.0.0.2/x \n":            true,
		"https://git.example.com/box/git":   false,
		"http://10.0.0.7:8000/box/git":      false,
		"http://crewlet.acme.svc:8000/x":    false,
		"localhost:8000":                    false,
		"/box/git":                          false,
		"":                                  false,
		"http://%zz":                        false,
		"http://localhost.example.com/x":    false,
		"http://[fe80::1%25eth0]:8000/x":    false,
		"http://169.254.169.254/latest/x":   false,
		"http://0.0.0.0:8000/box/git":       false,
		"http://[::ffff:127.0.0.1]:8000/x":  true,
		"https://user:pass@localhost:443/x": true,
	} {
		if got := httpx.LoopbackURL(raw); got != want {
			t.Errorf("LoopbackURL(%q) = %v, want %v", raw, got, want)
		}
	}
}
