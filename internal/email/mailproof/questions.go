package mailproof

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
)

// MaxQuestions is how many DNS questions one message may take. An honest one is far below
// it: measured over 62 well-known domains, SPF and DMARC take seven on average and 12 at
// most, or eight and 18 where the client's address is an IPv6 one, and each signature one
// more. A stranger's can ask for 111 within SPF's own limits, by ten `mx` with ten hosts
// each, and each costs the engine more than it costs him.
const MaxQuestions = 40

// maxRecord is how many bytes a TXT record may take. A longer one is none. The time that
// the SPF library takes for a macro grows with the square of its length: measured, 12 ms
// at 8 KB, and 0.8 s at 64 KB, which is what an answer can hold. The longest key that the
// DKIM library takes, of 8,192 bits, fills 1,427 bytes.
const maxRecord = 8_192

// Resolver answers DNS questions. A *[net.Resolver] is one, and so is whoever asks one on
// this package's behalf. An empty answer, or a *[net.DNSError] with IsNotFound, is that
// there is no such record. Every other error is that nobody answered. Every name ends with
// a dot, and network is ip4 or ip6 and never both, so that each call is one question and
// no answer is half of one: an address that is missing reads like one that is not listed.
//
// An answer may hold names that are none, such as an IP address in place of a mail server's
// name. They are left out, and an answer of nothing else is an empty one. It is no silence:
// it will be the same the next time. An address from inside a network may be left out as well,
// since no client has one, and to a stranger's record it would show what is there.
//
// Each call needs a limit of its own, well under the time that [Check] has. A DNS server
// that is gone does not fail, it says nothing, and would take all of that time alone.
type Resolver interface {
	LookupTXT(ctx context.Context, name string) ([]string, error)
	LookupMX(ctx context.Context, name string) ([]*net.MX, error)
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
	LookupAddr(ctx context.Context, addr string) ([]string, error)
}

// errSilent is that nobody answered. Both libraries know it by its type, and only where
// nothing is wrapped around it. That there is no such record is an empty answer.
var errSilent error = &net.DNSError{Err: "no DNS server answered", IsTemporary: true}

// questions asks what one message takes, each question once, and counts. It is a
// [Resolver] itself.
type questions struct {
	dns   Resolver
	asked int
	// silent counts the times that a question had no answer, each time it came up. spent is
	// whether one had none because there had been too many.
	silent int
	spent  bool

	txt   map[string]reply[string]
	mx    map[string]reply[*net.MX]
	ip    map[string]map[string]reply[netip.Addr] // by network
	names map[string]reply[string]
}

type reply[T any] struct {
	records []T
	err     error
}

func newQuestions(dns Resolver) *questions {
	return &questions{dns: dns, txt: map[string]reply[string]{}, mx: map[string]reply[*net.MX]{},
		ip: map[string]map[string]reply[netip.Addr]{"ip4": {}, "ip6": {}}, names: map[string]reply[string]{}}
}

func (q *questions) LookupTXT(ctx context.Context, name string) ([]string, error) {
	return ask(ctx, q, q.txt, whole(name), func(ctx context.Context, name string) ([]string, error) {
		all, err := q.dns.LookupTXT(ctx, name)
		var records []string
		for _, r := range all {
			if len(r) <= maxRecord {
				records = append(records, r)
			}
		}
		return records, err
	})
}

func (q *questions) LookupMX(ctx context.Context, name string) ([]*net.MX, error) {
	return ask(ctx, q, q.mx, whole(name), q.dns.LookupMX)
}

func (q *questions) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	return ask(ctx, q, q.ip[network], whole(host), func(ctx context.Context, host string) ([]netip.Addr, error) {
		return q.dns.LookupNetIP(ctx, network, host)
	})
}

func (q *questions) LookupAddr(ctx context.Context, addr string) ([]string, error) {
	return ask(ctx, q, q.names, addr, q.dns.LookupAddr)
}

// ask answers one question: from kept where it was asked before, and else from the
// resolver. Its only error is errSilent. An empty name is one that no record can have, and
// takes no question.
func ask[T any](ctx context.Context, q *questions, kept map[string]reply[T], name string,
	lookup func(context.Context, string) ([]T, error),
) ([]T, error) {
	if name == "" {
		return nil, nil
	}
	r, ok := kept[name]
	switch {
	case ok:
	case ctx.Err() != nil:
		r.err = errSilent
	case q.asked == MaxQuestions:
		q.spent = true
		r.err = errSilent
	default:
		q.asked++
		r = settled(lookup(ctx, name))
		kept[name] = r
	}
	if r.err != nil {
		q.silent++
	}
	return r.records, r.err
}

// brokenNames is what a net.Resolver says beside an answer out of which it left names that
// are none. Go has no better sign for it.
const brokenNames = "DNS response contained records which contain invalid names"

// settled is what a resolver's answer comes to: records, none, or silence. Broken names
// are the owner's doing and no silence: what is left without them is the answer, also
// where that is nothing, or a server whose reverse name is an IP address would be asked to
// come back for ever.
func settled[T any](records []T, err error) reply[T] {
	var said *net.DNSError
	var kind *net.AddrError // the hosts file has the name with the other kind of address alone
	byDNS := errors.As(err, &said)
	switch {
	case err == nil, byDNS && said.Err == brokenNames:
		return reply[T]{records: records}
	case byDNS && said.IsNotFound && !said.Temporary(), errors.As(err, &kind):
		return reply[T]{}
	}
	return reply[T]{err: errSilent}
}

// whole is name as it is asked for: in lower case, so that two spellings are one question,
// and with a dot at its end, so that no search domain is tried. It is empty for what no
// name can be, which SPF's macros make out of a stranger's words, and for an IP address
// where a name belongs.
func whole(name string) string {
	name = strings.TrimSuffix(name, ".")
	labels := strings.Split(name, ".")
	if len(name) > 253 || strings.Trim(labels[len(labels)-1], "0123456789") == "" {
		return "" // 255 bytes, one before each label and one for the root (RFC 1035 section 2.3.4)
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || strings.ContainsFunc(label, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_'
		}) {
			return ""
		}
	}
	return strings.ToLower(name) + "."
}
