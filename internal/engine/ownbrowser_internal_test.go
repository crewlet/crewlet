package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/authapi"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/oidc"
	"github.com/crewlet/crewlet/internal/oidc/oidctest"
)

// THE SIGN-IN SURFACE OVER THE REAL WRITER, APPLIER AND ROWS, as one browser meets it:
// on the node that holds them, and on one whose own copy is out of service and which
// makes everything through that node.

const (
	browserPassword    = "a-long-enough-passphrase"
	browserNewPassword = "another-long-enough-passphrase"
	browserClient      = "crewlet"
	browserBase        = "https://crewlet.example.com"
)

// ownBrowser is one person's, its cookies kept as a browser keeps them.
type ownBrowser struct {
	d       *directoryOfTwo
	surface http.Handler
	issuer  *oidctest.Issuer
	hasher  *credential.Hasher
	cookies map[string]string

	// required is whether the company asks everybody for a second factor.
	required bool
	seed     string

	// asks are Ask Crewlet's grants at that node, and begins what [ownBrowser.begin]
	// has a request do there.
	asks   *auth.Delegations
	begins func(ctx context.Context, by iam.Actor)
}

// sharedRows is a surface's directory over one engine: what the gestures here look up,
// and nothing else, which panics.
type sharedRows struct {
	authapi.Directory
	signIn   func(ctx context.Context, login, blind string) (iamdomain.SignIn, error)
	byIssuer func(ctx context.Context, blind string, from iamdomain.Through) (iamdomain.IssuerSignIn, error)
}

func (s sharedRows) SignIn(ctx context.Context, login, blind string) (iamdomain.SignIn, error) {
	return s.signIn(ctx, login, blind)
}

func (s sharedRows) SignInByIssuer(ctx context.Context, blind string, from iamdomain.Through) (iamdomain.IssuerSignIn, error) {
	return s.byIssuer(ctx, blind, from)
}

// browserAt is the colleague's browser at the directory's own node, or at one whose
// copy is out of service.
func (d *directoryOfTwo) browserAt(out bool) *ownBrowser {
	d.t.Helper()
	b := &ownBrowser{d: d, issuer: oidctest.New(d.t), cookies: map[string]string{},
		hasher: credential.NewHasher(credential.Params{Memory: 64, Time: 1, Threads: 1, KeyLen: 32}, 1)}
	boot := *d.node.boot
	boot.API.ExternalURL, boot.API.Auth.Admin = browserBase, iam.AdminServe
	boot.API.Auth.OIDC = config.APIOIDC{Issuer: b.issuer.URL, ClientID: browserClient}
	policy := func() config.SignInPolicy {
		p := config.DefaultSignInPolicy()
		if !b.required {
			p.SecondFactor = iam.SecondFactorOptional
		}
		return p
	}
	fleet, writer := d.node.FleetTime(), d.node.IAMWriter()
	signer, err := d.node.SessionSigner(func() session.Limits {
		return session.Limits{Lifetime: policy().SessionLifetime, Idle: policy().IdleTimeout}
	})
	d.must("build the signer", err)
	issuer, err := oidc.New(oidc.Settings{Issuer: b.issuer.URL, ClientID: browserClient,
		RedirectURL: browserBase + config.OIDCCallbackPath, Client: b.issuer.Client(), Fleet: fleet})
	d.must("build the relying party", err)
	e, rows := d.node, sharedRows{signIn: d.node.SignIn, byIssuer: d.node.SignInByIssuer}
	if out {
		e = d.askingNode()
		rows.signIn = e.SignIn
		rows.byIssuer = func(ctx context.Context, blind string, from iamdomain.Through) (iamdomain.IssuerSignIn, error) {
			return e.issuerSignInThrough(ctx, callerRows{peers: e.router}, blind, d.node.IdentityLogEnd, from)
		}
	}
	guard := auth.New(&boot, fleet).WithSignIn(policy)
	surface, err := authapi.New(authapi.Options{Bootstrap: &boot, Keys: d.node.SignInKeys(), SignIn: policy, Directory: rows,
		Seats: SeatViewOf(d.node), Writer: writer,
		Behalf:    func(p iam.Principal) authapi.Writer { return writer.For(p) },
		Ends:      e.SessionEnds(writer),
		EndsFor:   func(p iam.Principal) authapi.Ender { return e.SessionEnds(writer.For(p)) },
		Elsewhere: func(p iam.Principal) authapi.Opener { return e.SignInElsewhere(writer.For(p).Author()) },
		Account: func(p iam.Principal) authapi.AccountWriter {
			return d.node.OwnAccount(writer, p, guard.LineageSettings)
		},
		OutOfService: func(context.Context) bool { return out },
		AccountElsewhere: func(p iam.Principal) authapi.AccountWriter {
			return OwnAccountElsewhere{pages: PeopleWriter{engine: e, rows: d.node.IAM(), caller: p,
				settings: guard.LineageSettings, out: func(context.Context) bool { return out }}}
		},
		Signer: signer, Hasher: b.hasher, Throttle: credential.NewThrottle(credential.ThrottleDeps{}),
		Blinder: d.node.PersonBlinder(), Sealer: d.node.PersonSealer(), Sessions: e.SessionRows(),
		Clients: auth.NewClients(&boot), Audit: d.node.AuthEvents(), Issuer: issuer, Checks: d.node.IssuerCheckFiles(),
		Claims: d.node.Backends().Fleet, Marks: d.node.Backends().Fleet, Devices: d.node.PushDevices()})
	d.must("build the sign-in surface", err)
	sessions, err := auth.NewSessions(auth.SessionsDeps{Signer: signer, Directory: e.SessionRows(),
		Applier: e.SessionRows(), Chart: SeatViewOf(d.node), External: browserBase})
	d.must("build the session arm", err)
	mux := http.NewServeMux()
	surface.Routes(mux)
	mux.HandleFunc("GET /iam/people", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("POST "+browserBegins, func(_ http.ResponseWriter, r *http.Request) {
		p, _ := iam.From(r.Context())
		b.begins(r.Context(), iam.ActorFor(p))
	})
	b.surface = guard.WithSessions(sessions).Middleware(mux)
	b.asks, err = auth.NewDelegations(d.node.SignInKeys(), d.node, fleet)
	d.must("build Ask Crewlet's grants", err)
	d.must("bind them", guard.BindDelegations(b.asks))
	return b
}

// browserBegins is where [ownBrowser.begin] has something begun.
const browserBegins = "/case/begins"

// begin has does begin something in a request of the browser's, or in Ask Crewlet's once
// it was approved there.
func (b *ownBrowser) begin(assisted bool, does func(ctx context.Context, by iam.Actor)) {
	b.d.t.Helper()
	if !assisted {
		b.begins = does
		if rec := b.send(http.MethodPost, browserBegins, nil); rec.Code != http.StatusOK {
			b.d.t.Fatalf("begin something in the browser = %d %s", rec.Code, rec.Body)
		}
		return
	}
	call := exec.Request{Method: http.MethodPost, Path: browserBegins}
	var grant exec.Grant
	b.begin(false, func(ctx context.Context, _ iam.Actor) {
		var err error
		grant, err = b.asks.Derive(ctx, auth.AssistRequest{Conversation: uuid.Must(uuid.NewV7()), Turn: uuid.Must(uuid.NewV7()),
			Scope: iam.AssistScopeExec, Proposal: uuid.Must(uuid.NewV7()), Action: authz.ActionSecretWrite, Request: &call})
		b.d.must("approve what Ask Crewlet proposes", err)
	})
	b.begins = does
	asks := auth.NewDispatcher(b.asks)
	b.d.must("bind Ask Crewlet's requests", asks.Bind(b.surface))
	if answer, err := asks.Do(b.d.t.Context(), grant, call); err != nil || answer.Status != http.StatusOK {
		b.d.t.Fatalf("begin something through Ask Crewlet = %d %s (%v)", answer.Status, answer.Body, err)
	}
}

// askingNode is a node with no identity rows of its own to serve, whose router asks
// the directory's node for everything.
func (d *directoryOfTwo) askingNode() *Engine {
	return statelessWithDirectoryOver(d.t, d.node.local, func(q estate.Asker) estate.Asker { return q })
}

func (b *ownBrowser) send(method, path string, body map[string]string) *httptest.ResponseRecorder {
	b.d.t.Helper()
	raw, err := json.Marshal(body)
	b.d.must("write the request", err)
	req := httptest.NewRequestWithContext(b.d.t.Context(), method, path, strings.NewReader(string(raw)))
	for name, value := range b.cookies {
		req.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	rec := httptest.NewRecorder()
	b.surface.ServeHTTP(rec, req)
	for _, c := range rec.Result().Cookies() {
		if c.Value == "" || c.MaxAge < 0 {
			delete(b.cookies, c.Name)
			continue
		}
		b.cookies[c.Name] = c.Value
	}
	return rec
}

// throughIssuer goes to the issuer from path and comes back.
func (b *ownBrowser) throughIssuer(path string) *httptest.ResponseRecorder {
	b.d.t.Helper()
	rec := b.send(http.MethodPost, path, nil)
	if rec.Code != http.StatusOK {
		return rec
	}
	var away struct {
		To string `json:"authorization_url"`
	}
	b.d.must("read where the issuer is", json.Unmarshal(rec.Body.Bytes(), &away))
	back, err := b.issuer.Authorize(away.To, oidctest.Person{Key: "priya", Email: "priya.shah@example.com"})
	b.d.must("sign in at the issuer", err)
	return b.send(http.MethodGet, config.OIDCCallbackPath+"?"+
		url.Values{"code": {back.Code}, "state": {back.State}}.Encode(), nil)
}

// checks is every sign-in the issuer is asked about for a live session, each with
// whether what it is asked with is kept.
func (b *ownBrowser) checks() map[string]bool {
	b.d.t.Helper()
	var held []iamdomain.IssuerCheckedSession
	// OF ROWS THAT HOLD THE WHOLE LOG: a session just opened through another node may
	// not be applied here yet.
	waitUntil(b.d.t, 20*time.Second, "the rows to hold every session", func() bool {
		var whole bool
		var err error
		held, whole, err = b.d.node.issuerCheckedSessions(b.d.t.Context())
		b.d.must("read who the issuer is asked about", err)
		return whole
	})
	out := map[string]bool{}
	for _, s := range held {
		if s.Check.ID == "" {
			continue
		}
		_, kept, err := b.d.node.Backends().Fleet.IssuerCheck(b.d.t.Context(), uuid.MustParse(s.Check.ID))
		b.d.must("read what the issuer is asked with", err)
		out[s.Check.ID] = kept
	}
	return out
}

// code is the authenticator's after next more steps. A code is taken once, so whoever
// signed in with one confirms with the next.
func (b *ownBrowser) code(next int64) string {
	b.d.t.Helper()
	code, err := credential.TOTPCode(b.seed, credential.TOTPStep(time.Now())+next)
	b.d.must("make a code", err)
	return code
}

// startOver is the colleague as a gesture needs them, whatever the last one left:
// their password, an authenticator, an account at the issuer; and an empty browser.
func (b *ownBrowser) startOver(factor, linked bool) {
	b.d.t.Helper()
	ctx, d := b.d.t.Context(), b.d
	digest, err := b.hasher.Hash(ctx, browserPassword)
	d.must("hash the password", err)
	id := uuid.NewString()
	sealed, err := d.node.PersonSealer().SealCredential(d.colleague, id, iamdomain.FieldPassword, digest)
	d.must("seal the password", err)
	held := []iamdomain.Credential{{V: iamdomain.DocumentVersion, ID: id, Method: iamdomain.MethodPassword, Verifier: sealed}}
	b.seed, err = credential.NewTOTPSecret()
	d.must("make a seed", err)
	if factor {
		app := uuid.NewString()
		seed, err := d.node.PersonSealer().SealCredential(d.colleague, app, iamdomain.FieldTOTP, b.seed)
		d.must("seal the seed", err)
		held = append(held, iamdomain.TOTPCredential(app, seed, 0))
	}
	_, err = d.node.IAMWriter().SetCredentials(ctx, iamdomain.CredentialSet{PersonID: d.colleague, OpID: caseOp(),
		Reason: "a case", Apply: func([]iamdomain.Credential) ([]iamdomain.Credential, error) { return held, nil }})
	d.must("give them their credentials", err)
	var blind string
	if linked {
		blinder, err := d.node.PersonBlinder().Blinder(ctx)
		d.must("read the key they are blinded under", err)
		blind, err = blinder.IssuerSubject(b.issuer.URL, b.issuer.Subject(browserClient, "priya"))
		d.must("blind their account at the issuer", err)
	}
	_, err = d.node.IAMWriter().SetIssuerLink(ctx, iamdomain.IssuerLinkEdit{PersonID: d.colleague, Issuer: blind,
		OpID: caseOp(), Reason: "a case"})
	if !errors.Is(err, iamdomain.ErrNotLinked) {
		d.must("link them", err)
	}
	clear(b.cookies)
}

// signIn signs the browser in with the password, or at the issuer.
func (b *ownBrowser) signIn(factor, atIssuer bool) *httptest.ResponseRecorder {
	b.d.t.Helper()
	if atIssuer {
		return b.throughIssuer(auth.PathAuthOIDCStart)
	}
	typed := map[string]string{"login": "priya.shah", "password": browserPassword}
	if factor {
		typed["code"] = b.code(0)
	}
	return b.send(http.MethodPost, auth.PathAuthLogin, typed)
}

// madeNothing reports a change or a sign-in that wasn't made, the issuer's by where its
// callback sends the browser.
func madeNothing(rec *httptest.ResponseRecorder) bool {
	return rec.Code == http.StatusServiceUnavailable || strings.Contains(rec.Header().Get("Location"), "issuer_error=")
}

// WHOEVER CHANGES THEIR OWN ACCOUNT IS STILL SIGNED IN IN THAT BROWSER, whatever the
// change does to the session it was made in: each gesture that replaces it leaves the
// browser with the new one and the old one over, here and where everything is made
// through another node. Linking the issuer replaces nothing, and its session stands. One
// the issuer opened goes on being asked about, and a password's isn't from then on.
//
// Mutations: open a replacement that names no check, or one of its own; close the session a password change ended already; open a replacement on
// another proof than the change left; open none.
func TestWhoeverChangesTheirOwnAccountStaysSignedIn(t *testing.T) {
	t.Parallel()
	for name, out := range map[string]bool{"here": false, "through another node": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newDirectoryOfTwo(t).browserAt(out)
			for _, gesture := range []struct {
				name                       string
				factor, required, atIssuer bool
				stands                     bool
				make                       func() *httptest.ResponseRecorder
			}{
				{name: "a password change", make: func() *httptest.ResponseRecorder {
					return b.send(http.MethodPost, "/auth/password", map[string]string{
						"current_password": browserPassword, "new_password": browserNewPassword})
				}},
				{name: "a password change with a code", factor: true, make: func() *httptest.ResponseRecorder {
					return b.send(http.MethodPost, "/auth/password", map[string]string{"code": b.code(1),
						"current_password": browserPassword, "new_password": browserNewPassword})
				}},
				{name: "a password change in an issuer's session", factor: true, atIssuer: true,
					make: func() *httptest.ResponseRecorder {
						return b.send(http.MethodPost, "/auth/password", map[string]string{"code": b.code(1),
							"current_password": browserPassword, "new_password": browserNewPassword})
					}},
				{name: "a step-up by password", factor: true, make: func() *httptest.ResponseRecorder {
					return b.send(http.MethodPost, auth.PathAuthStepUp, map[string]string{
						"password": browserPassword, "code": b.code(1)})
				}},
				{name: "a step-up in an issuer's session", factor: true, atIssuer: true,
					make: func() *httptest.ResponseRecorder {
						return b.send(http.MethodPost, auth.PathAuthStepUp, map[string]string{"code": b.code(1)})
					}},
				{name: "a first factor", required: true, make: func() *httptest.ResponseRecorder {
					return b.send(http.MethodPost, auth.PathAuthTOTP, map[string]string{
						"secret": b.seed, "code": b.code(0)})
				}},
				{name: "a link to the issuer", factor: true, stands: true, make: func() *httptest.ResponseRecorder {
					return b.throughIssuer(authapi.PathAuthOIDCLink)
				}},
			} {
				t.Run(gesture.name, func(t *testing.T) {
					b.d.t = t
					var before, after, check string
					var earlier map[string]bool
					var made *httptest.ResponseRecorder
					// AGAIN FROM THE START where a real node didn't answer in time.
					for range 10 {
						b.required = gesture.required
						b.startOver(gesture.factor, gesture.atIssuer)
						earlier = b.checks()
						if in := b.signIn(gesture.factor, gesture.atIssuer); madeNothing(in) {
							continue
						}
						if before = b.cookies[session.HostCookieName]; before == "" {
							t.Fatal("the browser is not signed in before the change")
						}
						check = ""
						for id, kept := range b.checks() {
							if _, was := earlier[id]; !was {
								if check = id; !kept {
									t.Error("nothing is kept to ask the issuer with")
								}
							}
						}
						if check != "" != gesture.atIssuer {
							t.Fatalf("the sign-in is one the issuer is asked about: %v, want %v", check != "", gesture.atIssuer)
						}
						earlier = b.checks()
						if made = gesture.make(); !madeNothing(made) {
							break
						}
					}
					if made == nil {
						t.Fatal("no sign-in was answered")
					}
					if want := map[bool]int{true: http.StatusSeeOther, false: http.StatusOK}[gesture.stands]; made.Code != want || madeNothing(made) {
						t.Fatalf("answered %d %s %s, want %d", made.Code, made.Header().Get("Location"), made.Body, want)
					}
					if after = b.cookies[session.HostCookieName]; after == "" {
						t.Fatal("the browser was signed out")
					}
					if rec := b.send(http.MethodGet, "/iam/people", nil); rec.Code != http.StatusOK {
						t.Errorf("the browser is then answered %d %s, want it signed in", rec.Code, rec.Body)
					}
					now := b.checks()
					if check != "" && !now[check] {
						t.Error("the issuer isn't asked about the sign-in any more")
					}
					for id := range now {
						if _, was := earlier[id]; !was {
							t.Error("the change left another sign-in to ask the issuer about")
						}
					}
					if stood := before == after; stood != gesture.stands {
						t.Errorf("the session it was made in stands: %v, want %v", stood, gesture.stands)
					}
					b.cookies[session.HostCookieName] = before
					want := map[bool]int{true: http.StatusOK, false: http.StatusUnauthorized}[gesture.stands]
					if rec := b.send(http.MethodGet, "/iam/people", nil); rec.Code != want {
						t.Errorf("the session it was made in is answered %d %s, want %d", rec.Code, rec.Body, want)
					}
				})
			}
			if link, err := b.d.node.IAM().Person(t.Context(), b.d.colleague); err != nil || !link.IssuerLinked {
				t.Errorf("the last gesture left %+v (%v), want them linked", link, err)
			}
		})
	}
}
