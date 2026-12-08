// Package vaultkeyringtest is a recorded fake of the two Vault calls a wrapped
// keyring needs: a JWT or Kubernetes login and a transit decrypt, answered in
// the shapes Vault answers them, over TLS with a certificate of its own.
package vaultkeyringtest

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Vault is one fake server. Its fields are what a login must present and
// where the transit key lives; set them before the first request.
type Vault struct {
	URL, CAFile              string
	Mount, Role, JWT         string
	TransitMount, TransitKey string
	// Echo makes every refusal repeat the request body, as a careless
	// proxy might, so a test can hold errors to never carrying it.
	Echo bool

	mu        sync.Mutex
	plain     map[string]string
	tokens    map[string]bool
	logins    int
	decrypts  int
	unhandled []string
}

// New starts a fake Vault for t, with one role and one transit key.
func New(t *testing.T) *Vault {
	t.Helper()
	v := &Vault{
		Mount: "cell-a", Role: "company-a-engine", JWT: "header.payload." + randomText(t),
		TransitMount: "transit", TransitKey: "company-a",
		plain: map[string]string{}, tokens: map[string]bool{},
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(v.serve))
	t.Cleanup(srv.Close)
	v.URL = srv.URL
	v.CAFile = filepath.Join(t.TempDir(), "ca.crt")
	block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(v.CAFile, block, 0o600); err != nil {
		t.Fatal(err)
	}
	return v
}

// Wrap returns the ciphertext Vault would hand back for plaintext under the
// transit key (datakey/wrapped's answer), and remembers it for decrypt.
func (v *Vault) Wrap(t *testing.T, plaintext []byte) string {
	t.Helper()
	ciphertext := "vault:v1:" + randomText(t)
	v.mu.Lock()
	defer v.mu.Unlock()
	v.plain[ciphertext] = base64.StdEncoding.EncodeToString(plaintext)
	return ciphertext
}

// TokenFile writes the login's service account token to a file and returns
// its path, as a projected token is mounted.
func (v *Vault) TokenFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(v.JWT+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// Calls reports how many logins and decrypts were answered, and every request
// to a path this fake does not serve.
func (v *Vault) Calls() (logins, decrypts int, unhandled []string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.logins, v.decrypts, append([]string(nil), v.unhandled...)
}

func (v *Vault) serve(w http.ResponseWriter, r *http.Request) {
	var body map[string]string
	_ = json.NewDecoder(r.Body).Decode(&body)
	v.mu.Lock()
	defer v.mu.Unlock()
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/"+v.Mount+"/login":
		v.logins++
		if body["role"] != v.Role || body["jwt"] != v.JWT {
			v.refuse(w, http.StatusForbidden, "permission denied", body)
			return
		}
		token := "hvb." + base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("t", 24)+r.RemoteAddr))
		v.tokens[token] = true
		answer(w, http.StatusOK, map[string]any{"auth": map[string]any{
			"client_token": token, "policies": []string{v.Role}, "lease_duration": 300, "renewable": false,
		}})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/"+v.TransitMount+"/decrypt/"+v.TransitKey:
		v.decrypts++
		if !v.tokens[r.Header.Get("X-Vault-Token")] {
			v.refuse(w, http.StatusForbidden, "permission denied", body)
			return
		}
		plain, ok := v.plain[body["ciphertext"]]
		if !ok {
			v.refuse(w, http.StatusBadRequest, "cipher: message authentication failed", body)
			return
		}
		answer(w, http.StatusOK, map[string]any{"data": map[string]string{"plaintext": plain}})
	default:
		v.unhandled = append(v.unhandled, r.Method+" "+r.URL.Path)
		v.refuse(w, http.StatusNotFound, "unsupported path", body)
	}
}

func (v *Vault) refuse(w http.ResponseWriter, status int, said string, body map[string]string) {
	errs := []string{said}
	if v.Echo {
		for k, val := range body {
			errs = append(errs, k+"="+val)
		}
	}
	answer(w, status, map[string]any{"errors": errs})
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func randomText(t *testing.T) string {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b)
}
