package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
)

// A DIGEST NEVER ADMITS A BEARER CONFIG WOULD REFUSE AS A TOKEN: one in the
// assistant grant's shape, which the request path diverts before it gets
// here, and one carrying whitespace. Asserted on entry itself, so neither
// rests on the caller. Mutation: drop either check and its case matches.
func TestADigestEntryAdmitsNoBearerConfigWouldRefuse(t *testing.T) {
	t.Parallel()
	for name, bearer := range map[string]string{
		"assistant grant": iam.AssistBearerPrefix + "long-enough-to-pass-the-token-floor",
		"whitespace":      "a tier a token with spaces of enough length",
	} {
		sum := sha256.Sum256([]byte(bearer))
		g := &Guard{tokens: map[string]config.APIToken{
			"ops": {ID: "ops", TokenSHA256: hex.EncodeToString(sum[:])},
		}}
		if entry, ok := g.entry(bearer); ok {
			t.Errorf("%s: the bearer matched %q", name, entry.ID)
		}
	}
	// The control: the same entry admits a bearer config takes.
	good := "a-tier-a-token-held-only-as-its-digest"
	sum := sha256.Sum256([]byte(good))
	g := &Guard{tokens: map[string]config.APIToken{"ops": {ID: "ops", TokenSHA256: hex.EncodeToString(sum[:])}}}
	if _, ok := g.entry(good); !ok {
		t.Error("a bearer config takes was refused")
	}
}
