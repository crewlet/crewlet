package mailproof

import (
	"context"
	"errors"
	"net"
	"regexp"
	"slices"

	"blitiri.com.ar/go/spf"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// maxHelo is how long the name of a server may be (RFC 5321 section 4.5.3.1.2). A record
// can write it out some thousand times over (`%{h}`), so a longer one is none.
const maxHelo = 255

// spf is whether the domain of the return address lists the client (RFC 7208). A return
// address that is none, as a notice has, stands for the postmaster of the server that
// says hello (section 2.4).
func (q *questions) spf(ctx context.Context, e Envelope) Proof {
	helo := e.Helo
	if len(helo) > maxHelo {
		helo = ""
	}
	domain, sender := e.From.Domain(), e.From.String()
	if e.From.IsZero() {
		var err error
		if domain, err = mailtext.ParseDomain(helo); err != nil {
			return Proof{Verdict: VerdictNone}
		}
		sender = "postmaster@" + domain
	}
	dns := asker{q, []string{"ip6", "ip4"}}
	if e.Client.Unmap().Is4() {
		dns.networks = []string{"ip4"}
	}
	silent := q.silent
	// Its error says how it came to the result, in words of the record.
	result, _ := spf.CheckHostWithSender(e.Client.AsSlice(), helo, sender, spf.WithContext(ctx), spf.WithResolver(dns))
	if q.silent > silent && (result != spf.Pass || q.turned()) {
		// The library goes on past a silence about the client's own name (section 5.5).
		// A term behind it may still list the client, and then a name could only have
		// been one more. Whatever else it comes to, a name might have made it a pass.
		result = spf.TempError
	}
	return Proof{Domain: domain, Verdict: Verdict(result)}
}

// turning is a term that makes something else than a pass of the client's own name.
var turning = regexp.MustCompile(`(?i) [-~?](ptr|include:)`)

// turned is whether there is such a term in what was read.
func (q *questions) turned() bool {
	for _, r := range q.txt {
		if slices.ContainsFunc(r.records, turning.MatchString) {
			return true
		}
	}
	return false
}

// asker is questions as the SPF library asks them.
type asker struct {
	*questions
	networks []string
}

// LookupIPAddr asks for addresses of the client's own kind, since no other can match it
// (RFC 7208 section 5). But `exists` is about IPv4 for every client (section 5.7), and the
// library does not say which term it asks for, so an IPv6 client takes both.
func (a asker) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	var all []net.IPAddr
	for _, network := range a.networks {
		found, err := a.LookupNetIP(ctx, network, host)
		if errors.Is(err, errSilent) {
			return nil, err
		}
		for _, address := range found {
			all = append(all, net.IPAddr{IP: address.AsSlice()})
		}
	}
	return all, nil
}

// LookupAddr has a silence be an empty answer: to the library both are no name, but only
// the second counts towards the empty ones that a record may have (section 4.6.4), and it
// may have been one.
func (a asker) LookupAddr(ctx context.Context, addr string) ([]string, error) {
	names, _ := a.questions.LookupAddr(ctx, addr) // which counted the silence
	return names, nil
}
