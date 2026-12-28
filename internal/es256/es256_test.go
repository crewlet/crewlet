package es256_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/es256"
)

func pemOf(t *testing.T, key any) string {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

// A token verifies under the key's public half with a fixed-width signature,
// and names its key and algorithm; only one PKCS#8 P-256 block is a key.
//
// Mutation: sign ASN.1, or accept a P-384 or RSA key, and a vendor refuses
// every token, or a key of another curve is taken for one.
func TestATokenVerifiesUnderItsKeysPublicHalf(t *testing.T) {
	t.Parallel()
	priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	key, err := es256.ParseKey(pemOf(t, priv))
	if err != nil {
		t.Fatal(err)
	}
	tok, err := es256.Sign(key, "ABC123DEFG", "JWT", map[string]any{"aud": "https://api.example.com", "exp": 2})
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(tok, ".")
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if len(sig) != 64 || !ecdsa.Verify(&priv.PublicKey, digest[:], new(big.Int).SetBytes(sig[:32]),
		new(big.Int).SetBytes(sig[32:])) {
		t.Fatalf("the token does not verify: %s", tok)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[0])
	var header map[string]string
	if err := json.Unmarshal(raw, &header); err != nil || header["alg"] != "ES256" || header["kid"] != "ABC123DEFG" ||
		header["typ"] != "JWT" {
		t.Errorf("the header is %v (%v)", header, err)
	}
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	rsaKey, _ := rsa.GenerateKey(rand.Reader, 1024)
	for name, bad := range map[string]string{"P-384": pemOf(t, p384), "RSA": pemOf(t, rsaKey),
		"two keys": pemOf(t, priv) + pemOf(t, priv), "not PEM": "MIG...", "empty": ""} {
		if _, err := es256.ParseKey(bad); err == nil {
			t.Errorf("%s read as a P-256 key", name)
		}
	}
}

// A token whose verifier is handed the key itself names none: an empty key id
// is left out, never sent as an empty one.
//
// Mutation: write the empty id, and a push service is told of a key that has no
// name.
func TestATokenWithNoKeyIDNamesNone(t *testing.T) {
	t.Parallel()
	priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tok, err := es256.Sign(priv, "", "JWT", map[string]any{"exp": 2})
	if err != nil {
		t.Fatal(err)
	}
	head, _, _ := strings.Cut(tok, ".")
	if raw, _ := base64.RawURLEncoding.DecodeString(head); string(raw) != `{"alg":"ES256","typ":"JWT"}` {
		t.Errorf("the header is %s", raw)
	}
}

// One secret derives one key, asked again only where its value is no scalar of
// the curve, and never for ever.
//
// Mutation: take the first value whatever it is, and one secret in 2^32 leaves
// a company with no key.
func TestASecretDerivesOneKey(t *testing.T) {
	t.Parallel()
	past := bytes.Repeat([]byte{0xff}, 32) // past the curve's order
	good := bytes.Repeat([]byte{7}, 32)
	want, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), good)
	if err != nil {
		t.Fatal(err)
	}
	var tries []int
	got, err := es256.Derive(func(try int) []byte {
		tries = append(tries, try)
		if try < 2 {
			return past
		}
		return good
	})
	if err != nil || !got.Equal(want) || !slices.Equal(tries, []int{0, 1, 2}) {
		t.Errorf("derived %v on tries %v (%v)", got, tries, err)
	}
	if _, err := es256.Derive(func(int) []byte { return past }); err == nil {
		t.Error("a secret with no scalar in it derived a key")
	}
}

func sec1Of(t *testing.T, key *ecdsa.PrivateKey) string {
	t.Helper()
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}))
}

// An OpenSSL `EC PRIVATE KEY` (SEC 1), as Apple Ads asks a person to make,
// reads as the same P-256 key its PKCS #8 form does; SEC 1 of another curve,
// a SEC 1 body under the PKCS #8 label and two blocks are refused.
//
// Mutation: drop the SEC 1 case, and an Apple Ads key never reads; parse SEC 1
// without the curve check, and a P-384 key is taken for one.
func TestASEC1KeyReadsAsItsP256Key(t *testing.T) {
	t.Parallel()
	priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	key, err := es256.ParseKey(sec1Of(t, priv))
	if err != nil || !key.Equal(priv) {
		t.Fatalf("a SEC 1 P-256 key read as %v (%v)", key, err)
	}
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	der, _ := x509.MarshalECPrivateKey(priv)
	mislabelled := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	for name, bad := range map[string]string{"SEC 1 P-384": sec1Of(t, p384), "SEC 1 under the PKCS #8 label": mislabelled,
		"two SEC 1 keys": sec1Of(t, priv) + sec1Of(t, priv)} {
		if _, err := es256.ParseKey(bad); err == nil {
			t.Errorf("%s read as a P-256 key", name)
		}
	}
}

// flatten is pemText as a one-line box or a copy leaves it: every line break
// replaced with sep.
func flatten(pemText, sep string) string {
	return strings.Join(strings.Fields(pemText), sep)
}

// A key whose line breaks a one-line box dropped, or a copy turned into
// spaces or CRLF, is the same key; flattening never makes a non-key one.
//
// Mutation: parse without NormalisePEM, and every flattened case is refused;
// let it drop text around a block, and a key with a note beside it is taken.
func TestAKeyWhoseLineBreaksWereFlattenedIsTheSameKey(t *testing.T) {
	t.Parallel()
	priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	whole := pemOf(t, priv)
	for name, value := range map[string]string{
		"no breaks": strings.ReplaceAll(whole, "\n", ""),
		"spaces":    flatten(whole, " "),
		"CRLF":      strings.ReplaceAll(whole, "\n", "\r\n"),
		"as issued": whole,
	} {
		key, err := es256.ParseKey(value)
		if err != nil || !key.Equal(priv) {
			t.Errorf("%s: %v", name, err)
		}
		if got := es256.NormalisePEM(value); got != strings.TrimSpace(whole) {
			t.Errorf("%s: normalised to %q, want %q", name, got, whole)
		}
	}
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	for name, bad := range map[string]string{
		"P-384":      strings.ReplaceAll(pemOf(t, p384), "\n", ""),
		"two keys":   strings.ReplaceAll(whole+whole, "\n", ""),
		"note first": "my key " + strings.ReplaceAll(whole, "\n", ""),
		"cut short":  strings.ReplaceAll(whole[:len(whole)-40], "\n", ""),
		"mismatched": strings.Replace(strings.ReplaceAll(whole, "\n", ""), "END PRIVATE", "END EC PRIVATE", 1),
	} {
		if _, err := es256.ParseKey(bad); err == nil {
			t.Errorf("%s: a flattened non-key was taken for a P-256 key", name)
		}
	}
}

// A KEY SET PUBLISHES EACH KEY'S PUBLIC HALF AS AN ES256 SIGNING KEY, named by
// its RFC 7638 thumbprint, in the order given: the coordinates padded to 32
// bytes, no private member, and the id a token signed with it names.
//
// Mutation: hash the members in another order, publish `d`, or name a key by
// anything but its thumbprint, and this goes red.
func TestAKeySetPublishesEachPublicHalfNamedByItsThumbprint(t *testing.T) {
	t.Parallel()
	first, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	second, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	set, err := es256.KeySet(&first.PublicKey, &second.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Keys []map[string]string `json:"keys"`
	}
	if err := json.Unmarshal(set, &doc); err != nil || len(doc.Keys) != 2 {
		t.Fatalf("the set is %s (%v)", set, err)
	}
	for i, key := range []*ecdsa.PrivateKey{first, second} {
		got := doc.Keys[i]
		raw, _ := key.PublicKey.Bytes()
		x, y := base64.RawURLEncoding.EncodeToString(raw[1:33]), base64.RawURLEncoding.EncodeToString(raw[33:])
		canonical := `{"crv":"P-256","kty":"EC","x":"` + x + `","y":"` + y + `"}`
		sum := sha256.Sum256([]byte(canonical))
		kid := base64.RawURLEncoding.EncodeToString(sum[:])
		if len(got) != 7 || got["kty"] != "EC" || got["crv"] != "P-256" || got["x"] != x || got["y"] != y ||
			got["alg"] != "ES256" || got["use"] != "sig" || got["kid"] != kid {
			t.Errorf("key %d is %v, want its public half named %s", i, got, kid)
		}
		jwk, err := es256.PublicJWK(&key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := jwk.Thumbprint(); err != nil || got != kid {
			t.Errorf("key %d's thumbprint is %q (%v), want %s", i, got, err, kid)
		}
	}
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if _, err := es256.KeySet(&p384.PublicKey); !errors.Is(err, es256.ErrNotP256Public) {
		t.Errorf("a P-384 key was answered %v, want ErrNotP256Public", err)
	}
}
