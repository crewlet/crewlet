// Package oidc is the engine's OpenID Connect relying party: the protocol
// between a node and the one issuer its operator configures (ADR-0185), which
// is trusted for which subject is at the keyboard and for nothing else. It holds
// no session and writes nothing; internal/api/authapi binds a flight to the
// browser, maps the verified identity to a person and opens the session.
//
// # The flow
//
// The authorization code flow with PKCE, for a public client (OpenID Connect
// Core 1.0 section 3.1, RFC 7636): no client secret, so there is nothing per
// company to seal, rotate or leak. A sign-in is a [Flight]: a state, a nonce and
// a PKCE verifier, 32 random bytes each, and the instant it began.
// [RelyingParty.AuthorizationURL] sends the person to the issuer with the state,
// the nonce and the verifier's S256 challenge. `plain` is never sent: it puts the
// verifier itself in the browser's history and every log between, which is what
// PKCE exists to keep out of them. The caller compares the state the issuer
// returns with its flight's ([Flight.StateMatches], constant time) before it
// redeems anything, and [RelyingParty.Redeem] exchanges the code with the
// verifier at the token endpoint and verifies the ID token in the answer. The
// access token in that answer is neither kept nor logged, and the refresh token is
// handed over as one that prints as nothing ([RefreshToken]). A code
// is redeemed once because the issuer spends it (RFC 6749 section 4.1.2): this
// package keeps no record of the codes it redeemed, so a replayed return is
// refused by the issuer's invalid_grant, and the caller spends its flight.
//
// # An invitation's request
//
// [RelyingParty.InvitationURL] sends an invitation's flight, to an issuer whose
// discovery document advertises them ([RelyingParty.ReadsRequestObjects]), as
// a request object by value (RFC 9101): an ES256 JWS typed [RequestType],
// signed with the key the caller derives ([RequestKey]), holding the flight's
// parameters and the [Invitation] and no other member. It lives
// [RequestLifetime]; one a request cannot carry is never signed. An issuer
// that reads invitations returns the invited address folded, and [FoldEmail]
// folds the invitation's the same way (ADR-0208).
//
// # Asking again
//
// [RelyingParty.Renew] asks whether a session still stands at the issuer, with the
// refresh token its sign-in was answered with. ONLY the issuer's word about that one
// person ends it ([ErrEnded]); what may be about the client, can't be read or doesn't
// verify leaves it to the caller's own bound. `offline_access` is asked for only where
// the operator says so ([Settings.OfflineAccess]): a token issued under it normally
// outlives a sign-out at the issuer (Back-Channel Logout 1.0 section 2.7), so asking
// with it finds a closed account and no sign-out a notice was lost for.
//
// # What an ID token must be
//
// A three-part compact JWS whose signature verifies under a key the issuer's key
// set publishes for signing, by an asymmetric algorithm the issuer publishes and
// this engine implements (RS, PS and ES at 256, 384 and 512, and EdDSA over
// Ed25519). `none` and every HMAC are refused whatever the issuer publishes: an
// HMAC key would be a secret the issuer and every company share, and the
// classic confusion signs with the issuer's PUBLIC key as the secret. A token
// naming a critical header is refused, since this package implements no
// extension. A key that cannot carry the algorithm (another key type, another
// curve, an RSA modulus under 2048 bits) is refused as the wrong key, not
// tried.
//
// Then its claims, each a refusal of its own ([Reason]): `iss` is the configured
// issuer exactly, compared as strings with no normalising; `aud` names this
// client, and `azp` does too wherever it is present or there is more than one
// audience; `nonce` is the flight's; `exp` has not passed and `nbf` has come;
// `iat` lies inside the flight, so a token minted before this sign-in began is
// no proof of it; `sub` is 1 to 255 printable ASCII characters (Core 1.0 2);
// `email_verified` is the JSON literal true and `email` is present, as text
// with no control character (an internationalized address included), because
// an invitation is redeemed only by the address it was issued to.
//
// EVERY INSTANT IS JUDGED ON THE FLEET'S TIME ([Settings.Fleet]), held to [Skew] and
// nothing wider: too old by the earliest it can be, still to come by the latest. A
// node with no measure of it judges on its own clock, and what it would refuse for
// its time alone it answers as [ErrUndated], after every other rule had its say.
//
// # An issuer's notice
//
// The issuer also sends tokens outside any sign-in ([RelyingParty.VerifyDisable],
// [RelyingParty.VerifyLogout], notice.go): verified as an ID token is, then
// held to an explicit `typ`, an `iat` within its kind's lifetime
// ([EventLifetime], [LogoutLifetime]), a `jti` the caller takes once
// ([ReplayWindow]), no `nonce`, and exactly the one event it is read as.
//
// # Read from the issuer, once and bounded
//
// The discovery document is read on first use, never at start, so a node whose
// issuer is down still starts and serves every other way in. Its `issuer` must
// equal the configured one exactly (OpenID Connect Discovery 1.0 section 4.3),
// its three endpoints must be https, it must offer the code flow, it must offer
// S256 where it lists PKCE methods at all, and its signing algorithms must meet
// this engine's in one; a document that fails is [ErrUnusable]. It is kept for
// [documentLifetime]. The key set is kept for [keySetLifetime], so a key the
// issuer withdraws stops verifying within it, and read again at once for a key
// id it does not hold, at most once per [refetchFloor], so a stream of forged
// key ids costs the issuer one read a minute. A read that failed is not tried
// again for [RetryFloor]. One read runs at a time.
//
// Every request goes through the client the caller hands in (internal/httpx's,
// in the engine), follows no redirect, since an issuer's endpoints are exact, is
// bounded by [requestBudget], and reads its answer to a bound and no further.
//
// # What it says
//
// A [Refusal] is the issuer's answer refused, and names its [Reason] alone: no
// token, code, verifier, state, nonce or claim value is in any error, and this
// package logs nothing. [ErrUnreachable] is a fault waiting may clear: the
// issuer did not answer, answered 5xx or 429, or answered what cannot be read.
//
// # Why not a JWT library
//
// The decisions above are a closed set, and a general parser leaves open what
// its options do not close (which algorithm, which key, which claims). The
// standard library's verifiers and a few hundred lines keep every refusal in
// one reading.
package oidc

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
)

// Scope is what a sign-in asks the issuer for: the subject, and a verified
// address an invitation's redemption compares with its own.
const Scope = "openid email"

// ScopeOffline is asked for beside [Scope] under [Settings.OfflineAccess].
const ScopeOffline = "offline_access"

// MethodS256 is the one PKCE challenge method this package sends.
const MethodS256 = "S256"

// Skew is how far the issuer's clock may stand from the fleet's time on any instant
// a token carries: the 60 seconds internal/ssh's certificates already give an
// outside party's clock. Both run NTP; a token further off is refused.
const Skew = 60 * time.Second

// Ahead is how far past the fleet's time an accepted token's `iat` may stand:
// [Skew], judged on the latest that time can be, which a node's measure may put
// twice [fleettime.WindowClockErr] past it.
const Ahead = Skew + 2*fleettime.WindowClockErr

const (
	// requestBudget bounds one request to the issuer, its answer included: an
	// issuer answers in well under a second, and fifteen seconds is
	// internal/mcp/oauth's bound on the same kind of call.
	requestBudget = 15 * time.Second
	// maxDocument bounds the discovery document: a large real one is a few
	// kilobytes of lists.
	maxDocument = 64 << 10
	// maxKeySet bounds the key set: a 4096-bit RSA key is under 1 KiB of JSON,
	// so this holds a few hundred, far past any issuer's rotation.
	maxKeySet = 256 << 10
	// maxAnswer bounds the token endpoint's answer, internal/mcp/oauth's
	// bound: an ID token and two others are a few kilobytes.
	maxAnswer = 64 << 10
	// maxIDToken bounds an ID token: the claims read here and a signature are
	// well under 4 KiB, and 16 KiB keeps an issuer's extra claims whole.
	maxIDToken = 16 << 10
	// maxCode bounds the code a callback carries: opaque, tens to a few
	// hundred bytes, a JWT-shaped one a kilobyte or two.
	maxCode = 4 << 10
)

const (
	// documentLifetime is how long a discovery document is kept: an issuer's
	// endpoints move by announcement, and a day bounds how long a moved one
	// fails before it is read again.
	documentLifetime = 24 * time.Hour
	// keySetLifetime is how long a key set is kept, which bounds how long a
	// key the issuer withdrew still verifies, for one small read an hour.
	keySetLifetime = time.Hour
	// refetchFloor is how soon the key set is read again for a key id it does
	// not hold: an issuer publishes a key before it signs with it, so one read
	// finds a rotation, and a minute holds forged ids to one read a minute.
	refetchFloor = time.Minute
	// RetryFloor is how long a failed read stands before it is tried again:
	// a person retrying clicks again within seconds, and ten keeps a node to
	// six reads a minute of an issuer that is down.
	RetryFloor = 10 * time.Second
)

// flightBytes is the entropy of each of a flight's three values: RFC 7636's
// 32-byte verifier, which is 43 characters base64url, the shortest it allows.
const flightBytes = 32

// ErrUnreachable is a fault waiting may clear: the issuer did not answer,
// answered 5xx or 429, or answered what this engine cannot read.
var ErrUnreachable = errors.New("oidc: the issuer could not be reached")

// waits is a fault answered as an [ErrUnreachable] is, though the issuer was reached
// or never asked: it says what is wrong in words of its own, or whoever reads the log
// looks at the issuer or the network for it.
type waits string

func (w waits) Error() string { return string(w) }

// Unwrap makes it an [ErrUnreachable] to errors.Is.
func (w waits) Unwrap() error { return ErrUnreachable }

// ErrUnusable is a discovery document this engine will not sign in with: answered
// as an [ErrUnreachable], and the operator's to fix.
var ErrUnusable error = waits("oidc: the issuer's discovery document is not one this engine signs in with")

// ErrUndated is a token refused for its time alone by a node with no measure of the
// fleet's: its own clock may be what is off, so it is no [Refusal]. A measure comes
// with the node's next beat or two, so it is answered as an [ErrUnreachable].
var ErrUndated error = waits("oidc: this node has no measure of the fleet's time, and on its own " +
	"clock the token is too old or still to come")

// ErrBusy is a code exchange past the node's bounds ([ExchangeConcurrency],
// [ExchangeRate]): a fault waiting clears, so it is answered as an [ErrUnreachable].
var ErrBusy error = waits("oidc: this node is exchanging as many codes as it allows")

// The bounds on the code exchanges one node makes, node-wide and never per
// caller: a caller can mint flights at will, and each matched return is an
// exchange this node sends the issuer.
const (
	// ExchangeConcurrency is how many exchanges run at once: one is a round
	// trip of well under a second, and people sign in one at a time, so a
	// morning's rush overlaps a handful; sixteen holds it with room and
	// bounds the connections a caller can hold open toward the issuer.
	ExchangeConcurrency = 16
	// ExchangeRate is how many exchanges start a second, sustained, and
	// ExchangeBurst how many at once: a company signs in a few people a
	// second at its busiest, and ten a second keeps what a caller minting
	// flights can send the issuer to 600 requests a minute from one node.
	ExchangeRate  = 10
	ExchangeBurst = 30
)

// Settings are what a relying party is built from.
type Settings struct {
	// Issuer is the issuer exactly as configured: an https URL, no query or
	// fragment. Every `iss` is compared with it as a string.
	Issuer string
	// ClientID is this company's client at the issuer.
	ClientID string
	// RedirectURL is the one redirect URI, an https URL the issuer holds as an
	// exact match.
	RedirectURL string
	// OfflineAccess asks for a refresh token that outlives the person's session at
	// the issuer, for an issuer that gives no other.
	OfflineAccess bool
	// Client sends every request; the engine's is internal/httpx's.
	Client *http.Client
	// Fleet is the time every instant the issuer states is judged on, and a
	// request object is dated by. REQUIRED.
	Fleet fleettime.Clock
	// Now is this node's own clock, for the ages of what was read of the issuer
	// and the pace of the exchanges; nil is time.Now.
	Now func() time.Time
}

// RelyingParty signs people in through one issuer. Safe for concurrent use.
type RelyingParty struct {
	issuer, clientID, redirect, scope string
	client                            *http.Client
	fleet                             fleettime.Clock
	now                               func() time.Time

	// reading admits one read of the issuer at a time.
	reading chan struct{}

	// exchanging admits [ExchangeConcurrency] code exchanges at once, and
	// spent and filled are the token bucket that starts [ExchangeRate] a
	// second, [ExchangeBurst] at once ([RelyingParty.mayExchange]).
	exchanging chan struct{}
	bucketMu   sync.Mutex
	spent      float64
	filled     time.Time

	mu          sync.Mutex
	doc         *document
	docAt       time.Time
	docErr      error
	docFailedAt time.Time
	keys        *keySet
	keysAt      time.Time
	keysErr     error
	keysFailed  time.Time
}

// New builds a relying party, refusing settings it could never sign in with.
// It reads nothing from the issuer.
func New(s Settings) (*RelyingParty, error) {
	if err := CheckIssuer(s.Issuer); err != nil {
		return nil, err
	}
	if s.ClientID == "" {
		return nil, errors.New("oidc: a relying party needs its client id")
	}
	if u, err := url.Parse(s.RedirectURL); err != nil || u.Scheme != "https" || u.Host == "" ||
		u.Fragment != "" {
		return nil, fmt.Errorf("oidc: the redirect URL %q is not an absolute https URL without a fragment",
			s.RedirectURL)
	}
	if s.Client == nil {
		return nil, errors.New("oidc: a relying party needs an HTTP client")
	}
	if s.Fleet.IsZero() {
		return nil, errors.New("oidc: a relying party needs the fleet's clock to judge the issuer's tokens on")
	}
	client := *s.Client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	now := s.Now
	if now == nil {
		now = time.Now
	}
	scope := Scope
	if s.OfflineAccess {
		scope += " " + ScopeOffline
	}
	return &RelyingParty{
		issuer: s.Issuer, clientID: s.ClientID, redirect: s.RedirectURL, scope: scope,
		client: &client, fleet: s.Fleet.WithinAtMost(fleettime.WindowClockErr), now: now, reading: make(chan struct{}, 1),
		exchanging: make(chan struct{}, ExchangeConcurrency),
	}, nil
}

// MaxIssuerLength bounds an issuer: the 2048 characters every external address
// the engine takes is held to (internal/config's MaxExternalURLLength).
const MaxIssuerLength = 2048

// IssuerRefusal is an issuer refused for its shape, Said in words a
// configuration refusal quotes after the issuer.
type IssuerRefusal struct{ Issuer, Said string }

func (e *IssuerRefusal) Error() string {
	return fmt.Sprintf("oidc: the issuer %q %s", e.Issuer, e.Said)
}

// CheckIssuer holds an issuer to Core 1.0's shape (section 2): https, a host,
// no query, fragment or user information, and printable ASCII, since `iss` is
// compared byte for byte: an internationalized host is written in its ASCII
// form, as the issuer's own tokens carry it. The one check, which config uses.
func CheckIssuer(issuer string) error {
	refuse := func(said string) error { return &IssuerRefusal{Issuer: issuer, Said: said} }
	if len(issuer) > MaxIssuerLength {
		return refuse(fmt.Sprintf("is %d characters, past %d", len(issuer), MaxIssuerLength))
	}
	for i := 0; i < len(issuer); i++ {
		if issuer[i] <= ' ' || issuer[i] > '~' {
			return refuse("holds a space or a character outside printable ASCII: write an " +
				"internationalized host in its ASCII form, as the issuer's tokens name it")
		}
	}
	u, err := url.Parse(issuer)
	switch {
	case err != nil || u.Scheme != "https" || u.Hostname() == "":
		return refuse("must be an https URL with a host, as OpenID Connect requires of an issuer")
	case u.User != nil:
		return refuse("carries user information, which an issuer never does")
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(issuer, "?#"):
		return refuse("has a query or fragment, which an issuer never carries")
	}
	return nil
}

// Issuer is the issuer this relying party signs in through, as configured.
func (rp *RelyingParty) Issuer() string { return rp.issuer }

// ClientID is the client this relying party is at the issuer.
func (rp *RelyingParty) ClientID() string { return rp.clientID }

// Flight is one sign-in between its start and the issuer's return: the state
// and nonce that bind the answer to it and the PKCE verifier only it holds.
type Flight struct {
	State    string
	Nonce    string
	Verifier string
	// Began is when the flight was minted; an ID token issued before it is
	// refused.
	Began time.Time
	// Undated is a flight whose node had no measure of the fleet's time to date
	// Began by, so an ID token that seems issued before it is [ErrUndated].
	Undated bool
}

// NewFlight mints a flight beginning at now.
func NewFlight(now time.Time) (Flight, error) {
	f := Flight{Began: now.UTC()}
	for _, into := range []*string{&f.State, &f.Nonce, &f.Verifier} {
		b := make([]byte, flightBytes)
		if _, err := rand.Read(b); err != nil {
			return Flight{}, fmt.Errorf("oidc: minting a flight: %w", err)
		}
		*into = base64.RawURLEncoding.EncodeToString(b)
	}
	return f, nil
}

// StateMatches reports, in constant time, whether presented is this flight's
// state. An empty state matches nothing.
func (f Flight) StateMatches(presented string) bool {
	return f.State != "" && subtle.ConstantTimeCompare([]byte(f.State), []byte(presented)) == 1
}

// wellFormed reports whether every value is one [NewFlight] mints, so a flight
// a caller carried and decoded wrong is refused before it reaches the issuer.
func (f Flight) wellFormed() bool {
	for _, v := range []string{f.State, f.Nonce, f.Verifier} {
		if b, err := base64.RawURLEncoding.Strict().DecodeString(v); err != nil || len(b) != flightBytes {
			return false
		}
	}
	return !f.Began.IsZero()
}

// challengeOf is a verifier's S256 challenge (RFC 7636 section 4.2).
func challengeOf(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// Prompt is what the issuer is asked of the person (Core 1.0 section 3.1.2.1).
type Prompt string

const (
	// PromptDefault asks nothing: the issuer may answer from a session it
	// already holds for the browser.
	PromptDefault Prompt = ""
	// PromptLogin asks the issuer to have the person sign in again, so an
	// account linked is one they prove now, not whichever the browser holds.
	PromptLogin Prompt = "login"
)

// AuthorizationURL is where a flight sends the person: the issuer's
// authorization endpoint, carrying the flight's state, nonce and challenge,
// and prompt where one is asked.
func (rp *RelyingParty) AuthorizationURL(ctx context.Context, f Flight, prompt Prompt) (string, error) {
	if !f.wellFormed() {
		return "", &Refusal{Reason: ReasonFlight}
	}
	doc, err := rp.discovered(ctx)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(doc.authorization)
	if err != nil {
		return "", fmt.Errorf("%w: the authorization endpoint: %w", ErrUnusable, err)
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", rp.clientID)
	q.Set("redirect_uri", rp.redirect)
	q.Set("scope", rp.scope)
	q.Set("state", f.State)
	q.Set("nonce", f.Nonce)
	q.Set("code_challenge", challengeOf(f.Verifier))
	q.Set("code_challenge_method", MethodS256)
	if prompt != PromptDefault {
		q.Set("prompt", string(prompt))
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Identity is what a verified ID token says, and all this engine reads of it, with
// the refresh token that came beside it.
type Identity struct {
	// Issuer is the configured issuer, which the token's `iss` equals.
	Issuer string
	// ClientID is the configured client, which the token was issued to.
	ClientID string
	// Subject is `sub`: who signed in, local to this client.
	Subject string
	// Email is `email`, which the issuer said it verified.
	Email string
	// SessionID is `sid` where the issuer sent one, for its logout.
	SessionID string
	// Refresh is what [RelyingParty.Renew] asks with.
	Refresh Refresh
}

// Redeem exchanges the code the issuer returned to f for an ID token and
// verifies it. The caller has already matched the returned state to f's.
func (rp *RelyingParty) Redeem(ctx context.Context, f Flight, code string) (Identity, error) {
	if !f.wellFormed() {
		return Identity{}, &Refusal{Reason: ReasonFlight}
	}
	if code == "" || len(code) > maxCode || strings.ContainsFunc(code, notPrintable) {
		return Identity{}, &Refusal{Reason: ReasonCode}
	}
	// REFUSED AT ONCE PAST EITHER BOUND, never queued: a person retries, and
	// a waiting exchange is a request held open for whoever minted it.
	if !rp.mayExchange() {
		return Identity{}, ErrBusy
	}
	select {
	case rp.exchanging <- struct{}{}:
		defer func() { <-rp.exchanging }()
	default:
		return Identity{}, ErrBusy
	}
	doc, err := rp.discovered(ctx)
	if err != nil {
		return Identity{}, err
	}
	answer, err := rp.exchange(ctx, doc, f, code)
	if err != nil {
		return Identity{}, err
	}
	identity, err := rp.verify(ctx, doc, answer.IDToken, f)
	if err != nil {
		return Identity{}, err
	}
	identity.Refresh = Refresh{Token: answer.Refresh.kept(), Lasts: time.Duration(answer.Lasts)}
	return identity, nil
}

// mayExchange takes one exchange from the token bucket, refilled at
// [ExchangeRate] a second up to [ExchangeBurst], or answers false.
func (rp *RelyingParty) mayExchange() bool {
	rp.bucketMu.Lock()
	defer rp.bucketMu.Unlock()
	now := rp.now()
	if !rp.filled.IsZero() {
		rp.spent = max(0, rp.spent-now.Sub(rp.filled).Seconds()*ExchangeRate)
	}
	rp.filled = now
	if rp.spent+1 > ExchangeBurst {
		return false
	}
	rp.spent++
	return true
}

// notPrintable reports a rune outside printable ASCII.
func notPrintable(r rune) bool { return r < 0x20 || r > 0x7e }

// acquire takes the one read slot, or gives up with ctx.
func (rp *RelyingParty) acquire(ctx context.Context) error {
	select {
	case rp.reading <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%w: waiting for another read of the issuer: %w", ErrUnreachable, ctx.Err())
	}
}

func (rp *RelyingParty) release() { <-rp.reading }
