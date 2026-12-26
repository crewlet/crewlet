package storeindex

import (
	"bytes"
	"crypto/ed25519"
	"crypto/x509"
	_ "embed"
	"encoding/pem"
	"errors"
	"fmt"
)

//go:embed keys.txt
var shipped []byte

// Keys are the public keys this engine takes a list from, and none where it
// was shipped without one.
func Keys() ([]ed25519.PublicKey, error) {
	if !bytes.Contains(shipped, []byte("-----BEGIN")) {
		return nil, nil
	}
	return ParseKeys(shipped)
}

// ParseKeys reads public keys as `openssl pkey -pubout` prints them, one after
// another.
func ParseKeys(file []byte) ([]ed25519.PublicKey, error) {
	var keys []ed25519.PublicKey
	for {
		block, rest := pem.Decode(file)
		if block == nil {
			break
		}
		parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("a store's public key can't be read: %w", err)
		}
		key, ok := parsed.(ed25519.PublicKey)
		if !ok {
			return nil, fmt.Errorf("a store's public key is a %T, and must be an Ed25519 key", parsed)
		}
		keys, file = append(keys, key), rest
	}
	if len(keys) == 0 {
		return nil, errors.New("there is no public key")
	}
	return keys, nil
}

// ParseSigningKey reads a private key as `openssl genpkey -algorithm ed25519`
// writes it. No error says anything of the key.
func ParseSigningKey(file []byte) (ed25519.PrivateKey, error) {
	block, _ := pem.Decode(file)
	if block == nil {
		return nil, errors.New("the signing key is no PEM file")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("the signing key can't be read; make one with openssl genpkey -algorithm ed25519")
	}
	key, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("the signing key is a %T, and must be an Ed25519 key", parsed)
	}
	return key, nil
}
