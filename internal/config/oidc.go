package config

import (
	"errors"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/oidc"
)

// APIOIDC is the one OpenID Connect issuer this node signs people in through
// (ADR-0185), trusted for which subject is at the keyboard and for nothing
// else. Unset, the node signs nobody in through an issuer.
//
// TIER A because the issuer is part of the node's root of trust (ADR-0011):
// whoever controls it can open a session as any person linked to it. Nothing in
// the engine names a particular issuer.
type APIOIDC struct {
	// Issuer is the issuer's identifier, exactly as its ID tokens carry it in
	// `iss`. It is compared byte for byte, so it is never normalised.
	Issuer string `yaml:"issuer,omitempty" json:"issuer,omitempty" js:"maxlen=2048" desc:"The OpenID Connect issuer people sign in through, exactly as its ID tokens name it, e.g. https://id.example.com. An https URL in printable ASCII with no query or fragment (an internationalized host in its ASCII form). Needs an https api.external_url."`

	// ClientID is this company's client at the issuer: a public client with no
	// secret, which redirects only to api.external_url + /auth/oidc/callback.
	ClientID string `yaml:"client_id,omitempty" json:"client_id,omitempty" js:"maxlen=255" desc:"This company's client id at the issuer: a public client with no secret, whose one redirect URI is api.external_url followed by /auth/oidc/callback. At most 255 characters."`

	// OfflineAccess asks the issuer for a refresh token that outlives the person's
	// session there, for an issuer that gives no other. FALSE BY DEFAULT, since an
	// issuer normally keeps such a token through a sign-out, so the hourly check no
	// longer finds one whose notice was lost.
	OfflineAccess bool `yaml:"offline_access,omitempty" json:"offline_access,omitempty" desc:"Ask the issuer for offline_access, for an issuer that gives a refresh token only then. With it, the hourly check still ends the session of a closed account, but not one whose sign-out at the issuer Crewlet never heard of. Default false."`
}

// IsZero lets an unset block drop out of a JSON round trip.
func (o APIOIDC) IsZero() bool { return o == APIOIDC{} }

// Configured reports whether this node signs people in through an issuer.
func (o APIOIDC) Configured() bool { return o.Issuer != "" }

// OIDCCallbackPath is where the issuer returns a browser: the one redirect URI
// a company's client holds, appended to `api.external_url`.
const OIDCCallbackPath = "/auth/oidc/callback"

// IssuerSessionLifetimeCeiling is the longest session a node with an issuer
// lets a company set: no issuer sign-in outlives a week without the person
// returning to the issuer (ADR-0185).
const IssuerSessionLifetimeCeiling = 168 * time.Hour

// maxClientID bounds `client_id`: it rides every authorization request's
// query, and the identifiers issuers mint run to tens of characters.
const maxClientID = 255

// validate checks the issuer block against the node's external address.
//
// The external address must be https when set: the session and flight cookies
// need the `__Host-` prefix, which needs `Secure`. A node that serves the API
// has one already ([API.validateExternalURL]).
func (o APIOIDC) validate(path, apiPath Path, api API) error {
	var p problems
	if o.IsZero() {
		return nil
	}
	issuer, client := o.Issuer, o.ClientID
	if issuer == "" {
		p.add(at(path, "issuer"), ErrMissing, "required with `client_id`. Set it to "+
			"the issuer's identifier, e.g. https://id.example.com")
	} else {
		checkIssuer(&p, at(path, "issuer"), issuer)
	}
	switch {
	case client == "":
		p.add(at(path, "client_id"), ErrMissing, "required with `issuer`. Set it to "+
			"the client id the issuer gave this company")
	case utf8.RuneCountInString(client) > maxClientID:
		p.add(at(path, "client_id"), ErrOutOfRange, "is %d characters, past the %d an "+
			"issuer's client id runs to", utf8.RuneCountInString(client), maxClientID)
	case !visibleASCII(client):
		p.add(at(path, "client_id"), ErrShape, "%q holds a space or a character outside "+
			"printable ASCII, which no client id does (RFC 6749)", client)
	}
	if raw := strings.TrimSpace(api.ExternalURL); raw != "" {
		if u, err := url.Parse(raw); err == nil && u.Scheme != "https" {
			p.add(at(apiPath, "external_url"), ErrConflict, "%q is not https, and an issuer "+
				"needs it: the session and sign-in cookies take the __Host- prefix, "+
				"which browsers allow only over https. Serve this node over https, or "+
				"remove `api.auth.oidc`", raw)
		}
	}
	if raw := api.Auth.Limits.MaxSessionLifetimeRaw; raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > IssuerSessionLifetimeCeiling {
			p.add(at(apiPath, "auth.limits.max_session_lifetime"), ErrConflict,
				"%s is longer than a node with an issuer allows (%s): no issuer sign-in "+
					"outlives a week without the person returning to the issuer. Lower it, "+
					"or remove the line to use %s", raw, IssuerSessionLifetimeCeiling,
				IssuerSessionLifetimeCeiling)
		}
	}
	return p.err()
}

// validateKeyring holds a node with an issuer to [oidc.MaxRequestKeys] keyring
// entries, since it publishes a key for each (ADR-0208); a Vault keyring is
// counted once unwrapped, at start.
func (o APIOIDC) validateKeyring(path Path, s Secrets) error {
	if !o.Configured() || len(s.Keys) <= oidc.MaxRequestKeys {
		return nil
	}
	var p problems
	p.add(at(path, "keys"), ErrOutOfRange, "holds %d keys, and a node with an issuer "+
		"(api.auth.oidc) publishes a key for each, at most %d. "+
		"Drop a retired key (the last step of its rotation)", len(s.Keys), oidc.MaxRequestKeys)
	return p.err()
}

// checkIssuer holds the issuer to OpenID Connect's shape for it, through the
// relying party's own check ([oidc.CheckIssuer]), so the file and the engine
// can never disagree on an issuer.
func checkIssuer(p *problems, path Path, raw string) {
	var refused *oidc.IssuerRefusal
	if err := oidc.CheckIssuer(raw); errors.As(err, &refused) {
		p.add(path, ErrShape, "%q %s", raw, refused.Said)
	}
}

// visibleASCII reports whether s is printable ASCII with no space.
func visibleASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] <= ' ' || s[i] > '~' {
			return false
		}
	}
	return true
}

// SignInLimits are `api.auth.limits` as this node holds them: an issuer lowers
// the session lifetime's default ceiling to [IssuerSessionLifetimeCeiling],
// and an explicit value above it is refused ([APIOIDC.validate]). Every reader
// of the limits goes through here, never the raw field.
func (a *APIAuth) SignInLimits() SignInLimits {
	l := a.Limits
	if a.OIDC.Configured() && l.MaxSessionLifetimeRaw == "" {
		l.MaxSessionLifetimeRaw = IssuerSessionLifetimeCeiling.String()
	}
	return l
}
