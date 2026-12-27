// Package oidctest is an OpenID Connect issuer a test serves itself, so the
// relying party (internal/oidc) and the sign-in built on it (internal/api/authapi)
// are proved against an issuer with no network and no third-party account
// (ADR-0185's tests).
//
// It is an https server (httptest's TLS server; an issuer must be https), and
// [Issuer.Client] is that server's own client, per internal/httpx/httpxtest's
// rule. It publishes a discovery document, a key set holding an RSA 2048, a
// P-256 and an Ed25519 signing key, a 1024-bit RSA key no engine may accept and
// an encryption key, and a token endpoint that checks PKCE as an issuer must.
// [Issuer.Authorize] stands in for the person at the issuer's sign-in page,
// and reads an engine's request object for an invitation as the issuer's
// contract for engines does, under the key set the client registers
// ([Issuer.RegisterKeys]), which its discovery document then advertises.
//
// Subjects are PAIRWISE by default, as ADR-0185 expects of an issuer: one person
// is a different subject to each client ([Issuer.Subject]). A test reshapes the
// next tokens ([Issuer.Reshape]), the discovery document ([Issuer.Document]) and
// the token endpoint's answer ([Issuer.RefuseTokens]) to prove each refusal, and
// says how it hands out refresh tokens ([Issuer.Refresh]) and what ends them
// ([Issuer.SignOut], [Issuer.Close]).
package oidctest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// Key is which key a token is signed with.
type Key string

const (
	// KeyRSA is the published RSA 2048 key, RS256 by default.
	KeyRSA Key = "rsa"
	// KeyEC is the published P-256 key, ES256.
	KeyEC Key = "ec"
	// KeyEd25519 is the published Ed25519 key, EdDSA.
	KeyEd25519 Key = "ed25519"
	// KeyWeakRSA is a published 1024-bit RSA key, RS256.
	KeyWeakRSA Key = "weak-rsa"
	// KeyUnpublished is an RSA 2048 key the set does not hold for signing
	// until [Issuer.Publish]; its public half is published for encryption.
	KeyUnpublished Key = "unpublished"
	// KeyNone signs nothing: alg `none` and an empty signature.
	KeyNone Key = "none"
	// KeyHMAC is HS256 keyed with the published RSA key's public bytes, the
	// algorithm confusion an engine must refuse.
	KeyHMAC Key = "hmac"
)

// EncryptionKeyID is the key id the unpublished key's public half carries in
// the set, published with use `enc`.
const EncryptionKeyID = "enc-1"

// keys are generated once per test binary: RSA generation is the slow part.
var keys = sync.OnceValue(func() map[Key]crypto.Signer {
	gen := func(bits int) *rsa.PrivateKey {
		k, err := rsa.GenerateKey(rand.Reader, bits)
		if err != nil {
			panic(err)
		}
		return k
	}
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	_, ed, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	return map[Key]crypto.Signer{
		KeyRSA: gen(2048), KeyEC: ec, KeyEd25519: ed, KeyWeakRSA: gen(1024), KeyUnpublished: gen(2048),
	}
})

// KeyID is the key id a key's tokens name by default.
func KeyID(k Key) string {
	switch k {
	case KeyRSA, KeyHMAC:
		return "rsa-1"
	case KeyEC:
		return "ec-1"
	case KeyEd25519:
		return "ed-1"
	case KeyWeakRSA:
		return "weak-1"
	case KeyUnpublished:
		return "rotated-2"
	}
	return ""
}

// algorithmOf is the algorithm a key's tokens name by default.
func algorithmOf(k Key) string {
	switch k {
	case KeyEC:
		return "ES256"
	case KeyEd25519:
		return "EdDSA"
	case KeyNone:
		return "none"
	case KeyHMAC:
		return "HS256"
	}
	return "RS256"
}

// Person is somebody who signs in at the issuer.
type Person struct {
	// Key is who they are at the issuer; [Issuer.Subject] derives the subject
	// each client sees from it.
	Key string
	// Email is their address, which the issuer says it verified.
	Email string
}

// Token is an ID token before it is signed: what [Issuer.Reshape] changes.
type Token struct {
	Key    Key
	Header map[string]any
	Claims map[string]any
	// Mangle, when set, rewrites the signed compact token.
	Mangle func(string) string
}

// Use signs t with k under k's default algorithm and key id.
func (t *Token) Use(k Key) {
	t.Key = k
	t.Header["alg"], t.Header["kid"] = algorithmOf(k), KeyID(k)
	if k == KeyNone {
		delete(t.Header, "kid")
	}
}

// Callback is what the issuer sends the browser back to the redirect URI with:
// a code, or an error and the rule it was refused for, never both.
type Callback struct {
	Code, State, RedirectURI string
	Error, Reason            string
}

// grant is one code the issuer minted, and what redeeming it is held to.
type grant struct {
	clientID, redirect, challenge, method, nonce, sid string
	person                                            Person
	used, offline                                     bool
}

// Refreshing is how an issuer hands out refresh tokens and answers them.
type Refreshing struct {
	// OnlyOffline gives one to a client that asked for `offline_access` alone.
	OnlyOffline bool
	// Same answers a renewal with no new token, so the first stays good; else each
	// is spent by its use, and presented again ends its session's tokens (RFC 9700
	// section 4.14.2).
	Same bool
	// NoIDToken leaves the ID token out of a renewal's answer.
	NoIDToken bool
	// Idle is how long a refresh token lives unused, zero for ever, and is stated
	// beside each as `refresh_expires_in` unless Unstated.
	Idle     time.Duration
	Unstated bool
	// Long makes each token longer than an engine keeps.
	Long bool
}

// refresh is one refresh token, and the grant it renews.
type refresh struct {
	grant *grant
	spent bool
	dies  time.Time
}

// Issuer is the issuer a test serves.
type Issuer struct {
	// URL is the issuer: an https origin, as `iss` carries it.
	URL string

	srv *httptest.Server
	now func() time.Time

	// hold, arrived and release are [Issuer.HoldTokens]'s barrier.
	hold, arrived int
	release       chan struct{}

	mu            sync.Mutex
	public        bool
	codes         map[string]*grant
	refreshing    Refreshing
	refreshes     map[string]*refresh
	ended         map[string]bool
	shape         func(*Token)
	document      func(map[string]any)
	published     map[Key]bool
	refuseStatus  int
	refuseCode    string
	served        map[string]int
	lastIDToken   string
	lastSID       string
	lastForm      url.Values
	lastAuthorize string
	sessions      int

	// clientKeys are the key sets clients sign request objects under
	// ([Issuer.RegisterKeys]), and lastHeader and lastClaims the last
	// request object verified.
	clientKeys             map[string]func() ([]byte, error)
	lastHeader, lastClaims map[string]any
}

// Option configures [New].
type Option func(*Issuer)

// WithClock sets the issuer's clock; the default is time.Now.
func WithClock(now func() time.Time) Option { return func(i *Issuer) { i.now = now } }

// WithPublicSubjects gives a person one subject for every client, which
// ADR-0185 does not expect of an issuer and a test may need to prove.
func WithPublicSubjects() Option { return func(i *Issuer) { i.public = true } }

// New starts an issuer, closed when the test ends.
func New(tb testing.TB, opts ...Option) *Issuer {
	tb.Helper()
	i := &Issuer{
		now: time.Now, codes: map[string]*grant{}, served: map[string]int{},
		refreshes: map[string]*refresh{}, ended: map[string]bool{},
		published: map[Key]bool{KeyRSA: true, KeyEC: true, KeyEd25519: true, KeyWeakRSA: true},
	}
	for _, opt := range opts {
		opt(i)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", i.serveDocument)
	mux.HandleFunc("GET /keys", i.serveKeys)
	mux.HandleFunc("POST /token", i.serveToken)
	mux.HandleFunc("POST /moved", func(w http.ResponseWriter, r *http.Request) {
		i.count(r)
		http.Redirect(w, r, "/token", http.StatusTemporaryRedirect)
	})
	i.srv = httptest.NewTLSServer(mux)
	tb.Cleanup(i.srv.Close)
	i.URL = i.srv.URL
	keys()
	return i
}

// HoldTokens makes the token endpoint answer no request until n are in flight
// at once, so a test proves n exchanges run together rather than one after
// another; 0 releases every request held.
func (i *Issuer) HoldTokens(n int) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.release != nil && i.hold > 0 {
		close(i.release)
	}
	i.hold, i.arrived, i.release = n, 0, make(chan struct{})
}

// held counts one token request against the barrier and answers what to wait
// on, or nil with no barrier.
func (i *Issuer) held() chan struct{} {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.hold == 0 {
		return nil
	}
	i.arrived++
	release := i.release
	if i.arrived >= i.hold {
		close(release)
		i.hold = 0
	}
	return release
}

// Client is the server's own client, which trusts its certificate.
func (i *Issuer) Client() *http.Client { return i.srv.Client() }

// Subject is the subject person key is to clientID: pairwise unless the
// issuer was built [WithPublicSubjects].
func (i *Issuer) Subject(clientID, person string) string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.subjectLocked(clientID, person)
}

// Reshape applies shape to every token minted from now on; nil restores the
// default.
func (i *Issuer) Reshape(shape func(*Token)) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.shape = shape
}

// Document applies edit to the discovery document served from now on; nil
// restores the default.
func (i *Issuer) Document(edit func(doc map[string]any)) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.document = edit
}

// Publish adds k to the signing keys the set holds, as a rotation does.
func (i *Issuer) Publish(k Key) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.published[k] = true
}

// Withdraw removes k from the set, as an issuer retiring a key does.
func (i *Issuer) Withdraw(k Key) {
	i.mu.Lock()
	defer i.mu.Unlock()
	delete(i.published, k)
}

// RefuseTokens makes the token endpoint answer status with the OAuth error
// code until it is called with status 0.
func (i *Issuer) RefuseTokens(status int, code string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.refuseStatus, i.refuseCode = status, code
}

// Refresh sets how the issuer hands out refresh tokens from now on.
func (i *Issuer) Refresh(how Refreshing) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.refreshing = how
}

// SignOut ends the issuer's session sid, and with it the refresh tokens given under
// it without `offline_access` (Back-Channel Logout 1.0 section 2.7). It sends no
// notice.
func (i *Issuer) SignOut(sid string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.ended[sid] = true
}

// Close closes person's account: none of their refresh tokens is good any more.
func (i *Issuer) Close(person string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	for _, held := range i.refreshes {
		held.spent = held.spent || held.grant.person.Key == person
	}
}

// Served is how many requests path has answered.
func (i *Issuer) Served(path string) int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.served[path]
}

// LastIDToken is the last ID token the token endpoint answered.
func (i *Issuer) LastIDToken() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.lastIDToken
}

// LastTokenRequest is the last token request's form, and whether it carried
// an Authorization header.
func (i *Issuer) LastTokenRequest() (url.Values, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.lastForm, i.lastAuthorize != ""
}

func (i *Issuer) count(r *http.Request) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.served[r.URL.Path]++
}

// Authorize stands in for p at the issuer's sign-in page: it reads the request
// a relying party built, parameters or a request object ([Issuer.RegisterKeys]),
// and answers what the issuer redirects the browser back with.
func (i *Issuer) Authorize(authorizationURL string, p Person) (Callback, error) {
	u, err := url.Parse(authorizationURL)
	if err != nil {
		return Callback{}, err
	}
	if u.Scheme+"://"+u.Host != i.URL || u.Path != "/authorize" {
		return Callback{}, fmt.Errorf("oidctest: %s is not this issuer's authorization endpoint", u.Redacted())
	}
	q := u.Query()
	if q.Has("request") {
		return i.authorizeRequest(q, p)
	}
	switch {
	case q.Get("response_type") != "code":
		return Callback{}, errors.New("oidctest: response_type is not code")
	case q.Get("client_id") == "" || q.Get("redirect_uri") == "":
		return Callback{}, errors.New("oidctest: no client_id or redirect_uri")
	case !strings.Contains(" "+q.Get("scope")+" ", " openid "):
		return Callback{}, errors.New("oidctest: scope does not ask for openid")
	case q.Get("code_challenge") == "":
		return Callback{}, errors.New("oidctest: no code_challenge")
	}
	return i.grantCode(q.Get("client_id"), q.Get("redirect_uri"), q.Get("code_challenge"),
		q.Get("code_challenge_method"), q.Get("nonce"), q.Get("state"), q.Get("scope"), p), nil
}

// grantCode mints the code an authorization request answers p with.
func (i *Issuer) grantCode(clientID, redirect, challenge, method, nonce, state, scope string,
	p Person) Callback {

	code := random()
	i.mu.Lock()
	defer i.mu.Unlock()
	i.sessions++
	i.lastSID = fmt.Sprintf("sid-%d", i.sessions)
	i.codes[code] = &grant{clientID: clientID, redirect: redirect, challenge: challenge,
		method: method, nonce: nonce, sid: i.lastSID, person: p,
		offline: strings.Contains(" "+scope+" ", " offline_access ")}
	return Callback{Code: code, State: state, RedirectURI: redirect}
}

func (i *Issuer) serveDocument(w http.ResponseWriter, r *http.Request) {
	i.count(r)
	doc := map[string]any{
		"issuer":                                i.URL,
		"authorization_endpoint":                i.URL + "/authorize",
		"token_endpoint":                        i.URL + "/token",
		"jwks_uri":                              i.URL + "/keys",
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"pairwise"},
		"id_token_signing_alg_values_supported": []string{"RS256", "PS256", "ES256", "EdDSA"},
		"code_challenge_methods_supported":      []string{"S256"},
		"scopes_supported":                      []string{"openid", "email", "offline_access"},
	}
	i.mu.Lock()
	edit, reads := i.document, len(i.clientKeys) > 0
	i.mu.Unlock()
	if reads {
		doc["request_parameter_supported"] = true
		doc["request_object_signing_alg_values_supported"] = []string{"ES256", "RS256"}
	}
	if edit != nil {
		edit(doc)
	}
	writeJSON(w, http.StatusOK, doc)
}

func (i *Issuer) serveKeys(w http.ResponseWriter, r *http.Request) {
	i.count(r)
	i.mu.Lock()
	published := maps.Clone(i.published)
	i.mu.Unlock()
	var set []map[string]any
	for _, k := range []Key{KeyRSA, KeyEC, KeyEd25519, KeyWeakRSA, KeyUnpublished} {
		if published[k] {
			set = append(set, jwk(k, KeyID(k), "sig"))
		}
	}
	set = append(set, jwk(KeyUnpublished, EncryptionKeyID, "enc"))
	writeJSON(w, http.StatusOK, map[string]any{"keys": set})
}

// jwk is k's public half as a JWK.
func jwk(k Key, kid, use string) map[string]any {
	enc := base64.RawURLEncoding.EncodeToString
	out := map[string]any{"kid": kid, "use": use}
	switch pub := keys()[k].Public().(type) {
	case *rsa.PublicKey:
		out["kty"], out["n"], out["e"] = "RSA", enc(pub.N.Bytes()), enc(big.NewInt(int64(pub.E)).Bytes())
	case *ecdsa.PublicKey:
		raw, err := pub.Bytes()
		if err != nil {
			panic(err)
		}
		out["kty"], out["crv"], out["x"], out["y"] = "EC", "P-256", enc(raw[1:33]), enc(raw[33:])
	case ed25519.PublicKey:
		out["kty"], out["crv"], out["x"] = "OKP", "Ed25519", enc(pub)
	}
	return out
}

func (i *Issuer) serveToken(w http.ResponseWriter, r *http.Request) {
	i.count(r)
	if release := i.held(); release != nil {
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
	}
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.lastForm, i.lastAuthorize = r.PostForm, r.Header.Get("Authorization")
	if i.refuseStatus != 0 {
		oauthError(w, i.refuseStatus, i.refuseCode)
		return
	}
	if r.PostForm.Get("grant_type") == "refresh_token" {
		i.renew(w, r.PostForm)
		return
	}
	if r.PostForm.Get("grant_type") != "authorization_code" {
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type")
		return
	}
	g := i.codes[r.PostForm.Get("code")]
	verifier := r.PostForm.Get("code_verifier")
	switch {
	case g == nil || g.used:
		oauthError(w, http.StatusBadRequest, "invalid_grant")
		return
	case r.PostForm.Get("client_id") != g.clientID || r.PostForm.Get("redirect_uri") != g.redirect:
		g.used = true
		oauthError(w, http.StatusBadRequest, "invalid_grant")
		return
	case verifier == "" || g.method != "S256" || challengeOf(verifier) != g.challenge:
		// RFC 7636 4.6, held to S256: a missing, plain or mismatched verifier.
		g.used = true
		oauthError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	g.used = true
	token, err := i.mint(g)
	if err != nil {
		oauthError(w, http.StatusInternalServerError, "server_error")
		return
	}
	i.lastIDToken = token
	answer := map[string]any{"access_token": "at-" + random(), "token_type": "Bearer",
		"expires_in": 3600, "id_token": token}
	if g.offline || !i.refreshing.OnlyOffline {
		answer["refresh_token"] = i.mintRefresh(g)
		i.stateIdle(answer)
	}
	writeJSON(w, http.StatusOK, answer)
}

// mintRefresh is a new refresh token for g. Called with i.mu held.
func (i *Issuer) mintRefresh(g *grant) string {
	token := "rt-" + random()
	if i.refreshing.Long {
		token += strings.Repeat("x", 8<<10)
	}
	i.refreshes[token] = &refresh{grant: g, dies: i.now().Add(i.refreshing.Idle)}
	return token
}

// stateIdle says in answer how long its refresh token lives. Called with i.mu held.
func (i *Issuer) stateIdle(answer map[string]any) {
	if i.refreshing.Idle > 0 && !i.refreshing.Unstated {
		answer["refresh_expires_in"] = int(i.refreshing.Idle.Seconds())
	}
}

// renew answers a refresh token's request. Called with i.mu held.
func (i *Issuer) renew(w http.ResponseWriter, form url.Values) {
	held := i.refreshes[form.Get("refresh_token")]
	switch {
	case held == nil || form.Get("client_id") != held.grant.clientID,
		i.ended[held.grant.sid] && !held.grant.offline,
		i.refreshing.Idle > 0 && !i.now().Before(held.dies): //fixedwait:stated the issuer's own clock, by which its tokens die
		oauthError(w, http.StatusBadRequest, "invalid_grant")
		return
	case held.spent:
		// PRESENTED AGAIN: every token of the grant is taken back.
		for _, other := range i.refreshes {
			other.spent = other.spent || other.grant == held.grant
		}
		oauthError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	answer := map[string]any{"access_token": "at-" + random(), "token_type": "Bearer", "expires_in": 3600}
	if held.dies = i.now().Add(i.refreshing.Idle); !i.refreshing.Same {
		held.spent = true
		answer["refresh_token"] = i.mintRefresh(held.grant)
	}
	i.stateIdle(answer)
	if !i.refreshing.NoIDToken {
		// NO NONCE, as Core 1.0 section 12.2 has a renewal's.
		renewed := *held.grant
		renewed.nonce = ""
		token, err := i.mint(&renewed)
		if err != nil {
			oauthError(w, http.StatusInternalServerError, "server_error")
			return
		}
		i.lastIDToken, answer["id_token"] = token, token
	}
	writeJSON(w, http.StatusOK, answer)
}

// mint is the ID token a grant is answered with, reshaped as the test asked.
// Called with i.mu held.
func (i *Issuer) mint(g *grant) (string, error) {
	now := i.now().UTC()
	subject := i.subjectLocked(g.clientID, g.person.Key)
	t := &Token{Header: map[string]any{"typ": "JWT"}, Claims: map[string]any{
		"iss": i.URL, "sub": subject, "aud": g.clientID, "nonce": g.nonce,
		"iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(),
		"email": g.person.Email, "email_verified": true, "sid": g.sid,
		// What an engine must never read: a proof of age, a method and a level.
		"auth_time": now.Unix(), "amr": []string{"pwd", "mfa"}, "acr": "urn:example:loa:high",
	}}
	if g.nonce == "" {
		delete(t.Claims, "nonce")
	}
	t.Use(KeyRSA)
	if i.shape != nil {
		i.shape(t)
	}
	signed, err := sign(t)
	if err != nil {
		return "", err
	}
	if t.Mangle != nil {
		signed = t.Mangle(signed)
	}
	return signed, nil
}

func (i *Issuer) subjectLocked(clientID, person string) string {
	if i.public {
		clientID = ""
	}
	sum := sha256.Sum256([]byte(clientID + "\x00" + person))
	return "sub-" + hex.EncodeToString(sum[:16])
}

// sign signs t by the algorithm its header names with t.Key's private key.
func sign(t *Token) (string, error) {
	enc := base64.RawURLEncoding.EncodeToString
	header, err := json.Marshal(t.Header)
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(t.Claims)
	if err != nil {
		return "", err
	}
	input := enc(header) + "." + enc(payload)
	alg, _ := t.Header["alg"].(string)
	var sig []byte
	switch {
	case t.Key == KeyNone:
	case t.Key == KeyHMAC:
		der, derErr := x509.MarshalPKIXPublicKey(keys()[KeyRSA].Public())
		if derErr != nil {
			return "", derErr
		}
		mac := hmac.New(sha256.New, der)
		mac.Write([]byte(input))
		sig = mac.Sum(nil)
	default:
		if sig, err = signWith(keys()[t.Key], alg, []byte(input)); err != nil {
			return "", err
		}
	}
	return input + "." + enc(sig), nil
}

func signWith(k crypto.Signer, alg string, input []byte) ([]byte, error) {
	sum := sha256.Sum256(input)
	switch key := k.(type) {
	case *rsa.PrivateKey:
		if alg == "PS256" {
			return rsa.SignPSS(rand.Reader, key, crypto.SHA256, sum[:],
				&rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash})
		}
		return rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	case *ecdsa.PrivateKey:
		r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
		if err != nil {
			return nil, err
		}
		return append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...), nil
	case ed25519.PrivateKey:
		return ed25519.Sign(key, input), nil
	}
	return nil, fmt.Errorf("oidctest: no signer for %s", alg)
}

// challengeOf is a verifier's S256 challenge.
func challengeOf(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func random() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func oauthError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Notice is an issuer's notice before it is signed: a [Token] typed typ,
// carrying claims, under the RSA key. A test reshapes it before [Issuer.Sign].
func (i *Issuer) Notice(typ string, claims map[string]any) *Token {
	t := &Token{Header: map[string]any{"typ": typ}, Claims: claims}
	t.Use(KeyRSA)
	return t
}

// DisableClaims are the claims of a RISC account-disabled Security Event
// Token for the subject clientID sees for person, issued now.
func (i *Issuer) DisableClaims(clientID, person string) map[string]any {
	now := i.now().UTC()
	return map[string]any{
		"iss": i.URL, "aud": clientID, "iat": now.Unix(), "jti": rand.Text(),
		"sub_id": map[string]any{"format": "iss_sub", "iss": i.URL, "sub": i.Subject(clientID, person)},
		"events": map[string]any{
			"https://schemas.openid.net/secevent/risc/event-type/account-disabled": map[string]any{},
		},
	}
}

// Sign signs t as the issuer would, failing tb on an error.
func (i *Issuer) Sign(tb testing.TB, t *Token) string {
	tb.Helper()
	signed, err := sign(t)
	if err != nil {
		tb.Fatalf("oidctest: sign: %v", err)
	}
	if t.Mangle != nil {
		signed = t.Mangle(signed)
	}
	return signed
}

// LastSessionID is the `sid` of the session the issuer opened last, as it answered
// an authorization request: what that sign-in's ID token carries once its code is
// exchanged, and what a logout token names.
func (i *Issuer) LastSessionID() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.lastSID
}

// LogoutClaims are the claims of a logout token for the subject clientID sees
// for person and the issuer's session sid, issued now; an empty person or
// sid leaves its claim out.
func (i *Issuer) LogoutClaims(clientID, person, sid string) map[string]any {
	now := i.now().UTC()
	claims := map[string]any{
		"iss": i.URL, "aud": clientID, "iat": now.Unix(), "exp": now.Add(2 * time.Minute).Unix(),
		"jti":    rand.Text(),
		"events": map[string]any{"http://schemas.openid.net/event/backchannel-logout": map[string]any{}},
	}
	if person != "" {
		claims["sub"] = i.Subject(clientID, person)
	}
	if sid != "" {
		claims["sid"] = sid
	}
	return claims
}
