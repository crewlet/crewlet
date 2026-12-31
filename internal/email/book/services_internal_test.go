package book

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// The lists are asked for the domain that somebody registered, in lower case. A name in them
// that is none, such as mail.example.com, would never be found, and its customers would all
// pay for one of them. Nobody is known by a service that hands out addresses either, but those who
// write from there do count together.
//
// Mutation: put a service that hands out addresses back among the mail services, or leave it out of both.
func TestEveryMailServiceIsFoundByItsDomain(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, name := range strings.Fields(aliasNames) {
		if !handsOut(name) || !countsTogether(name) {
			t.Errorf("%s hands out addresses (%t), and all there count together (%t)", name, handsOut(name), countsTogether(name))
		}
	}
	for _, name := range strings.Fields(serviceNames) {
		if handsOut(name) || countsTogether(name) {
			t.Errorf("one customer of %s is one of a crowd", name)
		}
	}
	for _, name := range strings.Fields(serviceNames + aliasNames) {
		want, own := name, mailtext.Owner("somewhere.below."+name)
		if mailtext.IsShared(name) {
			want = "below." + name
		}
		if own != want {
			t.Errorf("somewhere.below.%s is %s's, want %s's", name, own, want)
		}
		if name != strings.ToLower(name) || !MailService(name) {
			t.Errorf("%s is not found", name)
		}
		if seen[name] {
			t.Errorf("%s is in the list twice", name)
		}
		seen[name] = true
	}
	// Below a domain that a service shares out a name can be everybody's all the same: Hushmail has two such.
	for name, together := range map[string]bool{"nym.hush.com": true, "mac.hush.com": false} {
		if own := mailtext.Owner(name); !MailService(own) || countsTogether(own) != together {
			t.Errorf("%s is one customer's (%t), and all there count together (%t)", name, !MailService(own), countsTogether(own))
		}
	}
	for _, name := range []string{"example.com", "mail.example.com", "microsoft.com", "google.com", "yahoo.example", "bakery.hush.com", ""} {
		if MailService(name) || !countsTogether(name) {
			t.Errorf("%q is taken for a mail service", name)
		}
	}
}
