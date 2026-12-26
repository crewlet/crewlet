package oidc

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// An issuer's NOTICE is a token it sends this engine outside any sign-in, to
// say that something happened to one of its accounts: a Security Event Token
// (RFC 8417) of the OpenID RISC `account-disabled` type, pushed to the engine
// (RFC 8935), or a logout token (OpenID Connect Back-Channel Logout 1.0). It
// is verified as an ID token is (signature, `iss`, `aud`) and then held to its
// own rules: an explicit `typ`, so an ID token or another kind of notice is
// never read as this one (a logout token may omit it, [VerifyLogout]); an `iat` within its lifetime; a
// `jti`, which the caller takes once; no `nonce`, which only an ID
// token carries; and exactly the one event it is read as.

const (
	// TypeSecurityEvent is the `typ` a Security Event Token carries (RFC 8417
	// section 2.3), compared without case and with `application/` optional.
	TypeSecurityEvent = "secevent+jwt"

	// TypeLogout is the `typ` a logout token carries (Back-Channel Logout
	// 1.0 section 2.4), compared as [TypeSecurityEvent] is.
	TypeLogout = "logout+jwt"

	// EventLogout is the event a logout token carries.
	EventLogout = "http://schemas.openid.net/event/backchannel-logout"

	// EventAccountDisabled is the RISC event saying the issuer disabled an
	// account (OpenID RISC Profile 1.0 section 2.3).
	EventAccountDisabled = "https://schemas.openid.net/secevent/risc/event-type/account-disabled"
)

// EventLifetime is how old a Security Event Token's `iat` may be, beside
// [Skew]. A transmitter delivers the SET it first signed again until it is
// taken (RFC 8935 section 2.4), with the same `iat` and `jti`, so a refused
// late retry would lose the event: a day covers a retry schedule and an
// outage here, and a captured notice gains nothing it could not do at once.
const EventLifetime = 24 * time.Hour

// LogoutLifetime is how old a logout token's `iat` may be, beside [Skew]: an
// issuer sends one once, at the logout, so minutes cover a slow delivery and
// [ReplayWindow] covers it whole.
const LogoutLifetime = 5 * time.Minute

// ReplayWindow is how long the caller claims a notice's `jti` fleet-wide: a
// logout token's whole lifetime, taken by the first node from [Ahead] before its
// `iat` and by the last until [Ahead] past [LogoutLifetime], and under the fleet's
// longest claim. A SET verifying past it is held to once by the operation its
// effect is written under, derived from its `jti`, which the identity log
// remembers for far longer than [EventLifetime].
const ReplayWindow = LogoutLifetime + 2*Ahead

// MaxNoticeBytes bounds a notice as an ID token is bounded.
const MaxNoticeBytes = maxIDToken

// noticeClaims are what this engine reads of a notice.
type noticeClaims struct {
	Issuer    string                     `json:"iss"`
	Subject   string                     `json:"sub"`
	Audience  audience                   `json:"aud"`
	IssuedAt  *numericDate               `json:"iat"`
	Expires   *numericDate               `json:"exp"`
	ID        string                     `json:"jti"`
	SessionID string                     `json:"sid"`
	Nonce     json.RawMessage            `json:"nonce"`
	Events    map[string]json.RawMessage `json:"events"`
	SubjectID json.RawMessage            `json:"sub_id"`
}

// Disable is a verified `account-disabled` notice: the issuer disabled the
// account Subject names.
type Disable struct {
	// Subject is the account's `sub`, at the configured issuer.
	Subject string
	// ID is the notice's `jti`, which the caller refuses a second time.
	ID string
	// IssuedAt is the notice's `iat`, which every delivery of it repeats.
	IssuedAt time.Time
}

// VerifyDisable verifies a pushed Security Event Token and reads the one
// `account-disabled` event it must carry.
func (rp *RelyingParty) VerifyDisable(ctx context.Context, raw string) (Disable, error) {
	c, err := rp.notice(ctx, raw, TypeSecurityEvent, EventLifetime)
	if err != nil {
		return Disable{}, err
	}
	event, ok := c.Events[EventAccountDisabled]
	if len(c.Events) != 1 || !ok || !isObject(event) {
		return Disable{}, &Refusal{Reason: ReasonEvent}
	}
	var payload struct {
		Subject json.RawMessage `json:"subject"`
	}
	if json.Unmarshal(event, &payload) != nil {
		return Disable{}, &Refusal{Reason: ReasonEvent}
	}
	subject, reason := rp.eventSubject(c, payload.Subject)
	if reason != "" {
		return Disable{}, &Refusal{Reason: reason}
	}
	return Disable{Subject: subject, ID: c.ID, IssuedAt: c.IssuedAt.time()}, nil
}

// Logout is a verified logout token: the issuer ended the session SessionID
// names, or every session of Subject where it names no session. At least one
// is set.
type Logout struct {
	// Subject is the account's `sub` at the configured issuer, or empty.
	Subject string
	// SessionID is the issuer's session, `sid`, or empty.
	SessionID string
	// ID is the token's `jti`, which the caller refuses a second time.
	ID string
}

// VerifyLogout verifies a logout token (Back-Channel Logout 1.0 section
// 2.6): a notice typed `logout+jwt` or untyped, that carries an `exp`, the
// logout event as an object, and a `sub`, a `sid` or both. UNTYPED IS TAKEN
// because the specification only recommends the type, and the event and the
// refused `nonce` already keep an ID token or another notice from reading as
// one; another type is still refused.
func (rp *RelyingParty) VerifyLogout(ctx context.Context, raw string) (Logout, error) {
	c, err := rp.notice(ctx, raw, TypeLogout, LogoutLifetime)
	if err != nil {
		return Logout{}, err
	}
	event, ok := c.Events[EventLogout]
	switch {
	case c.Expires == nil:
		return Logout{}, &Refusal{Reason: ReasonExpired}
	case !ok || !isObject(event):
		return Logout{}, &Refusal{Reason: ReasonEvent}
	case c.Subject == "" && c.SessionID == "",
		c.Subject != "" && !printable(c.Subject),
		c.SessionID != "" && !printable(c.SessionID):
		return Logout{}, &Refusal{Reason: ReasonSubject}
	}
	return Logout{Subject: c.Subject, SessionID: c.SessionID, ID: c.ID}, nil
}

// notice verifies a notice of the type typ, issued within lifetime, and holds
// its claims to the rules every notice shares (this file's head).
func (rp *RelyingParty) notice(ctx context.Context, raw, typ string,
	lifetime time.Duration) (noticeClaims, error) {
	doc, err := rp.discovered(ctx)
	if err != nil {
		return noticeClaims{}, err
	}
	t, err := rp.signed(ctx, doc, raw)
	if err != nil {
		return noticeClaims{}, err
	}
	if !typed(t.typ, typ) && (typ != TypeLogout || t.typ != "") {
		return noticeClaims{}, &Refusal{Reason: ReasonType}
	}
	var c noticeClaims
	if json.Unmarshal(t.payload, &c) != nil {
		return noticeClaims{}, &Refusal{Reason: ReasonMalformed}
	}
	switch {
	case c.Issuer != rp.issuer:
		return c, &Refusal{Reason: ReasonIssuer}
	case !slices.Contains(c.Audience, rp.clientID):
		return c, &Refusal{Reason: ReasonAudience}
	case c.IssuedAt == nil:
		return c, &Refusal{Reason: ReasonIssuedAt}
	case !printable(c.ID):
		return c, &Refusal{Reason: ReasonNoticeID}
	case len(c.Nonce) > 0:
		// A NONCE, EVEN null, marks an ID token: a notice never carries one.
		return c, &Refusal{Reason: ReasonNonce}
	}
	// ITS TIME LAST: a node that can't date it refuses it for anything else.
	at, issued := rp.fleet.Outside(), c.IssuedAt.time()
	switch {
	case at.ToCome(issued.Add(-Skew)), at.Past(issued.Add(lifetime + Skew)):
		return c, late(at, ReasonIssuedAt)
	case c.Expires != nil && at.Past(c.Expires.time().Add(Skew)):
		return c, late(at, ReasonExpired)
	}
	return c, nil
}

// eventSubject is the account a security event names, at this issuer: RFC
// 9493's `sub_id`, the RISC event's own `subject`, or the token's `sub`, each
// as an issuer and subject pair. Every one present must name the same
// subject; an address or another format is never read, since the engine
// keys an account on (`iss`, `sub`) alone (ADR-0185).
func (rp *RelyingParty) eventSubject(c noticeClaims, inEvent json.RawMessage) (string, Reason) {
	var named []string
	for _, raw := range []json.RawMessage{c.SubjectID, inEvent} {
		if len(raw) == 0 {
			continue
		}
		var id struct {
			Format      string `json:"format"`
			SubjectType string `json:"subject_type"`
			Issuer      string `json:"iss"`
			Subject     string `json:"sub"`
		}
		if json.Unmarshal(raw, &id) != nil {
			return "", ReasonSubject
		}
		format := id.Format
		if format == "" {
			// The RISC profile's own spelling of the same pair.
			format = strings.ReplaceAll(id.SubjectType, "-", "_")
		}
		if format != "iss_sub" || id.Issuer != rp.issuer {
			return "", ReasonSubject
		}
		named = append(named, id.Subject)
	}
	if c.Subject != "" {
		named = append(named, c.Subject)
	}
	if len(named) == 0 {
		return "", ReasonSubject
	}
	for _, sub := range named {
		if sub != named[0] || !printable(sub) {
			return "", ReasonSubject
		}
	}
	return named[0], ""
}

// typed reports whether a header's `typ` is want, compared without case and
// with the `application/` prefix RFC 7515 section 4.1.9 lets a sender drop.
func typed(typ, want string) bool {
	return strings.EqualFold(strings.TrimPrefix(strings.ToLower(typ), "application/"), want)
}

// isObject reports whether raw is a JSON object.
func isObject(raw json.RawMessage) bool {
	return bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{"))
}
