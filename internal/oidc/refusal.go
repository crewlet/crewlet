package oidc

import (
	"slices"

	"github.com/crewlet/crewlet/internal/fleettime"
)

// Reason is why an issuer's answer was refused.
type Reason string

// The reasons, one per refusal the package doc lists.
const (
	ReasonFlight          Reason = "flight"
	ReasonCode            Reason = "code"
	ReasonIssuerRefused   Reason = "issuer_refused"
	ReasonNoIDToken       Reason = "no_id_token"
	ReasonMalformed       Reason = "malformed"
	ReasonAlgorithm       Reason = "algorithm"
	ReasonCritical        Reason = "critical_header"
	ReasonUnknownKey      Reason = "unknown_key"
	ReasonKeyType         Reason = "key_type"
	ReasonSignature       Reason = "signature"
	ReasonIssuer          Reason = "issuer"
	ReasonAudience        Reason = "audience"
	ReasonAuthorizedParty Reason = "authorized_party"
	ReasonNonce           Reason = "nonce"
	ReasonExpired         Reason = "expired"
	ReasonIssuedAt        Reason = "issued_at"
	ReasonNotYetValid     Reason = "not_yet_valid"
	ReasonSubject         Reason = "subject"
	ReasonEmailUnverified Reason = "email_unverified"
	ReasonEmail           Reason = "email"
	ReasonType            Reason = "type"
	ReasonNoticeID        Reason = "notice_id"
	ReasonEvent           Reason = "event"
)

// Reasons are every reason, in the order the flow meets them.
var Reasons = []Reason{
	ReasonFlight, ReasonCode, ReasonIssuerRefused, ReasonNoIDToken, ReasonMalformed,
	ReasonAlgorithm, ReasonCritical, ReasonUnknownKey, ReasonKeyType, ReasonSignature,
	ReasonIssuer, ReasonAudience, ReasonAuthorizedParty, ReasonNonce, ReasonExpired,
	ReasonIssuedAt, ReasonNotYetValid, ReasonSubject, ReasonEmailUnverified, ReasonEmail,
	ReasonType, ReasonNoticeID, ReasonEvent,
}

// Valid reports whether r is a reason this build knows.
func (r Reason) Valid() bool { return slices.Contains(Reasons, r) }

// sentences say each reason in words, for an operator reading a log.
var sentences = map[Reason]string{
	ReasonFlight:          "the sign-in's own state, nonce or verifier is not one this engine minted",
	ReasonCode:            "the issuer returned no usable code",
	ReasonIssuerRefused:   "the issuer refused to exchange the code",
	ReasonNoIDToken:       "the issuer's answer carried no ID token",
	ReasonMalformed:       "the token is not a well-formed signed token",
	ReasonAlgorithm:       "the token is signed by an algorithm this engine does not accept from this issuer",
	ReasonCritical:        "the token names a critical extension this engine does not implement",
	ReasonUnknownKey:      "the token names a key the issuer does not publish for signing",
	ReasonKeyType:         "the token's key cannot carry the algorithm it names",
	ReasonSignature:       "the token's signature does not verify",
	ReasonIssuer:          "the token is from another issuer",
	ReasonAudience:        "the token is not for this client",
	ReasonAuthorizedParty: "the ID token was not issued to this client",
	ReasonNonce:           "the ID token does not carry this sign-in's nonce, or a notice carries one",
	ReasonExpired:         "the token has expired",
	ReasonIssuedAt:        "the token was not issued during this sign-in, or a notice is not recent",
	ReasonNotYetValid:     "the ID token is not valid yet",
	ReasonSubject:         "the token's subject is missing or not one an issuer may send",
	ReasonEmailUnverified: "the issuer does not say it verified the address",
	ReasonEmail:           "the ID token carries no usable address",
	ReasonType:            "the token's typ is not the kind of notice it was sent as",
	ReasonNoticeID:        "the notice carries no usable jti",
	ReasonEvent:           "the notice does not carry exactly the one event it was sent as",
}

// Refusal is an issuer's answer refused. It names its reason and, for a token
// endpoint's refusal, the issuer's error code; never a value the answer held.
type Refusal struct {
	Reason Reason
	// IssuerError is the token endpoint's `error` (RFC 6749 section 5.2), kept
	// only when it is a short code of lowercase letters, digits and
	// underscores, so a log may carry it.
	IssuerError string
}

func (r *Refusal) Error() string {
	said, ok := sentences[r.Reason]
	if !ok {
		said = "the issuer's answer was refused"
	}
	if r.IssuerError != "" {
		said += " (" + r.IssuerError + ")"
	}
	return "oidc: " + said
}

// late is a token refused for its time alone, as at judged it.
func late(at fleettime.Outside, reason Reason) error {
	if !at.Measured() {
		return ErrUndated
	}
	return &Refusal{Reason: reason}
}

// maxIssuerError bounds the issuer's error code a refusal keeps: RFC 6749's
// codes are under 30 characters.
const maxIssuerError = 64

// issuerError is code when it is safe to keep, or empty.
func issuerError(code string) string {
	if len(code) == 0 || len(code) > maxIssuerError {
		return ""
	}
	for _, c := range code {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return ""
		}
	}
	return code
}
