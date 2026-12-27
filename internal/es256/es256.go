// Package es256 signs JSON Web Tokens with a P-256 key (RFC 7518's ES256), for
// whoever takes a token the engine signs itself: App Store Connect signs every
// request with a team key, Apple Ads a client secret, the sign-in issuer an
// invitation's request object (internal/api/authapi), and a browser's push
// service every message (internal/webpush). Each names its type in the header,
// so no token of one kind passes as another's.
//
// A leaf of the standard library. The private key is read from one PEM block,
// PKCS #8 (App Store Connect's .p8 file) or SEC 1 (the `EC PRIVATE KEY` OpenSSL
// writes, which Apple Ads asks for), or derived from a secret its caller holds
// ([Derive]), held only in memory, and never written anywhere. Its public half
// is published as a JSON Web Key Set ([KeySet]) whose key ids are the keys' own
// thumbprints.
package es256

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// ErrNotP256 is a value that is not one PEM block holding a P-256 key.
var ErrNotP256 = errors.New("es256: not one PKCS #8 or SEC 1 PEM block holding a P-256 private key")

// NewKey makes a P-256 key and answers it as PKCS #8 in PEM, which [ParseKey] reads.
func NewKey() (string, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", fmt.Errorf("es256: making a key: %w", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", fmt.Errorf("es256: writing a key: %w", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), nil
}

// ParseKey reads one PEM private key holding a P-256 key: PKCS #8 (`BEGIN
// PRIVATE KEY`), as App Store Connect's .p8 file and the engine's minted keys
// are, or SEC 1 (`BEGIN EC PRIVATE KEY`), as `openssl ecparam -genkey` writes
// Apple Ads' key. Text around the block is refused, so a paste of two keys is
// not one.
func ParseKey(value string) (*ecdsa.PrivateKey, error) {
	block, rest := pem.Decode([]byte(NormalisePEM(value)))
	if block == nil || strings.TrimSpace(string(rest)) != "" {
		return nil, ErrNotP256
	}
	var key *ecdsa.PrivateKey
	switch block.Type {
	case "PRIVATE KEY":
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, ErrNotP256
		}
		key, _ = parsed.(*ecdsa.PrivateKey)
	case "EC PRIVATE KEY":
		parsed, err := x509.ParseECPrivateKey(block.Bytes)
		if err != nil {
			return nil, ErrNotP256
		}
		key = parsed
	}
	if key == nil || key.Curve != elliptic.P256() {
		return nil, ErrNotP256
	}
	return key, nil
}

// pemArmour is one PEM block, its line breaks any or none: its BEGIN type, its
// body, and its END type. Compiled at first use, not at init (setup's shape.go
// says why).
var pemArmour = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`-----BEGIN ([A-Z0-9 ]+)-----([A-Za-z0-9+/=\s]*)-----END ([A-Z0-9 ]+)-----`)
})

// NormalisePEM is value's PEM blocks written as [pem.Encode] writes them, each
// body re-wrapped at 64 characters, whatever line breaks the value arrived with,
// and trimmed as every stored value is.
//
// A ONE-LINE BOX STRIPS LINE BREAKS: a .p8 file pasted into a password input
// reaches the engine as `-----BEGIN PRIVATE KEY-----MIGT...-----END PRIVATE
// KEY-----`, which [pem.Decode] refuses, and some tools flatten them to spaces.
// Base64 holds no whitespace, so dropping it from the body loses nothing.
// Anything else is returned as it came, for the parser to refuse: text around
// or between the blocks, a body holding headers (an encrypted key), or a BEGIN
// and END that disagree.
func NormalisePEM(value string) string {
	value = strings.TrimSpace(value)
	found := pemArmour().FindAllStringSubmatchIndex(value, -1)
	if len(found) == 0 {
		return value
	}
	blocks := make([]string, 0, len(found))
	last := 0
	for _, m := range found {
		if strings.TrimSpace(value[last:m[0]]) != "" {
			return value
		}
		kind, body, end := value[m[2]:m[3]], value[m[4]:m[5]], value[m[6]:m[7]]
		if kind != end {
			return value
		}
		body = strings.Join(strings.Fields(body), "")
		lines := []string{"-----BEGIN " + kind + "-----"}
		for len(body) > 64 {
			lines = append(lines, body[:64])
			body = body[64:]
		}
		if body != "" {
			lines = append(lines, body)
		}
		blocks = append(blocks, strings.Join(append(lines, "-----END "+kind+"-----"), "\n"))
		last = m[1]
	}
	if strings.TrimSpace(value[last:]) != "" {
		return value
	}
	return strings.Join(blocks, "\n")
}

// deriveTries bounds [Derive]: a random 256-bit value lands past P-256's order
// about once in 2^32, so each further try is a one in 2^32 event.
const deriveTries = 4

// Derive is the key whose scalar is the 32 bytes seed gives, asked again under
// the next try in the rare case they are not one. One seed is always one key,
// so a node holding the secret holds the key with nothing stored beside it.
func Derive(seed func(try int) []byte) (*ecdsa.PrivateKey, error) {
	for try := range deriveTries {
		if key, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), seed(try)); err == nil {
			return key, nil
		}
	}
	return nil, fmt.Errorf("es256: the secret derives no P-256 key in %d tries", deriveTries)
}

// Sign is a compact JWS of claims under key, its header naming kid and typ,
// signed as RFC 7518's fixed-width r || s, never ASN.1, which every verifier of
// these tokens refuses. An empty kid is left out: a verifier handed the key
// itself, as a push service is, has none to look up.
func Sign(key *ecdsa.PrivateKey, kid, typ string, claims any) (string, error) {
	named := map[string]string{"alg": "ES256", "typ": typ}
	if kid != "" {
		named["kid"] = kid
	}
	header, err := json.Marshal(named)
	if err != nil {
		return "", fmt.Errorf("es256: encode the header: %w", err)
	}
	body, err := json.Marshal(claims)
	if err != nil {
		return "", fmt.Errorf("es256: encode the claims: %w", err)
	}
	input := b64(header) + "." + b64(body)
	digest := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return "", fmt.Errorf("es256: sign: %w", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return input + "." + b64(sig), nil
}

// JWK is the public half of a P-256 key as RFC 7517 names its members, in the
// lexicographic order RFC 7638's thumbprint hashes them.
type JWK struct {
	Crv string `json:"crv"`
	Kty string `json:"kty"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// ErrNotP256Public is a public key that is not a point on P-256.
var ErrNotP256Public = errors.New("es256: not a P-256 public key")

// PublicJWK is key's public half, its coordinates padded to the curve's 32
// bytes as RFC 7518 requires.
func PublicJWK(key *ecdsa.PublicKey) (JWK, error) {
	if key == nil || key.Curve != elliptic.P256() {
		return JWK{}, ErrNotP256Public
	}
	raw, err := key.Bytes()
	// AN UNCOMPRESSED POINT: 0x04, then X and Y at 32 bytes each.
	if err != nil || len(raw) != 65 || raw[0] != 4 {
		return JWK{}, ErrNotP256Public
	}
	return JWK{Crv: "P-256", Kty: "EC", X: b64(raw[1:33]), Y: b64(raw[33:])}, nil
}

// Thumbprint is the key's RFC 7638 thumbprint, base64url over SHA-256: the key
// id a token signed with it names and a key set lists it under.
func (k JWK) Thumbprint() (string, error) {
	canonical, err := json.Marshal(k)
	if err != nil {
		return "", fmt.Errorf("es256: encode the key for its thumbprint: %w", err)
	}
	sum := sha256.Sum256(canonical)
	return b64(sum[:]), nil
}

// keySetMember is one key of a [KeySet]: its public half, then how it is used
// and the id it is named by.
type keySetMember struct {
	JWK
	Alg string `json:"alg"`
	Use string `json:"use"`
	Kid string `json:"kid"`
}

// KeySet is the JSON Web Key Set (RFC 7517 section 5) publishing keys as ES256
// signing keys, in the order given, each named by its [JWK.Thumbprint]. NEVER
// A PRIVATE HALF: the set is built from the public points alone.
func KeySet(keys ...*ecdsa.PublicKey) ([]byte, error) {
	members := make([]keySetMember, 0, len(keys))
	for _, key := range keys {
		jwk, err := PublicJWK(key)
		if err != nil {
			return nil, err
		}
		kid, err := jwk.Thumbprint()
		if err != nil {
			return nil, err
		}
		members = append(members, keySetMember{JWK: jwk, Alg: "ES256", Use: "sig", Kid: kid})
	}
	return json.Marshal(struct {
		Keys []keySetMember `json:"keys"`
	}{Keys: members})
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }
