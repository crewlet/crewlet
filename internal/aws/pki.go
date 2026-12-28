package aws

import (
	"crypto"
	"crypto/x509"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/clientca"
)

// The company's certificate authority, minted and sealed by setup
// ([setup.ShapeCertificateAuthority]): every CreateSession signs with a fresh
// in-memory leaf key under a short-lived leaf certificate, so the CA key is the
// one secret.

// LeafLifetime only has to outlive one CreateSession call; a leaf that leaks is
// useless a quarter of an hour later.
const LeafLifetime = 15 * time.Minute

// cnPattern keeps a CN inside what STS accepts as a source identity behind
// Roles Anywhere's "CN=" prefix (61 characters) and inside the tag pattern.
var cnPattern = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^crewlet-[a-z0-9-]{1,53}$`)
})

// CA is the company's certificate authority, parsed from its sealed bundle.
type CA = clientca.Authority

// ParseCA reads a sealed bundle back.
func ParseCA(bundle string) (*CA, error) {
	ca, err := clientca.Parse(bundle)
	if err != nil {
		return nil, fmt.Errorf("aws: %w", err)
	}
	return ca, nil
}

// leafOf mints an end-entity certificate for one CreateSession, whose CN becomes
// the session's source identity.
func leafOf(ca *CA, cn string, now time.Time) (*x509.Certificate, crypto.Signer, error) {
	if !cnPattern().MatchString(cn) {
		return nil, nil, fmt.Errorf("aws: leaf common name %q must match %s", cn, cnPattern())
	}
	return ca.Leaf(cn, now, LeafLifetime)
}

// hasPEMPrivateKey reports text that carries a private key, which nothing
// shown or rendered may.
func hasPEMPrivateKey(s string) bool { return strings.Contains(s, "PRIVATE KEY") }
