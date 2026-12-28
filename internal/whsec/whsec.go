// Package whsec is the Standard Webhooks signing-secret format, and the one
// place that decides what a valid one is.
//
// A secret is `whsec_` followed by STANDARD base64 (padded) over the key, and
// the HMAC key is those DECODED bytes rather than the printable form. A key is
// 24 to 64 bytes long, and one minted here is 32.
//
// # Getting the encoding wrong is silent
//
// A URL-safe payload usually fails a standard decode. A verifier that then
// keyed on the printable string would seem to work, while the sender keyed on
// the decoded bytes: every delivery would be refused with a signature mismatch
// and nothing would name the encoding. So a secret this package cannot decode
// is a secret nothing can verify with, and the caller says so.
package whsec

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"strings"
)

// Prefix marks a Standard Webhooks signing secret.
const Prefix = "whsec_"

// KeyBytes is the length of a key minted here: the output of HMAC-SHA256, past
// which a longer key adds no strength.
const KeyBytes = 32

// The key lengths the Standard Webhooks specification allows a sender.
const (
	MinKeyBytes = 24
	MaxKeyBytes = 64
)

// Key decodes a signing secret to its raw HMAC key, reporting whether it is one
// the specification allows. An empty secret is none: a caller that must tell
// "not configured" from "unusable" looks before it asks.
func Key(secret string) ([]byte, bool) {
	payload, ok := strings.CutPrefix(secret, Prefix)
	if !ok {
		return nil, false
	}
	raw, err := base64.StdEncoding.DecodeString(payload)
	if err != nil || len(raw) < MinKeyBytes || len(raw) > MaxKeyBytes {
		return nil, false
	}
	return raw, true
}

// Mint generates a signing secret.
func Mint() (string, error) {
	raw := make([]byte, KeyBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("whsec: generate a signing secret: %w", err)
	}
	return Prefix + base64.StdEncoding.EncodeToString(raw), nil
}
