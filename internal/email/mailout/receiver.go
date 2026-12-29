package mailout

import (
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/unseen"
)

// AddressFaults is what keeps an email from the address that its agent chose, as [Faults] is of its
// words. IT IS FOR AN EMAIL THAT BEGINS A CONVERSATION: an answer goes to whoever wrote, and a
// colleague's address comes from the accounts.
//
// An address tells whoever has it all of itself, and the DNS what stands behind the @. So it has to
// stand in something given, whole and letter for letter, as a link has to. AND IT HOLDS NO SECRET, WHEREVER IT
// STANDS: another agent may have asked for the email, and a tool may give back what it was given. Whatever
// case it is in, since a domain is in small letters. A login or a host that the company keeps among its
// secrets is none in an address that ends in it: whoever is written to there has it.
func AddressFaults(to mailtext.Address, given []email.Source, secrets []string) []string {
	address, theirs := to.Key(), mailtext.Registered(to.Domain())
	isTold := func(secret string) bool {
		secret = strings.ToLower(secret)
		return strings.Contains(address, secret) && (!strings.HasSuffix(address, secret) || !strings.Contains(secret, theirs))
	}
	hasShape := func(as string) bool { return shapeAt(as) < len(as) }
	switch {
	case slices.ContainsFunc(secrets, isTold), hasShape(to.String()), hasShape(strings.ToUpper(address)):
		return []string{"A password, a key or a token stands in the address in `to`. Nobody gets one by email, so write to an " +
			"address without it."}
	case !slices.ContainsFunc(given, func(from email.Source) bool {
		shown, _ := mailtext.Shown(from.Text)
		return to.StandsIn(from.Text) || to.StandsIn(unseen.WithoutAny(shown))
	}):
		return []string{"The address in `to` stands in nothing that Crewlet has seen you read since this run began or last waited. " +
			"Write the one that does, letter for letter, or read what has it again. If Crewlet can't see that, quote the place as a " +
			"source."}
	}
	return nil
}
