package setup

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"strings"

	"github.com/crewlet/crewlet/internal/es256"
)

// An ES256 signing key the engine mints and holds ([ShapeES256Key]).
//
// THE PRIVATE HALF NEVER LEAVES THE SECRET STORE: it is sealed like every
// other minted credential and read back only to sign. What a person is shown,
// and what a vendor is told to trust, is the public half alone, a key set
// named by the key's own thumbprint ([es256.KeySet]).

// pemPrivateKey is the PEM type of a PKCS#8 private key.
const pemPrivateKey = "PRIVATE KEY"

// errNotES256 is a value that is not one PKCS#8 PEM block holding a P-256 key.
var errNotES256 = errors.New("not an ES256 private key: one PKCS#8 PEM block holding a P-256 key")

// parseES256 reads value as [es256.NewKey] writes it, its line breaks as
// [es256.NormalisePEM] restores them.
func parseES256(value string) (*ecdsa.PrivateKey, error) {
	block, rest := pem.Decode([]byte(es256.NormalisePEM(value)))
	if block == nil || block.Type != pemPrivateKey || len(strings.TrimSpace(string(rest))) > 0 {
		return nil, errNotES256
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errNotES256
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errNotES256
	}
	return key, nil
}
