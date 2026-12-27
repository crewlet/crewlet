package mailproof

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
)

// MaxQuestions is how many DNS questions one message may take. An honest one is far below
// it: measured over 59 well-known domains, SPF and DMARC take seven on average and 13 at
// most, and each signature one more. A stranger's can ask for 111 within SPF's own limits,
// by ten `mx` with ten hosts each, and each costs the engine more than it costs him.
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
// Each call needs a limit of its own, well under the time that [Check] has. A DNS server
// that is gone does not fail, it says nothing, and would take all of that time alone.
type Resolver interface {
	LookupTXT(ctx context.Context, name string) ([]string, error)
	LookupMX(ctx context.Context, name string) ([]*net.MX, error)
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
	LookupAddr(ctx context.Context, addr string) ([]string, error)
}

// errNone and errSilent are the two ways to have no record: there is none, and nobody
// said. Both libraries tell them apart by this type, and only where nothing is wrapped
// around it.
var (
	errNone   error = &net.DNSError{Err: "there is no such record", IsNotFound: true}
	errSilent error = &net.DNSError{Err: "no DNS server answered", IsTemporary: true}
)

// questions asks what one message takes, each question once, and counts. It is a
// [Resolver] itself.
type questions struct {
	dns   Resolver
	asked int
	// silent is how often there was no answer, for a question that came up twice both
	// times. spent is whether one of them had none because there were too many.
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
// resolver. Its error is errNone or errSilent. An empty name is one that no record can
// have, and takes no question.
func ask[T any](ctx context.Context, q *questions, kept map[string]reply[T], name string,
	lookup func(context.Context, string) ([]T, error),
) ([]T, error) {
	if name == "" {
		return nil, errNone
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
	if errors.Is(r.err, errSilent) {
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
	if errors.As(err, &said) && said.Err == brokenNames {
		err = nil
	}
	switch {
	case err == nil && len(records) > 0:
		return reply[T]{records: records}
	case err == nil, said != nil && said.IsNotFound && !said.Temporary(), errors.As(err, &kind):
		return reply[T]{err: errNone}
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
