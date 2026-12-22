package vaultkeyring

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
)

// failingTransport fails every request with an error repeating its token and
// body, as a transport's error may repeat what it was handed.
type failingTransport struct{}

func (failingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, errors.New("connection reset while sending X-Vault-Token " + r.Header.Get("X-Vault-Token"))
}

// A transport's error is scrubbed like Vault's own: the token it was sending
// never reaches the error a person reads.
func TestATransportErrorCarriesNoToken(t *testing.T) {
	t.Parallel()
	c, err := newClient(Source{Address: "https://vault.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	const token = "hvb.the-vault-token"
	c.secrets = []string{token}
	c.http.Transport = failingTransport{}
	err = c.post(t.Context(), "transit/decrypt/k", token, map[string]string{"ciphertext": "vault:v1:x"}, &struct{}{})
	if err == nil || strings.Contains(err.Error(), token) {
		t.Errorf("a transport failure answered %v, which must exist and not carry the token", err)
	}
	// And as a proxy's JSON holds a key's base64.
	c.secrets = []string{"a2V5/of+the/keyring"}
	if got := c.scrub(`sent {"plaintext":"a2V5\/of\u002bthe\/keyring"}`); got != `sent {"plaintext":"[redacted]"}` {
		t.Errorf("a quoted body reads %q", got)
	}
}

// cutTransport answers every request with 200 and body, once before has
// returned.
type cutTransport struct {
	before func(*http.Request)
	body   io.Reader
}

func (c cutTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.before(r)
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(c.body), Request: r}, nil
}

// An answer that can't be used names the bound or the cancellation that cut
// it, and is called Vault's malformed JSON only while the call still stood.
func TestACutAnswerNamesWhatCutIt(t *testing.T) {
	t.Parallel()
	const partial = `{"data":{"plaintext":"AAAA`
	stands := func(context.CancelFunc) func(*http.Request) { return func(*http.Request) {} }
	cancelled := func(cancel context.CancelFunc) func(*http.Request) { return func(*http.Request) { cancel() } }
	bounded := func(context.CancelFunc) func(*http.Request) {
		return func(r *http.Request) { <-r.Context().Done() }
	}
	unread := func() io.Reader { return iotest.ErrReader(io.ErrUnexpectedEOF) }
	for _, c := range []struct {
		name, want string
		before     func(context.CancelFunc) func(*http.Request)
		body       func() io.Reader
	}{
		{"partial while the call stands", "not JSON", stands, func() io.Reader { return strings.NewReader(partial) }},
		{"partial once the start is cancelled", "context canceled", cancelled, func() io.Reader { return strings.NewReader(partial) }},
		{"empty past the call's bound", "deadline exceeded", bounded, func() io.Reader { return strings.NewReader("") }},
		{"unread while the call stands", "unexpected EOF", stands, unread},
		{"unread once the start is cancelled", "context canceled", cancelled, unread},
		{"unread past the call's bound", "deadline exceeded", bounded, unread},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				vault, err := newClient(Source{Address: "https://vault.example.com"})
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				vault.http.Transport = cutTransport{before: c.before(cancel), body: c.body()}
				err = vault.post(ctx, "transit/decrypt/k", "", nil, &struct{}{})
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("answered %v, want a failure saying %q", err, c.want)
				}
			})
		})
	}
}
