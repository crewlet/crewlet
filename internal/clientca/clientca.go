// Package clientca makes and holds a certificate authority of a company's own: a P-256 key
// that the engine generates and seals, whose certificate a vendor registers as whom it
// trusts (AWS IAM Roles Anywhere's trust anchor). Whoever signs in there does it with a
// certificate that lives minutes and has a fresh key of its own ([Authority.Leaf]), so the
// authority's key is the one secret.
//
// A leaf of the standard library.
package clientca

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"
)

const (
	// Lifetime outlasts any plausible rotation: a vendor's anchor holds two certificates,
	// so a new one is added beside the old one first.
	Lifetime = 5 * 365 * 24 * time.Hour

	// Skew tolerates a host clock behind the vendor's.
	Skew = 5 * time.Minute

	// MaxName is the most characters of a certificate's common name (X.520's upper bound).
	MaxName = 64
)

// Authority is one, read from what [New] sealed.
type Authority struct {
	Cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

// New makes an authority and answers the text to seal: the key's PEM, then the
// certificate's. It meets AWS's rules for a trust anchor (X.509v3, CA:true, Certificate
// Sign, SHA-256). Its name has a random end, which tells two of them apart while an anchor
// holds both.
func New(now time.Time) (string, error) {
	suffix := make([]byte, 8)
	_, _ = rand.Read(suffix) // never fails: crypto/rand ends the process instead
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", err
	}
	serial, err := newSerial()
	if err != nil {
		return "", err
	}
	made := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "crewlet-ca-" + hex.EncodeToString(suffix), Organization: []string{"Crewlet"}},
		NotBefore:             now.Add(-Skew),
		NotAfter:              now.Add(Lifetime),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
		SignatureAlgorithm:    x509.ECDSAWithSHA256,
	}
	der, err := x509.CreateCertificate(rand.Reader, made, made, &key.PublicKey, key)
	if err != nil {
		return "", err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})) + certificatePEM(der), nil
}

func newSerial() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
}

func certificatePEM(der []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// Parse reads what [New] made: a certificate authority's certificate, and the key that is
// the certificate's.
func Parse(sealed string) (*Authority, error) {
	var a Authority
	for rest := []byte(sealed); ; {
		var block *pem.Block
		if block, rest = pem.Decode(rest); block == nil {
			break
		}
		var err error
		switch block.Type {
		case "EC PRIVATE KEY":
			a.key, err = x509.ParseECPrivateKey(block.Bytes)
		case "CERTIFICATE":
			a.Cert, err = x509.ParseCertificate(block.Bytes)
		}
		if err != nil {
			return nil, fmt.Errorf("the certificate authority's %s: %w", strings.ToLower(block.Type), err)
		}
	}
	switch {
	case a.key == nil || a.Cert == nil:
		return nil, errors.New("a certificate authority is its key and its certificate, both in PEM")
	case !a.Cert.IsCA:
		return nil, errors.New("the certificate is not a certificate authority's")
	}
	if public, ok := a.Cert.PublicKey.(*ecdsa.PublicKey); !ok || !public.Equal(&a.key.PublicKey) {
		return nil, errors.New("the certificate authority's certificate is another key's")
	}
	return &a, nil
}

// CertificatePEM is its public half: what the vendor is given.
func (a *Authority) CertificatePEM() string { return certificatePEM(a.Cert.Raw) }

// Leaf is a certificate for one sign-in and its key, made for it: name says who signs in,
// and it ends lasts from now.
func (a *Authority) Leaf(name string, now time.Time, lasts time.Duration) (*x509.Certificate, crypto.Signer, error) {
	if name == "" || len(name) > MaxName || strings.ContainsFunc(name, func(r rune) bool { return r < ' ' || r > '~' }) {
		return nil, nil, fmt.Errorf("a certificate is for a name of 1 to %d plain characters, and %q is none", MaxName, name)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := newSerial()
	if err != nil {
		return nil, nil, err
	}
	made := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             now.Add(-Skew),
		NotAfter:              now.Add(lasts),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		SignatureAlgorithm:    x509.ECDSAWithSHA256,
	}
	der, err := x509.CreateCertificate(rand.Reader, made, a.Cert, key.Public(), a.key)
	if err != nil {
		return nil, nil, err
	}
	cert, err := x509.ParseCertificate(der)
	return cert, key, err
}
