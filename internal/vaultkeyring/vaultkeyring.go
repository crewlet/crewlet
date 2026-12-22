// Package vaultkeyring opens a keyring kept as HashiCorp Vault transit
// ciphertext: each entry of `secrets.keys` stored wrapped under a Vault transit
// key, so the node's host holds no key material at rest and only the engine's
// memory ever holds it in the clear.
//
// # What it does, once per start
//
// [ReadWrapped] reads the wrapped entries from a directory, one file per key
// id holding that entry's ciphertext (a mounted Kubernetes Secret has this
// shape). [Unwrap] then logs in at `auth/<mount>/login` with the role and a
// service account token (Vault's JWT and Kubernetes auth methods take the same
// login), decrypts each entry at `<transit mount>/decrypt/<key>` and returns
// the plaintext in the form `secrets.keys[].material` takes. The Vault token
// lives in one call's frame and is dropped on return: nothing here renews,
// revokes or keeps it, so a running engine never calls Vault again.
//
// # Why it fails closed and never retries
//
// A keyring that does not open is a node that does not start, as one with no
// keyring is refused today. Retrying in process would only hold a half-started
// node; the supervisor's restart backoff retries a fresh start instead.
//
// # What it never says
//
// No error, log line or panic carries the service account token, the Vault
// token, a ciphertext or a key already decrypted: Vault's own error text, and
// a transport's, is passed on only with each of them removed ([scrub]), and
// each failure names the role, mount, key and entry id.
//
// # Its own transport
//
// Calls go over a transport of their own: no proxy from the environment, TLS
// verified against the configured bundle, no redirect followed (it would carry
// the token elsewhere), and plain http only to a literal loopback address or
// `localhost` ([PlainHTTPAllowed]), since the answers carry keys.
//
// # What the engine's user can read
//
// For the pod's life the token file and the wrapped entries stay readable by
// the user the engine runs as, so anything running as that user can log in as
// the engine's role and decrypt them. That is no regression: a keyring held in
// the file is readable by the same user in the clear. A token handed over once
// at start and then removed (an init container's short-lived token) would
// close it, and is not built.
//
// # Why a leaf
//
// It imports nothing of the engine, so the configuration that names its
// inputs can call it without a cycle.
package vaultkeyring

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Source is where a wrapped keyring is opened: Vault's address, how the engine
// logs in, and the transit key its entries are wrapped under.
type Source struct {
	// Address is Vault's base URL, such as https://vault.example.com:8200.
	Address string
	// CAFile is a PEM bundle Vault's certificate is verified against; empty
	// trusts the system's roots.
	CAFile string
	// AuthMount is the JWT or Kubernetes auth mount's path, without `auth/`.
	AuthMount string
	// Role is the role the engine logs in as.
	Role string
	// TokenFile holds the service account token presented at login.
	TokenFile string
	// TransitMount is the transit secrets engine's path.
	TransitMount string
	// TransitKey is the transit key every entry is wrapped under.
	TransitKey string
}

// requestTimeout bounds each call to Vault. A login may make Vault fetch the
// issuer's signing keys first, a second or two on a cold cache; past this the
// start fails and the supervisor's backoff tries a fresh one.
const requestTimeout = 30 * time.Second

// Size limits on what is read: a wrapped 32-byte key is under 100 bytes and a
// projected token under 2 KiB, so anything past these is not one.
const (
	maxWrappedBytes  = 4 << 10
	maxTokenBytes    = 16 << 10
	maxResponseBytes = 64 << 10
)

// ErrUnwrap is every failure to open a wrapped keyring.
var ErrUnwrap = errors.New("the keyring could not be unwrapped from Vault")

// PlainHTTPAllowed reports whether a Vault address on host may be plain http:
// a literal loopback address or `localhost`, never a name that resolves
// elsewhere (a `*.localhost` name is resolved like any other).
func PlainHTTPAllowed(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// ReadWrapped reads the wrapped entries in dir: each regular file is one entry,
// its name the key id and its content the transit ciphertext. Names starting
// with `..` are a mounted Secret's own bookkeeping and are skipped.
func ReadWrapped(dir string) (map[string]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("%w: reading the wrapped entries: %w", ErrUnwrap, err)
	}
	wrapped := make(map[string]string, len(entries))
	for _, entry := range entries {
		id := entry.Name()
		if strings.HasPrefix(id, "..") {
			continue
		}
		path := filepath.Join(dir, id)
		// Stat follows the mounted Secret's symlinks to the file they name.
		info, err := os.Stat(path)
		if err != nil {
			return nil, fmt.Errorf("%w: reading entry %q: %w", ErrUnwrap, id, err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		content, err := readLimited(path, maxWrappedBytes)
		if err != nil {
			return nil, fmt.Errorf("%w: reading entry %q: %w", ErrUnwrap, id, err)
		}
		ciphertext := strings.TrimSpace(string(content))
		if !strings.HasPrefix(ciphertext, "vault:") {
			return nil, fmt.Errorf("%w: entry %q is not a Vault transit ciphertext (vault:v<n>:...)", ErrUnwrap, id)
		}
		wrapped[id] = ciphertext
	}
	if len(wrapped) == 0 {
		return nil, fmt.Errorf("%w: %s holds no wrapped entry", ErrUnwrap, dir)
	}
	return wrapped, nil
}

// Unwrap logs in to Vault and decrypts each wrapped entry, returning each
// entry's plaintext (base64, as Vault returns it) by key id. The token is
// dropped when it returns.
func Unwrap(ctx context.Context, src Source, wrapped map[string]string) (map[string]string, error) {
	raw, err := readLimited(src.TokenFile, maxTokenBytes)
	if err != nil {
		return nil, fmt.Errorf("%w: reading the service account token: %w", ErrUnwrap, err)
	}
	jwt := strings.TrimSpace(string(raw))
	if jwt == "" {
		return nil, fmt.Errorf("%w: the service account token file %s is empty", ErrUnwrap, src.TokenFile)
	}
	c, err := newClient(src)
	if err != nil {
		return nil, err
	}
	secrets := []string{jwt}
	for _, ciphertext := range wrapped {
		secrets = append(secrets, ciphertext)
	}
	c.secrets = secrets

	var login struct {
		Auth struct {
			ClientToken string `json:"client_token"`
		} `json:"auth"`
	}
	if err := c.post(ctx, "auth/"+src.AuthMount+"/login", "", map[string]string{"role": src.Role, "jwt": jwt}, &login); err != nil {
		return nil, fmt.Errorf("%w: logging in at auth/%s as role %q: %w", ErrUnwrap, src.AuthMount, src.Role, err)
	}
	token := login.Auth.ClientToken
	if token == "" {
		return nil, fmt.Errorf("%w: logging in at auth/%s as role %q: Vault returned no token", ErrUnwrap, src.AuthMount, src.Role)
	}
	c.secrets = append(c.secrets, token)

	plain := make(map[string]string, len(wrapped))
	decrypt := src.TransitMount + "/decrypt/" + src.TransitKey
	for _, id := range slices.Sorted(maps.Keys(wrapped)) {
		var out struct {
			Data struct {
				Plaintext string `json:"plaintext"`
			} `json:"data"`
		}
		if err := c.post(ctx, decrypt, token, map[string]string{"ciphertext": wrapped[id]}, &out); err != nil {
			return nil, fmt.Errorf("%w: decrypting entry %q with %s as role %q: %w", ErrUnwrap, id, decrypt, src.Role, err)
		}
		if out.Data.Plaintext == "" {
			return nil, fmt.Errorf("%w: decrypting entry %q with %s: Vault returned no plaintext", ErrUnwrap, id, decrypt)
		}
		// A later entry's failure must not repeat an earlier entry's key.
		c.secrets = append(c.secrets, out.Data.Plaintext)
		plain[id] = out.Data.Plaintext
	}
	return plain, nil
}

// client is one start's conversation with Vault. secrets are the values its
// errors must never carry.
type client struct {
	base    *url.URL
	http    *http.Client
	secrets []string
}

func newClient(src Source) (*client, error) {
	base, err := url.Parse(strings.TrimRight(src.Address, "/"))
	if err != nil || base.Host == "" {
		return nil, fmt.Errorf("%w: the address %q is not a URL", ErrUnwrap, src.Address)
	}
	// Checked again here, not only where the address is configured: the
	// answers carry keys, so no caller reaches Vault over plain http elsewhere.
	if base.Scheme != "https" && (base.Scheme != "http" || !PlainHTTPAllowed(base.Hostname())) {
		return nil, fmt.Errorf("%w: the address %q is not https, or plain http on a loopback address", ErrUnwrap, src.Address)
	}
	var pool *x509.CertPool
	if src.CAFile != "" {
		pem, err := readLimited(src.CAFile, maxResponseBytes)
		if err != nil {
			return nil, fmt.Errorf("%w: reading the CA bundle: %w", ErrUnwrap, err)
		}
		pool = x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("%w: the CA bundle %s holds no PEM certificate", ErrUnwrap, src.CAFile)
		}
	}
	dialer := &net.Dialer{Timeout: requestTimeout, KeepAlive: requestTimeout}
	hc := &http.Client{
		// Its own transport, so no proxy from the environment sees a token
		// and no other client's settings apply.
		Transport: &http.Transport{
			Proxy:               nil,
			DialContext:         dialer.DialContext,
			TLSClientConfig:     &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout: requestTimeout,
			ForceAttemptHTTP2:   true,
			MaxIdleConns:        1,
		},
		// Vault's standbys forward rather than redirect, and a redirect would
		// carry the token wherever it points: one is an answer, not followed.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &client{base: base, http: hc}, nil
}

// post sends body to path under /v1 and decodes a 2xx answer into out.
func (c *client) post(ctx context.Context, path, token string, body any, out any) error {
	// The bound is the context's rather than the http.Client's, so one check
	// tells an answer it cut from one Vault wrote badly.
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base.JoinPath("v1", path).String(), bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-Vault-Token", token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return errors.New(c.scrub(err.Error()))
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return c.unusable(ctx, fmt.Errorf("reading the answer: %w", err))
	}
	if len(answer) > maxResponseBytes {
		return fmt.Errorf("status %d: the answer is larger than %d bytes", resp.StatusCode, maxResponseBytes)
	}
	if resp.StatusCode/100 != 2 {
		var failure struct {
			Errors []string `json:"errors"`
		}
		_ = json.Unmarshal(answer, &failure)
		said := strings.Join(failure.Errors, "; ")
		if said == "" {
			said = http.StatusText(resp.StatusCode)
		}
		return fmt.Errorf("status %d: %s", resp.StatusCode, c.scrub(said))
	}
	if err := json.Unmarshal(answer, out); err != nil {
		return c.unusable(ctx, fmt.Errorf("the answer is not JSON: %w", err))
	}
	return nil
}

// unusable is why an answer could not be used. Once ctx has ended, that is the
// bound or the cancellation that ended it: a server that sees its connection
// close may still send an empty or partial answer, and "not JSON" would point
// an operator at Vault for a start that was cut short.
func (c *client) unusable(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		err = fmt.Errorf("the answer was cut short: %w", context.Cause(ctx))
	}
	return errors.New(c.scrub(err.Error()))
}

// scrub removes every secret of this start from text Vault or the network
// wrote, which might echo what it was sent.
func (c *client) scrub(text string) string {
	for _, s := range c.secrets {
		if s != "" {
			text = strings.ReplaceAll(text, s, "[redacted]")
		}
	}
	return text
}

func readLimited(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	content, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(content)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, limit)
	}
	return content, nil
}
