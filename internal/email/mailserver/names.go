package mailserver

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/email/mailproof"
)

// Names is who asks the DNS about email, for every part of the engine: the servers that this
// machine is set up with, by Go's own resolver.
//
//   - NOBODY SAID IS NOT NO. An answer is records, or an error that is a *[net.DNSError]:
//     with IsNotFound where there are none, and with IsTemporary where nobody said, which
//     every other failure is. Half an answer is the second, and what there is of it stands
//     beside the error.
//   - Every name is asked for with a dot at its end, so that no search domain of this
//     machine's is tried, whose catch-all entry would answer for the whole internet.
//   - Only names on the internet are asked for ([inside]). Any other is not found.
//
// No error holds the name that was asked for, since a stranger may have chosen it.
func Names() mailproof.Resolver {
	return names{&net.Resolver{PreferGo: true, StrictErrors: true}}
}

// names is [Names] over whoever does the asking, a *[net.Resolver].
type names struct {
	dns interface {
		LookupTXT(ctx context.Context, name string) ([]string, error)
		LookupMX(ctx context.Context, name string) ([]*net.MX, error)
		LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
		LookupAddr(ctx context.Context, addr string) ([]string, error)
	}
}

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

// LookupIPAddr asks for each of the two families by itself. Go's own lookup of both passes
// over a server that refuses to say what there is of one, and the other then looks like all.
func (n names) LookupIPAddr(ctx context.Context, name string) ([]net.IPAddr, error) {
	name, ok := absolute(name)
	if !ok {
		return nil, errNone
	}
	var six []netip.Addr
	var errSix error
	var asked sync.WaitGroup
	asked.Go(func() { six, errSix = settled(n.dns.LookupNetIP(ctx, "ip6", name)) })
	four, err := settled(n.dns.LookupNetIP(ctx, "ip4", name))
	asked.Wait()

	var records []net.IPAddr
	for _, ip := range slices.Concat(four, six) {
		records = append(records, net.IPAddr{IP: ip.AsSlice(), Zone: ip.Zone()})
	}
	switch {
	case isSilence(err):
	case isSilence(errSix):
		err = errSix
	case len(records) > 0:
		err = nil
	}
	return records, err
}

// settled is what an answer comes to for whoever asks [Names].
func settled[T any](records []T, err error) ([]T, error) {
	var said *net.DNSError
	var other *net.AddrError // the hosts file has the name, with addresses of the other family
	known := err == nil || errors.As(err, &said) && !said.Temporary()
	switch {
	case known && len(records) > 0:
		// Beside an error too: Go leaves out the names in an answer that are none.
		return records, nil
	case known && (err == nil || said.IsNotFound), errors.As(err, &other):
		return nil, errNone
	}
	silence := &net.DNSError{Err: "no DNS server answered", IsTemporary: true}
	if said != nil {
		silence.Err, silence.Server = said.Err, said.Server
	}
	return records, silence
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
	is := strings.Contains(name, ".") && !slices.ContainsFunc(inside, func(end string) bool {
		return len(name) >= len(end) && strings.EqualFold(name[len(name)-len(end):], end)
	})
	return name + ".", is
}
