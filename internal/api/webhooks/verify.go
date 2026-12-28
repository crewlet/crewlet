package webhooks

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"strings"
	"sync"
)

// The provider signature scheme: Atlassian's prefixed hex, which Jira and
// Confluence share. The Forge relay verifies an invocation JWT instead
// (forge.go), and a module's file names its own.
//
// It decodes the presented signature and compares BYTES with
// hmac.Equal. Comparing the hex TEXT would be case- and
// padding-sensitive (an uppercase digest would fail an arithmetically correct
// signature) and Go's text comparison is not constant-time.

// verifyAtlassian checks X-Hub-Signature, which Jira and Confluence Data
// Center both send: "sha256=" + hex(HMAC-SHA256(body)).
//
// ONE function for the two, because it is one scheme. Two copies of a
// signature check is how they come to disagree — and the disagreement is
// silent, because each half stays self-consistent.
func verifyAtlassian(body []byte, secret, signature string) bool {
	digest, ok := strings.CutPrefix(signature, "sha256=")
	if !ok {
		return false
	}
	return equalHex(digest, mac(secret, body))
}

// decoy is the key a delivery to a seat with no secret of its own is checked
// against, so the refusal costs what a wrong signature on a real seat costs.
//
// RANDOM PER PROCESS, and never a constant in the source, although the answer
// it produces is discarded either way: this repository is public, and a
// published key that a refactor one day stopped discarding would be a key
// anybody could sign an accepted delivery with.
//
//nolint:gochecknoglobals // a value computed once, not state
var decoy = sync.OnceValue(rand.Text)

func mac(secret string, body []byte) []byte { return macKey([]byte(secret), body) }

func macKey(key, body []byte) []byte {
	h := hmac.New(sha256.New, key)
	h.Write(body)
	return h.Sum(nil)
}

// equalHex decodes a presented hex digest and compares it in constant time.
func equalHex(presented string, want []byte) bool {
	got, err := hex.DecodeString(presented)
	if err != nil {
		return false
	}
	return hmac.Equal(got, want)
}

// verifyToken compares a shared token constant-time.
//
// The check for a provider that CANNOT sign a body: Confluence Cloud delivers
// only what was written into its URL. The token IS the authentication, hence constant-time.
//
// ONE FUNCTION, because a constant-time compare written twice is how one copy
// stops being constant-time.
//
// The body is taken and ignored to fit its neighbours' shape. An empty secret
// never reaches here: [Receiver.authenticate] answers 503 first.
func verifyToken(_ []byte, secret, token string) bool {
	if token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(secret)) == 1
}
