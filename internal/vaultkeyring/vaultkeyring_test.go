package vaultkeyring_test

import (
	"bytes"
	"context"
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

// secretsOf are every value a failure must not carry: the service account
// token, every Vault token issued, every ciphertext and every key.
func secretsOf(v *vaultkeyringtest.Vault, wrapped map[string]string, keys ...[]byte) []string {
	out := append([]string{v.JWT}, v.Tokens()...)
	for _, c := range wrapped {
		out = append(out, c)
	}
	for _, k := range keys {
		out = append(out, base64.StdEncoding.EncodeToString(k))
	}
	return out
}

func carriesNone(t *testing.T, err error, secrets []string) {
	t.Helper()
	for _, s := range secrets {
		if strings.Contains(err.Error(), s) {
			t.Errorf("the failure carries %q: %v", s, err)
		}
	}
}

// Vault, or anything between, may repeat what it was sent and what it has
// answered. The error a person reads names the role and entry, never the
// service account token, the Vault token, a ciphertext or a key: each case
// fails if its value is not scrubbed.
func TestNoFailureCarriesATokenACiphertextOrAKey(t *testing.T) {
	t.Parallel()
	t.Run("a refused login", func(t *testing.T) {
		t.Parallel()
		v := vaultkeyringtest.New(t)
		v.Echo = true
		src := source(t, v)
		src.Role = "company-b-engine"
		wrapped := map[string]string{"key-1": v.Wrap(t, make([]byte, 32))}
		_, err := vaultkeyring.Unwrap(t.Context(), src, wrapped)
		if !errors.Is(err, vaultkeyring.ErrUnwrap) || !strings.Contains(err.Error(), "company-b-engine") {
			t.Fatalf("a refused login answered %v, want ErrUnwrap naming the role", err)
		}
		carriesNone(t, err, secretsOf(v, wrapped))
	})
	t.Run("a second entry refused after the first decrypted", func(t *testing.T) {
		t.Parallel()
		v := vaultkeyringtest.New(t)
		v.Echo = true
		first := bytes.Repeat([]byte{9}, 32)
		wrapped := map[string]string{"key-1": v.Wrap(t, first), "key-2": "vault:v1:bm90LXdyYXBwZWQtYnktdGhpcy1rZXk="}
		_, err := vaultkeyring.Unwrap(t.Context(), source(t, v), wrapped)
		if err == nil || !strings.Contains(err.Error(), `"key-2"`) {
			t.Fatalf("a second entry Vault cannot open answered %v, want a failure naming it", err)
		}
		if len(v.Tokens()) != 1 {
			t.Fatalf("the case logged in %d times", len(v.Tokens()))
		}
		carriesNone(t, err, secretsOf(v, wrapped, first))
	})
}

// Each way a decrypt can go wrong ends the start, names the entry, and carries
// nothing it was sent.
//
// In the case with no answer the deadline falls once Vault holds the decrypt,
// and the handler aborts rather than returns: a return sends an empty 200, and
// a client closing its connection at the deadline may still read one.
func TestEveryBadDecryptAnswerFailsClosed(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, want string
		answer     http.HandlerFunc // nil for none before the deadline
	}{
		{"a server error", "status 503", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, `{"errors":["Vault is sealed"]}`, http.StatusServiceUnavailable)
		}},
		{"a 2xx with no plaintext", "no plaintext", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"data":{}}`))
		}},
		{"an oversized answer", "larger than", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"data":{"plaintext":"` + strings.Repeat("A", 70<<10) + `"}}`))
		}},
		{"a truncated answer", "not JSON", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"data":{"plaintext":"AAAA`))
		}},
		{"no answer before the deadline", "deadline", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			v := vaultkeyringtest.New(t)
			v.Decrypt = c.answer
			ctx := t.Context()
			if c.answer == nil {
				// The start's own bound is requestTimeout; a cancelled start
				// ends the same way, sooner.
				bounded, end := context.WithCancelCause(ctx)
				defer end(nil)
				ctx = bounded
				v.Decrypt = func(_ http.ResponseWriter, r *http.Request) {
					end(context.DeadlineExceeded)
					<-r.Context().Done()
					panic(http.ErrAbortHandler)
				}
			}
			wrapped := map[string]string{"key-1": v.Wrap(t, make([]byte, 32))}
			_, err := vaultkeyring.Unwrap(ctx, source(t, v), wrapped)
			if !errors.Is(err, vaultkeyring.ErrUnwrap) || !strings.Contains(err.Error(), c.want) ||
				!strings.Contains(err.Error(), `"key-1"`) {
				t.Fatalf("answered %v, want ErrUnwrap naming the entry and saying %q", err, c.want)
			}
			carriesNone(t, err, secretsOf(v, wrapped))
		})
	}
}

// A token file that holds nothing is no login: nothing is sent.
func TestAnEmptyTokenFileLogsInNowhere(t *testing.T) {
	t.Parallel()
	v := vaultkeyringtest.New(t)
	src := source(t, v)
	src.TokenFile = filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(src.TokenFile, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := vaultkeyring.Unwrap(t.Context(), src, map[string]string{"key-1": v.Wrap(t, make([]byte, 32))})
	if !errors.Is(err, vaultkeyring.ErrUnwrap) || !strings.Contains(err.Error(), "empty") {
		t.Errorf("an empty token file answered %v", err)
	}
	if logins, _, _ := v.Calls(); logins != 0 {
		t.Errorf("Vault saw %d logins without a token", logins)
	}
}

// Plain http reaches only a literal loopback address or localhost: a name
// under .localhost resolves like any other.
func TestPlainHTTPReachesOnlyLoopback(t *testing.T) {
	t.Parallel()
	for host, want := range map[string]bool{
		"127.0.0.1": true, "[::1]": true, "localhost": true, "LOCALHOST": true,
		"vault.localhost": false, "vault.example.com": false, "10.0.0.1": false,
	} {
		if got := vaultkeyring.PlainHTTPAllowed(host); got != want {
			t.Errorf("PlainHTTPAllowed(%q) = %v, want %v", host, got, want)
		}
	}
	v := vaultkeyringtest.New(t)
	src := source(t, v)
	src.Address = "http://vault.localhost:8200"
	if _, err := vaultkeyring.Unwrap(t.Context(), src, map[string]string{"key-1": "vault:v1:x"}); err == nil ||
		!strings.Contains(err.Error(), "not https") {
		t.Errorf("plain http to a .localhost name answered %v, want a refusal before any dial", err)
	}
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

// A Secret's keys mounted under a subdirectory (items with a path, as the
// operator mounts them beside crewlet.yaml) leave the directory itself a link:
// keyring -> ..data/keyring, holding the files.
func TestReadWrappedFollowsAMountedSubdirectory(t *testing.T) {
	t.Parallel()
	mount := t.TempDir()
	stamp := filepath.Join(mount, "..2026_12_08_10_00_00.000000002")
	if err := os.MkdirAll(filepath.Join(stamp, "keyring"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stamp, "keyring", "key-1"), []byte("vault:v1:AAAA"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Base(stamp), filepath.Join(mount, "..data")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..data", "keyring"), filepath.Join(mount, "keyring")); err != nil {
		t.Fatal(err)
	}
	wrapped, err := vaultkeyring.ReadWrapped(filepath.Join(mount, "keyring"))
	if err != nil || len(wrapped) != 1 || wrapped["key-1"] != "vault:v1:AAAA" {
		t.Errorf("read %v (%v), want the one entry through the links", wrapped, err)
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

// handoffSource is source with a handoff file in a directory of its own, and
// a service account token file that does not exist: a start that takes the
// handed-over token must not need it.
func handoffSource(t *testing.T, v *vaultkeyringtest.Vault) (login, start vaultkeyring.Source) {
	t.Helper()
	login = source(t, v)
	login.HandoffFile = filepath.Join(t.TempDir(), "token")
	start = login
	start.TokenFile = filepath.Join(t.TempDir(), "absent")
	return login, start
}

// A token handed over is taken by one start, which logs in nowhere itself and
// leaves no token behind; the next start finds none and says it needs a
// fresh login, asking Vault nothing.
func TestAHandedOverTokenOpensOneStartAndIsGoneAfterIt(t *testing.T) {
	t.Parallel()
	v := vaultkeyringtest.New(t)
	key := bytes.Repeat([]byte{4}, 32)
	wrapped := map[string]string{"key-1": v.Wrap(t, key)}
	login, start := handoffSource(t, v)

	lease, err := vaultkeyring.Handoff(t.Context(), login)
	if err != nil || lease != 300*time.Second {
		t.Fatalf("handoff: %v, lease %s; want the role's 5-minute token", err, lease)
	}
	info, err := os.Stat(login.HandoffFile)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the handed-over token is %v (%v), want a file only its owner reads", info, err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(login.HandoffFile), ".handoff-*")); len(leftovers) != 0 {
		t.Errorf("the handoff left %v beside the token", leftovers)
	}

	plain, err := vaultkeyring.Unwrap(t.Context(), start, wrapped)
	if err != nil || plain["key-1"] != base64.StdEncoding.EncodeToString(key) {
		t.Fatalf("a start with the handed-over token: %v, %q", err, plain["key-1"])
	}
	if _, err := os.Stat(login.HandoffFile); !os.IsNotExist(err) {
		t.Errorf("the token outlasts the start that took it: %v", err)
	}
	logins, decrypts, unhandled := v.Calls()
	if logins != 1 || decrypts != 1 || len(unhandled) != 0 {
		t.Errorf("Vault saw %d logins, %d decrypts and %v; want the handoff's login and one decrypt", logins, decrypts, unhandled)
	}

	_, err = vaultkeyring.Unwrap(t.Context(), start, wrapped)
	if !errors.Is(err, vaultkeyring.ErrHandoffSpent) || !errors.Is(err, vaultkeyring.ErrUnwrap) {
		t.Fatalf("a second start answered %v, want ErrHandoffSpent", err)
	}
	if again, decryptsAgain, _ := v.Calls(); again != 1 || decryptsAgain != 1 {
		t.Errorf("a start with no token asked Vault (%d logins, %d decrypts in all)", again, decryptsAgain)
	}
}

// A start that fails part way has still removed the token: nothing running
// beside a half-started engine can log in with it.
func TestAFailedStartLeavesNoHandedOverToken(t *testing.T) {
	t.Parallel()
	v := vaultkeyringtest.New(t)
	v.Echo = true
	login, start := handoffSource(t, v)
	if _, err := vaultkeyring.Handoff(t.Context(), login); err != nil {
		t.Fatalf("handoff: %v", err)
	}
	wrapped := map[string]string{"key-1": "vault:v1:bm90LXdyYXBwZWQtYnktdGhpcy1rZXk="}
	_, err := vaultkeyring.Unwrap(t.Context(), start, wrapped)
	if err == nil || errors.Is(err, vaultkeyring.ErrHandoffSpent) {
		t.Fatalf("an entry Vault cannot open answered %v, want the decrypt's failure", err)
	}
	carriesNone(t, err, secretsOf(v, wrapped))
	if _, err := os.Stat(login.HandoffFile); !os.IsNotExist(err) {
		t.Errorf("the token outlasts the failed start: %v", err)
	}
}

// Only a short, non-renewable token is handed over: one that outlives the
// projected token it replaces, or can be kept alive, is refused and written
// nowhere, naming the role and what to set.
func TestOnlyAShortBatchTokenIsHandedOver(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		lease     int
		renewable bool
		want      string
	}{
		{"an hour's token", 3600, false, "token_ttl"},
		{"a token with no lease", 0, false, "token_ttl"},
		{"a renewable token", 300, true, "token_type batch"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			v := vaultkeyringtest.New(t)
			v.LeaseSeconds, v.Renewable = c.lease, c.renewable
			login, _ := handoffSource(t, v)
			_, err := vaultkeyring.Handoff(t.Context(), login)
			if !errors.Is(err, vaultkeyring.ErrHandoff) || !strings.Contains(err.Error(), c.want) ||
				!strings.Contains(err.Error(), v.Role) {
				t.Fatalf("handoff answered %v, want ErrHandoff naming the role and %q", err, c.want)
			}
			carriesNone(t, err, secretsOf(v, nil))
			if _, err := os.Stat(login.HandoffFile); !os.IsNotExist(err) {
				t.Errorf("a refused token was handed over: %v", err)
			}
		})
	}
	t.Run("ten minutes, the most", func(t *testing.T) {
		t.Parallel()
		v := vaultkeyringtest.New(t)
		v.LeaseSeconds = int(vaultkeyring.MaxHandoffLease / time.Second)
		login, _ := handoffSource(t, v)
		if _, err := vaultkeyring.Handoff(t.Context(), login); err != nil {
			t.Fatalf("a token of the longest lease allowed: %v", err)
		}
	})
}

// A refused login hands nothing over and repeats neither the service account
// token nor anything Vault echoes of it.
func TestARefusedHandoffLoginCarriesNoToken(t *testing.T) {
	t.Parallel()
	v := vaultkeyringtest.New(t)
	v.Echo = true
	login, _ := handoffSource(t, v)
	login.Role = "company-b-engine"
	_, err := vaultkeyring.Handoff(t.Context(), login)
	if !errors.Is(err, vaultkeyring.ErrHandoff) || !strings.Contains(err.Error(), "company-b-engine") {
		t.Fatalf("a refused login answered %v, want ErrHandoff naming the role", err)
	}
	carriesNone(t, err, secretsOf(v, nil))
	if _, err := os.Stat(login.HandoffFile); !os.IsNotExist(err) {
		t.Errorf("a refused login handed something over: %v", err)
	}
}
