package mailproof

import (
	"context"
	"net/netip"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/httpx"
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

// MaxWait is how long all questions of one proof may take together, beyond which nobody has said.
// RFC 7208 section 4.6.4 would have SPF alone take 20 seconds. But whoever brought the email waits
// meanwhile, and there is more to do with it than this. Whoever has an email proven holds it to that.
const MaxWait = 10 * time.Second

// Check finds out who wrote message, which is as it came over SMTP, and what proves it. It
// asks dns at most [MaxQuestions] questions, one after another, and none once ctx has
// ended. Its only error is that of ctx, where that ended before anybody could tell. A yes or
// a no that is there by then stands, since no answer could undo it. All else, a broken
// message and a silent DNS server among it, is in the result.
//
// Its time grows with the length of message, which the caller holds to a limit.
func Check(ctx context.Context, dns Resolver, envelope Envelope, message []byte) (Result, error) {
	if !httpx.Public(envelope.Client) {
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
	proofs, over := q.signatures(ctx, header, lines, message[body:])
	r.Signatures = proofs
	a := q.author(ctx, r.Writer.Domain())
	r.DMARC = a.report()
	for i, s := range r.Signatures {
		r.Signatures[i].Aligned = q.aligned(ctx, a, s.Domain, a.record.strictDKIM, s.Verdict.holds() != No)
	}
	// Last, since it can take the most questions, and a stranger's domain says how many.
	r.SPF = q.spf(ctx, envelope)
	r.SPF.Aligned = q.aligned(ctx, a, r.SPF.Domain, a.record.strictSPF, r.SPF.Verdict.holds() != No)
	r = r.sum(q.spent)
	if err := ctx.Err(); err != nil && r.Proven == Unknown {
		return Result{}, err
	}
	r.Unproven = r.unproven(header, over)
	return r, nil
}
