package mailserver

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/crewlet/crewlet/internal/email/mailproof"
)

// Names is who asks the DNS about email, for every part of the engine: the servers that this
// machine is set up with, by Go's own resolver.
//
//   - NOBODY SAID IS NOT NO. An answer is records, or an error that is a *[net.DNSError]:
//     with IsNotFound where there are none, and with IsTemporary where nobody said, which
//     every other failure is.
//   - Every name is asked for with a dot at its end, so that no search domain of this
//     machine's is tried, whose catch-all entry would answer for the whole internet.
//   - Only names on the internet are asked for ([inside]). Any other is not found.
//   - A DNS server that says nothing is given up after two seconds, and the next one asked.
//
// The hosts file of this machine comes before the DNS for an address, and for the names of
// one. No error holds the name that was asked for, since a stranger may have chosen it.
func Names() mailproof.Resolver {
	return names{resolver((&net.Dialer{Timeout: aServer}).DialContext)}
}

// aServer is the time that one DNS server has to say something: less than half of what a
// question has ([anAnswer]), so that the second one in /etc/resolv.conf has as much, or the
// only one is asked again where a packet was lost. Go would give the first one five seconds,
// and then nobody waits for the second.
const aServer = 2 * time.Second

// resolver is Go's own, which reaches its DNS servers by dial.
func resolver(dial func(ctx context.Context, network, address string) (net.Conn, error)) *net.Resolver {
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		c, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		// It would wait for a silent server to the end of its time, though nobody waits for
		// the answer any more.
		context.AfterFunc(ctx, func() { _ = c.Close() })
		if udp, is := c.(*net.UDPConn); is {
			return overUDP{udp}, nil // Go speaks another way with one that it sees is UDP
		}
		return overTCP{c}, nil
	}}
}

// A connection to a DNS server holds it to [aServer], and its replies to [referral].
type (
	overUDP struct{ *net.UDPConn }
	overTCP struct{ net.Conn }
)

func (c overUDP) SetDeadline(by time.Time) error { return c.UDPConn.SetDeadline(soon(by)) }
func (c overTCP) SetDeadline(by time.Time) error { return c.Conn.SetDeadline(soon(by)) }

// soon is by, but no later than a server has.
func soon(by time.Time) time.Time {
	if most := time.Now().Add(aServer); most.Before(by) {
		return most
	}
	return by
}

func (c overUDP) Read(p []byte) (int, error) {
	n, err := c.UDPConn.Read(p) // a whole reply
	referral(p[:n])
	return n, err
}

// Read fills p, which is as long as a reply, once Go has read how long that is.
func (c overTCP) Read(p []byte) (int, error) {
	n, err := io.ReadFull(c.Conn, p)
	referral(p[:n])
	return n, err
}

// referral makes a failure of a reply that only names others to ask, after which Go asks the
// next server. It has such a one for "there is none" where the reply has an additional record,
// as each has that answers a question with EDNS, which Go's are. A server that does say that
// there is none adds the SOA record of the zone (RFC 2308 section 2.2).
func referral(reply []byte) {
	var p dnsmessage.Parser
	head, err := p.Start(reply)
	if err != nil || head.Authoritative || head.RecursionAvailable || head.RCode != dnsmessage.RCodeSuccess || p.SkipAllQuestions() != nil {
		return
	}
	if _, err = p.AnswerHeader(); !errors.Is(err, dnsmessage.ErrSectionDone) || p.SkipAllAnswers() != nil {
		return
	}
	for {
		about, end := p.AuthorityHeader()
		if errors.Is(end, dnsmessage.ErrSectionDone) {
			reply[3] |= byte(dnsmessage.RCodeServerFailure) // its lowest bits are the code (RFC 1035 section 4.1.1)
			return
		}
		if end != nil || about.Type == dnsmessage.TypeSOA || p.SkipAuthority() != nil {
			return
		}
	}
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

// LookupNetIP asks for one family of addresses, ip4 or ip6. Go would ask for both at once,
// but passes over a server that refuses to say what there is of one, and what there is of
// the other then looks like all.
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

// brokenNames is what Go says beside an answer out of which it left the names that are none.
// It has no better sign for that.
const brokenNames = "DNS response contained records which contain invalid names"

// settled is what an answer comes to for whoever asks [Names]. Names that are none are the
// doing of whoever has the record: what is left without them is the answer, also where that
// is nothing. Else a server whose reverse name is no name would be asked to come back for
// ever.
func settled[T any](records []T, err error) ([]T, error) {
	var said *net.DNSError
	var other *net.AddrError // the hosts file has the name, with addresses of the other family
	if errors.As(err, &said) && said.Err == brokenNames {
		err = nil
	}
	switch {
	case err == nil && len(records) > 0:
		return records, nil
	case err == nil, said != nil && said.IsNotFound && !said.Temporary(), errors.As(err, &other):
		return nil, errNone
	}
	silence := &net.DNSError{Err: "no DNS server answered", IsTemporary: true}
	if said != nil {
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
	is := strings.Contains(name, ".") && !slices.ContainsFunc(inside, func(end string) bool {
		return len(name) >= len(end) && strings.EqualFold(name[len(name)-len(end):], end)
	})
	return name + ".", is
}
