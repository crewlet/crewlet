package oidc

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// maxSubject is Core 1.0 section 2's bound on `sub`, and on `sid`.
	maxSubject = 255
	// maxEmail is an address's longest: a 64-character local part, the @ and
	// a 255-character domain.
	maxEmail = 320
)

// tokens is what this engine reads of the token endpoint's answer.
type tokens struct {
	Access  string       `json:"access_token"`
	IDToken string       `json:"id_token"`
	Refresh RefreshToken `json:"refresh_token"`
	Lasts   lifetime     `json:"refresh_expires_in"`
}

// exchange redeems code at the token endpoint and answers the raw ID token, and
// the refresh token beside it where there is one.
func (rp *RelyingParty) exchange(ctx context.Context, doc *document, f Flight, code string) (tokens, error) {
	answer, err := rp.askTokens(ctx, doc, url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {rp.redirect},
		"client_id": {rp.clientID}, "code_verifier": {f.Verifier},
	})
	if err != nil {
		return tokens{}, err
	}
	if answer.IDToken == "" {
		return tokens{}, &Refusal{Reason: ReasonNoIDToken}
	}
	return answer, nil
}

// askTokens sends form to the token endpoint. A public client: the verifier or the
// refresh token is the proof, and no secret or Authorization header is sent.
func (rp *RelyingParty) askTokens(ctx context.Context, doc *document, form url.Values) (tokens, error) {
	ctx, cancel := context.WithTimeout(ctx, requestBudget)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, doc.token, strings.NewReader(form.Encode()))
	if err != nil {
		return tokens{}, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := rp.client.Do(req)
	if err != nil {
		return tokens{}, fmt.Errorf("%w: the token endpoint: %w", ErrUnreachable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := readBounded(resp.Body, maxAnswer)
	if err != nil {
		return tokens{}, fmt.Errorf("the token endpoint: %w", err)
	}
	switch status := resp.StatusCode; {
	case status == http.StatusOK:
	case status == http.StatusTooManyRequests || status >= 500 || status < 400:
		// A 3xx lands here too: an issuer's endpoints are exact, and one that
		// moves is not the person's to fix.
		return tokens{}, fmt.Errorf("%w: the token endpoint answered %d", ErrUnreachable, status)
	default:
		var refused struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &refused)
		return tokens{}, &Refusal{Reason: ReasonIssuerRefused, IssuerError: issuerError(refused.Error)}
	}
	var answer tokens
	if err := json.Unmarshal(body, &answer); err != nil {
		return tokens{}, fmt.Errorf("%w: the token endpoint's answer is not a JSON object: %w", ErrUnreachable, err)
	}
	return answer, nil
}

// jws is a compact JWS split and decoded, its header read for what this
// package decides on.
type jws struct {
	alg, kid, typ   string
	critical        bool
	signed, payload []byte
	signature       []byte
}

// parseJWS splits a compact JWS. An empty signature parses, so `none` is
// refused as the algorithm it is rather than as malformed.
func parseJWS(raw string) (jws, error) {
	malformed := &Refusal{Reason: ReasonMalformed}
	if len(raw) > maxIDToken {
		return jws{}, malformed
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return jws{}, malformed
	}
	header, okH := decode(parts[0])
	payload, okP := decode(parts[1])
	signature, okS := decode(parts[2])
	if !okH || !okP || !okS {
		return jws{}, malformed
	}
	var h map[string]json.RawMessage
	if json.Unmarshal(header, &h) != nil {
		return jws{}, malformed
	}
	t := jws{signed: []byte(parts[0] + "." + parts[1]), payload: payload, signature: signature}
	if json.Unmarshal(h["alg"], &t.alg) != nil {
		return jws{}, &Refusal{Reason: ReasonAlgorithm}
	}
	if kid, named := h["kid"]; named && json.Unmarshal(kid, &t.kid) != nil {
		return jws{}, malformed
	}
	if typ, named := h["typ"]; named && json.Unmarshal(typ, &t.typ) != nil {
		return jws{}, malformed
	}
	_, t.critical = h["crit"]
	return t, nil
}

// claims are what this engine reads of an ID token, and nothing else: no
// `acr`, `amr`, `auth_time` or group is ever read (ADR-0185).
type claims struct {
	Issuer          string          `json:"iss"`
	Subject         string          `json:"sub"`
	Audience        audience        `json:"aud"`
	AuthorizedParty string          `json:"azp"`
	Nonce           string          `json:"nonce"`
	Expires         *numericDate    `json:"exp"`
	IssuedAt        *numericDate    `json:"iat"`
	NotBefore       *numericDate    `json:"nbf"`
	Email           string          `json:"email"`
	EmailVerified   json.RawMessage `json:"email_verified"`
	SessionID       string          `json:"sid"`
}

// verify checks an ID token's signature and then its claims, in that order:
// nothing a token says is read before its signature is.
func (rp *RelyingParty) verify(ctx context.Context, doc *document, raw string, f Flight) (Identity, error) {
	t, err := rp.signed(ctx, doc, raw)
	if err != nil {
		return Identity{}, err
	}
	var c claims
	if json.Unmarshal(t.payload, &c) != nil {
		return Identity{}, &Refusal{Reason: ReasonMalformed}
	}
	if reason := rp.judge(c, f); reason != "" {
		return Identity{}, &Refusal{Reason: reason}
	}
	if err := rp.dated(c, f); err != nil {
		return Identity{}, err
	}
	return Identity{Issuer: rp.issuer, ClientID: rp.clientID, Subject: c.Subject, Email: c.Email, SessionID: c.SessionID}, nil
}

// signed parses a compact JWS and verifies its header and signature, the
// steps an ID token and an issuer's notice share: nothing a token says is read
// before its signature is.
func (rp *RelyingParty) signed(ctx context.Context, doc *document, raw string) (jws, error) {
	t, err := parseJWS(raw)
	if err != nil {
		return jws{}, err
	}
	if !slices.Contains(doc.algorithms, t.alg) {
		return jws{}, &Refusal{Reason: ReasonAlgorithm}
	}
	if t.critical {
		return jws{}, &Refusal{Reason: ReasonCritical}
	}
	if err := rp.checkSignature(ctx, doc, t); err != nil {
		return jws{}, err
	}
	return t, nil
}

// checkSignature finds the key a token names, reading the set again once for
// a key it does not hold, and verifies the signature under it.
func (rp *RelyingParty) checkSignature(ctx context.Context, doc *document, t jws) error {
	set, err := rp.keySetFor(ctx, doc, false)
	if err != nil {
		return err
	}
	found, reason := set.candidates(t.kid, t.alg)
	if reason == ReasonUnknownKey {
		if set, err = rp.keySetFor(ctx, doc, true); err != nil {
			return err
		}
		found, reason = set.candidates(t.kid, t.alg)
	}
	if reason != "" {
		return &Refusal{Reason: reason}
	}
	for _, k := range found {
		if k.verifies(algorithms[t.alg], t.signed, t.signature) {
			return nil
		}
	}
	return &Refusal{Reason: ReasonSignature}
}

// judge holds a signed token's claims to the package doc's list, answering
// the first reason it is refused, or none; its instants are [RelyingParty.dated]'s,
// asked after.
func (rp *RelyingParty) judge(c claims, f Flight) Reason {
	switch reason := rp.addressed(c); {
	case reason != "":
		return reason
	case c.Nonce == "" || subtle.ConstantTimeCompare([]byte(c.Nonce), []byte(f.Nonce)) != 1:
		return ReasonNonce
	case !bytes.Equal(c.EmailVerified, []byte("true")):
		return ReasonEmailUnverified
	case !addressText(c.Email):
		return ReasonEmail
	case c.SessionID != "" && !printable(c.SessionID):
		return ReasonMalformed
	}
	return ""
}

// addressed holds a token to what every ID token must be: this issuer's, for this
// client, about a subject, and dated.
func (rp *RelyingParty) addressed(c claims) Reason {
	switch {
	case c.Issuer != rp.issuer:
		return ReasonIssuer
	case !slices.Contains(c.Audience, rp.clientID):
		return ReasonAudience
	case (len(c.Audience) > 1 || c.AuthorizedParty != "") && c.AuthorizedParty != rp.clientID:
		return ReasonAuthorizedParty
	case c.Expires == nil:
		return ReasonExpired
	case c.IssuedAt == nil:
		return ReasonIssuedAt
	case !printable(c.Subject):
		return ReasonSubject
	}
	return ""
}

// dated holds an ID token's instants to the fleet's time and to the flight's start.
// The issuer's `iat` is on its clock, not the fleet's: [Skew] is all that holds it to
// the start.
func (rp *RelyingParty) dated(c claims, f Flight) error {
	if err := rp.lives(c); err != nil {
		return err
	}
	if !c.IssuedAt.time().Before(f.Began.Add(-Skew)) {
		return nil
	}
	if f.Undated {
		return ErrUndated
	}
	return &Refusal{Reason: ReasonIssuedAt}
}

// lives holds an ID token's instants to the fleet's time.
func (rp *RelyingParty) lives(c claims) error {
	at := rp.fleet.Outside()
	switch {
	case at.Past(c.Expires.time().Add(Skew)):
		return late(at, ReasonExpired)
	case at.ToCome(c.IssuedAt.time().Add(-Skew)):
		return late(at, ReasonIssuedAt)
	case c.NotBefore != nil && at.ToCome(c.NotBefore.time().Add(-Skew)):
		return late(at, ReasonNotYetValid)
	}
	return nil
}

// addressText reports whether s can be an address: 1 to [maxEmail] bytes of
// text. Not ASCII alone: an issuer takes internationalized addresses (RFC
// 6532) and names one as the account stores it, folded ([FoldEmail]).
func addressText(s string) bool {
	return s != "" && len(s) <= maxEmail && plainText(s)
}

// plainText reports whether s is UTF-8 holding no control or bidirectional
// character, which could break a log line or reorder what a page shows.
func plainText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)
	})
}

// printable reports whether s is 1 to [maxSubject] characters of printable
// ASCII, as `sub`, `sid` and `jti` are.
func printable(s string) bool {
	return s != "" && len(s) <= maxSubject && !strings.ContainsFunc(s, notPrintable)
}

// audience is `aud`, which Core 1.0 lets be one string or an array of them.
type audience []string

func (a *audience) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*a = audience{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return errors.New("aud is neither a string nor an array of strings")
	}
	*a = many
	return nil
}

// numericDate is a JWT instant: seconds since the epoch, possibly fractional.
type numericDate struct{ at time.Time }

// maxNumericDate is the year 9999, past which no instant a token carries means
// anything and a conversion would overflow.
const maxNumericDate = 253402300799

func (d *numericDate) UnmarshalJSON(b []byte) error {
	var n json.Number
	if bytes.HasPrefix(b, []byte(`"`)) || json.Unmarshal(b, &n) != nil {
		return errors.New("a date is not a number")
	}
	v, err := n.Float64()
	if err != nil || math.IsNaN(v) || v < 0 || v > maxNumericDate {
		return errors.New("a date is not an instant")
	}
	whole, frac := math.Modf(v)
	d.at = time.Unix(int64(whole), int64(frac*1e9)).UTC()
	return nil
}

func (d *numericDate) time() time.Time { return d.at }
