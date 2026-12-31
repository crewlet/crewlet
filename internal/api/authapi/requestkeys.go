package authapi

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/es256"
	"github.com/crewlet/crewlet/internal/oidc"
	"github.com/crewlet/crewlet/internal/runtoken"
)

// THE KEYS AN INVITATION'S REQUEST IS SIGNED WITH: one P-256 key derived from
// each of the fleet's, the active one signing and the newest published, so they
// are renewed as those are (ADR-0208).

// requestKeyDomain separates these keys from every other key the keyring
// derives (internal/runtoken's rule).
const requestKeyDomain = "crewlet/auth/oidc-request/v1"

// requestKeys are a ring's request keys: the one that signs, and the key set
// [Service.IssuerKeys] publishes.
type requestKeys struct {
	active oidc.RequestKey
	set    []byte
}

// published is the keys of m that are published: as many as the set has room
// for, the newest, and always the one that signs. NOTHING IS LOST with an older
// one, since a request is good for minutes.
func published(m runtoken.Material) []runtoken.KeyMaterial {
	keys := slices.Clone(m.Keys)
	for len(keys) > oidc.MaxRequestKeys {
		oldest := 0
		if keys[oldest].ID == m.ActiveID {
			oldest++
		}
		keys = slices.Delete(keys, oldest, oldest+1)
	}
	return keys
}

// deriveRequestKeys derives the request key of each of m's that is published.
func deriveRequestKeys(m runtoken.Material) (*requestKeys, error) {
	keys := published(m)
	out := &requestKeys{}
	publics := make([]*ecdsa.PublicKey, 0, len(keys))
	for _, k := range keys {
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
		return nil, errors.New("authapi: the ring has no active key to sign an invitation's request with")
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
