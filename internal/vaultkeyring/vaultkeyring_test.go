package vaultkeyring_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/vaultkeyring"
	"github.com/crewlet/crewlet/internal/vaultkeyring/vaultkeyringtest"
)

func source(t *testing.T, v *vaultkeyringtest.Vault) vaultkeyring.Source {
	t.Helper()
	return vaultkeyring.Source{
		Address: v.URL, CAFile: v.CAFile, AuthMount: v.Mount, Role: v.Role,
		TokenFile: v.TokenFile(t), TransitMount: v.TransitMount, TransitKey: v.TransitKey,
	}
}

// The start logs in once and decrypts each entry once, and asks Vault for
// nothing else: no renewal, lookup or revocation of the token it drops.
func TestAWrappedKeyringOpensWithOneLoginAndOneDecryptPerEntry(t *testing.T) {
	t.Parallel()
	v := vaultkeyringtest.New(t)
	one, two := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	wrapped := map[string]string{"key-1": v.Wrap(t, one), "key-2": v.Wrap(t, two)}

	plain, err := vaultkeyring.Unwrap(t.Context(), source(t, v), wrapped)
	if err != nil {
		t.Fatalf("unwrap: %v", err)
	}
	for id, want := range map[string][]byte{"key-1": one, "key-2": two} {
		if got := plain[id]; got != base64.StdEncoding.EncodeToString(want) {
			t.Errorf("entry %s unwrapped to %q, want the key it wraps", id, got)
		}
	}
	logins, decrypts, unhandled := v.Calls()
	if logins != 1 || decrypts != 2 || len(unhandled) != 0 {
		t.Errorf("Vault saw %d logins, %d decrypts and %v; want one login, one decrypt per entry and nothing else",
			logins, decrypts, unhandled)
	}
}

// Vault, or anything between, may repeat what it was sent in a refusal. The
// error a person reads names the role and entry, never the token, the
// ciphertext or the service account token.
func TestNoFailureCarriesTheTokenOrACiphertext(t *testing.T) {
	t.Parallel()
	t.Run("login", func(t *testing.T) {
		t.Parallel()
		v := vaultkeyringtest.New(t)
		v.Echo = true
		src := source(t, v)
		src.Role = "company-b-engine"
		_, err := vaultkeyring.Unwrap(t.Context(), src, map[string]string{"key-1": v.Wrap(t, make([]byte, 32))})
		if err == nil || !errors.Is(err, vaultkeyring.ErrUnwrap) {
			t.Fatalf("a refused login answered %v, want ErrUnwrap", err)
		}
		if strings.Contains(err.Error(), v.JWT) || !strings.Contains(err.Error(), "company-b-engine") {
			t.Errorf("the refusal must name the role and never the token: %v", err)
		}
	})
	t.Run("decrypt", func(t *testing.T) {
		t.Parallel()
		v := vaultkeyringtest.New(t)
		v.Echo = true
		foreign := "vault:v1:bm90LXdyYXBwZWQtYnktdGhpcy1rZXk="
		_, err := vaultkeyring.Unwrap(t.Context(), source(t, v), map[string]string{"key-1": foreign})
		if err == nil {
			t.Fatal("a ciphertext Vault cannot open unwrapped")
		}
		if strings.Contains(err.Error(), foreign) || !strings.Contains(err.Error(), `"key-1"`) {
			t.Errorf("the refusal must name the entry and never its ciphertext: %v", err)
		}
	})
}

// A redirect would carry the Vault token to wherever it points, so it is an
// answer, never followed.
func TestARedirectIsRefusedRatherThanFollowed(t *testing.T) {
	t.Parallel()
	var reached atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }))
	t.Cleanup(elsewhere.Close)
	redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirecting.Close)
	v := vaultkeyringtest.New(t)
	src := source(t, v)
	src.Address, src.CAFile = redirecting.URL, ""

	if _, err := vaultkeyring.Unwrap(t.Context(), src, map[string]string{"key-1": "vault:v1:x"}); err == nil {
		t.Fatal("a redirected login unwrapped")
	}
	if reached.Load() != 0 {
		t.Error("the login followed a redirect to another server")
	}
}

// Vault's certificate is verified against the configured bundle alone.
func TestAVaultCertificateOutsideTheBundleIsRefused(t *testing.T) {
	t.Parallel()
	v := vaultkeyringtest.New(t)
	wrapped := map[string]string{"key-1": v.Wrap(t, make([]byte, 32))}
	for name, ca := range map[string]string{"another CA": otherCA(t), "the system's roots": ""} {
		src := source(t, v)
		src.CAFile = ca
		if _, err := vaultkeyring.Unwrap(t.Context(), src, wrapped); err == nil {
			t.Errorf("trusting %s, a server it does not vouch for unwrapped the keyring", name)
		}
	}
	if logins, _, _ := v.Calls(); logins != 0 {
		t.Errorf("an unverified server was sent %d logins", logins)
	}
}

// otherCA writes a self-signed certificate no fake Vault serves.
func otherCA(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "another CA"},
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// A mounted Secret is a directory of symlinks into a timestamped directory,
// with `..data` naming the current one: each key is read through its link and
// the bookkeeping is skipped.
func TestReadWrappedReadsAMountedSecretsLayout(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stamp := filepath.Join(dir, "..2026_12_08_10_00_00.000000001")
	if err := os.Mkdir(stamp, 0o700); err != nil {
		t.Fatal(err)
	}
	for id, ciphertext := range map[string]string{"key-1": "vault:v1:AAAA\n", "key-2": "vault:v2:BBBB"} {
		if err := os.WriteFile(filepath.Join(stamp, id), []byte(ciphertext), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join("..data", id), filepath.Join(dir, id)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Base(stamp), filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}

	wrapped, err := vaultkeyring.ReadWrapped(dir)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(wrapped) != 2 || wrapped["key-1"] != "vault:v1:AAAA" || wrapped["key-2"] != "vault:v2:BBBB" {
		t.Errorf("read %v, want the two entries trimmed and nothing of the mount's bookkeeping", wrapped)
	}
}

// What is not a wrapped entry ends the start, as an empty directory does.
func TestReadWrappedRefusesWhatIsNotAKeyring(t *testing.T) {
	t.Parallel()
	plaintext := t.TempDir()
	if err := os.WriteFile(filepath.Join(plaintext, "key-1"), []byte(base64.StdEncoding.EncodeToString(make([]byte, 32))), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, dir := range map[string]string{"a plaintext key": plaintext, "an empty directory": t.TempDir()} {
		if _, err := vaultkeyring.ReadWrapped(dir); !errors.Is(err, vaultkeyring.ErrUnwrap) {
			t.Errorf("%s read as a wrapped keyring: %v", name, err)
		}
	}
}
