package secrets

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/keyring"
)

func testRing(t *testing.T) Keyring {
	t.Helper()
	k1, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	k2, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	return Keyring{ActiveID: "k2", Keys: map[string][]byte{"k1": k1, "k2": k2}}
}

func TestRoundTrip(t *testing.T) {
	t.Parallel()
	c, err := NewCipher(testRing(t))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	const secret = "sk-ant-not-a-real-key"
	token, err := c.Encrypt(secret, AADForVar("ANTHROPIC_API_KEY"))
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if !IsEnvelope(token) {
		t.Errorf("Encrypt produced %q, which is not a recognised envelope", token)
	}
	if strings.Contains(token, secret) {
		t.Error("the envelope contains its own plaintext")
	}
	got, err := c.Decrypt(token, AADForVar("ANTHROPIC_API_KEY"))
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	if got != secret {
		t.Errorf("Decrypt = %q, want %q", got, secret)
	}
}

// TestAADBindsLocation is the property that makes a sealed value
// non-portable: a ciphertext moved to a different field or variable must
// fail to authenticate, so nobody can promote a high-privilege token by
// copying it into a lower-privilege slot.
func TestAADBindsLocation(t *testing.T) {
	t.Parallel()
	c, _ := NewCipher(testRing(t))
	token, _ := c.Encrypt("privileged", AADForVar("ADMIN_TOKEN"))

	if _, err := c.Decrypt(token, AADForVar("READONLY_TOKEN")); !errors.Is(err, ErrDecrypt) {
		t.Errorf("a ciphertext moved between variables decrypted: %v", err)
	}
	if _, err := c.Decrypt(token, AADForDocument); !errors.Is(err, ErrDecrypt) {
		t.Errorf("a variable ciphertext decrypted as a document: %v", err)
	}
}

// TestEveryFailureIsOneError guards against a decryption oracle: an attacker
// probing a config must not be able to tell a wrong key from a wrong field
// from tampered bytes.
func TestEveryFailureIsOneError(t *testing.T) {
	t.Parallel()
	c, _ := NewCipher(testRing(t))
	good, _ := c.Encrypt("value", AADForVar("A"))

	other, _ := NewCipher(testRing(t)) // different key material entirely
	tampered := good[:len(good)-4] + "AAAA"

	for _, tc := range []struct {
		name string
		run  func() (string, error)
	}{
		{"unknown key id", func() (string, error) { return c.Decrypt("enc:v1:nope:AAAA", AADForVar("A")) }},
		{"wrong keyring", func() (string, error) { return other.Decrypt(good, AADForVar("A")) }},
		{"wrong aad", func() (string, error) { return c.Decrypt(good, AADForVar("B")) }},
		{"tampered ciphertext", func() (string, error) { return c.Decrypt(tampered, AADForVar("A")) }},
		{"not an envelope", func() (string, error) { return c.Decrypt("plain", AADForVar("A")) }},
		{"truncated", func() (string, error) { return c.Decrypt("enc:v1:k2:", AADForVar("A")) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := tc.run()
			if !errors.Is(err, ErrDecrypt) {
				t.Errorf("got %v, want ErrDecrypt — failure modes must be indistinguishable", err)
			}
		})
	}
}

// TestRotationKeepsOldCiphertextReadable is why the key id rides in the
// envelope: during a rotation one revision holds values under a mix of keys.
func TestRotationKeepsOldCiphertextReadable(t *testing.T) {
	t.Parallel()
	ring := testRing(t)

	old := Keyring{ActiveID: "k1", Keys: ring.Keys}
	oldCipher, _ := NewCipher(old)
	sealedUnderOld, _ := oldCipher.Encrypt("legacy", AADForVar("V"))

	// Rotate: k2 is now active, k1 remains in the ring.
	rotated, _ := NewCipher(ring)
	got, err := rotated.Decrypt(sealedUnderOld, AADForVar("V"))
	if err != nil || got != "legacy" {
		t.Fatalf("after rotation, old ciphertext = (%q, %v), want (legacy, nil)", got, err)
	}
	fresh, _ := rotated.Encrypt("current", AADForVar("V"))
	if !strings.HasPrefix(fresh, EnvelopePrefix+"k2:") {
		t.Errorf("new value sealed under %q, want the active key", fresh)
	}
}

// A RENEWAL REACHES THE CIPHERS THAT ARE BUILT ALREADY: a node builds each
// once, and the fleet's keys are renewed while it runs. What they seal next is
// under the new key, and what they sealed before still opens.
func TestARenewalReachesTheCiphersThatAreBuiltAlready(t *testing.T) {
	t.Parallel()
	ring := testRing(t)
	live := keyring.NewLive(Keyring{ActiveID: "k1", Keys: map[string][]byte{"k1": ring.Keys["k1"]}})
	c, err := NewCipher(live)
	if err != nil {
		t.Fatal(err)
	}
	files, err := NewStreamSealer(live)
	if err != nil {
		t.Fatal(err)
	}
	value, err := c.Encrypt("legacy", AADForVar("V"))
	if err != nil {
		t.Fatal(err)
	}
	stream := sealAll(t, files, []byte("legacy"), []byte("aad"))
	if c.Holds("k2") {
		t.Fatal("the premise: the ring holds k1 alone before the renewal")
	}

	live.Replace(ring)
	if !c.Holds("k2") {
		t.Error("after the renewal the cipher holds no k2")
	}
	if got, openErr := c.Decrypt(value, AADForVar("V")); openErr != nil || got != "legacy" {
		t.Errorf("a value sealed before the renewal opens as (%q, %v)", got, openErr)
	}
	if got, openErr := openAll(files, stream, []byte("aad")); openErr != nil || string(got) != "legacy" {
		t.Errorf("a stream sealed before the renewal opens as (%q, %v)", got, openErr)
	}
	fresh, err := c.Encrypt("current", AADForVar("V"))
	if err != nil {
		t.Fatal(err)
	}
	if id, _ := EnvelopeKeyID(fresh); id != "k2" {
		t.Errorf("after the renewal a value is sealed under %q, want k2", id)
	}
	if _, id, sealErr := files.Seal(io.Discard, nil); sealErr != nil || id != "k2" || files.ActiveKeyID() != "k2" {
		t.Errorf("after the renewal a stream is sealed under (%q, %v) and said to be under %q, want k2",
			id, sealErr, files.ActiveKeyID())
	}
}

func TestKeyringValidation(t *testing.T) {
	t.Parallel()
	good, _ := GenerateKey()
	for _, tc := range []struct {
		name string
		ring Keyring
	}{
		{"empty", Keyring{}},
		{"no active id", Keyring{Keys: map[string][]byte{"k": good}}},
		{"active key absent", Keyring{ActiveID: "missing", Keys: map[string][]byte{"k": good}}},
		{"short key", Keyring{ActiveID: "k", Keys: map[string][]byte{"k": []byte("too short")}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := NewCipher(tc.ring); err == nil {
				t.Error("NewCipher accepted an unusable keyring; it must fail loudly")
			}
		})
	}
}

// A SEALED CREDENTIAL VALUE IS UNREADABLE UNDER ANY OTHER CREDENTIAL ID.
//
// THE FAILURE THIS BINDING EXISTS FOR is not a stolen key — it is a ciphertext
// MOVED. A person holds several credentials at once: a password, a second
// factor, a machine token or two. With nothing binding a
// sealed value to the credential it belongs to, anybody who can write a row
// can paste one credential's sealed secret over another's and it opens
// perfectly, under the same key, on every node.
func TestASealedVerifierIsUnreadableUnderADifferentCredentialId(t *testing.T) {
	t.Parallel()
	c, err := NewCipher(testRing(t))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	const secret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"

	sealed, err := c.Encrypt(secret, AADForCredential("cred-a", "totp"))
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	if got, err := c.Decrypt(sealed, AADForCredential("cred-a", "totp")); err != nil ||
		got != secret {
		t.Fatalf("the value did not open under its own binding: (%q, %v)", got, err)
	}
	for name, aad := range map[string]string{
		"another credential":  AADForCredential("cred-b", "totp"),
		"another field":       AADForCredential("cred-a", "verifier"),
		"the variable form":   AADForVar("cred-a"),
		"no binding at all":   "",
		"the id concatenated": "iam_credential/cred-atotp",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got, err := c.Decrypt(sealed, aad); err == nil {
				t.Errorf("the value opened as %q under %q", got, aad)
			}
		})
	}
}

// AND THE TWO BINDINGS CANNOT COLLIDE BY CONCATENATION.
//
// A binding built by joining terms with no separator lets one pair of terms
// spell another: `cred-a` + `totp` and `cred-at` + `otp` would be one string,
// so two different credentials' values would be interchangeable.
func TestTheCredentialBindingCannotBeSpelledTwoWays(t *testing.T) {
	t.Parallel()
	if AADForCredential("cred-a", "totp") == AADForCredential("cred-at", "otp") {
		t.Error("two different (credential, field) pairs produce one binding")
	}
	if AADForCredential("a", "b") == AADForVar("a/b") {
		t.Error("a credential binding collides with a secret-store one, so a " +
			"value can be moved between the two estates")
	}
}
