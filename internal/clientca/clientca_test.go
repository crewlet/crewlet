package clientca

import (
	"crypto/ecdsa"
	"crypto/x509"
	"strings"
	"testing"
	"time"
)

func made(t *testing.T) (*Authority, string) {
	t.Helper()
	sealed, err := New(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	a, err := Parse(sealed)
	if err != nil {
		t.Fatal(err)
	}
	return a, sealed
}

// AN AUTHORITY IS ONE THAT A VENDOR TAKES: a v3 certificate that may sign others and none
// that may sign in turn, with a name of its own, whose text to show has no key in it.
func TestAnAuthorityIsOneThatAVendorTakes(t *testing.T) {
	t.Parallel()
	a, sealed := made(t)
	other, _ := made(t)
	c := a.Cert
	if !c.IsCA || !c.MaxPathLenZero || c.KeyUsage&x509.KeyUsageCertSign == 0 || c.Version != 3 || c.SignatureAlgorithm != x509.ECDSAWithSHA256 {
		t.Errorf("%+v is no signing authority", c)
	}
	if c.Subject.CommonName == other.Cert.Subject.CommonName {
		t.Errorf("two of them are called %s", c.Subject.CommonName)
	}
	if !strings.Contains(sealed, "PRIVATE KEY") || strings.Contains(a.CertificatePEM(), "PRIVATE KEY") ||
		!strings.HasPrefix(a.CertificatePEM(), "-----BEGIN CERTIFICATE-----\n") {
		t.Errorf("its public half is %s", a.CertificatePEM())
	}
}

// A CERTIFICATE FOR A SIGN-IN SAYS WHO SIGNS IN, for minutes, under a key that no other
// has, and can sign no further one.
func TestACertificateForASignInSaysWhoSignsIn(t *testing.T) {
	t.Parallel()
	a, _ := made(t)
	now := time.Now().UTC().Truncate(time.Second)
	leaf, key, err := a.Leaf("crewlet-acme-seat-sre-0a1b2c", now, 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(a.Cert)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: pool, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Errorf("the authority doesn't vouch for it: %v", err)
	}
	if leaf.IsCA || leaf.Subject.CommonName != "crewlet-acme-seat-sre-0a1b2c" || !leaf.NotAfter.Equal(now.Add(15*time.Minute)) || !leaf.NotBefore.Equal(now.Add(-Skew)) {
		t.Errorf("%s from %s to %s, an authority: %v", leaf.Subject, leaf.NotBefore, leaf.NotAfter, leaf.IsCA)
	}
	again, second, err := a.Leaf("x", now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if again.SerialNumber.Cmp(leaf.SerialNumber) == 0 || second.(*ecdsa.PrivateKey).Equal(key) {
		t.Error("a second one has the first one's key or number")
	}
	for _, bad := range []string{"", strings.Repeat("a", MaxName+1), "a\nb", "é"} {
		if _, _, err := a.Leaf(bad, now, time.Minute); err == nil {
			t.Errorf("one was made for %q", bad)
		}
	}
}

// WHAT IS READ BACK IS AN AUTHORITY AND ITS OWN KEY, whole.
func TestWhatIsReadBackIsAnAuthorityAndItsOwnKey(t *testing.T) {
	t.Parallel()
	a, sealed := made(t)
	b, _ := made(t)
	key, _, _ := strings.Cut(sealed, "-----BEGIN CERTIFICATE")
	for name, text := range map[string]string{
		"nothing":             "",
		"no certificate":      key,
		"no key":              a.CertificatePEM(),
		"another's":           key + b.CertificatePEM(),
		"a broken block":      strings.Replace(sealed, "CERTIFICATE-----\nMI", "CERTIFICATE-----\nAA", 1),
		"no authority's cert": key + leafPEM(t, a),
	} {
		if _, err := Parse(text); err == nil {
			t.Errorf("%s was read as one", name)
		}
	}
}

func leafPEM(t *testing.T, a *Authority) string {
	t.Helper()
	leaf, _, err := a.Leaf("x", time.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return certificatePEM(leaf.Raw)
}
