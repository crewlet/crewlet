package httpx

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

// notGlobal4 are the IPv4 blocks no address on the public internet is in: IANA's
// IPv4 Special-Purpose Address Registry, held whole
// (TestEveryReservedRangeIsNotPublic copies it row by row), plus 192.88.99.0/24
// (retired 6to4 relay anycast, which delivers to the IPv4 address a 6to4
// packet carries), multicast, which IANA keeps elsewhere, and [cloudInside],
// which IANA knows as ordinary public addresses.
//
// 192.0.0.0/24 is refused whole though 192.0.0.9 and .10 are globally
// reachable: anycast services (PCP, TURN), never a host a dial means to reach.
//
// IPv4 is a list of what is reserved, IPv6 a list of what is allocated
// ([global6]), because IPv4 has no unallocated remainder.
var notGlobal4 = slices.Concat(cloudInside, []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // "this network" (RFC 791); 0.0.0.0 is in it
	netip.MustParsePrefix("10.0.0.0/8"),      // private use (RFC 1918)
	netip.MustParsePrefix("100.64.0.0/10"),   // shared address space, carrier-grade NAT (RFC 6598)
	netip.MustParsePrefix("127.0.0.0/8"),     // loopback (RFC 1122)
	netip.MustParsePrefix("169.254.0.0/16"),  // link local (RFC 3927): the cloud metadata address
	netip.MustParsePrefix("172.16.0.0/12"),   // private use (RFC 1918)
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments (RFC 6890), whole
	netip.MustParsePrefix("192.0.2.0/24"),    // documentation (RFC 5737)
	netip.MustParsePrefix("192.88.99.0/24"),  // 6to4 relay anycast, deprecated (RFC 7526)
	netip.MustParsePrefix("192.168.0.0/16"),  // private use (RFC 1918)
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking (RFC 2544)
	netip.MustParsePrefix("198.51.100.0/24"), // documentation (RFC 5737)
	netip.MustParsePrefix("203.0.113.0/24"),  // documentation (RFC 5737)
	netip.MustParsePrefix("224.0.0.0/4"),     // multicast (RFC 5771)
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved (RFC 1112); 255.255.255.255 is in it
})

// cloudInside are blocks a cloud numbered its inside from though a registry
// lists them as public: what answers there answers the cloud's own machines
// alone. Each row names the vendor's own page. NOT A COMPLETE LIST: the pages
// read for it (2026-12-25) were Microsoft's, IBM's, Google's, Oracle's,
// Alibaba's and Hetzner's.
//
// Google's 199.36.153.4/30 and .8/30, which only its own network routes, are no
// row: a network may point the ordinary names of Google's public APIs at them,
// and nothing else answers there.
var cloudInside = []netip.Prefix{
	// Azure's platform, under every machine of it:
	// learn.microsoft.com/azure/virtual-network/what-is-ip-address-168-63-129-16
	netip.MustParsePrefix("168.63.129.16/32"),
	// IBM Cloud's service network and service endpoints, on its private network:
	// cloud.ibm.com/docs/vpc?topic=vpc-service-endpoints-for-vpc
	netip.MustParsePrefix("161.26.0.0/16"),
	netip.MustParsePrefix("166.8.0.0/14"),
}

// global6 is global unicast, the one block IANA allocates IPv6 unicast
// addresses from (its IPv6 Address Space registry: "IANA unicast address
// assignments are currently limited to ... 2000::/3"). Every IPv6 address on
// the public internet is in it.
var global6 = netip.MustParsePrefix("2000::/3")

// notGlobal6 are the blocks inside [global6] that are not on the public
// internet: those IANA's IPv6 Special-Purpose Address Registry marks not
// globally reachable, and the two that carry an IPv4 address a relay delivers
// to.
//
// 2001::/23 is refused whole. It holds Teredo, benchmarking and ORCHID, and
// the entries the registry marks globally reachable inside it are anycast
// services (PCP, TURN, DNS-SD, AMT, AS112) and identifiers (ORCHIDv2, drone
// tags), never a host a dial here means to reach.
var notGlobal6 = []netip.Prefix{
	netip.MustParsePrefix("2001::/23"),     // IETF protocol assignments (RFC 2928), whole
	netip.MustParsePrefix("2001:db8::/32"), // documentation (RFC 3849)
	netip.MustParsePrefix("2002::/16"),     // 6to4 (RFC 3056), which carries an IPv4 address
	netip.MustParsePrefix("3fff::/20"),     // documentation (RFC 9637)
}

// Resolver is what the rule asks of a resolver: the addresses a name has, of
// the family network names ("ip" for every address, "ip6" for AAAA records
// alone). *net.Resolver has it; a test answers it from a table and reaches no
// network.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Rule is the public-address rule as it holds on one network: which addresses
// are public there, given the NAT64 prefixes its resolver names. [NewRule] is
// the only way to a Rule that calls any address public, so no dial judges an
// address the prefixes can change without them ([Public] is for a caller with
// no dial): one in a network-specific prefix inside 2000::/3 carrying a
// private IPv4 address would be called public. The zero and nil Rule refuse
// every address.
//
// A Rule is one dial's or resolve's: it asks the resolver for prefixes at most
// once, when an address first needs them, and nothing keeps the answer
// (discoverNAT64). Safe for concurrent use, as a racing dialer uses it.
type Rule struct {
	// resolver is the network's own, the one the host judged is resolved
	// with. It is nil in the zero Rule.
	resolver Resolver

	// mu holds the one ask: a judgment that needs its answer while it is out
	// waits for it.
	mu sync.Mutex
	// asked is set once the resolver has been asked. nat64 and err are what
	// it answered: the network-specific NAT64 prefixes it named where they
	// count ([honoured]), or the failure that kept it from naming any. The
	// well-known prefix counts on every network, and is not among them.
	asked bool
	nat64 []netip.Prefix
	err   error

	// own answers the blocks this machine is reached in, asked at each verdict
	// that would be public; nil in a rule that does not ask ([NewOffHostRule]).
	own func() ([]netip.Prefix, error)
}

// NewRule returns the public-address rule on the network r resolves on. r
// must be the resolver the host to be judged is resolved with, since only a
// network's own resolver names the prefixes it translates through (RFC 7050;
// discoverNAT64 says how). It asks r nothing until an address needs it.
func NewRule(r Resolver) *Rule {
	return &Rule{resolver: r}
}

// NewOffHostRule is [NewRule] for an address a MODEL picks, which refuses this
// machine's own public addresses too: a connection to one never leaves the
// machine, so it goes round the firewall in front of it and finds whatever
// listens on every interface. A caller that asks about this very address, as a
// check of the company's own site does, takes [NewRule]. The refusal wraps
// [ErrNotPublic] and says which it is.
func NewOffHostRule(r Resolver) *Rule {
	return &Rule{resolver: r, own: ownBlocks}
}

// interfaceAddrs is net's, a variable for this package's test, whose machine has
// no public address of its own.
var interfaceAddrs = net.InterfaceAddrs

// ownBlocks is each address of this machine's interfaces, an IPv6 one with the
// prefix it is on: its neighbours there are reached without passing the
// router's firewall. NOT SO FOR IPv4, where a provider may put a whole public
// /20 of strangers on one link.
func ownBlocks() ([]netip.Prefix, error) {
	held, err := interfaceAddrs()
	if err != nil {
		return nil, err
	}
	return blocksOf(held), nil
}

// blocksOf is [ownBlocks] of the addresses held.
func blocksOf(held []net.Addr) []netip.Prefix {
	var out []netip.Prefix
	for _, a := range held {
		on, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(on.IP)
		if !ok {
			continue
		}
		ip = ip.Unmap()
		bits, _ := on.Mask.Size()
		if ip.Is4() {
			bits = ip.BitLen()
		}
		out = append(out, netip.PrefixFrom(ip, bits).Masked())
	}
	return out
}

// Public reports whether ip is public on the rule's network, or the failure
// that kept it from being judged.
//
// PREFIXES ARE ASKED FOR ONLY WHERE THEY CAN CHANGE THE VERDICT
// ([namedCanHold]), at the first such IPv6 address; every other address has
// the same verdict on any network. So a resolver failure refuses only an address
// that needed the answer, wrapped, never on a guess; an IPv4 host is neither
// refused nor kept waiting. The ask, failure included, stands for the rule's
// life. It is a wall only where a dialer asks it: in net.Dialer's
// ControlContext, of the address each connection is made to, so a resolver
// answering twice cannot slip between judgment and dial.
func (r *Rule) Public(ctx context.Context, ip netip.Addr) (bool, error) {
	ok, err := r.onInternet(ctx, ip)
	if !ok || err != nil || r.own == nil {
		return ok, err
	}
	own, err := r.own()
	if err != nil {
		return false, fmt.Errorf("httpx: %s cannot be judged until this machine's own addresses can be listed: %w", ip, err)
	}
	if inAny(own, ip.Unmap()) {
		return false, fmt.Errorf("%w: %s is this machine's own, or beside it on its network", ErrNotPublic, ip)
	}
	return true, nil
}

// onInternet is [Rule.Public] of the address alone, whoever's it is.
func (r *Rule) onInternet(ctx context.Context, ip netip.Addr) (bool, error) {
	if r == nil || r.resolver == nil {
		return false, nil
	}
	if !namedCanHold(ip) {
		return public(ip, nil), nil
	}
	nat64, err := r.named(ctx)
	if err != nil {
		return false, fmt.Errorf("httpx: %s cannot be judged until the resolver answers an AAAA lookup of %s, "+
			"even with no record: it names the NAT64 prefixes this network translates through (RFC 7050): %w",
			ip, ipv4onlyArpa, err)
	}
	return public(ip, nat64), nil
}

// named is what the network's resolver answers when asked for its NAT64
// prefixes, asked the first time it is called and kept for the rule's life.
// Not a sync.OnceValues: the ask takes the context of the judgment that needs
// it first, which a OnceValues' function cannot be handed.
func (r *Rule) named(ctx context.Context) ([]netip.Prefix, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.asked {
		r.nat64, r.err = discoverNAT64(ctx, r.resolver)
		r.asked = true
	}
	return r.nat64, r.err
}

// ResolvePublic returns the addresses host names, each judged public by the
// rule on r's network ([NewRule]), as the address to dial (IPv4-in-IPv6
// unmapped); one that is not refuses the host with [ErrNotPublic].
//
// IT IS THE DOOR FOR A DIALER THAT HANDS THE ADDRESS TO ANOTHER PROGRAM: it
// must dial an address returned here, never the name again (a resolver
// answering twice). A dialer making its own connections uses [Rule.Public]
// at its socket. NAT64 prefixes are asked of r at most once a call, only when
// needed; a failure refuses the host, unless another address is not public:
// that [ErrNotPublic] is the more definite answer, in any order.
func ResolvePublic(ctx context.Context, r Resolver, host string) ([]netip.Addr, error) {
	var addrs []netip.Addr
	literal, err := netip.ParseAddr(host)
	if err == nil {
		addrs = []netip.Addr{literal}
	} else {
		if addrs, err = r.LookupNetIP(ctx, "ip", host); err != nil {
			return nil, err
		}
		if len(addrs) == 0 {
			return nil, fmt.Errorf("httpx: %s resolves to no address", host)
		}
	}
	rule := NewRule(r)
	judged := make([]netip.Addr, 0, len(addrs))
	var unjudged error
	for _, ip := range addrs {
		ip = ip.Unmap()
		ok, err := rule.Public(ctx, ip)
		switch {
		case err != nil:
			if unjudged == nil {
				unjudged = err
			}
		case !ok:
			if literal.IsValid() {
				return nil, fmt.Errorf("%w: %s", ErrNotPublic, host)
			}
			return nil, fmt.Errorf("%w: %s resolves to %s", ErrNotPublic, host, ip)
		default:
			judged = append(judged, ip)
		}
	}
	if unjudged != nil {
		return nil, unjudged
	}
	return judged, nil
}

// public reports whether ip is public on a network translating through the
// NAT64 prefixes nat64 (the well-known one counts everywhere). IPv4 is public
// unless in [notGlobal4]; IPv4-in-IPv6 is judged as IPv4. A ZONED IPv6 ADDRESS
// IS REFUSED FIRST: no internet host is named with one, and the blocks refuse
// it only because Prefix.Contains answers false, while netip's predicates and
// carried ignore the zone, so a reshaped rule would call 2606:4700::1%eth0
// public. A NAT64 address is judged BEFORE the allowlist, by the IPv4 address
// it carries alone, since a translator delivers 64:ff9b::a00:5 to 10.0.0.5 and
// a network-specific prefix may sit in 2000::/3; the prefix is not refused
// whole, as DNS64 hosts resolve into it. IPv6 IS AN ALLOWLIST (2000::/3 minus
// [notGlobal6]): a denylist calls each block IANA newly reserves public. One
// it reserves inside 2000::/3 still needs its row in notGlobal6.
func public(ip netip.Addr, nat64 []netip.Prefix) bool {
	ip = ip.Unmap()
	switch {
	case ip.Is4():
		return !inAny(notGlobal4, ip)
	case ip.Is6():
		if ip.Zone() != "" {
			// Before any block is asked: none contains a zoned address.
			return false
		}
		if in, carriesPublic := translated(ip, nat64); in {
			return carriesPublic
		}
		return allowlisted(ip)
	}
	return false
}

// ServerAddress reports whether ip may be where a server the operator registered
// is reached: a private address included, since an operator's own servers are
// often on one, but never this host (loopback or unspecified), a link-local
// address (where a cloud's metadata service answers) or a multicast group. An
// IPv4 address written in IPv6 form is judged as itself, and a zoned address
// names one of this host's links, so it is refused.
func ServerAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsValid() && ip.Zone() == "" && !ip.IsLoopback() && !ip.IsUnspecified() &&
		!ip.IsLinkLocalUnicast() && !ip.IsLinkLocalMulticast() && !ip.IsMulticast()
}

// metadata are the addresses a cloud answers a machine's metadata, its
// credentials among it, at: link-local, and AWS's and Google's in IPv6
// (docs.aws.amazon.com/AWSEC2/latest/UserGuide/instancedata-data-retrieval.html,
// cloud.google.com/compute/docs/metadata/querying-metadata).
var metadata = []netip.Prefix{
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("fd00:ec2::/32"),
	netip.MustParsePrefix("fd20:ce::254/128"),
}

// Metadata reports whether ip is one a cloud may answer a machine's metadata at.
func Metadata(ip netip.Addr) bool { return inAny(metadata, ip.Unmap().WithZone("")) }

// allowlisted reports whether ip is in global unicast and outside every block
// there that is not on the internet ([notGlobal6]): the allowlist an IPv6
// address no NAT64 prefix holds is judged by.
func allowlisted(ip netip.Addr) bool {
	return global6.Contains(ip) && !inAny(notGlobal6, ip)
}

// inAny reports whether ip is in one of blocks.
func inAny(blocks []netip.Prefix, ip netip.Addr) bool {
	for _, b := range blocks {
		if b.Contains(ip) {
			return true
		}
	}
	return false
}

// LoopbackHost reports whether host names this machine's loopback interface
// alone: `localhost` or a name under it (RFC 6761 reserves both for loopback,
// in any case), or a loopback address in either family, bracketed or not.
func LoopbackHost(host string) bool {
	host = strings.Trim(host, "[]")
	const suffix = ".localhost"
	if strings.EqualFold(host, "localhost") ||
		(len(host) > len(suffix) && strings.EqualFold(host[len(host)-len(suffix):], suffix)) {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// LoopbackURL reports whether raw is an absolute URL whose host names this
// machine's loopback ([LoopbackHost]): an address no process on another
// machine can dial.
func LoopbackURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && u.Host != "" && LoopbackHost(u.Hostname())
}

// JudgeWritten refuses host, what a proxy would be asked for, where it is an
// address, in any spelling, and not public on the rule's network: with
// [ErrNotPublic], or with the failure that kept it from being judged. A name is
// the proxy's to resolve and passes (ADR-0072); what is neither, and `localhost`
// or a name under it, is refused.
func (r *Rule) JudgeWritten(ctx context.Context, host string) error {
	return judgeWritten(ctx, host, r.Public)
}

// judgeWritten is [Rule.JudgeWritten] under the judgement public. WHAT IS NO
// ADDRESS PASSES ONLY AS A NAME: an address in a spelling netip does not read is
// refused unread, and so is a host no resolver could be asked for, since several
// proxies take `*`, an empty host or a digit beside an invisible character for
// their own machine (measured).
func judgeWritten(ctx context.Context, host string, public judgement) error {
	ip, err := netip.ParseAddr(host)
	if err != nil {
		// As the transport spells it, which writes a digit outside ASCII as one.
		ascii, unreadable := asciiHost(host)
		name := strings.TrimRight(ascii, ".")
		if ip, err = netip.ParseAddr(name); err != nil {
			if unreadable != nil || !isName(name) || LoopbackHost(name) || endsInNumber(name) {
				return fmt.Errorf("%w: %q is no name of a host there", ErrNotPublic, host)
			}
			return nil
		}
	}
	ok, err := public(ctx, ip)
	if err == nil && !ok {
		err = fmt.Errorf("%w: %s", ErrNotPublic, ip)
	}
	return err
}

// spelled converts a host outside ASCII as a lookup does, but for the rule that a
// name holds no underscore, which names in use break.
var spelled = idna.New(idna.MapForLookup(), idna.BidiRule(), idna.StrictDomainName(false))

// asciiHost is host in ASCII, or the failure to write it so.
func asciiHost(host string) (string, error) {
	if strings.IndexFunc(host, func(r rune) bool { return r >= utf8.RuneSelf }) < 0 {
		return host, nil
	}
	return spelled.ToASCII(host)
}

// isName reports whether host holds what a name does and nothing else.
func isName(host string) bool {
	return host != "" && strings.IndexFunc(host, func(r rune) bool {
		return r != '-' && r != '_' && r != '.' && (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z')
	}) < 0
}

// endsInNumber reports whether host's last label is a number, decimal or
// hexadecimal, which no name's is: the URL Standard's test of an IPv4 address.
func endsInNumber(host string) bool {
	last := strings.ToLower(host[strings.LastIndex(host, ".")+1:])
	digits := "0123456789"
	if hex, ok := strings.CutPrefix(last, "0x"); ok {
		last, digits = hex+"0", digits+"abcdef"
	}
	return last != "" && strings.Trim(last, digits) == ""
}
