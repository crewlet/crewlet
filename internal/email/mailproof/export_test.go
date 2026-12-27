package mailproof

import (
	"context"
	"strings"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// Over is the header lines of message that the DKIM library gets to see for the signature
// at line at, which is over the lines called signed.
func Over(message string, at int, signed ...string) string {
	header, _, err := mailtext.ReadHeader([]byte(message))
	if err != nil {
		panic(err)
	}
	lines, _, _ := mailtext.SplitHeader([]byte(message))
	return string(signature{signed: signed}.over(header, lines, at))
}

// SPF is what SPF says of e, whose client may be one that the standards print. Those are
// addresses for documentation, and [Check] takes no message from one.
func SPF(ctx context.Context, dns Resolver, e Envelope) Verdict {
	return newQuestions(dns).spf(ctx, e).Verdict
}

// Organization is the domain that stands for the owner of domain, by the DMARC records
// that dns has.
func Organization(ctx context.Context, dns Resolver, domain string) string {
	found, err := newQuestions(dns).walk(ctx, domain)
	if err != nil {
		panic(err)
	}
	return organization(domain, found)
}

// Verify is the verdict on the signature on top of message, for one who has read that it
// is domain's and over the lines called signed.
func Verify(ctx context.Context, dns Resolver, message, domain string, signed ...string) Verdict {
	return newQuestions(dns).verify(ctx, signature{domain: domain, signed: signed}, strings.NewReader(message))
}
