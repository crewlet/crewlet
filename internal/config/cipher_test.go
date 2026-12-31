package config_test

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/secrets"
)

// The keys in the file open the fleet's own, and live in Tier A, never in the
// store that keeps what they seal. What these pin is that a file with none, or
// with one that is no key, never boots.

func keyMaterial(t *testing.T) string {
	t.Helper()
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(key)
}

// A FILE WITH NO KEYS IS REFUSED, naming the field.
func TestNoKeyringIsRefused(t *testing.T) {
	t.Parallel()
	var none config.Secrets
	if _, err := none.Keyring(); !errors.Is(err, config.ErrMissing) || !strings.Contains(err.Error(), "secrets.keys") {
		t.Fatalf("an empty keyring: err = %v, want ErrMissing naming secrets.keys", err)
	}
}

// EVERY KEY OF THE FILE IS IN ITS KEYRING, and which of them is the active one:
// while one takes the place of another, either opens what the fleet has.
func TestAKeyringHoldsEveryKeyOfTheFile(t *testing.T) {
	t.Parallel()
	one, two := keyMaterial(t), keyMaterial(t)
	file := config.Secrets{ActiveKeyID: "k2", Keys: []config.SecretKey{{ID: "k1", Material: one}, {ID: "k2", Material: two}}}
	ring, err := file.Keyring()
	if err != nil {
		t.Fatal(err)
	}
	if ring.ActiveID != "k2" || len(ring.Keys) != 2 || base64.StdEncoding.EncodeToString(ring.Keys["k1"]) != one ||
		base64.StdEncoding.EncodeToString(ring.Keys["k2"]) != two {
		t.Errorf("the keyring of %v is active under %q and holds %d keys", file, ring.ActiveID, len(ring.Keys))
	}
}

func TestUnusableKeyMaterialRefusesToBoot(t *testing.T) {
	t.Parallel()
	// Booting past it would seal the fleet's own keys under a key nobody can
	// reproduce, and the failure would surface at a later start.
	ring := config.Secrets{
		ActiveKeyID: "k1",
		Keys:        []config.SecretKey{{ID: "k1", Material: "not base64 at all!!"}},
	}
	_, err := ring.Keyring()
	if err == nil {
		t.Fatal("unusable key material was taken")
	}
	if !strings.Contains(err.Error(), "k1") {
		t.Errorf("the error does not name the key: %v", err)
	}
	// The MATERIAL never reaches the message, even when it is nonsense: a
	// key id is a name and key material is a credential, and an error goes
	// to a log.
	if strings.Contains(err.Error(), "not base64 at all") {
		t.Errorf("the error carries the key material: %v", err)
	}
}

func TestKeyMaterialWithACorruptedTailIsRefused(t *testing.T) {
	t.Parallel()
	// The case the length check alone misses, and the reason the decode
	// error is checked rather than discarded: base64 that decodes to a full
	// 32 bytes BEFORE the corruption. Ignoring the error would boot on the
	// valid prefix — a working cipher with the wrong key.
	good := keyMaterial(t)
	ring := config.Secrets{
		ActiveKeyID: "k1",
		Keys:        []config.SecretKey{{ID: "k1", Material: good + "!!!"}},
	}
	if _, err := ring.Keyring(); err == nil {
		t.Fatal("key material with a corrupted tail was accepted, so the " +
			"key is whatever decoded before the corruption")
	}
}

func TestKeyMaterialOfTheWrongLengthIsRefused(t *testing.T) {
	t.Parallel()
	// Valid base64 and not a key. AES-256 needs 32 bytes, and a shorter
	// one is an operator who truncated a paste.
	ring := config.Secrets{
		ActiveKeyID: "k1",
		Keys: []config.SecretKey{{ID: "k1",
			Material: base64.StdEncoding.EncodeToString([]byte("too short"))}},
	}
	if _, err := ring.Keyring(); err == nil {
		t.Fatal("a 9-byte key was accepted as AES-256")
	}
}

// VALIDATION REFUSES THE KEY MATERIAL THE BOOT WOULD, or `crewlet validate`
// prints a clean summary for a key that is not base64, or is base64 of three
// bytes, and the boot then fails. Tier A resolves ${VAR} before it decodes, so
// validation sees the material the boot uses, judged by one decoder in one
// sentence. Each row names the key's
// material field and never carries the material.
//
// The control is the same file holding a 32-byte key.
//
// Mutation: drop the decode from validation and every row validates.
func TestValidationRefusesTheKeyMaterialTheBootWould(t *testing.T) {
	t.Parallel()
	file := func(material string) []byte {
		return []byte("node:\n  roles: [data, seats]\napi:\n  port: 0\n" +
			config.TestStreamYAML +
			"secrets:\n  active_key_id: k1\n  keys:\n    - id: k1\n      material: \"" +
			material + "\"\n")
	}
	for name, material := range map[string]string{
		"not base64":  "not-base64-at-all",
		"three bytes": "AAAA",
		"31 bytes":    base64.StdEncoding.EncodeToString(make([]byte, 31)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := config.ParseBootstrap(file(material), config.EnvOnly())
			if !errors.Is(err, config.ErrShape) {
				t.Fatalf("validation = %v, want the material refused as ErrShape", err)
			}
			for _, says := range []string{"secrets.keys[0].material", `key "k1"`,
				secrets.ErrKeyMaterial.Error(), "crewlet secrets keygen"} {
				if !strings.Contains(err.Error(), says) {
					t.Errorf("the refusal does not say %q: %v", says, err)
				}
			}
			if strings.Contains(err.Error(), material) {
				t.Errorf("the refusal carries the key material: %v", err)
			}
			// THE BOOT SAYS THE SAME, so the command and the node agree.
			ring := config.Secrets{ActiveKeyID: "k1",
				Keys: []config.SecretKey{{ID: "k1", Material: material}}}
			if _, boot := ring.Keyring(); boot == nil ||
				!strings.Contains(boot.Error(), secrets.ErrKeyMaterial.Error()) {
				t.Errorf("the boot refuses it in other words: %v", boot)
			}
		})
	}

	// THE CONTROL: the same file with a key.
	if _, err := config.ParseBootstrap(file(keyMaterial(t)), config.EnvOnly()); err != nil {
		t.Fatalf("the same file with a 32-byte key was refused: %v", err)
	}
}
