package nodejoin

import (
	"crypto/hpke"
	"crypto/sha256"
	"fmt"
	"strings"
)

// PublicKeyBytes is how long the public half of a machine's key is.
const PublicKeyBytes = 1216

// sealedFor binds what is sealed to this use of it, and with the join's id to one join.
const sealedFor = "crewlet.node.join.given.v1 "

// kem is how the key that seals is agreed: X25519 together with ML-KEM-768. WHAT CROSSES HERE IS WORTH
// KEEPING for whoever listens, as the company's keys open everything it has, for as long as they stay. So it
// has to hold against a computer that can't be built yet too.
func kem() hpke.KEM { return hpke.MLKEM768X25519() }

// Key is a machine's key pair.
type Key struct{ private hpke.PrivateKey }

// NewKey makes one.
func NewKey() (Key, error) {
	private, err := kem().GenerateKey()
	if err != nil {
		return Key{}, fmt.Errorf("nodejoin: make this machine's key: %w", err)
	}
	return Key{private}, nil
}

// ParseKey reads a key as [Key.Bytes] writes it.
func ParseKey(raw []byte) (Key, error) {
	private, err := kem().NewPrivateKey(raw)
	if err != nil {
		return Key{}, fmt.Errorf("nodejoin: this machine's key: %w", err)
	}
	return Key{private}, nil
}

// Bytes is the whole key, for the file that keeps it until the machine has joined.
func (k Key) Bytes() ([]byte, error) {
	raw, err := k.private.Bytes()
	if err != nil {
		return nil, fmt.Errorf("nodejoin: this machine's key: %w", err)
	}
	return raw, nil
}

// Public is the half that the machine asks with.
func (k Key) Public() []byte { return k.private.PublicKey().Bytes() }

// Open is what was sealed for this key in the join with id.
func (k Key) Open(id string, sealed []byte) ([]byte, error) {
	plain, err := hpke.Open(k.private, hpke.HKDFSHA256(), hpke.AES256GCM(), []byte(sealedFor+id), sealed)
	if err != nil {
		return nil, fmt.Errorf("nodejoin: what this machine was given doesn't open with its key: %w", err)
	}
	return plain, nil
}

// Seal is plain for the machine with public alone, in the join with id.
func Seal(public []byte, id string, plain []byte) ([]byte, error) {
	key, err := kem().NewPublicKey(public)
	if err != nil {
		return nil, fmt.Errorf("nodejoin: a machine's key: %w", err)
	}
	sealed, err := hpke.Seal(key, hpke.HKDFSHA256(), hpke.AES256GCM(), []byte(sealedFor+id), plain)
	if err != nil {
		return nil, fmt.Errorf("nodejoin: seal what a machine is given: %w", err)
	}
	return sealed, nil
}

// ValidPublic refuses what nothing can be sealed to.
func ValidPublic(public []byte) error {
	_, err := Seal(public, "", nil)
	return err
}

// Characters is a public key in eight characters, which the machine and the dashboard both show. THEY TELL
// TWO MACHINES APART AND PROVE NOTHING: whoever makes keys for long enough finds one with the same.
func Characters(public []byte) string {
	sum := sha256.Sum256(public)
	said := strings.ToUpper(letters.EncodeToString(sum[:idBytes]))
	return said[:4] + "-" + said[4:]
}
