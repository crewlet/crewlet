package module

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/clientca"
	"github.com/crewlet/crewlet/internal/es256"
	"github.com/crewlet/crewlet/internal/whsec"
)

// Make is a form of secret the engine makes.
type Make string

const (
	// MakeToken is 43 characters that need no escaping anywhere.
	MakeToken Make = "token"
	// MakeHex is 64 hexadecimal digits.
	MakeHex Make = "hex"
	// MakeWhsec is a Standard Webhooks key, `whsec_` and base64.
	MakeWhsec Make = "whsec"
	// MakeES256 is a P-256 key that a [JWT] is signed with.
	MakeES256 Make = "es256"
	// MakeAuthority is a certificate authority ([clientca]), which a [Certificate] is
	// signed with.
	MakeAuthority Make = "authority"
)

// Makes is every form.
var Makes = []Make{MakeToken, MakeHex, MakeWhsec, MakeES256, MakeAuthority}

// Valid reports whether m is a form this build knows.
func (m Make) Valid() bool { return slices.Contains(Makes, m) }

// Pair reports a form that is two halves: a key that only signs, which no request and no
// box is ever sent, and what a vendor is told to trust, which is no secret.
func (m Make) Pair() bool { return len(m.Publics()) > 0 }

// Publics are the names of what a [Make.Pair] shows of itself, each a place of its own
// (`{company.key.jwks}`).
func (m Make) Publics() []string {
	switch m {
	case MakeES256:
		// The JSON Web Key Set that holds it, and its name there.
		return []string{"jwks", "id"}
	case MakeAuthority:
		return []string{"certificate"}
	default:
		return nil
	}
}

// Public is that one of [Make.Publics], of the secret this form made.
func (m Make) Public(secret, name string) (string, error) {
	if m == MakeAuthority {
		a, err := clientca.Parse(secret)
		if err != nil {
			return "", err
		}
		return a.CertificatePEM(), nil
	}
	key, err := es256.ParseKey(secret)
	if err != nil {
		return "", err
	}
	if name == "jwks" {
		set, err := es256.KeySet(&key.PublicKey)
		return string(set), err
	}
	jwk, err := es256.PublicJWK(&key.PublicKey)
	if err != nil {
		return "", err
	}
	return jwk.Thumbprint()
}

// New is a new secret of this form. A token's is 32 random bytes, written its way.
func (m Make) New(now time.Time) (string, error) {
	switch m {
	case MakeES256:
		return es256.NewKey()
	case MakeAuthority:
		return clientca.New(now)
	default:
	}
	raw := make([]byte, whsec.KeyBytes)
	_, _ = rand.Read(raw) // never fails: crypto/rand ends the process instead
	switch m {
	case MakeHex:
		return hex.EncodeToString(raw), nil
	case MakeWhsec:
		return whsec.Prefix + base64.StdEncoding.EncodeToString(raw), nil
	default:
		return base64.RawURLEncoding.EncodeToString(raw), nil
	}
}
