package oidc

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// discoveryPath is where an issuer publishes its configuration, appended to
// the issuer with any trailing slash removed (Discovery 1.0 section 4.1).
const discoveryPath = "/.well-known/openid-configuration"

// signingAlgorithms are the algorithms this engine verifies, in the order it
// prefers them; [document.algorithms] is the issuer's list held to these.
var signingAlgorithms = []string{
	"RS256", "RS384", "RS512", "PS256", "PS384", "PS512", "ES256", "ES384", "ES512", "EdDSA",
}

// document is what this engine reads of a discovery document.
type document struct {
	authorization, token, keys string
	algorithms                 []string
	// requests is whether the issuer reads an ES256 request object by value.
	requests bool
}

// discovered answers the issuer's document, reading it when none is kept or
// the kept one is past [documentLifetime].
func (rp *RelyingParty) discovered(ctx context.Context) (*document, error) {
	if doc, ok, err := rp.keptDocument(); ok {
		return doc, err
	}
	if err := rp.acquire(ctx); err != nil {
		return nil, err
	}
	defer rp.release()
	if doc, ok, err := rp.keptDocument(); ok {
		return doc, err
	}
	doc, err := rp.discover(ctx)
	rp.mu.Lock()
	defer rp.mu.Unlock()
	if err != nil {
		rp.docErr, rp.docFailedAt = err, rp.now()
		return nil, err
	}
	rp.doc, rp.docAt, rp.docErr = doc, rp.now(), nil
	return doc, nil
}

// keptDocument answers the kept document or the kept failure, and whether it
// answered at all.
func (rp *RelyingParty) keptDocument() (*document, bool, error) {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	now := rp.now()
	if rp.doc != nil && now.Sub(rp.docAt) < documentLifetime {
		return rp.doc, true, nil
	}
	if rp.docErr != nil && now.Sub(rp.docFailedAt) < RetryFloor {
		return nil, true, rp.docErr
	}
	return nil, false, nil
}

// discover reads and checks the discovery document.
func (rp *RelyingParty) discover(ctx context.Context) (*document, error) {
	body, err := rp.get(ctx, strings.TrimSuffix(rp.issuer, "/")+discoveryPath, maxDocument)
	if err != nil {
		return nil, fmt.Errorf("reading the issuer's discovery document: %w", err)
	}
	var raw struct {
		Issuer        string    `json:"issuer"`
		Authorization string    `json:"authorization_endpoint"`
		Token         string    `json:"token_endpoint"`
		Keys          string    `json:"jwks_uri"`
		ResponseTypes []string  `json:"response_types_supported"`
		Methods       *[]string `json:"code_challenge_methods_supported"`
		Algorithms    []string  `json:"id_token_signing_alg_values_supported"`
		Requests      bool      `json:"request_parameter_supported"`
		RequestAlgs   *[]string `json:"request_object_signing_alg_values_supported"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("%w: it is not a JSON object: %w", ErrUnusable, err)
	}
	if raw.Issuer != rp.issuer {
		return nil, fmt.Errorf("%w: it names the issuer %q, not the configured %q exactly",
			ErrUnusable, raw.Issuer, rp.issuer)
	}
	for _, e := range []struct{ name, at string }{
		{"authorization_endpoint", raw.Authorization}, {"token_endpoint", raw.Token},
		{"jwks_uri", raw.Keys},
	} {
		if u, err := url.Parse(e.at); err != nil || u.Scheme != "https" || u.Host == "" || u.Fragment != "" {
			return nil, fmt.Errorf("%w: its %s %q is not an https URL", ErrUnusable, e.name, e.at)
		}
	}
	if !slices.Contains(raw.ResponseTypes, "code") {
		return nil, fmt.Errorf("%w: it does not offer the authorization code flow", ErrUnusable)
	}
	if raw.Methods != nil && !slices.Contains(*raw.Methods, MethodS256) {
		return nil, fmt.Errorf("%w: it lists PKCE methods and S256 is not among them", ErrUnusable)
	}
	// REQUEST OBJECTS ONLY WHERE ADVERTISED (Discovery 1.0 section 3: the
	// parameter defaults to false), and signed with ES256 where it lists algorithms.
	doc := &document{authorization: raw.Authorization, token: raw.Token, keys: raw.Keys,
		requests: raw.Requests && (raw.RequestAlgs == nil || slices.Contains(*raw.RequestAlgs, "ES256"))}
	for _, alg := range signingAlgorithms {
		if slices.Contains(raw.Algorithms, alg) {
			doc.algorithms = append(doc.algorithms, alg)
		}
	}
	if len(doc.algorithms) == 0 {
		return nil, fmt.Errorf("%w: it signs ID tokens with none of %s",
			ErrUnusable, strings.Join(signingAlgorithms, ", "))
	}
	return doc, nil
}

// get reads one JSON resource from the issuer, to limit bytes.
func (rp *RelyingParty) get(ctx context.Context, at string, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, requestBudget)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, at, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := rp.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: %s answered %d", ErrUnreachable, at, resp.StatusCode)
	}
	return readBounded(resp.Body, limit)
}

// readBounded reads body to limit bytes, refusing a longer one.
func readBounded(body io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%w: reading the answer: %w", ErrUnreachable, err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%w: the answer is longer than %d bytes", ErrUnreachable, limit)
	}
	return b, nil
}
