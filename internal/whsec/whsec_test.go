package whsec_test

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/whsec"
)

// A MINTED SECRET IS ONE THE VERIFIER CAN USE. The two halves of this
// package have to meet, and they are the only halves — if minting and
// decoding disagreed, every delivery would fail with a signature mismatch
// and nothing would name the encoding.
func TestAMintedSecretDecodesToItsOwnKey(t *testing.T) {
	t.Parallel()
	secret, err := whsec.Mint()
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	if !strings.HasPrefix(secret, whsec.Prefix) {
		t.Fatalf("minted %q, which carries no %s prefix", secret, whsec.Prefix)
	}
	key, ok := whsec.Key(secret)
	if !ok {
		t.Fatalf("the verifier cannot decode a secret this package minted: %q", secret)
	}
	if len(key) != whsec.KeyBytes {
		t.Errorf("key is %d bytes, want %d", len(key), whsec.KeyBytes)
	}
	// The KEY is the decoded bytes, never the printable form. Keying on the
	// text is the mistake that costs every delivery while looking correct
	// from both ends.
	if string(key) == secret {
		t.Error("the key is the printable secret rather than its decoded bytes")
	}
}

// TWO MINTS DIFFER. A constant would verify every forged delivery in every
// deployment, and there is no other symptom.
func TestTwoMintsDiffer(t *testing.T) {
	t.Parallel()
	first, err := whsec.Mint()
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	second, err := whsec.Mint()
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	if first == second {
		t.Fatal("two mints produced the same secret")
	}
}

// A SECRET NO SENDER CAN SIGN WITH IS REFUSED, whatever is wrong with it: its
// prefix, its encoding or the length of its key. One read anyway would verify
// nothing, or verify against a weaker key than whoever set it believes.
func TestASecretOutsideTheSpecificationIsRefused(t *testing.T) {
	t.Parallel()
	key := make([]byte, whsec.KeyBytes)
	urlSafe := base64.URLEncoding.EncodeToString(bytes.Repeat([]byte{0xfb, 0xff, 0xfe}, 8))
	for name, secret := range map[string]string{
		"empty":                       "",
		"no prefix":                   base64.StdEncoding.EncodeToString(key),
		"a hyphen for the underscore": "whsec-" + base64.StdEncoding.EncodeToString(key),
		"not base64 at all":           whsec.Prefix + "not base64!!",
		"url-safe base64":             whsec.Prefix + urlSafe,
		"the prefix alone":            whsec.Prefix,
	} {
		if key, ok := whsec.Key(secret); ok {
			t.Errorf("%s: %q is read as a key of %d bytes", name, secret, len(key))
		}
	}
	for size, want := range map[int]bool{16: false, 23: false, 24: true, 32: true, 64: true, 65: false} {
		secret := whsec.Prefix + base64.StdEncoding.EncodeToString(make([]byte, size))
		key, ok := whsec.Key(secret)
		if ok != want || ok && len(key) != size {
			t.Errorf("a key of %d bytes: read %v as %d bytes, want %v", size, ok, len(key), want)
		}
	}
}
