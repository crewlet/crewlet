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
		if own := mailtext.Owner("somewhere.below." + name); own != name {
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
