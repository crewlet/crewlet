package webpush

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
)

const (
	// saltBytes is the length of a message's salt, and recordBytes the record
	// size its header states: RFC 8188's, and the 4096 RFC 8291 caps it at.
	saltBytes   = 16
	recordBytes = 4096

	// lastRecord ends the content of a message's one record (RFC 8188, section
	// 2); every zero after it is padding.
	lastRecord = 2
)

// MaxPayloadBytes is the most a message may say, and what every message is
// padded to, so its length says nothing.
//
// 2 KiB: sealed it is 2,151 bytes, inside the 4,096 every push service takes and
// the 2,744 Mozilla's may be held to on the way to Firefox for Android.
const MaxPayloadBytes = 2048

// seal is payload encrypted to one browser (RFC 8291 over RFC 8188's
// aes128gcm): a key agreed between the browser's pair and one made for this
// message, in one record, padded with zeros up to size bytes.
func seal(to receiver, payload []byte, size int) ([]byte, error) {
	once, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("webpush: make a message's key: %w", err)
	}
	salt := make([]byte, saltBytes)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("webpush: make a message's salt: %w", err)
	}
	return sealWith(to, payload, size, once, salt)
}

// sealWith is [seal] over a given key and salt, which the standard's own example
// fixes.
func sealWith(to receiver, payload []byte, size int, once *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	shared, err := once.ECDH(to.point)
	if err != nil {
		return nil, fmt.Errorf("webpush: agree a message's key: %w", err)
	}
	mine := once.PublicKey().Bytes()
	ikm, err := hkdf.Key(sha256.New, shared, to.auth, "WebPush: info\x00"+string(to.point.Bytes())+string(mine), 32)
	if err != nil {
		return nil, fmt.Errorf("webpush: derive a message's key: %w", err)
	}
	key, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, fmt.Errorf("webpush: derive a message's key: %w", err)
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, fmt.Errorf("webpush: derive a message's nonce: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("webpush: seal a message: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("webpush: seal a message: %w", err)
	}

	record := make([]byte, max(len(payload), size)+1)
	copy(record, payload)
	record[len(payload)] = lastRecord

	// THE HEADER: the salt, the record size, and this message's public key as
	// the key id, its length first.
	body := make([]byte, 0, saltBytes+4+1+len(mine)+len(record)+gcm.Overhead())
	body = append(body, salt...)
	body = binary.BigEndian.AppendUint32(body, recordBytes)
	body = append(body, byte(len(mine)))
	body = append(body, mine...)
	return gcm.Seal(body, nonce, record, nil), nil
}
