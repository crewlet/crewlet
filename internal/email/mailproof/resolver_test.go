package mailproof_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailproof"
)

// RFC 7208 section 5: an address of the other kind can match nobody, so a DNS server that
// fails for it alone must not matter. And each question costs whoever answers it.
func TestOnlyTheKindOfAddressThatCanMatchIsAskedFor(t *testing.T) {
	records := map[string][]string{"TXT example.com": {"v=spf1 a:mail.example.com -all"}, "A mail.example.com": {client}, "AAAA mail.example.com": {"2606:4700::1"}}
	for address, want := range map[string][]string{
		client:             {"A mail.example.com."},
		"::ffff:" + client: {"A mail.example.com."},
		"2606:4700::1":     {"AAAA mail.example.com.", "A mail.example.com."}, // `exists` is about IPv4 (section 5.7)
	} {
		z := dns(records)
		r := check(t, z, envelope(address, "mail.example.com", "ada@example.com"), letter)
		got := slices.DeleteFunc(z.asked, func(q string) bool { return strings.HasPrefix(q, "TXT ") })
		if r.Proven != mailproof.Yes || !slices.Equal(got, want) {
			t.Errorf("from %s: proven %q after %q, want %q", address, r.Proven, got, want)
		}
	}
}
