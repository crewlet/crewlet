package authapi

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/es256"
	"github.com/crewlet/crewlet/internal/oidc"
	"github.com/crewlet/crewlet/internal/runtoken"
)

// THE KEYS AN INVITATION'S REQUEST IS SIGNED WITH (ADR-0208): one P-256 key
// per keyring entry, derived from it as every key this engine signs with is
// and never stored, so every node of a fleet signs with and publishes the same
// keys. The active entry's key signs; every entry's is published, so the
// keyring's rotation publishes a new key from its first restart, signs with it
// from the flip, and withdraws the old one only when it leaves the ring.

// requestKeyDomain separates these keys from every other key the keyring
// derives (internal/runtoken's rule).
const requestKeyDomain = "crewlet/auth/oidc-request/v1"

// requestKeyTries bounds the derivation: a 256-bit value lands past P-256's
// order about once in 2^32, so each further try is a one in 2^32 event.
const requestKeyTries = 4

// requestKeys are a node's request keys: the one that signs, and the key set
// [Service.IssuerKeys] publishes.
type requestKeys struct {
	active oidc.RequestKey
	set    []byte
}

// newRequestKeys derives the request keys of every keyring entry, refusing a
// ring of more entries than the issuer reads keys of a client's set.
func newRequestKeys(m runtoken.Material) (*requestKeys, error) {
	if len(m.Keys) > oidc.MaxRequestKeys {
		return nil, fmt.Errorf("authapi: the keyring holds %d keys, and a node with an issuer "+
			"publishes a key for each, of which the issuer reads at most %d. Drop a retired key "+
			"from `secrets.keys` (the last step of its rotation)", len(m.Keys), oidc.MaxRequestKeys)
	}
	out := &requestKeys{}
	publics := make([]*ecdsa.PublicKey, 0, len(m.Keys))
	for _, k := range m.Keys {
		key, err := deriveRequestKey(k)
		if err != nil {
			return nil, err
		}
		publics = append(publics, &key.PublicKey)
		if k.ID == m.ActiveID {
			jwk, err := es256.PublicJWK(&key.PublicKey)
			if err != nil {
				return nil, fmt.Errorf("authapi: an invitation's request key: %w", err)
			}
			kid, err := jwk.Thumbprint()
			if err != nil {
				return nil, fmt.Errorf("authapi: an invitation's request key: %w", err)
			}
			out.active = oidc.RequestKey{ID: kid, Key: key}
		}
	}
	if out.active.Key == nil {
		return nil, errors.New("authapi: the keyring has no active key to sign an " +
			"invitation's request with. Set `secrets.keys` and its active key")
	}
	set, err := es256.KeySet(publics...)
	switch {
	case err != nil:
		return nil, fmt.Errorf("authapi: the request keys' set: %w", err)
	case len(set) > oidc.MaxRequestKeySetBytes:
		return nil, fmt.Errorf("authapi: the request keys' set is %d bytes, past the %d the "+
			"issuer reads", len(set), oidc.MaxRequestKeySetBytes)
	}
	out.set = set
	return out, nil
}

// deriveRequestKey is k's request key: the derived 32 bytes as a P-256
// scalar, derived again under the next try's label in the rare case they are
// not one.
func deriveRequestKey(k runtoken.KeyMaterial) (*ecdsa.PrivateKey, error) {
	for try := range requestKeyTries {
		seed := runtoken.DeriveKey(requestKeyDomain+"#"+strconv.Itoa(try), k.ID, k.Material)
		if key, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), seed); err == nil {
			return key, nil
		}
	}
	return nil, fmt.Errorf("authapi: keyring entry %q derives no P-256 key in %d tries",
		k.ID, requestKeyTries)
}

// IssuerKeys publishes the keys an invitation's request is signed with
// (ADR-0208): the set the company's client at the issuer registers as its
// `jwks_uri`, `api.external_url` followed by /auth/oidc/jwks.
//
// UNGUARDED: public keys, which the issuer reads server to server. Served on
// the address people reach, which is the client's host the issuer requires
// the set on, never the public listener's.
func (s *Service) IssuerKeys(w http.ResponseWriter, _ *http.Request) {
	if s.issuer == nil {
		noIssuer(w)
		return
	}
	httpjson.Write(w, http.StatusOK, json.RawMessage(s.requests.set))
}
