package book

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// The list is asked for the domain that somebody registered, in lower case. A name in it
// that is none, such as mail.example.com, would never be found, and its customers would all
// pay for one of them.
func TestEveryMailServiceIsFoundByItsDomain(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, name := range strings.Fields(serviceNames) {
		if own := Owner("somewhere.below." + name); own != name {
			t.Errorf("%s is not a domain that somebody registered, which is %s", name, own)
		}
		if name != strings.ToLower(name) || !MailService(name) {
			t.Errorf("%s is not found", name)
		}
		if seen[name] {
			t.Errorf("%s is in the list twice", name)
		}
		seen[name] = true
	}
	for _, name := range []string{"example.com", "mail.example.com", "microsoft.com", "google.com", "yahoo.example", ""} {
		if MailService(name) {
			t.Errorf("%q is taken for a mail service", name)
		}
	}
}

// BELOW A DOMAIN THAT A SERVICE SHARES OUT EACH NAME IS ANOTHER OWNER'S, and whatever that one
// has below it is his. The domain itself, and everybody else's, are what somebody registered.
func TestATenantOwnsTheNameBelowItsService(t *testing.T) {
	t.Parallel()
	for _, name := range strings.Fields(sharedNames) {
		if name != strings.ToLower(name) || !shared()[mailtext.Registered(name)] && mailtext.Registered(name) == name {
			t.Errorf("%s is not found", name)
		}
		if got := Owner("mail.bakery." + name); got != "bakery."+name {
			t.Errorf("mail.bakery.%s is %s's", name, got)
		}
	}
	for domain, want := range map[string]string{
		"bakery.onmicrosoft.com":      "bakery.onmicrosoft.com",
		"bakery.mail.onmicrosoft.com": "bakery.mail.onmicrosoft.com",
		"onmicrosoft.com":             "onmicrosoft.com",
		"a.b.example.co.uk":           "example.co.uk",
		"example.com":                 "example.com",
	} {
		if got := Owner(domain); got != want {
			t.Errorf("%s is %s's, want %s's", domain, got, want)
		}
	}
}
