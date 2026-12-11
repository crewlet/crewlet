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

// RequestLifetime is how long a request object is good for after it is
// signed. The browser goes to the issuer as the answer arrives, so five
// minutes covers the issuer's 60 seconds of skew and a slow redirect, half
// the 10 minutes the issuer takes at most.
const RequestLifetime = 5 * time.Minute

// The issuer's bounds on what it reads of an engine (its contract for
// engines), which the engine holds itself to before it publishes or signs.
const (
	// MaxRequestKeys is how many keys the published key set may hold.
	MaxRequestKeys = 4
	// MaxRequestKeySetBytes is the most of the key set the issuer reads.
	MaxRequestKeySetBytes = 16 << 10
	// maxRequestObject is the longest request object the issuer reads.
	maxRequestObject = 8 << 10
	// maxInviterName is the longest inviter's name, in characters.
	maxInviterName = 200
)

// Role is what an invitation makes the person, as the issuer's pages say it.
type Role string

// The roles: an administrator holds the engine's admin grant, a member does
// not.
const (
	RoleAdmin  Role = "admin"
	RoleMember Role = "member"
)

// Valid reports whether the issuer takes r.
func (r Role) Valid() bool { return r == RoleAdmin || r == RoleMember }

// Invitation is what a request object tells the issuer of the invitation a
// person is opening: the issuer shows it, signs in only its address, and
// mails the inviter when the person asks for a new one. It names no company:
// the issuer shows the name the client is registered under.
type Invitation struct {
	// InviterName and InviterEmail are who sent it ([ValidInviterName]).
	InviterName  string
	InviterEmail string
	// Role is what redeeming it makes the person.
	Role Role
	// Email is the address it was issued to.
	Email string
	// ExpiresAt is when it ends; an ended one is signed too, so the issuer
	// shows its expired page.
	ExpiresAt time.Time
}

// ValidInviterName reports whether the issuer shows name as an inviter's: 1 to
// 200 characters of text, no control or bidirectional characters, no outer
// spaces.
func ValidInviterName(name string) bool {
	return name != "" && plainText(name) && utf8.RuneCountInString(name) <= maxInviterName &&
		strings.TrimSpace(name) == name
}

// check refuses an invitation the issuer would answer
// `invalid_request_object`, naming the rule and never a value.
func (inv Invitation) check() error {
	switch {
	case !ValidInviterName(inv.InviterName):
		return errors.New("oidc: an invitation's inviter needs a name of 1 to 200 characters of text")
	case !bareAddress(inv.InviterEmail):
		return errors.New("oidc: an invitation's inviter needs an address")
	case !inv.Role.Valid():
		return fmt.Errorf("oidc: an invitation's role is %s or %s", RoleAdmin, RoleMember)
	case !bareAddress(inv.Email):
		return errors.New("oidc: an invitation needs the address it was issued to")
	case inv.ExpiresAt.Unix() <= 0:
		return errors.New("oidc: an invitation needs its end")
	}
	return nil
}

// bareAddress reports whether s is one address and nothing else.
func bareAddress(s string) bool {
	parsed, err := mail.ParseAddress(s)
	return err == nil && parsed.Address == s
}

// FoldEmail is an address as the issuer stores it and as its ID token's
// `email` names an invited person: Unicode NFC, then Unicode case folding,
// outer spaces removed. An invitation's address is compared with the token's
// folded so, never by a fold a mailbox provider might make.
func FoldEmail(address string) string {
	return cases.Fold().String(norm.NFC.String(strings.TrimSpace(address)))
}

// RequestKey is the key a request object is signed with: its id in the key set
// the engine publishes, and its private half.
type RequestKey struct {
	ID  string
	Key *ecdsa.PrivateKey
}

// requestObject is a request object's claims, every member the issuer reads
// and no other, since it refuses any it does not. No `nbf` and no `prompt`: an
// invitation asks nothing of the issuer's session.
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

// jtiBytes is a request object's id's entropy: unique per object, never
// tracked by the issuer, so 128 random bits are plenty.
const jtiBytes = 16

// InvitationURL is where a flight opening an invitation sends the person: the
// issuer's authorization endpoint carrying the client id and a request object
// (RFC 9101, by value) signed with key, which holds the flight's parameters
// and inv. The parameters ride in the object alone, never beside it in the
// query, where the issuer would ignore them.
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
	u, err := url.Parse(doc.authorization)
	if err != nil {
		return "", fmt.Errorf("%w: the authorization endpoint: %w", ErrUnusable, err)
	}
	jti := make([]byte, jtiBytes)
	if _, err = rand.Read(jti); err != nil {
		return "", fmt.Errorf("oidc: minting a request object's id: %w", err)
	}
	signed := rp.now().UTC().Truncate(time.Second)
	object, err := es256.Sign(key.Key, key.ID, RequestType, requestObject{
		Iss: rp.clientID, Aud: rp.issuer,
		Iat: signed.Unix(), Exp: signed.Add(RequestLifetime).Unix(),
		Jti:          base64.RawURLEncoding.EncodeToString(jti),
		ResponseType: "code", ClientID: rp.clientID, RedirectURI: rp.redirect, Scope: Scope,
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
		return "", fmt.Errorf("oidc: an invitation's request is %d bytes, past the %d the issuer reads",
			len(object), maxRequestObject)
	}
	q := u.Query()
	q.Set("client_id", rp.clientID)
	q.Set("request", object)
	u.RawQuery = q.Encode()
	return u.String(), nil
}
