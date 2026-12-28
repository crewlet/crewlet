package module

import (
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // an HMAC does not rest on what SHA-1 lost ([SHA1])
	"crypto/sha256"
	"crypto/sha512"
	"hash"
	"slices"
)

// Signature is the hash of a text under a secret: what proves a delivery ([Proof]), or
// what shows with a request that its sender has a second secret ([HMAC]).
type Signature struct {
	Hash Hash

	// Value is how the hash is written, {hex} or {base64}, and Signs the text it
	// covers.
	Value Template
	Signs Template
}

// keys read s, whose text names the places of covered.
func (s *Signature) keys(covered spot) keys {
	return keys{
		"hash": func(v at) { s.Hash = oneOf(v, Hashes) },
		"value": func(v at) {
			s.Value = v.template(maxLabel, spot{own: []string{"hex", "base64"}})
			if !s.Value.IsZero() && len(s.Value.Places()) != 1 {
				v.fail("is not one signature: it holds {hex} or {base64}, once")
			}
		},
		"signs": func(v at) { s.Signs = v.template(maxValue, covered) },
	}
}

// HMAC is a signature made for each request ([Auth]).
type HMAC struct {
	Signature

	// Secret is the one place holding the secret.
	Secret Template
}

// hmac reads a hash of one value under another, beside the credential of a request.
func (a at) hmac(s spot) *HMAC {
	var h HMAC
	known := h.keys(s)
	known["secret"] = func(v at) { h.Secret = v.signingSecret(s) }
	a.object(known, "hash", "signs", "secret", "value")
	return &h
}

// signingSecret reads the one place of the secret that something is signed under.
func (a at) signingSecret(s spot) Template {
	s.secrets, s.signs = true, true
	t := a.template(maxLabel, s)
	if _, only := t.Only(); !only && !t.IsZero() {
		a.fail("is not the place of one secret: write that alone, such as {company.signing_secret}")
	}
	return t
}

// Hash is the hash of an HMAC.
type Hash string

// The hashes a vendor's HMAC may use.
const (
	SHA256 Hash = "sha256"
	SHA512 Hash = "sha512"
	// SHA1 is still what some vendors sign with. An HMAC does not rest on
	// what SHA-1 lost.
	SHA1 Hash = "sha1"
)

// Hashes is every one.
var Hashes = []Hash{SHA256, SHA512, SHA1}

// Valid reports whether h is one this build knows.
func (h Hash) Valid() bool { return slices.Contains(Hashes, h) }

// Under is the HMAC of text under secret, nil for a hash this build does not know.
func (h Hash) Under(secret, text string) []byte {
	of := map[Hash]func() hash.Hash{SHA256: sha256.New, SHA512: sha512.New, SHA1: sha1.New}[h]
	if of == nil {
		return nil
	}
	mac := hmac.New(of, []byte(secret))
	mac.Write([]byte(text))
	return mac.Sum(nil)
}
