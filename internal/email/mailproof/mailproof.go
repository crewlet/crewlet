package mailproof

import (
	"context"
	"net/netip"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// Envelope is what is known of a message beside the message: the connection it came over.
type Envelope struct {
	// Client is the address of the server that brought it.
	Client netip.Addr `json:"client"`
	// Helo is the name that server gave itself.
	Helo string `json:"helo,omitempty" untrusted:"name"`
	// From is the return address, none for `<>`.
	From mailtext.Address `json:"from,omitzero"`
}

// shared is the address space that providers share out inside their networks (RFC 6598).
// The package netip knows the other private ones.
var shared = netip.MustParsePrefix("100.64.0.0/10")

// private is whether address is from inside somebody's network, or is none.
func private(address netip.Addr) bool {
	address = address.Unmap()
	return !address.IsGlobalUnicast() || address.IsPrivate() || shared.Contains(address)
}

// Check finds out who wrote message, which is as it came over SMTP, and what proves it. It
// asks dns at most [MaxQuestions] questions, one after another. Its only error is that of
// ctx, which ends it. All else, a broken message and a silent DNS server among it, is in
// the result.
//
// Its time grows with the length of message, which the caller holds to a limit.
func Check(ctx context.Context, dns Resolver, envelope Envelope, message []byte) (Result, error) {
	if private(envelope.Client) {
		return unread(ReasonPrivateClient), nil
	}
	header, body, err := mailtext.ReadHeader(message)
	r, why := readWriter(header)
	if err != nil {
		why = ReasonBrokenHeader
	}
	if why != "" {
		return unread(why), nil
	}
	lines, _, _ := mailtext.SplitHeader(message) // as they were just read

	q := newQuestions(dns)
	r.Signatures = q.signatures(ctx, header, lines, message[body:])
	a := q.author(ctx, r.Writer.Domain())
	r.DMARC = a.report()
	for i, s := range r.Signatures {
		r.Signatures[i].Aligned = q.aligned(ctx, a, s.Domain, a.record.strictDKIM, s.Verdict.holds() != No)
	}
	// Last, since it can take the most questions, and a stranger's domain says how many.
	r.SPF = q.spf(ctx, envelope)
	r.SPF.Aligned = q.aligned(ctx, a, r.SPF.Domain, a.record.strictSPF, r.SPF.Verdict.holds() != No)
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	return r.sum(q.spent), nil
}
