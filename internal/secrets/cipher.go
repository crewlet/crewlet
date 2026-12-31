// Package secrets seals configuration secrets at rest.
//
// ONE KEYRING, TWO SHAPES OF SEALED VALUE: a Cipher, which seals a value into
// a self-describing envelope, used both for whole-document company-config
// encryption and for the per-variable secret store; and a [StreamSealer],
// which seals a value too large to hold whole while it streams, in
// authenticated chunks (stream.go says why a second format exists). Everything
// here is about the KEYRING and the two formats; nothing here reads a value.
// It imports nothing of the engine but internal/envref, internal/keyring,
// internal/redact and internal/words, so internal/config can depend on it.
//
// # Where ${VAR} resolution lives, and why not here
//
// Not in this package. The chain that answers a reference — the secret store
// first, the process environment behind it, so a rotated secret beats a stale
// `.env` — is `config.Resolver`, because resolution is a CONFIG concern:
// it is the resolver that knows Tier A must never source a value from the
// store it holds the keys to, that carries the per-name shadow warning, and
// that walks a YAML document reporting the path of every reference it could
// not answer. None of that is expressible from behind a bare Lookup.
//
// This package shipped a second, unreferenced resolution chain of its own
// for a while — a lookup source type, Chain, MapSource and Snapshot — a
// complete parallel implementation with no caller, kept alive by its own
// tests. It is gone; `config.Resolver` is the one answer. The [Source] this
// package declares now is unrelated to resolving anything: it is the write
// path a stored secret arrived by.
//
// # The envelope
//
// "enc:v1:<key_id>:<base64>". It carries the id of the key that sealed it,
// so one revision can hold ciphertexts under a MIX of keys during a rotation
// and each decrypts under the right entry. The "v1" is how a future
// algorithm change stays distinguishable from existing ciphertext rather
// than silently failing to parse.
//
// # Associated data is not optional
//
// Every seal binds the value's location — a field path, or the variable's
// name in the secret store — as AEAD associated data. Without it a
// ciphertext is portable: an operator (or an attacker with write access to
// the config) could move a sealed high-privilege token into a
// lower-privilege field and the engine would decrypt it happily. With it,
// the move fails to authenticate.
package secrets

import (
	"cmp"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/keyring"
)

const (
	// EnvelopePrefix tags every sealed value.
	EnvelopePrefix = "enc:v1:"

	// keyBytes is the AES-256 key size.
	keyBytes = 32
)

// ErrDecrypt is returned for EVERY unsealing failure — wrong key, unknown
// key id, tampered ciphertext, or an associated-data mismatch.
//
// Deliberately uniform: a caller that could tell those apart would have a
// decryption oracle, and the difference between "wrong key" and "wrong
// field" is exactly the signal an attacker probing a config would want.
var ErrDecrypt = errors.New("secret could not be decrypted")

// ErrNoKey means the keyring has no usable key. Distinct from ErrDecrypt
// because it is an operator configuration problem, not a data problem, and
// it must fail loudly rather than yielding an empty string — an empty secret
// becomes an empty Bearer token discovered hours later.
var ErrNoKey = errors.New("no encryption key configured")

// Cipher seals and unseals secrets.
type Cipher interface {
	// Encrypt seals plaintext, binding aad as associated data.
	Encrypt(plaintext, aad string) (string, error)
	// Decrypt unseals an envelope, requiring the same aad.
	Decrypt(token, aad string) (string, error)
	// Holds reports whether this node's ring has the key id names, an id an
	// envelope states in the clear ([EnvelopeKeyID]). [ErrDecrypt] never says
	// which it was, and a value under a key this node has not been given yet
	// opens on one that has: whoever would destroy it for not opening asks first.
	Holds(id string) bool
	// ActiveKeyID names the key that whatever is sealed now is under.
	ActiveKeyID() string
}

// IsEnvelope reports whether a value is a well-formed sealed envelope.
//
// Used to tell an already-sealed value from a plaintext one so re-sealing a
// document is idempotent, and so a redaction pass can recognise ciphertext
// without attempting to decrypt it.
func IsEnvelope(value string) bool {
	_, ok := EnvelopeKeyID(value)
	return ok
}

// EnvelopeKeyID reads which keyring key sealed a value.
//
// THE ONE PARSE of the envelope's shape, because the key id is denormalised
// into a column — a rotation sweep finds stale rows by comparing it, without
// decrypting any of them — and a second reading of the format is how the
// column and the ciphertext come to disagree about which key opens a row.
//
// False for anything that is not a well-formed envelope, which is what
// [IsEnvelope] is: telling a sealed value from a plaintext one is the same
// question as "which key sealed it", answered once.
func EnvelopeKeyID(value string) (string, bool) {
	id, _, ok := splitEnvelope(value)
	return id, ok
}

// splitEnvelope is THE parse of the envelope's shape: prefix, key id,
// base64 payload. Both the key-id reader above and Decrypt below go through
// it, because two readings of one format is how a column that says which key
// opens a row comes to disagree with the ciphertext in it.
func splitEnvelope(value string) (id string, raw []byte, ok bool) {
	if !strings.HasPrefix(value, EnvelopePrefix) {
		return "", nil, false
	}
	id, blob, cut := strings.Cut(strings.TrimPrefix(value, EnvelopePrefix), ":")
	if !cut || id == "" || blob == "" {
		return "", nil, false
	}
	decoded, err := base64.StdEncoding.DecodeString(blob)
	if err != nil {
		return "", nil, false
	}
	return id, decoded, true
}

// Keyring is a set of named AES-256 keys, one of which is active.
//
// Multiple keys exist so a rotation is zero-downtime: the new key becomes
// active and seals new values, while old ciphertext keeps decrypting under
// the key that sealed it until a rekey pass rewrites it.
type Keyring struct {
	// ActiveID names the key new values are sealed under.
	ActiveID string
	// Keys maps key id to a 32-byte AES-256 key.
	Keys map[string][]byte
	// DerivesFrom names the key that [Keyring.Derive] derives from, one that
	// stays as others are renewed. Empty is the active one.
	DerivesFrom string
}

// Ring implements [keyring.Source]: a Keyring is one that never changes.
func (k Keyring) Ring() (Keyring, uint64) { return k, 0 }

// Validate reports whether a keyring is usable.
func (k Keyring) Validate() error {
	if len(k.Keys) == 0 {
		return ErrNoKey
	}
	if k.ActiveID == "" {
		return fmt.Errorf("%w: no active key id", ErrNoKey)
	}
	if _, ok := k.Keys[k.ActiveID]; !ok {
		return fmt.Errorf("%w: active key %q is not in the keyring", ErrNoKey, k.ActiveID)
	}
	if _, ok := k.Keys[k.DerivesFrom]; !ok && k.DerivesFrom != "" {
		return fmt.Errorf("%w: key %q, which others are derived from, is not in the keyring", ErrNoKey, k.DerivesFrom)
	}
	var errs []error
	for id, key := range k.Keys {
		if len(key) != keyBytes {
			errs = append(errs, fmt.Errorf("key %q is %d bytes, want %d", id, len(key), keyBytes))
		}
	}
	return errors.Join(errs...)
}

// Derive is a 32-byte key for one purpose, derived with HKDF-SHA256 (no salt,
// info naming the purpose) from the key that [Keyring.DerivesFrom] names: a key
// every node holding this keyring derives alike, which no other purpose's key
// and no ciphertext reveals. Nil for a keyring without that key ([Keyring.Validate]).
//
// FOR A SECRET THE FLEET MUST SHARE AND NOTHING SEALS: an HMAC that has to be
// comparable across nodes and restarts, such as the sign-in identity a model's
// sit-out is kept under. Another key there changes every value derived from it;
// a caller that cannot afford that does not derive.
func (k *Keyring) Derive(info string) []byte {
	key, ok := k.Keys[cmp.Or(k.DerivesFrom, k.ActiveID)]
	if !ok || len(key) != keyBytes {
		return nil
	}
	derived, err := hkdf.Key(sha256.New, key, nil, info, keyBytes)
	if err != nil {
		// hkdf.Key fails only for an output longer than 255 hash blocks.
		return nil
	}
	return derived
}

// usable is a copy of ring to seal under, or [Keyring.Validate]'s refusal. A
// copy of the key material too, so a later mutation of the caller's map cannot
// silently change which key seals what.
func usable(ring Keyring) (Keyring, error) {
	if err := ring.Validate(); err != nil {
		return Keyring{}, err
	}
	keys := make(map[string][]byte, len(ring.Keys))
	for id, k := range ring.Keys {
		keys[id] = append([]byte(nil), k...)
	}
	return Keyring{ActiveID: ring.ActiveID, Keys: keys}, nil
}

// keyringCipher is the AES-256-GCM implementation.
type keyringCipher struct {
	keys *keyring.Derived[Keyring, Keyring]
}

// NewCipher builds a Cipher over the fleet's keyring as it stands at each use.
func NewCipher(keys keyring.Source[Keyring]) (Cipher, error) {
	held, err := keyring.Derive(keys, usable)
	if err != nil {
		return nil, err
	}
	return &keyringCipher{keys: held}, nil
}

// aead is the AEAD of the key id names, or [ErrDecrypt] for one the ring does
// not hold.
func (k Keyring) aead(id string) (cipher.AEAD, error) {
	key, ok := k.Keys[id]
	if !ok {
		return nil, ErrDecrypt
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrDecrypt
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, ErrDecrypt
	}
	return gcm, nil
}

// Holds reports whether the ring has the key id names.
func (c *keyringCipher) Holds(id string) bool {
	_, ok := c.keys.Get().Keys[id]
	return ok
}

// ActiveKeyID names the key that seals.
func (c *keyringCipher) ActiveKeyID() string { return c.keys.Get().ActiveID }

// Encrypt seals plaintext under the active key.
func (c *keyringCipher) Encrypt(plaintext, aad string) (string, error) {
	ring := c.keys.Get()
	gcm, err := ring.aead(ring.ActiveID)
	if err != nil {
		return "", fmt.Errorf("%w: active key unusable", ErrNoKey)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}
	// The nonce is prefixed to the ciphertext rather than stored
	// separately: it is not secret, it must never repeat under one key,
	// and keeping it beside the bytes it belongs to removes any way for
	// the two to be separated.
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), []byte(aad))
	return EnvelopePrefix + ring.ActiveID + ":" + base64.StdEncoding.EncodeToString(sealed), nil
}

// Decrypt unseals an envelope under whichever key sealed it.
func (c *keyringCipher) Decrypt(token, aad string) (string, error) {
	id, raw, ok := splitEnvelope(token)
	if !ok {
		return "", ErrDecrypt
	}
	gcm, err := c.keys.Get().aead(id)
	if err != nil {
		return "", ErrDecrypt
	}
	if len(raw) < gcm.NonceSize() {
		return "", ErrDecrypt
	}
	nonce, ct := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
	plaintext, err := gcm.Open(nil, nonce, ct, []byte(aad))
	if err != nil {
		// Every failure mode collapses to one error here. See ErrDecrypt.
		return "", ErrDecrypt
	}
	return string(plaintext), nil
}

// GenerateKey returns a fresh random AES-256 key.
func GenerateKey() ([]byte, error) {
	key := make([]byte, keyBytes)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate key: %w", err)
	}
	return key, nil
}

// EncodeKey renders a key in the form the config's `material` field takes.
//
// Base64 of the raw bytes, which is what [DecodeKey] reads — so `crewlet
// secrets keygen` emits something pasteable rather than something to
// convert, and there is one definition of the encoding rather than one here
// and one in the loader.
func EncodeKey(key []byte) string { return base64.StdEncoding.EncodeToString(key) }

// ErrKeyMaterial reports key material that is not a key: not base64, or not
// the size of an AES-256 key once decoded.
var ErrKeyMaterial = errors.New("key material must be the base64 of a 32-byte key")

// DecodeKey reads key material in the form [EncodeKey] writes it.
//
// THE ONE DECODER, because two places ask the question and they must never
// disagree: the Tier A loader building the cipher a node boots with, and the
// validation `crewlet validate` runs, which promises the loader will succeed.
// The validation used to check only that the material was present, so a
// file whose key was not base64, or was base64 of three bytes, validated
// clean and was refused at boot.
//
// Surrounding whitespace is ignored, since a key pasted into YAML or an
// environment variable routinely carries a newline. The error never carries
// the material.
func DecodeKey(material string) ([]byte, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(material))
	if err != nil {
		return nil, fmt.Errorf("%w: it is not base64", ErrKeyMaterial)
	}
	if len(key) != keyBytes {
		return nil, fmt.Errorf("%w: it decodes to %d bytes", ErrKeyMaterial, len(key))
	}
	return key, nil
}

// AADForVar is the associated data binding a secret-store value to its
// variable name, so a ciphertext moved between rows fails to authenticate.
//
// The prefix names the node table the store began in. A binding only has to
// be distinct from every other one — [AADForCredential]'s, a config payload's
// — which this is, and it is part of what every sealed row authenticates
// against, so respelling it would leave every stored value unopenable for the
// sake of a word.
func AADForVar(name string) string { return "secret_values/" + name }

// AADForCredential binds a sealed credential value to the CREDENTIAL it
// belongs to and to which field of it, so a ciphertext moved between rows
// fails to authenticate.
//
// THE CREDENTIAL AND NOT THE PERSON: a person holds several credentials (a
// password, a second factor, machine tokens), so binding to the person alone
// would let a second factor's sealed secret be pasted over a first one's on the
// same row and still open. The field is the second term for the same reason one
// level down. It lives here rather than in internal/iam/credential because the
// sealer and the reader must agree on it, and a rule written at each of them is
// how duplicated grammars drift.
func AADForCredential(credentialID, field string) string {
	return "iam_credential/" + credentialID + "/" + field
}

// AADForIssuerCheck binds what an identity issuer is asked again with to the one
// sign-in it was given to (internal/issuercheck).
func AADForIssuerCheck(id string) string { return "issuer_check/" + id }

// AADForDocument is the associated data for a whole-config document.
const AADForDocument = "company_config/document"
