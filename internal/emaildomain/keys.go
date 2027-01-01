package emaildomain

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/secrets"
)

// The names of the company's two keys for email in its secret store. Both are in the
// engine's own namespace ([secrets.Reserved]), so nobody can list, read or replace one,
// and no `${VAR}` can name it. Neither is ever changed: every value here is sealed under
// the first, and every address is found by the second.
const (
	// ContentKeyName is the key every email is sealed under. It is the store's own and not
	// the fleet's keyring, so changing that one seals this key again and no email. The
	// number is the key's id in what it sealed.
	ContentKeyName = "email/content-key/" + contentKeyID

	// LookupKeyName is the key of the hashes that stand in the clear, by which an address
	// or a message's own id is found without being stored. Private addresses are made with it.
	LookupKeyName = "email/blind-index-key"

	contentKeyID = "1"
)

// Keys seal what the book stores, the files of emails among it, and find it again.
//
// A hash is an HMAC and no plain digest, because addresses can be guessed: a domain and a
// list of names is a few million tries. AES-GCM draws its nonce at random, which NIST
// allows for 2^32 values under one key (SP 800-38D, section 8.3): at ten for each of a
// thousand emails a day, that is more than a thousand years.
type Keys struct {
	cipher secrets.Cipher
	files  *secrets.StreamSealer
	lookup []byte
}

// NewKeys builds them from the two values as the secret store keeps them
// ([secrets.EncodeKey]).
func NewKeys(content, lookup string) (*Keys, error) {
	key, err := secrets.DecodeKey(content)
	if err != nil {
		return nil, fmt.Errorf("emaildomain: the company's %s: %w", ContentKeyName, err)
	}
	blind, err := secrets.DecodeKey(lookup)
	if err != nil {
		return nil, fmt.Errorf("emaildomain: the company's %s: %w", LookupKeyName, err)
	}
	ring := secrets.Keyring{ActiveID: contentKeyID, Keys: map[string][]byte{contentKeyID: key}}
	cipher, err := secrets.NewCipher(ring)
	if err != nil {
		return nil, fmt.Errorf("emaildomain: the company's %s: %w", ContentKeyName, err)
	}
	files, err := secrets.NewStreamSealer(ring)
	if err != nil {
		return nil, fmt.Errorf("emaildomain: the company's %s: %w", ContentKeyName, err)
	}
	return &Keys{cipher: cipher, files: files, lookup: blind}, nil
}

// KeySource is where the book gets the company's keys, asked at each call, since a company has
// none until the first decision about an email makes them ([Options.MakeKeys]), long after every
// node has built its book: [ErrNoKeys] says so. Any other error says that they could not be had.
type KeySource func(ctx context.Context) (*Keys, error)

// seal seals plain to the place aad names.
func (k *Keys) seal(plain, aad string) (string, error) {
	sealed, err := k.cipher.Encrypt(plain, aad)
	if err != nil {
		return "", fmt.Errorf("emaildomain: seal a value: %w", err)
	}
	return sealed, nil
}

// open opens a value sealed to aad; anything that does not open is [ErrUnreadable].
func (k *Keys) open(sealed, aad string) (string, error) {
	plain, err := k.cipher.Decrypt(sealed, aad)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrUnreadable, err)
	}
	return plain, nil
}

// Hash is what a text is found by: the first 128 bits of the HMAC, in hexadecimal digits.
// RFC 2104 (section 5) has half of the digest as the least that may be left of one, and an
// email has up to seven of them, each in an index.
func (k *Keys) Hash(text string) string {
	mac := hmac.New(sha256.New, k.lookup)
	_, _ = mac.Write([]byte("crewlet/email/lookup/v1\x00" + text))
	return hex.EncodeToString(mac.Sum(nil)[:sha256.Size/2])
}

// Private is what a private address is made of ([email.Private]): the HMAC of whom it is for,
// so every server gives the same one, nobody else can tell it, and no table has to hold it. It
// has a label of its own, so none of the hashes that stand in the book says anything of an
// address.
func (k *Keys) Private(whom ...string) [sha256.Size]byte {
	mac := hmac.New(sha256.New, k.lookup)
	_, _ = mac.Write([]byte("crewlet/email/private/v1\x00" + strings.Join(whom, "\x00")))
	return [sha256.Size]byte(mac.Sum(nil))
}
