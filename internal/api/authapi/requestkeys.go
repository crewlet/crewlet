package authapi

import (
	"crypto/ecdsa"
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

// THE KEYS AN INVITATION'S REQUEST IS SIGNED WITH: one P-256 key derived per
// keyring entry, the active one signing and every one published, so the
// keyring's rotation rotates them (ADR-0208).

// requestKeyDomain separates these keys from every other key the keyring
// derives (internal/runtoken's rule).
const requestKeyDomain = "crewlet/auth/oidc-request/v1"

// requestKeys are a ring's request keys: the one that signs, and the key set
// [Service.IssuerKeys] publishes.
type requestKeys struct {
	active oidc.RequestKey
	set    []byte
}

// deriveRequestKeys derives the request keys of every entry of m, refusing a
// ring of more entries than [oidc.MaxRequestKeys].
func deriveRequestKeys(m runtoken.Material) (*requestKeys, error) {
	if len(m.Keys) > oidc.MaxRequestKeys {
		// A FILE'S KEYRING IS REFUSED AT VALIDATION: one Vault unwrapped is counted here.
		return nil, fmt.Errorf("authapi: the keyring unwrapped from Vault (`secrets.vault`) holds %d "+
			"keys, and a node with an issuer publishes a key for each, at most %d. Drop a retired "+
			"wrapped entry (the last step of its rotation)", len(m.Keys), oidc.MaxRequestKeys)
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
		return nil, fmt.Errorf("authapi: the request keys' set is %d bytes, past its %d",
			len(set), oidc.MaxRequestKeySetBytes)
	}
	out.set = set
	return out, nil
}

// deriveRequestKey is k's request key, derived from its material
// ([es256.Derive]).
func deriveRequestKey(k runtoken.KeyMaterial) (*ecdsa.PrivateKey, error) {
	key, err := es256.Derive(func(try int) []byte {
		return runtoken.DeriveKey(requestKeyDomain+"#"+strconv.Itoa(try), k.ID, k.Material)
	})
	if err != nil {
		return nil, fmt.Errorf("authapi: keyring entry %q: %w", k.ID, err)
	}
	return key, nil
}

// IssuerKeys publishes the keys an invitation's request is signed with, the
// client's `jwks_uri` (ADR-0208). UNGUARDED: public keys, on the address people
// reach, the client's own host.
func (s *Service) IssuerKeys(w http.ResponseWriter, _ *http.Request) {
	if s.issuer == nil {
		noIssuer(w)
		return
	}
	httpjson.Write(w, http.StatusOK, json.RawMessage(s.requests.Get().set))
}
