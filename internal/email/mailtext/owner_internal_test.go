package mailtext

import (
	"strings"
	"testing"
)

// BELOW A DOMAIN THAT A SERVICE SHARES OUT EACH NAME IS ANOTHER OWNER'S, and whatever that one
// has below it is his. The domain itself, and everybody else's, are what somebody registered:
// one that a service shares out below its own, such as e.telefonica.net, is the service's.
//
// Mutation: go down from what was registered, and only as long as that is shared out.
func TestATenantOwnsTheNameBelowItsService(t *testing.T) {
	t.Parallel()
	for _, name := range sharedNames {
		if name != strings.ToLower(name) || !IsShared(name) {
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
		"jane.fastmail.com":           "jane.fastmail.com",
		"fastmail.com":                "fastmail.com",
		"bakery.e.telefonica.net":     "bakery.e.telefonica.net",
		"e.telefonica.net":            "telefonica.net",
		"mail.telefonica.net":         "telefonica.net",
		"nyc.rr.com":                  "rr.com", // a region's, and nobody's own
		"a.b.example.co.uk":           "example.co.uk",
		"example.com":                 "example.com",
		"co.uk":                       "co.uk",
		"a..fastmail.com":             "a..fastmail.com",
		"":                            "",
	} {
		if got := Owner(domain); got != want {
			t.Errorf("%s is %s's, want %s's", domain, got, want)
		}
	}
	for _, name := range []string{"bakery.onmicrosoft.com", "microsoft.com", "telefonica.net", "example.com", "com", ""} {
		if IsShared(name) {
			t.Errorf("%q is taken for one that a service shares out", name)
		}
	}
}

// A NAME IS WITHIN A DOMAIN WHERE ITS LAST LABELS ARE THAT ONE'S, whole ones: notexample.com has
// nothing to do with example.com. LETTER FOR LETTER, since whoever asks has both in one spelling: in
// another it is a mistake of the code that hands it on, and shows.
//
// Mutation: compare without case.
func TestANameIsWithinADomainByWholeLabels(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		domain, of string
		want       bool
	}{
		{"example.com", "example.com", true},
		{"mail.example.com", "example.com", true},
		{"a.b.mail.example.com", "mail.example.com", true},
		{"mail.example.com", "Example.com", false},
		{"notexample.com", "example.com", false},
		{"example.com", "mail.example.com", false},
		{"example.com.example.net", "example.com", false},
		{"example.com", "com", true},
		{"example.com", "", false},
		{"", "example.com", false},
		{"", "", false},
	} {
		if got := IsWithin(c.domain, c.of); got != c.want {
			t.Errorf("%q within %q: %t", c.domain, c.of, got)
		}
	}
}
