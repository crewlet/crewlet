package vaultkeyring

import (
	"errors"
	"net/http"
	"strings"
	"testing"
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
