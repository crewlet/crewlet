package email_test

import (
	"crypto/sha256"
	"regexp"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// A PRIVATE ADDRESS IS ONE THAT EVERY MAIL SERVER CAN WRITE TO, whatever the name is: at most 64
// letters before the @ (RFC 5321, section 4.5.3.1.1). It keeps ten letters that nobody can
// guess, and six where the name leaves no room for more. Two names that are cut short to the
// same letters have two addresses, and so has one name for two hashes.
//
// Mutation: cut no name, leave a long one fewer letters, or let none of the hash in.
func TestAPrivateAddressFitsHoweverLongItsName(t *testing.T) {
	t.Parallel()
	form := regexp.MustCompile(`^[a-z0-9-]+\.[0-9a-hjkmnp-tv-z]{6,10}$`)
	for name, letters := range map[string]int{"maya": 10, strings.Repeat("a", 53): 10, strings.Repeat("a", 54): 9,
		strings.Repeat("a", 57): 6, strings.Repeat("a", 58): 6, strings.Repeat("a", 64): 6} {
		got, err := email.Private(name, sha256.Sum256([]byte(name)), "agents.example.com")
		if err != nil {
			t.Fatalf("%s has none: %v", name, err)
		}
		before, behind, _ := strings.Cut(got.Local(), ".")
		if len(got.Local()) > mailtext.MaxLocal || len(behind) != letters || !strings.HasPrefix(name, before) || !form.MatchString(got.Local()) {
			t.Errorf("%s has %s, want %d letters behind its name", name, got, letters)
		}
	}
	long := strings.Repeat("a", 60)
	seen := map[string]bool{}
	for _, name := range []string{long + "bcde", long + "bcdf", "maya", "ben"} {
		for _, site := range []string{"tool.example.com", "shop.example.com"} {
			got, err := email.Private(name, sha256.Sum256([]byte(name+site)), "agents.example.com")
			if err != nil || seen[got.Key()] {
				t.Errorf("%s has %s at %s, which is another's: %v", name, got, site, err)
			}
			seen[got.Key()] = true
		}
	}
}
