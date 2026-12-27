package oidc

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/crewlet/crewlet/internal/es256"
)

// RequestType is the `typ` a request object's header carries (RFC 9101
// section 10.8), so no other token this engine signs passes as one.
const RequestType = "oauth-authz-req+jwt"

// RequestLifetime is how long a request object is good for: the browser goes
// at once, and five minutes leaves room for an issuer's clock skew and a slow
// redirect, within the ten an issuer that reads invitations may allow.
const RequestLifetime = 5 * time.Minute

// The engine's own bounds on what it publishes and signs (ADR-0208), each one
// an issuer that reads invitations may also hold it to.
const (
	// MaxRequestKeys is the most keys the published key set holds.
	MaxRequestKeys = 4
	// MaxRequestKeySetBytes is the most bytes the published key set takes.
	MaxRequestKeySetBytes = 16 << 10
	// maxRequestObject is the longest request object it signs.
	maxRequestObject = 8 << 10
	// maxInviterName is the longest inviter's name, in characters.
	maxInviterName = 200
	// maxAddress is the longest address, RFC 5321's path less its brackets.
	maxAddress = 254
)

// ErrNoRequestObjects is an issuer whose discovery document does not offer an
// ES256 request object by value: an invitation goes to it as a sign-in does.
var ErrNoRequestObjects = errors.New("oidc: the issuer does not read request objects")

// Role is what an invitation makes the person, as the issuer's pages say it.
type Role string

// The roles: an administrator holds the engine's admin grant, a member does
// not.
const (
	RoleAdmin  Role = "admin"
	RoleMember Role = "member"
)

// Valid reports whether r is one of the roles.
func (r Role) Valid() bool { return r == RoleAdmin || r == RoleMember }

// Invitation is what a request object tells the issuer of the invitation a
// person is opening, so it can show it and sign in only its address.
type Invitation struct {
	// InviterName and InviterEmail are who sent it ([ValidInviterName],
	// [ValidAddress]).
	InviterName  string
	InviterEmail string
	// Role is what redeeming it makes the person.
	Role Role
	// Email is the address it was issued to.
	Email string
	// ExpiresAt is when it ends, signed for an ended one too.
	ExpiresAt time.Time
}

// ValidInviterName reports whether name can stand as an inviter's: 1 to 200
// characters of text, no control or bidirectional characters, no outer spaces.
func ValidInviterName(name string) bool {
	return name != "" && plainText(name) && utf8.RuneCountInString(name) <= maxInviterName &&
		strings.TrimSpace(name) == name
}

// ValidAddress reports whether s is one bare address of at most 254 bytes, and
// nothing else, as a request object's addresses must be.
func ValidAddress(s string) bool {
	if s == "" || len(s) > maxAddress {
		return false
	}
	parsed, err := mail.ParseAddress(s)
	return err == nil && parsed.Name == "" && parsed.Address == s
}

// check refuses an invitation a request object cannot carry, naming the rule
// and never a value.
func (inv Invitation) check() error {
	switch {
	case !ValidInviterName(inv.InviterName):
		return errors.New("oidc: an invitation's inviter needs a name of 1 to 200 characters of text")
	case !ValidAddress(inv.InviterEmail):
		return errors.New("oidc: an invitation's inviter needs an address")
	case !inv.Role.Valid():
		return fmt.Errorf("oidc: an invitation's role is %s or %s", RoleAdmin, RoleMember)
	case !ValidAddress(inv.Email):
		return errors.New("oidc: an invitation needs the address it was issued to")
	case inv.ExpiresAt.Unix() <= 0:
		return errors.New("oidc: an invitation needs its end")
	}
	return nil
}

// FoldEmail is an address folded as an issuer that reads invitations folds the
// one its ID token names: Unicode NFC, then case folding, outer spaces removed.
func FoldEmail(address string) string {
	return cases.Fold().String(norm.NFC.String(strings.TrimSpace(address)))
}

// ReadsRequestObjects reports whether the issuer advertises an ES256 request
// object by value, reading its discovery document as a sign-in does.
func (rp *RelyingParty) ReadsRequestObjects(ctx context.Context) (bool, error) {
	doc, err := rp.discovered(ctx)
	if err != nil {
		return false, err
	}
	return doc.requests, nil
}

// RequestKey is the key a request object is signed with: its id in the key set
// the engine publishes, and its private half.
type RequestKey struct {
	ID  string
	Key *ecdsa.PrivateKey
}

// requestObject is a request object's claims and no other member, since an
// issuer may refuse one it does not read; no `nbf` or `prompt`.
type requestObject struct {
	Iss                 string           `json:"iss"`
	Aud                 string           `json:"aud"`
	Iat                 int64            `json:"iat"`
	Exp                 int64            `json:"exp"`
	Jti                 string           `json:"jti"`
	ResponseType        string           `json:"response_type"`
	ClientID            string           `json:"client_id"`
	RedirectURI         string           `json:"redirect_uri"`
	Scope               string           `json:"scope"`
	State               string           `json:"state"`
	Nonce               string           `json:"nonce"`
	CodeChallenge       string           `json:"code_challenge"`
	CodeChallengeMethod string           `json:"code_challenge_method"`
	Invitation          invitationMember `json:"invitation"`
}

type invitationMember struct {
	Inviter   inviterMember `json:"inviter"`
	Role      Role          `json:"role"`
	Email     string        `json:"email"`
	ExpiresAt int64         `json:"expires_at"`
}

type inviterMember struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// jtiBytes is a request object's id's entropy: 128 random bits keep each
// object's id its own.
const jtiBytes = 16

// InvitationURL is where a flight opening inv sends the person: the client id
// and a request object signed with key, which carries every parameter (RFC
// 9101, by value). [ErrNoRequestObjects] where the issuer reads none.
func (rp *RelyingParty) InvitationURL(ctx context.Context, f Flight, inv Invitation, key RequestKey) (
	string, error) {

	if !f.wellFormed() {
		return "", &Refusal{Reason: ReasonFlight}
	}
	if err := inv.check(); err != nil {
		return "", err
	}
	if key.Key == nil || key.ID == "" {
		return "", errors.New("oidc: no key to sign an invitation's request with")
	}
	doc, err := rp.discovered(ctx)
	if err != nil {
		return "", err
	}
	if !doc.requests {
		return "", ErrNoRequestObjects
	}
	u, err := url.Parse(doc.authorization)
	if err != nil {
		return "", fmt.Errorf("%w: the authorization endpoint: %w", ErrUnusable, err)
	}
	jti := make([]byte, jtiBytes)
	if _, err = rand.Read(jti); err != nil {
		return "", fmt.Errorf("oidc: minting a request object's id: %w", err)
	}
	// AT THE EARLIEST THE FLEET'S TIME CAN BE, so no issuer reads it as still to come.
	signed := rp.fleet.Proved().Shown().Truncate(time.Second)
	object, err := es256.Sign(key.Key, key.ID, RequestType, requestObject{
		Iss: rp.clientID, Aud: rp.issuer,
		Iat: signed.Unix(), Exp: signed.Add(RequestLifetime).Unix(),
		Jti:          base64.RawURLEncoding.EncodeToString(jti),
		ResponseType: "code", ClientID: rp.clientID, RedirectURI: rp.redirect, Scope: rp.scope,
		State: f.State, Nonce: f.Nonce,
		CodeChallenge: challengeOf(f.Verifier), CodeChallengeMethod: MethodS256,
		Invitation: invitationMember{
			Inviter: inviterMember{Name: inv.InviterName, Email: inv.InviterEmail},
			Role:    inv.Role, Email: inv.Email, ExpiresAt: inv.ExpiresAt.Unix(),
		},
	})
	if err != nil {
		return "", fmt.Errorf("oidc: signing an invitation's request: %w", err)
	}
	if len(object) > maxRequestObject {
		return "", fmt.Errorf("oidc: an invitation's request is %d bytes, past the %d it may take",
			len(object), maxRequestObject)
	}
	q := u.Query()
	q.Set("client_id", rp.clientID)
	q.Set("request", object)
	u.RawQuery = q.Encode()
	return u.String(), nil
}
