package oidc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"time"
)

// RefreshToken is what the issuer is asked with whether a session still stands
// there. A CREDENTIAL, so it prints as a placeholder: who keeps it converts it.
type RefreshToken string

// String is the placeholder, for every verb and log that prints a value.
func (RefreshToken) String() string { return "[refresh token]" }

// GoString is the placeholder under %#v.
func (t RefreshToken) GoString() string { return t.String() }

// LogValue is the placeholder in a structured log.
func (t RefreshToken) LogValue() slog.Value { return slog.StringValue(t.String()) }

// MaxRefreshToken bounds a refresh token, opaque and tens of bytes or a JWT of a
// kilobyte or two, so that sealed it fits a small coordination record
// (internal/coord's MaxIssuerCheckSealed).
const MaxRefreshToken = 8 << 10

// kept is t where it is one RFC 6749 lets an issuer send (printable ASCII) within
// [MaxRefreshToken], or empty.
func (t RefreshToken) kept() RefreshToken {
	if len(t) > MaxRefreshToken || strings.ContainsFunc(string(t), notPrintable) {
		return ""
	}
	return t
}

// Refresh is a refresh token as the issuer answered it.
type Refresh struct {
	// Token is what to ask with next, empty where there is none this engine keeps
	// ([MaxRefreshToken]).
	Token RefreshToken
	// Lasts is how long the issuer says the token lives unused, zero where it says
	// nothing: `refresh_expires_in`, which no standard has and Keycloak sends.
	Lasts time.Duration
}

// lifetime is a token's, sent in seconds, and zero for one that says nothing: absent,
// not a number, none (0, an offline token's), or past [maxLifetime]. NEVER AN ERROR,
// which would refuse the whole answer beside it.
type lifetime time.Duration

// maxLifetime is a year, far past any token whose life decides when to ask.
const maxLifetime = 365 * 24 * time.Hour

func (l *lifetime) UnmarshalJSON(b []byte) error {
	var n json.Number
	_ = json.Unmarshal(b, &n) // what is no number leaves n empty, which is none below
	if s, err := n.Float64(); err == nil && s > 0 && s <= maxLifetime.Seconds() {
		*l = lifetime(s * float64(time.Second))
	}
	return nil
}

// ErrEnded is the issuer's word that a session is over there: its person signs in
// again or not at all. Nothing else [RelyingParty.Renew] answers says so.
var ErrEnded = errors.New("oidc: the issuer says the session is over")

// overCodes are the token endpoint's errors about the ONE person asked for: the
// grant is over (an account closed, a sign-out, a token that ran out: the issuer
// doesn't say which), or they have to come back to the issuer. Every other code,
// `consent_required` included, can be about the client, and one wrong setting there
// must not end everybody's session.
var overCodes = []string{"invalid_grant", "interaction_required", "login_required"}

// Renew asks the issuer whether the session held was issued for still stands, for
// the subject its sign-in named, and answers the token to ask with next: held again
// where the issuer sent no other, none where it sent one this engine can't keep.
//
// THE TOKEN IS ANSWERED BESIDE AN ERROR TOO, and is the one to keep: an issuer that
// rotates has spent held by the time an ID token beside the new one fails here.
//
// [ErrEnded] alone says the session is over. After a [Refusal], about the client or not
// to be trusted, and [ErrUnreachable], no answer, it stands as it did.
//
// The caller bounds how many it asks at once: these aren't a stranger's to start,
// so they take none of the code exchanges' allowance ([ExchangeRate]).
func (rp *RelyingParty) Renew(ctx context.Context, held RefreshToken, subject string) (Refresh, error) {
	next := Refresh{Token: held}
	if held == "" || subject == "" {
		return next, errors.New("oidc: a renewal needs the refresh token and the subject its sign-in named")
	}
	doc, err := rp.discovered(ctx)
	if err != nil {
		return next, err
	}
	answer, err := rp.askTokens(ctx, doc, url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {string(held)}, "client_id": {rp.clientID},
	})
	var refused *Refusal
	if errors.As(err, &refused) && slices.Contains(overCodes, refused.IssuerError) {
		return next, fmt.Errorf("%w (%s)", ErrEnded, refused.IssuerError)
	}
	if err != nil {
		return next, err
	}
	if next.Lasts = time.Duration(answer.Lasts); answer.Refresh != "" {
		next.Token = answer.Refresh.kept()
	}
	switch {
	case answer.Access == "" && answer.IDToken == "":
		return next, fmt.Errorf("%w: the token endpoint's answer to a renewal holds no token", ErrUnreachable)
	case answer.IDToken == "":
		// Core 1.0 section 12.2 lets a renewal come without one.
		return next, nil
	}
	return next, rp.verifyRenewed(ctx, doc, answer.IDToken, subject)
}

// verifyRenewed holds a renewal's ID token to Core 1.0 section 12.2: this issuer's,
// for this client, and the subject's. NO NONCE IS READ, which a renewal's should not
// carry, nor an address, which opens nothing here.
func (rp *RelyingParty) verifyRenewed(ctx context.Context, doc *document, raw, subject string) error {
	t, err := rp.signed(ctx, doc, raw)
	if err != nil {
		return err
	}
	var c claims
	if json.Unmarshal(t.payload, &c) != nil {
		return &Refusal{Reason: ReasonMalformed}
	}
	if reason := rp.addressed(c); reason != "" {
		return &Refusal{Reason: reason}
	}
	if err := rp.lives(c); err != nil {
		return err
	}
	if c.Subject != subject {
		return fmt.Errorf("%w: it answered for another account", ErrEnded)
	}
	return nil
}
