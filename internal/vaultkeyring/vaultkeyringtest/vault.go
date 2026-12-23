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
	// Echo makes every refusal repeat what it was sent (the body and the
	// X-Vault-Token header) and every plaintext it has answered, as a careless
	// server or proxy might, so a test can hold errors to never carrying them.
	Echo bool
	// Decrypt, set, answers every authorised decrypt in place of the transit
	// engine: a test's 5xx, empty, oversized, truncated or hanging answer.
	Decrypt http.HandlerFunc
	// LeaseSeconds and Renewable are what a login's token is issued with:
	// 300 and false, a short batch token, unless a test sets them.
	LeaseSeconds int
	Renewable    bool

	mu        sync.Mutex
	plain     map[string]string
	tokens    map[string]bool
	answered  []string
	logins    int
	decrypts  int
	unhandled []string
}

// New starts a fake Vault for t, with one role and one transit key.
func New(t *testing.T) *Vault {
	t.Helper()
	v := &Vault{
		Mount: "cell-a", Role: "company-a-engine", JWT: "header.payload." + randomText(t),
		TransitMount: "transit", TransitKey: "company-a", LeaseSeconds: 300,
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
	token := r.Header.Get("X-Vault-Token")
	if v.override(r, token) {
		v.Decrypt(w, r)
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/"+v.Mount+"/login":
		v.logins++
		if body["role"] != v.Role || body["jwt"] != v.JWT {
			v.refuse(w, http.StatusForbidden, "permission denied", body, token)
			return
		}
		issued := "hvb." + base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("t", 24)+r.RemoteAddr))
		v.tokens[issued] = true
		answer(w, http.StatusOK, map[string]any{"auth": map[string]any{
			"client_token": issued, "policies": []string{v.Role}, "lease_duration": v.LeaseSeconds, "renewable": v.Renewable,
		}})
	case r.Method == http.MethodPost && r.URL.Path == v.decryptPath():
		v.decrypts++
		if !v.tokens[token] {
			v.refuse(w, http.StatusForbidden, "permission denied", body, token)
			return
		}
		plain, ok := v.plain[body["ciphertext"]]
		if !ok {
			v.refuse(w, http.StatusBadRequest, "cipher: message authentication failed", body, token)
			return
		}
		v.answered = append(v.answered, plain)
		answer(w, http.StatusOK, map[string]any{"data": map[string]string{"plaintext": plain}})
	default:
		v.unhandled = append(v.unhandled, r.Method+" "+r.URL.Path)
		v.refuse(w, http.StatusNotFound, "unsupported path", body, token)
	}
}

// override reports whether Decrypt answers r, counting it: an authorised
// decrypt while Decrypt is set.
func (v *Vault) override(r *http.Request, token string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.Decrypt == nil || r.URL.Path != v.decryptPath() || !v.tokens[token] {
		return false
	}
	v.decrypts++
	return true
}

func (v *Vault) decryptPath() string { return "/v1/" + v.TransitMount + "/decrypt/" + v.TransitKey }

func (v *Vault) refuse(w http.ResponseWriter, status int, said string, body map[string]string, token string) {
	errs := []string{said}
	if v.Echo {
		for k, val := range body {
			errs = append(errs, k+"="+val)
		}
		errs = append(errs, "X-Vault-Token: "+token)
		errs = append(errs, v.answered...)
	}
	answer(w, status, map[string]any{"errors": errs})
}

// Tokens are the Vault tokens this fake has issued.
func (v *Vault) Tokens() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	out := make([]string, 0, len(v.tokens))
	for t := range v.tokens {
		out = append(out, t)
	}
	return out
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
