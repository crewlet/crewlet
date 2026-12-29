package googleauth_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/googleauth"
)

// EVERY ID THE ENGINE MAKES FITS GOOGLE'S RULE AND NEVER COLLIDES: 6 to 30
// lowercase letters, digits and dashes, one account's distinct from another's
// whose name slugs or is cut alike, from the same name made for something else,
// and from one with no letter to name it by.
func TestEveryAccountIDFitsGooglesRuleAndNeverCollides(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("growth-marketing-lead-", 4)
	ids := map[string]string{
		"a name":                  googleauth.ServiceAccountID("crewlet-", "growth-lead", "agent", "acme/growth-lead"),
		"the same name elsewhere": googleauth.ServiceAccountID("crewlet-", "growth-lead", "agent", "other/growth-lead"),
		"a long name":             googleauth.ServiceAccountID("crewlet-", long, "agent", "acme/"+long),
		"a long name, one more":   googleauth.ServiceAccountID("crewlet-", long+"x", "agent", "acme/"+long+"x"),
		"a name with no letter":   googleauth.ServiceAccountID("crewlet-", "!!", "agent", "acme/!!"),
	}
	seen := map[string]string{}
	for what, id := range ids {
		if len(id) < 6 || len(id) > 30 || strings.Trim(id, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" ||
			strings.HasSuffix(id, "-") || !strings.HasPrefix(id, "crewlet-") {
			t.Errorf("%s: %q is not a service account ID Google accepts", what, id)
		}
		if prior, dup := seen[id]; dup {
			t.Errorf("%s and %s share %q", what, prior, id)
		}
		seen[id] = what
	}
	if !strings.HasPrefix(ids["a name with no letter"], "crewlet-agent-") {
		t.Errorf("a name with no letter is %q, want the fallback in it", ids["a name with no letter"])
	}
}
