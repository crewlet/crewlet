package mailout

import (
	"math"
	"strings"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/redact"
)

// AddressFaults is what keeps an email from the address that its agent chose, as [Faults] is of its
// words. IT IS FOR AN EMAIL THAT BEGINS A CONVERSATION: an answer goes to whoever wrote, and a
// colleague's address comes from the accounts.
//
// An address tells whoever has it all of itself, and the DNS what stands behind the @. So it has to
// stand in something given, whole and letter for letter, as a link has to. ONE THAT THE ENGINE SAW THE
// AGENT READ IS SOMEBODY'S ADDRESS, also where the company keeps it among its secrets, as many a login
// is one. One that only the agent says it read is held to the rules about secrets as well. A secret is
// looked for in whatever case, since a domain is in small letters.
func AddressFaults(to mailtext.Address, given []email.Source, secrets []string) []string {
	quoted := false
	for _, from := range given {
		shown, _ := mailtext.Shown(from.Text)
		if !to.StandsIn(from.Text) && !to.StandsIn(allSeen(shown)) {
			continue
		}
		if from.Seen {
			return nil
		}
		quoted = true
	}
	small := make([]string, len(secrets))
	for i, secret := range secrets {
		small[i] = strings.ToLower(secret)
	}
	address := to.String()
	switch held := redact.NewKnown(small, math.MaxInt); {
	case min(shapeAt(address), heldAt(to.Key(), held)) < len(address):
		return []string{"A password, a key or a token stands in the address in `to`. Nobody gets one by email, so write to an " +
			"address without it. If it is none, read what has the address again with one of Crewlet's tools."}
	case !quoted:
		return []string{"The address in `to` stands in nothing that Crewlet has seen you read since this run began or last waited. " +
			"Write the one that does, letter for letter, or read what has it again. If Crewlet can't see that, quote the place as a " +
			"source."}
	}
	return nil
}
