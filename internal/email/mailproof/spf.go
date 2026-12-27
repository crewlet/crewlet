package mailproof

import (
	"context"

	"blitiri.com.ar/go/spf"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// The questions SPF may take, by RFC 7208 section 4.6.4: terms that ask the DNS, and
// answers that there is nothing.
const (
	maxSPFLookups = 10
	maxSPFVoid    = 2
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
	silent := q.silent
	// Its error says how it came to the result, in words of the record.
	result, _ := spf.CheckHostWithSender(e.Client.AsSlice(), helo, sender, spf.WithContext(ctx), spf.WithResolver(q),
		spf.OverrideLookupLimit(maxSPFLookups), spf.OverrideVoidLookupLimit(maxSPFVoid))
	if q.silent > silent {
		// The library goes on past a silence about the client's own name (section 5.5),
		// and what it comes to then may be a pass or a fail that the answer would have
		// turned around.
		result = spf.TempError
	}
	return Proof{Domain: domain, Verdict: Verdict(result)}
}
