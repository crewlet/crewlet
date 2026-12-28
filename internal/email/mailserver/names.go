package mailserver

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/email/mailproof"
)

// Names is who asks the DNS about email, for every part of the engine: the DNS servers of this
// machine ([dnsServers]), and nothing that this machine says of a name by itself ([asker]).
//
//   - NOBODY SAID IS NOT NO. An answer is records, or an error that is a *[net.DNSError]:
//     with IsNotFound where there are none, and with IsTemporary where nobody said, which
//     every other failure is.
//   - Every name is asked for with a dot at its end, so that no search domain of this
//     machine's is tried, whose catch-all entry would answer for the whole internet.
//   - Only names on the internet are asked for ([inside]). Any other is not found.
//
// No error holds the name that was asked for, since a stranger may have chosen it.
func Names() mailproof.Resolver {
	return names{asker{servers: dnsServers, dial: new(net.Dialer).DialContext}}
}

// names is [Names] over whoever does the asking.
type names struct{ dns mailproof.Resolver }

// errNone is that there is no such record.
var errNone error = &net.DNSError{Err: "there is no such record", IsNotFound: true}

func (n names) LookupTXT(ctx context.Context, name string) ([]string, error) {
	name, ok := absolute(name)
	if !ok {
		return nil, errNone
	}
	return settled(n.dns.LookupTXT(ctx, name))
}

func (n names) LookupMX(ctx context.Context, name string) ([]*net.MX, error) {
	name, ok := absolute(name)
	if !ok {
		return nil, errNone
	}
	return settled(n.dns.LookupMX(ctx, name))
}

func (n names) LookupAddr(ctx context.Context, addr string) ([]string, error) {
	return settled(n.dns.LookupAddr(ctx, addr))
}

// LookupNetIP asks for one family of addresses, ip4 or ip6. With both at once, what there is of
// one would look like all where nobody said what there is of the other.
func (n names) LookupNetIP(ctx context.Context, network, name string) ([]netip.Addr, error) {
	name, ok := absolute(name)
	switch {
	case network != "ip4" && network != "ip6":
		return nil, &net.DNSError{Err: "nobody was asked: ask for ip4 or ip6, and never for both at once", IsTemporary: true}
	case !ok:
		return nil, errNone
	}
	return settled(n.dns.LookupNetIP(ctx, network, name))
}

// HasCAA is [asker.HasCAA], for whoever does the asking and can be asked that.
func (n names) HasCAA(ctx context.Context, name string) (bool, error) {
	name, ok := absolute(name)
	if !ok {
		return false, nil
	}
	dns, can := n.dns.(interface {
		HasCAA(ctx context.Context, name string) (bool, error)
	})
	if !can {
		return false, &net.DNSError{Err: "nobody was asked: this resolver knows no CAA record", IsTemporary: true}
	}
	return dns.HasCAA(ctx, name)
}

// settled is what an answer comes to for whoever asks [Names], also one of a resolver with
// words of its own for that there is nothing, or that nobody said.
func settled[T any](records []T, err error) ([]T, error) {
	var said *net.DNSError
	is := errors.As(err, &said)
	switch {
	case err == nil && len(records) > 0:
		return records, nil
	case err == nil, is && said.IsNotFound && !said.Temporary():
		return nil, errNone
	}
	silence := &net.DNSError{Err: "no DNS server answered", IsTemporary: true}
	if is {
		silence.Err, silence.Server = said.Err, said.Server
	}
	return nil, silence
}

func isSilence(err error) bool { return err != nil && !errors.Is(err, errNone) }

// inside are the ends of names that nobody has on the internet, and that somebody may have in
// his own network: to ask for one there is to show a stranger what is in it. They are
// invalid, localhost and test (RFC 6761), local (RFC 6762) with those that its appendix G
// found in use, onion (RFC 7686), home.arpa (RFC 8375), alt (RFC 9476), and mail, which ICANN
// gives to nobody, as corp and home.
var inside = []string{".alt", ".corp", ".home", ".home.arpa", ".internal", ".intranet", ".invalid", ".lan", ".local",
	".localhost", ".mail", ".onion", ".private", ".test"}

// absolute is name with a dot at its end, and whether it can be one on the internet: a name
// of one label is one inside a network too.
func absolute(name string) (string, bool) {
	name = strings.TrimSuffix(name, ".")
	is := strings.Contains(name, ".") && isName(name+".") && !slices.ContainsFunc(inside, func(end string) bool {
		return len(name) >= len(end) && strings.EqualFold(name[len(name)-len(end):], end)
	})
	return name + ".", is
}

// isName is whether name can be one of a server: it has a letter in it, since the four numbers
// of an address are no name, and nothing that [isAsked] lets no name have.
func isName(name string) bool {
	name = strings.ToLower(name)
	return strings.ContainsAny(name, "abcdefghijklmnopqrstuvwxyz") && isAsked(name)
}
