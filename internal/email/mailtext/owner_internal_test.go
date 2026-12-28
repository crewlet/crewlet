package mailtext

import (
	"strings"
	"testing"
)

// BELOW A DOMAIN THAT A SERVICE SHARES OUT EACH NAME IS ANOTHER OWNER'S, and whatever that one
// has below it is his. The domain itself, and everybody else's, are what somebody registered.
func TestATenantOwnsTheNameBelowItsService(t *testing.T) {
	t.Parallel()
	for _, name := range strings.Fields(sharedNames) {
		if own := Registered(name); name != strings.ToLower(name) || !IsShared(name) || !IsShared(own) {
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
	for _, name := range []string{"bakery.onmicrosoft.com", "microsoft.com", "example.com", "com", ""} {
		if IsShared(name) {
			t.Errorf("%q is taken for one that a service shares out", name)
		}
	}
}

// A NAME IS WITHIN A DOMAIN WHERE ITS LAST LABELS ARE THAT ONE'S, whole ones: notexample.com has
// nothing to do with example.com.
func TestANameIsWithinADomainByWholeLabels(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		domain, of string
		want       bool
	}{
		{"example.com", "example.com", true},
		{"mail.example.com", "example.com", true},
		{"a.b.Mail.Example.COM", "mail.example.com", true},
		{"mail.example.com", "Example.Com", true},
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
