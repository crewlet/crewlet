package httpx

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A FILE OF AUTHORITIES IS A REGULAR ONE WITHIN ITS BOUND: a pipe or a device
// named by mistake adds none, as a missing file does, and never holds the call
// or fills the memory.
//
// Mutation: read the file with os.ReadFile, and the pipe is waited on for ever.
func TestAFileOfAuthoritiesIsARegularOneWithinItsBound(t *testing.T) {
	t.Parallel()
	server := httptest.NewTLSServer(nil)
	t.Cleanup(server.Close)
	authority := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	sized := func(size int) string {
		at := filepath.Join(t.TempDir(), "ca.pem")
		if err := os.WriteFile(at, append(authority, strings.Repeat("\n", size-len(authority))...), 0o600); err != nil {
			t.Fatal(err)
		}
		return at
	}
	pipe := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		file string
		adds bool
	}{
		"a pipe nobody writes":   {pipe, false},
		"a device without end":   {"/dev/zero", false},
		"a missing file":         {pipe + "-none", false},
		"a file at the bound":    {sized(maxCertificates), true},
		"a file past the bound":  {sized(maxCertificates + 1), false},
		"a file of its own size": {sized(len(authority)), true},
	} {
		if roots := RootsIn(map[string]string{"SSL_CERT_FILE": tc.file}, nil); (roots != nil) != tc.adds {
			t.Errorf("%s adds authorities: %t, want %t", name, roots != nil, tc.adds)
		}
	}
}

// A MACHINE'S OWN AUTHORITIES ARE NEVER ADDED TO by the built-in ones: they stand
// in where it has none, the company's own named by a variable beside them.
//
// Mutation: take the built-in ones for an empty pool alone, or always.
func TestBuiltInAuthoritiesStandInForNone(t *testing.T) {
	t.Parallel()
	authority := func() (*x509.Certificate, []byte) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		of := &x509.Certificate{SerialNumber: big.NewInt(1), IsCA: true, BasicConstraintsValid: true, NotAfter: time.Now().Add(time.Hour)}
		der, err := x509.CreateCertificate(rand.Reader, of, of, key.Public(), key)
		if err != nil {
			t.Fatal(err)
		}
		made, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		return made, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	}
	theirs, _ := authority()
	company, named := authority()
	ours, _ := authority()
	pool := func(of ...*x509.Certificate) *x509.CertPool {
		p := x509.NewCertPool()
		for _, one := range of {
			p.AddCert(one)
		}
		return p
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "company.pem"), named, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, env := range map[string]map[string]string{
		"none": {}, "a file": {"SSL_CERT_FILE": filepath.Join(dir, "company.pem")},
		"a directory": {"SSL_CERT_DIR": filepath.Join(dir, "none") + ":" + dir},
	} {
		held, with := authoritiesIn(env), []*x509.Certificate{}
		if name != "none" {
			with = append(with, company)
		}
		builtin := func(p *x509.CertPool) { p.AddCert(ours) }
		for machine, c := range map[string]struct{ has, want *x509.CertPool }{
			"none":                 {pool(), pool(append(with, ours)...)},
			"the variable's alone": {pool(with...), pool(append(with, ours)...)},
			"its own":              {pool(theirs), pool(append(with, theirs)...)},
		} {
			if got := rootsOf(c.has, held, builtin); !got.Equal(c.want) {
				t.Errorf("a variable naming %s on a machine with %s: other authorities than wanted", name, machine)
			}
		}
	}
}
