package oidc

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
)

// RSA moduli this engine verifies under. Under 2048 bits is factorable within
// reach; past 8192 no issuer publishes, and the bound caps what a verification
// costs this node.
const (
	minRSABits = 2048
	maxRSABits = 8192
)

// algorithm is how one JWS algorithm verifies: the key type and curve it
// needs, its hash, and for ECDSA the size of each half of the signature.
type algorithm struct {
	kty, crv string
	hash     crypto.Hash
	pss      bool
	half     int
}

var algorithms = map[string]algorithm{
	"RS256": {kty: "RSA", hash: crypto.SHA256}, "RS384": {kty: "RSA", hash: crypto.SHA384},
	"RS512": {kty: "RSA", hash: crypto.SHA512},
	"PS256": {kty: "RSA", hash: crypto.SHA256, pss: true},
	"PS384": {kty: "RSA", hash: crypto.SHA384, pss: true},
	"PS512": {kty: "RSA", hash: crypto.SHA512, pss: true},
	"ES256": {kty: "EC", crv: "P-256", hash: crypto.SHA256, half: 32},
	"ES384": {kty: "EC", crv: "P-384", hash: crypto.SHA384, half: 48},
	"ES512": {kty: "EC", crv: "P-521", hash: crypto.SHA512, half: 66},
	"EdDSA": {kty: "OKP", crv: "Ed25519"},
}

// curves are the EC curves by their JWK names.
var curves = map[string]elliptic.Curve{
	"P-256": elliptic.P256(), "P-384": elliptic.P384(), "P-521": elliptic.P521(),
}

// key is one signing key the issuer publishes. A key this engine cannot use
// (unreadable, a short modulus, off its curve) is kept as unusable, so a
// token naming it is refused as the wrong key rather than an unknown one.
type key struct {
	kid, kty, crv, alg string
	usable             bool
	rsa                *rsa.PublicKey
	ec                 *ecdsa.PublicKey
	ed                 ed25519.PublicKey
}

// keySet is the issuer's signing keys.
type keySet struct{ keys []key }

// fits reports whether k can carry alg.
func (k key) fits(alg string, a algorithm) bool {
	return k.usable && k.kty == a.kty && (a.crv == "" || k.crv == a.crv) && (k.alg == "" || k.alg == alg)
}

// candidates are the keys a token naming kid (or none) under alg may verify
// under, or the reason there are none.
func (s *keySet) candidates(kid, alg string) ([]key, Reason) {
	a := algorithms[alg]
	var named, fit []key
	for _, k := range s.keys {
		if kid != "" && k.kid != kid {
			continue
		}
		named = append(named, k)
		if k.fits(alg, a) {
			fit = append(fit, k)
		}
	}
	switch {
	case len(named) == 0:
		return nil, ReasonUnknownKey
	case len(fit) == 0:
		return nil, ReasonKeyType
	}
	return fit, ""
}

// verifies reports whether sig is a's signature of input under k.
func (k key) verifies(a algorithm, input, sig []byte) bool {
	switch a.kty {
	case "RSA":
		d := digest(a.hash, input)
		if a.pss {
			return rsa.VerifyPSS(k.rsa, a.hash, d, sig,
				&rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash, Hash: a.hash}) == nil
		}
		return rsa.VerifyPKCS1v15(k.rsa, a.hash, d, sig) == nil
	case "EC":
		if len(sig) != 2*a.half {
			return false
		}
		r, s := new(big.Int).SetBytes(sig[:a.half]), new(big.Int).SetBytes(sig[a.half:])
		return ecdsa.Verify(k.ec, digest(a.hash, input), r, s)
	case "OKP":
		return len(sig) == ed25519.SignatureSize && ed25519.Verify(k.ed, input, sig)
	}
	return false
}

func digest(h crypto.Hash, input []byte) []byte {
	switch h {
	case crypto.SHA384:
		sum := sha512.Sum384(input)
		return sum[:]
	case crypto.SHA512:
		sum := sha512.Sum512(input)
		return sum[:]
	}
	sum := sha256.Sum256(input)
	return sum[:]
}

// keySetFor answers the kept key set, reading it again past [keySetLifetime],
// or, when the caller is missing a key, past [refetchFloor].
func (rp *RelyingParty) keySetFor(ctx context.Context, doc *document, missing bool) (*keySet, error) {
	if set, ok, err := rp.keptKeys(missing); ok {
		return set, err
	}
	if err := rp.acquire(ctx); err != nil {
		return nil, err
	}
	defer rp.release()
	if set, ok, err := rp.keptKeys(missing); ok {
		return set, err
	}
	set, err := rp.readKeys(ctx, doc)
	rp.mu.Lock()
	defer rp.mu.Unlock()
	if err != nil {
		rp.keysErr, rp.keysFailed = err, rp.now()
		return nil, err
	}
	rp.keys, rp.keysAt, rp.keysErr = set, rp.now(), nil
	return set, nil
}

// keptKeys answers the kept set or the kept failure, and whether it answered.
func (rp *RelyingParty) keptKeys(missing bool) (*keySet, bool, error) {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	now := rp.now()
	age := now.Sub(rp.keysAt)
	if rp.keys != nil && age < keySetLifetime && (!missing || age < refetchFloor) {
		return rp.keys, true, nil
	}
	if rp.keysErr != nil && now.Sub(rp.keysFailed) < RetryFloor {
		return nil, true, rp.keysErr
	}
	return nil, false, nil
}

// readKeys reads the issuer's key set, keeping the keys published for signing.
func (rp *RelyingParty) readKeys(ctx context.Context, doc *document) (*keySet, error) {
	body, err := rp.get(ctx, doc.keys, maxKeySet)
	if err != nil {
		return nil, fmt.Errorf("reading the issuer's keys: %w", err)
	}
	var raw struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("%w: the issuer's key set is not a JSON object: %w", ErrUnreachable, err)
	}
	set := &keySet{}
	for _, entry := range raw.Keys {
		var j struct {
			Kty, Kid, Use, Alg, Crv, N, E, X, Y string
		}
		if json.Unmarshal(entry, &j) != nil {
			continue
		}
		if j.Use != "" && j.Use != "sig" {
			continue
		}
		set.keys = append(set.keys, parseKey(j.Kid, j.Kty, j.Alg, j.Crv, j.N, j.E, j.X, j.Y))
	}
	return set, nil
}

// parseKey reads one JWK (RFC 7518 section 6), marking it unusable where it is
// not a key this engine verifies under.
func parseKey(kid, kty, alg, crv, n, e, x, y string) key {
	k := key{kid: kid, kty: kty, crv: crv, alg: alg}
	switch kty {
	case "RSA":
		mod, okN := decode(n)
		exp, okE := decode(e)
		if !okN || !okE || len(exp) == 0 || len(exp) > 4 {
			return k
		}
		pub := &rsa.PublicKey{N: new(big.Int).SetBytes(mod), E: int(new(big.Int).SetBytes(exp).Int64())}
		bits := pub.N.BitLen()
		k.rsa, k.usable = pub, bits >= minRSABits && bits <= maxRSABits && pub.E > 1 && pub.E%2 == 1
	case "EC":
		curve, known := curves[crv]
		px, okX := decode(x)
		py, okY := decode(y)
		if !known || !okX || !okY {
			return k
		}
		size := (curve.Params().BitSize + 7) / 8
		if len(px) != size || len(py) != size {
			return k
		}
		pub, err := ecdsa.ParseUncompressedPublicKey(curve, append(append([]byte{4}, px...), py...))
		k.ec, k.usable = pub, err == nil
	case "OKP":
		px, ok := decode(x)
		if crv == "Ed25519" && ok && len(px) == ed25519.PublicKeySize {
			k.ed, k.usable = ed25519.PublicKey(px), true
		}
	}
	return k
}

// decode is strict base64url with no padding, as JOSE writes it.
func decode(s string) ([]byte, bool) {
	b, err := base64.RawURLEncoding.Strict().DecodeString(s)
	return b, err == nil
}
