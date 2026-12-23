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
// # A token handed over at start
//
// With a handoff file, another process logs in ([Handoff], an init container
// alone holding the service account token) and leaves a short-lived token
// there, which [Unwrap] takes and removes before asking Vault anything.
//
// So once the engine has started, nothing it can read logs in to Vault. A
// second start finds no token ([ErrHandoffSpent]) and needs a fresh login.
//
// # What the engine's user can read
//
// Without a handoff, the token file stays readable by the engine's user for
// the pod's life, so anything running as that user can decrypt the entries:
// no regression, as a keyring held in the file is readable in the clear.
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
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/redact"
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
	// HandoffFile, set, is where a Vault token is handed over for one start
	// ([Handoff]): [Unwrap] takes it from there and does not log in.
	HandoffFile string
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

// ErrHandoffSpent is a start that finds no handed-over token: one is handed
// over per login and taken by the first start, so a restarted engine needs a
// fresh login, which under Kubernetes means its pod's init containers again.
var ErrHandoffSpent = errors.New("no Vault token was handed over for this start")

// ErrHandoff is every failure to log in and hand a token over.
var ErrHandoff = errors.New("no Vault token could be handed over")

// MaxHandoffLease is the longest a handed-over token may live: no longer than
// the projected service account token it stands in for, so the handoff never
// leaves a credential behind that outlives the one it replaces.
const MaxHandoffLease = 10 * time.Minute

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

// Unwrap logs in to Vault, or takes the token handed over in src.HandoffFile,
// and decrypts each wrapped entry, returning each one's plaintext (base64, as
// Vault returns it) by key id. The token is dropped when it returns.
func Unwrap(ctx context.Context, src Source, wrapped map[string]string) (map[string]string, error) {
	// A handed-over token is taken first, so it is gone however the rest goes.
	var handed, jwt string
	var err error
	if src.HandoffFile != "" {
		handed, err = takeHandoff(src.HandoffFile)
	} else {
		jwt, err = serviceAccountToken(src.TokenFile, ErrUnwrap)
	}
	if err != nil {
		return nil, err
	}
	c, err := newClient(src)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnwrap, err)
	}
	c.secrets = []string{handed, jwt}
	for _, ciphertext := range wrapped {
		c.secrets = append(c.secrets, ciphertext)
	}
	token := handed
	if token == "" {
		auth, err := c.login(ctx, src, jwt)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrUnwrap, err)
		}
		token = auth.ClientToken
	}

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

// Handoff logs in as src.Role with src.TokenFile and writes the Vault token to
// src.HandoffFile, mode 0600, for the engine's next start ([Unwrap]). It
// refuses a renewable token or one living past [MaxHandoffLease].
func Handoff(ctx context.Context, src Source) (time.Duration, error) {
	if src.HandoffFile == "" {
		return 0, fmt.Errorf("%w: no handoff file is configured", ErrHandoff)
	}
	jwt, err := serviceAccountToken(src.TokenFile, ErrHandoff)
	if err != nil {
		return 0, err
	}
	c, err := newClient(src)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrHandoff, err)
	}
	c.secrets = []string{jwt}
	auth, err := c.login(ctx, src, jwt)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrHandoff, err)
	}
	lease := time.Duration(auth.LeaseDuration) * time.Second
	at := fmt.Sprintf("auth/%s as role %q", src.AuthMount, src.Role)
	switch {
	case auth.Renewable:
		return 0, fmt.Errorf("%w: logging in at %s gave a renewable token, which whoever holds it can keep alive: "+
			"have the role issue batch tokens (token_type batch)", ErrHandoff, at)
	case lease <= 0 || lease > MaxHandoffLease:
		return 0, fmt.Errorf("%w: logging in at %s gave a token living %s, and a handed-over token lives at most %s: "+
			"set the role's token_ttl to %s or less", ErrHandoff, at, lease, MaxHandoffLease, MaxHandoffLease)
	}
	if err := writeHandoff(src.HandoffFile, auth.ClientToken); err != nil {
		return 0, fmt.Errorf("%w: writing %s: %w", ErrHandoff, src.HandoffFile, err)
	}
	return lease, nil
}

// loginAuth is the part of Vault's login answer a start reads.
type loginAuth struct {
	ClientToken   string `json:"client_token"`
	LeaseDuration int64  `json:"lease_duration"`
	Renewable     bool   `json:"renewable"`
}

// login logs in at auth/<mount>/login as src.Role and adds the token to what
// c's errors never carry.
func (c *client) login(ctx context.Context, src Source, jwt string) (loginAuth, error) {
	var answer struct {
		Auth loginAuth `json:"auth"`
	}
	if err := c.post(ctx, "auth/"+src.AuthMount+"/login", "", map[string]string{"role": src.Role, "jwt": jwt}, &answer); err != nil {
		return loginAuth{}, fmt.Errorf("logging in at auth/%s as role %q: %w", src.AuthMount, src.Role, err)
	}
	if answer.Auth.ClientToken == "" {
		return loginAuth{}, fmt.Errorf("logging in at auth/%s as role %q: Vault returned no token", src.AuthMount, src.Role)
	}
	c.secrets = append(c.secrets, answer.Auth.ClientToken)
	return answer.Auth, nil
}

// serviceAccountToken reads the token a login presents, failing as kind.
func serviceAccountToken(path string, kind error) (string, error) {
	raw, err := readLimited(path, maxTokenBytes)
	if err != nil {
		return "", fmt.Errorf("%w: reading the service account token: %w", kind, err)
	}
	jwt := strings.TrimSpace(string(raw))
	if jwt == "" {
		return "", fmt.Errorf("%w: the service account token file %s is empty", kind, path)
	}
	return jwt, nil
}

// takeHandoff reads the handed-over token and removes it before Vault is
// asked anything, so a start that fails part way leaves no token behind.
func takeHandoff(path string) (string, error) {
	raw, err := readLimited(path, maxTokenBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("%w: %w: %s holds none; a token is handed over once per login (crewlet secrets "+
			"vault-login), so this start needs a fresh one", ErrUnwrap, ErrHandoffSpent, path)
	}
	if err != nil {
		return "", fmt.Errorf("%w: reading the handed-over token: %w", ErrUnwrap, err)
	}
	if err := os.Remove(path); err != nil {
		return "", fmt.Errorf("%w: removing the handed-over token, which must not outlast the start: %w", ErrUnwrap, err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", fmt.Errorf("%w: the handed-over token file %s is empty", ErrUnwrap, path)
	}
	return token, nil
}

// writeHandoff puts token at path in one rename, so a start never reads half
// a token, with mode 0600.
func writeHandoff(path, token string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".handoff-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.WriteString(token); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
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
		return nil, fmt.Errorf("the address %q is not a URL", src.Address)
	}
	// Checked again here, not only where the address is configured: the
	// answers carry keys, so no caller reaches Vault over plain http elsewhere.
	if base.Scheme != "https" && (base.Scheme != "http" || !PlainHTTPAllowed(base.Hostname())) {
		return nil, fmt.Errorf("the address %q is not https, or plain http on a loopback address", src.Address)
	}
	var pool *x509.CertPool
	if src.CAFile != "" {
		pem, err := readLimited(src.CAFile, maxResponseBytes)
		if err != nil {
			return nil, fmt.Errorf("reading the CA bundle: %w", err)
		}
		pool = x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("the CA bundle %s holds no PEM certificate", src.CAFile)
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
	return redact.Withhold(text, "[redacted]", c.secrets...)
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
