package authapi

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/keyring"
	"github.com/crewlet/crewlet/internal/oidc"
	"github.com/crewlet/crewlet/internal/runtoken"
)

// A FLIGHT is one sign-in through the issuer while the browser is away at it
// (ADR-0185): the state, nonce and PKCE verifier [oidc.NewFlight] minted, what
// the sign-in is for, and when it began. It rides in a `__Host-` cookie SEALED
// under a key derived from the fleet keyring, so whichever node the issuer
// returns the browser to opens it, and the browser holds ciphertext: the
// verifier and an invitation's secret are never readable from the cookie.

// flightCookieName is the flight's cookie. ALWAYS `__Host-`: a node with an
// issuer has an https external address (internal/config), so the cookie is
// Secure, host-only and path `/`, and no sibling host can plant one.
const flightCookieName = "__Host-crewlet_oidc_flight"

// flightLifetime bounds the time a person spends at the issuer: ten minutes,
// the longest RFC 6749 (section 4.1.2) lets an authorization code live, which
// covers a sign-in page and its second factor.
const flightLifetime = 10 * time.Minute

// flightClockErr is the most a measure may err by and still correct a
// flight's clock ([fleettime.Clock.WithinAtMost]). A start stamped at the
// latest stands up to twice its node's error past the fleet's time; held to
// half of [oidc.Skew], the future guard never refuses a live flight and the
// issuer's `iat` keeps the other half against it.
const flightClockErr = oidc.Skew / 4

// flightDomain separates the flight's key from every other key the keyring
// derives (internal/runtoken's rule), and is the seal's associated data.
const flightDomain = "crewlet/auth/oidc-flight/v1"

// flightPurpose is what a flight's return completes.
type flightPurpose string

const (
	// purposeSignIn signs in the person the issuer's subject is linked to.
	purposeSignIn flightPurpose = "sign_in"
	// purposeInvite redeems an invitation for the subject the issuer names.
	purposeInvite flightPurpose = "invite"
	// purposeLink links the subject to the signed-in person who asked.
	purposeLink flightPurpose = "link"
	// purposeFactor is an issuer's sign-in the company's policy asks the
	// engine's own second factor of: the person it proved and the issuer's
	// session, held until the code ([Service.IssuerFactor]).
	purposeFactor flightPurpose = "factor"
)

// flight is what the cookie seals.
type flight struct {
	Purpose  flightPurpose `json:"purpose"`
	State    string        `json:"state"`
	Nonce    string        `json:"nonce"`
	Verifier string        `json:"verifier"`
	// Began is when the flight began, on the fleet's time: the node the
	// issuer returns the browser to ages it, never early.
	Began fleettime.Started `json:"began"`
	// Stamped is the same beginning for the issuer's notices to be ordered
	// against ([Service.begins]), and the SIGN-IN'S: a factor flight keeps it.
	Stamped fleettime.Happened `json:"stamped,omitzero"`

	// Invitation, Secret, Login and Name are a redemption's: the link and
	// what its form chose, held for the return.
	Invitation string `json:"invitation,omitempty"`
	Secret     string `json:"secret,omitempty"`
	Login      string `json:"login,omitempty"`
	Name       string `json:"name,omitempty"`

	// Person and Lineage are a link's: who asked, through which session,
	// which the return finds the browser still holding.
	Person  string `json:"person,omitempty"`
	Lineage string `json:"lineage,omitempty"`

	// Link, Under, Vouched and Rows are a factor's: the issuer link the issuer
	// vouched for, and the blind of the issuer's session the sign-in opens under
	// ([iamdomain.Session.IssuerSession]).
	Link  string `json:"link,omitempty"`
	Under string `json:"under,omitempty"`
	// Check is what the issuer is asked again about the sign-in by
	// ([iamdomain.Session.IssuerCheck]): its refresh token is kept already, and never
	// rides here.
	Check session.IssuerCheck `json:"check,omitzero"`
	// Vouched is where the person's counters stood when the issuer vouched
	// for the link ([iamdomain.SessionProof.VouchedAt]).
	Vouched *iamdomain.Counters `json:"vouched,omitempty"`
	// Rows is what the rows that found the person were current through, and on
	// which log: the code may reach another node, whose answer is never older.
	Rows iamdomain.Through `json:"rows,omitzero"`

	// Request is whether the flight went as a signed request object.
	Request bool `json:"request"`
}

// provesFactor reports whether f is an issuer's sign-in held for the engine's
// own factor, with everything the session it opens states it was proved by.
func (f flight) provesFactor() bool {
	return f.Purpose == purposeFactor && f.Person != "" && f.Link != "" && f.Vouched != nil
}

// protocol is the flight as internal/oidc reads it.
func (f flight) protocol() oidc.Flight {
	// Shown: oidc holds the issuer's `iat` to it, and the issuer's clock is
	// not the fleet's, so only oidc.Skew stands between them.
	return oidc.Flight{State: f.State, Nonce: f.Nonce, Verifier: f.Verifier, Began: f.Began.Shown(),
		Undated: f.Stamped.IsZero()}
}

// flights seals and opens flight cookies under the fleet keyring.
type flights struct {
	keys *keyring.Derived[runtoken.Material, flightKeys]
}

// flightKeys are one sealing key per keyring entry, each under its tag, so a
// flight sealed before a rotation opens after it, as a session's bearer does.
type flightKeys struct {
	active string
	byTag  map[string]cipher.AEAD
}

// newFlights builds the flights' seal over m, refusing one with no active key.
func newFlights(m runtoken.Source) (*flights, error) {
	keys, err := keyring.Derive(m, deriveFlightKeys)
	if err != nil {
		return nil, err
	}
	return &flights{keys: keys}, nil
}

func deriveFlightKeys(ring runtoken.Material) (flightKeys, error) {
	derived := runtoken.KeysIn(flightDomain, ring)
	if derived.Active == "" {
		return flightKeys{}, errors.New("authapi: the keyring has no active key to seal a " +
			"sign-in flight under. Set `secrets.keys` and its active key")
	}
	out := flightKeys{active: derived.Active, byTag: make(map[string]cipher.AEAD, len(derived.ByTag))}
	for tag, key := range derived.ByTag {
		block, err := aes.NewCipher(key)
		if err != nil {
			return flightKeys{}, fmt.Errorf("authapi: the sign-in flight's key: %w", err)
		}
		if out.byTag[tag], err = cipher.NewGCM(block); err != nil {
			return flightKeys{}, fmt.Errorf("authapi: the sign-in flight's key: %w", err)
		}
	}
	return out, nil
}

// seal is the cookie value for f: the key's tag, then the nonce and the
// ciphertext, base64url.
func (fs *flights) seal(f flight) (string, error) {
	plain, err := json.Marshal(f)
	if err != nil {
		return "", err
	}
	keys := fs.keys.Get()
	aead := keys.byTag[keys.active]
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := aead.Seal(nonce, nonce, plain, []byte(flightDomain))
	return keys.active + "." + base64.RawURLEncoding.EncodeToString(sealed), nil
}

// errFlightLost is a flight cookie that does not open: absent, forged, sealed
// under a key this node does not hold, or past [flightLifetime].
var errFlightLost = errors.New("authapi: no sign-in flight this node can open")

// open reads a cookie value back, refusing one that does not open, that is
// older than [flightLifetime] on the fleet's time, or that began more than
// [oidc.Skew] past it.
func (fs *flights) open(value string, fleet fleettime.Clock) (flight, error) {
	tag, body, ok := strings.Cut(value, ".")
	aead, held := fs.keys.Get().byTag[tag]
	if !ok || !held {
		return flight{}, errFlightLost
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil || len(raw) < aead.NonceSize() {
		return flight{}, errFlightLost
	}
	plain, err := aead.Open(nil, raw[:aead.NonceSize()], raw[aead.NonceSize():],
		[]byte(flightDomain))
	if err != nil {
		return flight{}, errFlightLost
	}
	var f flight
	if err := json.Unmarshal(plain, &f); err != nil {
		return flight{}, errFlightLost
	}
	if f.Began.IsZero() || f.Began.Older(fleet, flightLifetime) || f.Began.Ahead(fleet, oidc.Skew) {
		return flight{}, errFlightLost
	}
	return f, nil
}

// flightCookie is the flight's cookie as a browser must be given it, or its
// deletion for an empty value. SameSite Lax, because the issuer returns the
// browser by a cross-site top-level navigation, which Lax still sends it on.
func flightCookie(value string) *http.Cookie {
	c := &http.Cookie{
		Name: flightCookieName, Value: value, Path: "/",
		MaxAge: int(flightLifetime / time.Second), HttpOnly: true, Secure: true,
		SameSite: http.SameSiteLaxMode,
	}
	if value == "" {
		c.MaxAge = -1
	}
	return c
}
