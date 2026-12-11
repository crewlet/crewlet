package oidctest

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"strings"
	"time"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// THE REQUEST OBJECTS AN ENGINE SENDS FOR AN INVITATION, read as the issuer's
// contract for engines says, spelled here apart from internal/oidc so a test
// proves what the engine sends rather than what it meant to: a compact ES256
// JWS typed `oauth-authz-req+jwt`, verified under the key set the client
// registers, carrying exactly the members the issuer reads.

// ErrInvitationEnded is a request for an ended invitation: the issuer shows
// its expired page, where the person asks the inviter for a new one, and signs
// nobody in.
var ErrInvitationEnded = errors.New("oidctest: the invitation has ended: the expired invitation's page")

// ErrNotInvited is a sign-in at an address other than the invitation's, which
// the issuer refuses on its own page.
var ErrNotInvited = errors.New("oidctest: only the invited address signs in")

// ErrRequestRefused is a request object the issuer refuses on its own page,
// before it can trust the redirect URI: no key set, an unknown key, a bad
// signature or header.
var ErrRequestRefused = errors.New("oidctest: the request object is refused on the issuer's page")

// The issuer's bounds on a request object and a client's key set.
const (
	requestType        = "oauth-authz-req+jwt"
	maxRequestLifetime = 10 * time.Minute
	maxRequestObject   = 8 << 10
	maxKeySetBytes     = 16 << 10
	maxKeySetKeys      = 4
	requestSkew        = 60 * time.Second
)

// RegisterKeys registers the key set clientID signs its request objects
// under, read through keySet at every request as the issuer reads a client's
// `jwks_uri`.
func (i *Issuer) RegisterKeys(clientID string, keySet func() ([]byte, error)) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.clientKeys == nil {
		i.clientKeys = map[string]func() ([]byte, error){}
	}
	i.clientKeys[clientID] = keySet
}

// LastRequestObject is the header and claims of the last request object the
// issuer verified, as decoded JSON.
func (i *Issuer) LastRequestObject() (header, claims map[string]any) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.lastHeader, i.lastClaims
}

// requestClaims are the members a request object may carry; any other is
// refused.
type requestClaims struct {
	Iss                 string            `json:"iss"`
	Aud                 string            `json:"aud"`
	Iat                 *int64            `json:"iat"`
	Exp                 *int64            `json:"exp"`
	Nbf                 *int64            `json:"nbf"`
	Jti                 string            `json:"jti"`
	ResponseType        string            `json:"response_type"`
	ClientID            string            `json:"client_id"`
	RedirectURI         string            `json:"redirect_uri"`
	Scope               string            `json:"scope"`
	State               string            `json:"state"`
	Nonce               string            `json:"nonce"`
	CodeChallenge       string            `json:"code_challenge"`
	CodeChallengeMethod string            `json:"code_challenge_method"`
	Prompt              *string           `json:"prompt"`
	Invitation          *invitationClaims `json:"invitation"`
}

type invitationClaims struct {
	Inviter *struct {
		Name  string `json:"name"`
		Email string `json:"email"`
	} `json:"inviter"`
	Role      string `json:"role"`
	Email     string `json:"email"`
	ExpiresAt *int64 `json:"expires_at"`
}

// authorizeRequest answers a request object for p: a refusal on the issuer's
// page as an error, a refusal of the object's claims at the redirect URI as
// `invalid_request_object`, and otherwise a code, in a sign-in limited to the
// invited address.
func (i *Issuer) authorizeRequest(q url.Values, p Person) (Callback, error) {
	for name, values := range q {
		if len(values) != 1 {
			return Callback{}, fmt.Errorf("%w: %s is repeated", ErrRequestRefused, name)
		}
	}
	clientID, raw := q.Get("client_id"), q.Get("request")
	header, payload, err := i.verifyRequest(clientID, raw)
	if err != nil {
		return Callback{}, err
	}
	var c requestClaims
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Callback{}, fmt.Errorf("%w: the claims: %w", ErrRequestRefused, err)
	}
	refuse := Callback{Error: "invalid_request_object", State: c.State, RedirectURI: c.RedirectURI}
	if reason := i.checkRequest(c, clientID); reason != "" {
		refuse.Reason = reason
		return refuse, nil
	}
	var claims map[string]any
	_ = json.Unmarshal(payload, &claims)
	i.mu.Lock()
	i.lastHeader, i.lastClaims = header, claims
	i.mu.Unlock()
	if i.now().Unix() >= *c.Invitation.ExpiresAt {
		return Callback{}, ErrInvitationEnded
	}
	if foldEmail(p.Email) != foldEmail(c.Invitation.Email) {
		return Callback{}, ErrNotInvited
	}
	// THE ACCOUNT'S ADDRESS AS THE ISSUER STORES IT, folded, is what the ID
	// token names.
	p.Email = foldEmail(p.Email)
	return i.grantCode(clientID, c.RedirectURI, c.CodeChallenge, c.CodeChallengeMethod, c.Nonce,
		c.State, p), nil
}

// verifyRequest checks raw's header and signature under clientID's registered
// key set, answering its header and payload.
func (i *Issuer) verifyRequest(clientID, raw string) (map[string]any, []byte, error) {
	refused := func(why string) error { return fmt.Errorf("%w: %s", ErrRequestRefused, why) }
	if len(raw) > maxRequestObject {
		return nil, nil, refused("too long")
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return nil, nil, refused("not a compact JWS")
	}
	var header map[string]any
	if err := decodeSegment(parts[0], &header); err != nil {
		return nil, nil, refused("the header does not decode")
	}
	kid, _ := header["kid"].(string)
	if len(header) != 3 || header["alg"] != "ES256" || header["typ"] != requestType || kid == "" {
		return nil, nil, refused(fmt.Sprintf("the header is %v", header))
	}
	i.mu.Lock()
	fetch := i.clientKeys[clientID]
	i.mu.Unlock()
	if fetch == nil {
		return nil, nil, refused("the client registers no key set")
	}
	set, err := fetch()
	if err != nil {
		return nil, nil, refused("the key set does not read: " + err.Error())
	}
	key, err := keyOf(set, kid)
	if err != nil {
		return nil, nil, refused(err.Error())
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err != nil || len(sig) != 64 || !ecdsa.Verify(key, digest[:], new(big.Int).SetBytes(sig[:32]),
		new(big.Int).SetBytes(sig[32:])) {
		return nil, nil, refused("the signature does not verify")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, nil, refused("the claims do not decode")
	}
	return header, payload, nil
}

// keyOf is the key set's P-256 key named kid, holding the set to the
// issuer's rules for a registered one.
func keyOf(set []byte, kid string) (*ecdsa.PublicKey, error) {
	if len(set) > maxKeySetBytes {
		return nil, fmt.Errorf("the key set is %d bytes", len(set))
	}
	var doc struct {
		Keys []map[string]string `json:"keys"`
	}
	if err := json.Unmarshal(set, &doc); err != nil {
		return nil, fmt.Errorf("the key set is not one: %w", err)
	}
	if len(doc.Keys) == 0 || len(doc.Keys) > maxKeySetKeys {
		return nil, fmt.Errorf("the key set holds %d keys", len(doc.Keys))
	}
	seen := map[string]bool{}
	var found *ecdsa.PublicKey
	for _, k := range doc.Keys {
		if k["kid"] == "" || seen[k["kid"]] || k["alg"] != "ES256" || k["kty"] != "EC" ||
			k["crv"] != "P-256" || k["d"] != "" || (k["use"] != "" && k["use"] != "sig") {
			return nil, fmt.Errorf("the key set holds a key the issuer refuses: %v", k)
		}
		seen[k["kid"]] = true
		x, errX := base64.RawURLEncoding.DecodeString(k["x"])
		y, errY := base64.RawURLEncoding.DecodeString(k["y"])
		if errX != nil || errY != nil || len(x) != 32 || len(y) != 32 {
			return nil, fmt.Errorf("the key %s is no P-256 point", k["kid"])
		}
		pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), append(append([]byte{4}, x...), y...))
		if err != nil {
			return nil, fmt.Errorf("the key %s is no P-256 point: %w", k["kid"], err)
		}
		if k["kid"] == kid {
			found = pub
		}
	}
	if found == nil {
		return nil, fmt.Errorf("the key set holds no key %s", kid)
	}
	return found, nil
}

// checkRequest answers the rule c breaks, or "".
func (i *Issuer) checkRequest(c requestClaims, clientID string) string {
	now := i.now().Unix()
	switch {
	case c.Iss != clientID || c.ClientID != clientID:
		return "iss and client_id must be the client the query names"
	case c.Aud != i.URL:
		return "aud must be the issuer"
	case c.Jti == "":
		return "jti is missing"
	case c.Iat == nil || c.Exp == nil:
		return "iat and exp are required"
	case *c.Exp <= now:
		return "the request object has expired"
	case *c.Exp < *c.Iat || *c.Exp-*c.Iat > int64(maxRequestLifetime/time.Second):
		return "exp must be at most 10 minutes after iat"
	case *c.Iat > now+int64(requestSkew/time.Second):
		return "iat is in the future"
	case c.ResponseType != "code" || c.RedirectURI == "" || c.CodeChallenge == "" ||
		c.CodeChallengeMethod != "S256" || c.State == "" || c.Nonce == "" ||
		!strings.Contains(" "+c.Scope+" ", " openid "):
		return "an authorization parameter breaks the endpoint's rules"
	case c.Invitation == nil || c.Invitation.Inviter == nil || c.Invitation.Inviter.Name == "" ||
		c.Invitation.Inviter.Email == "" || c.Invitation.Email == "" || c.Invitation.ExpiresAt == nil:
		return "the invitation is incomplete"
	case c.Invitation.Role != "admin" && c.Invitation.Role != "member":
		return "the invitation's role is not supported"
	}
	return ""
}

// foldEmail is an address as the issuer stores it: NFC, then Unicode case
// folding, outer spaces removed.
func foldEmail(address string) string {
	return cases.Fold().String(norm.NFC.String(strings.TrimSpace(address)))
}

// decodeSegment decodes one base64url JSON segment of a compact JWS.
func decodeSegment(segment string, into any) error {
	raw, err := base64.RawURLEncoding.DecodeString(segment)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, into)
}
