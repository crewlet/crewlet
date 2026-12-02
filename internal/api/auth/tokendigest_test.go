package auth_test

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
)

func digestOf(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// A TOKEN HELD AS ITS DIGEST ADMITS THE TOKEN, as its own login, and refuses
// every other bearer, the digest itself included.
func TestATokenHeldAsItsDigestAdmitsTheTokenAlone(t *testing.T) {
	t.Parallel()
	token := "a-tier-a-token-held-only-as-its-digest"
	g := guard(t, withTokens(
		config.APIToken{ID: "ops", TokenSHA256: digestOf(token)},
		config.APIToken{ID: "ci", Token: "a-tier-a-token-held-as-its-value"},
	))
	res, seen := serve(t, g, "POST", "/agents", "Bearer "+token)
	if res.StatusCode != http.StatusOK || seen != iam.TokenLogin("ops") {
		t.Errorf("the token resolved to %q (%d), want %q", seen, res.StatusCode, iam.TokenLogin("ops"))
	}
	res, seen = serve(t, g, "POST", "/agents", "Bearer a-tier-a-token-held-as-its-value")
	if res.StatusCode != http.StatusOK || seen != iam.TokenLogin("ci") {
		t.Errorf("the value-held token resolved to %q (%d)", seen, res.StatusCode)
	}
	for _, wrong := range []string{"", token + "x", strings.ToUpper(token), token[1:], digestOf(token)} {
		res, seen := serve(t, g, "POST", "/agents", "Bearer "+wrong)
		if res.StatusCode != http.StatusUnauthorized || seen != "" {
			t.Errorf("%q authenticated as %q (%d)", wrong, seen, res.StatusCode)
		}
	}
}

// A BEARER UNDER THE TOKEN FLOOR OR IN THE ASSISTANT GRANT'S SHAPE IS NEVER
// ADMITTED BY A DIGEST, which config would have refused as a token value.
func TestADigestNeverAdmitsWhatConfigWouldRefuseAsAToken(t *testing.T) {
	t.Parallel()
	for _, weak := range []string{"short", iam.AssistBearerPrefix + "long-enough-to-pass-the-token-floor"} {
		g := guard(t, withTokens(config.APIToken{ID: "ops", TokenSHA256: digestOf(weak)}))
		res, seen := serve(t, g, "POST", "/agents", "Bearer "+weak)
		if res.StatusCode != http.StatusUnauthorized || seen != "" {
			t.Errorf("%q authenticated as %q (%d)", weak, seen, res.StatusCode)
		}
	}
}
