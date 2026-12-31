package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/mcp/oauth"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/modulekeep"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/module/pack"
	"github.com/crewlet/crewlet/internal/secrets"
)

// clubVendor is the made-up club ([moduletest.Clubs]): somebody signs in there,
// as an app that the company registered, and its members are read with that.
type clubVendor struct {
	srv *httptest.Server

	mu         sync.Mutex
	challenges map[string]string // by code
	refresh    map[string]bool   // those that renew
	access     string            // the one token it takes
	serial     int
	renewals   int
	read       int
	revoked    []string
	// lasts is how many seconds a token lives. fixed is that no token of its is
	// renewed, refuses that it renews none any more, and away that it issues none for
	// now. grants are the scopes that it says it gave, where it says so.
	lasts                int
	fixed, refuses, away bool
	grants               string
	// forgot is that it does not know the company's app.
	forgot bool
	// revoking is what happens, once, while it is asked to end a sign-in.
	revoking func()
}

func newClubVendor(t *testing.T) *clubVendor {
	t.Helper()
	v := &clubVendor{challenges: map[string]string{}, refresh: map[string]bool{}, lasts: 3600}
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/token", v.token)
	mux.HandleFunc("/oauth/revoke", func(_ http.ResponseWriter, r *http.Request) {
		v.mu.Lock()
		meanwhile := v.revoking
		v.revoking = nil
		v.mu.Unlock()
		if meanwhile != nil {
			meanwhile()
		}
		v.mu.Lock()
		defer v.mu.Unlock()
		if _, secret, _ := r.BasicAuth(); secret == "sh-1" {
			v.revoked = append(v.revoked, r.PostFormValue("token_type_hint"))
		}
	})
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		v.mu.Lock()
		defer v.mu.Unlock()
		v.read++
		if r.Header.Get("Authorization") != "Bearer "+v.access {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		writeJSONBody(w, map[string]any{"members": []any{map[string]any{"name": "Bob"}}})
	})
	v.srv = httptest.NewServer(mux)
	t.Cleanup(v.srv.Close)
	return v
}

func (v *clubVendor) token(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	defer v.mu.Unlock()
	no := func(code string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"error": %q}`, code)
	}
	if v.away {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	id, secret, ok := r.BasicAuth()
	if !ok {
		id, secret = r.PostFormValue("client_id"), r.PostFormValue("client_secret")
	}
	if v.forgot || id != "crewlet" || secret != "sh-1" {
		no("invalid_client")
		return
	}
	if r.PostFormValue("grant_type") == "refresh_token" {
		v.renewals++
		if v.refuses || !v.refresh[r.PostFormValue("refresh_token")] {
			no("invalid_grant")
			return
		}
	} else if want := v.challenges[r.PostFormValue("code")]; want == "" || oauth.ChallengeOf(r.PostFormValue("code_verifier")) != want {
		no("invalid_grant")
		return
	}
	v.serial++
	v.access = fmt.Sprintf("access-%d", v.serial)
	out := map[string]any{"access_token": v.access, "token_type": "Bearer", "expires_in": v.lasts}
	if v.grants != "" {
		out["scope"] = v.grants
	}
	if !v.fixed && r.PostFormValue("grant_type") != "refresh_token" {
		more := fmt.Sprintf("refresh-%d", v.serial)
		v.refresh[more], out["refresh_token"] = true, more
	}
	writeJSONBody(w, out)
}

// allows is the person allowing what address asks for, which is answered too.
func (v *clubVendor) allows(t *testing.T, address string) (code string, asked url.Values) {
	t.Helper()
	u, err := url.Parse(address)
	if err != nil || !strings.HasPrefix(address, v.srv.URL+"/oauth/authorize?") {
		t.Fatalf("a person is sent to %s (%v)", address, err)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	code = fmt.Sprintf("code-%d", len(v.challenges))
	v.challenges[code] = u.Query().Get("code_challenge")
	return code, u.Query()
}

// now is what the club was asked, read under its lock.
func (v *clubVendor) now() (read, renewals int, revoked []string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.read, v.renewals, slices.Clone(v.revoked)
}

func (v *clubVendor) set(change func(*clubVendor)) {
	v.mu.Lock()
	defer v.mu.Unlock()
	change(v)
}

const clubInstalled = "modules:\n  club: {source: ghcr.io/acme/crewlet-club, version: 1.0.0, digest: \"" + moduletest.Digest + "\"}\n"

// connections is the club and its shop, which has a sign-in of its own as the
// club's app.
func (v *clubVendor) connections(clientID string) string {
	return "integrations:\n  club: {settings: {url: \"" + v.srv.URL + "\", client_id: " + clientID +
		", client_secret: \"${SECRET}\"}}\n  club_shop: {base: club}\n"
}

// pairClock is a fleet's one adjustable clock.
type pairClock struct{ at atomic.Pointer[time.Time] }

func (c *pairClock) now() time.Time { return *c.at.Load() }
func (c *pairClock) advance(d time.Duration) {
	next := c.now().Add(d)
	c.at.Store(&next)
}

// pairedNodes are two nodes of one fleet, sharing its stores, keyring and clock.
func pairedNodes(t *testing.T) (*Engine, *Engine, *pairClock) {
	t.Helper()
	company := companyFor(t, "name: Acme\n")
	fleet, backend := coordmem.NewFleet(), coordmem.New()
	cipher, err := secrets.NewCipher(secrets.Keyring{ActiveID: "k1",
		Keys: map[string][]byte{"k1": []byte("crewlet-test-sealing-key-32bytes")}})
	if err != nil {
		t.Fatal(err)
	}
	boot := &config.Bootstrap{Secrets: config.Secrets{ActiveKeyID: "k1", Keys: []config.SecretKey{
		{ID: "k1", Material: base64.StdEncoding.EncodeToString([]byte("crewlet-test-signing-key-32bytes"))}}}}
	clock := &pairClock{}
	start := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	clock.at.Store(&start)
	node := func(id string) *Engine {
		e := &Engine{backends: &Backends{Fleet: fleet, Coord: backend}, cipher: cipher, boot: boot, keys: fleetKeysOn(t, fleet, boot),
			testNode: id, webhookBase: "https://crewlet.example.com", externalBase: "https://crewlet.example.com",
			environ: config.MapSource{"SECRET": "sh-1"}, clock: clock.now}
		e.epoch.current.Store(company)
		return e
	}
	return node("node-a"), node("node-b"), clock
}

// clubNodes are two nodes of a company that is connected to the club, sharing
// one fleet and one clock.
func clubNodes(t *testing.T, v *clubVendor) (*Engine, *Engine, *pairClock) {
	t.Helper()
	a, b, clock := pairedNodes(t)
	for _, e := range []*Engine{a, b} {
		e.epoch.current.Store(revisedWith(t, e, clubInstalled, v.connections("crewlet"), moduletest.Clubs()))
	}
	return a, b, clock
}

// clubSignIn signs somebody in at name through a, who lands on b, and answers
// what they were asked for.
func clubSignIn(t *testing.T, v *clubVendor, a, b *Engine, name string) url.Values {
	t.Helper()
	started, err := a.StartIntegrationSignIn(t.Context(), integration.Kind(name), signingJane)
	if err != nil {
		t.Fatalf("the sign-in at %s starts with %v", name, err)
	}
	code, asked := v.allows(t, started.AuthorizeURL)
	landed, err := b.CompleteSignIn(t.Context(), SignInLanding{State: asked.Get("state"), Code: code})
	if err != nil || landed.Name != name || !landed.Integration {
		t.Fatalf("the sign-in at %s lands as %+v, %v", name, landed, err)
	}
	return asked
}

// clubAsks has e ask the connection of that name what its first tool does.
func clubAsks(t *testing.T, e *Engine, name string) error {
	t.Helper()
	c, err := e.connection(name)
	if err != nil {
		t.Fatal(err)
	}
	by, err := e.moduleSender(c)
	if err != nil {
		t.Fatal(err)
	}
	_, err = by.caller.Send(t.Context(), &c.Module.Tools[0].Request, call.For{Agent: "ada"})
	return err
}

// overAt is why e holds the sign-in at name back, nil where it doesn't.
func overAt(t *testing.T, e *Engine, name string) *call.Over {
	t.Helper()
	in, err := e.ModuleSignIn(t.Context(), name)
	if err != nil || in == nil {
		t.Fatalf("the sign-in at %s is %+v, %v", name, in, err)
	}
	standing, err := e.IntegrationSignedIn(t.Context(), integration.Kind(name))
	if err != nil || standing != (in.Over == nil) {
		t.Errorf("the form reads a sign-in at %s that is over (%v) as standing: %v, %v", name, in.Over, standing, err)
	}
	return in.Over
}

// WHOEVER SIGNS IN AT A MODULE'S APP DOES IT WHERE ITS FILE SAYS, and every node of
// the company sends with that: started on one and landed on another, renewed once the
// app takes the token no more, and never told anybody that nothing was asked for. A
// token just issued is refused for a reason that no other one changes, so it is sent
// again and the refresh token isn't spent on it.
func TestAModulesSignInIsMadeKeptAndRenewed(t *testing.T) {
	t.Parallel()
	v := newClubVendor(t)
	a, b, clock := clubNodes(t, v)
	if missing, ok := errors.AsType[*module.Missing](clubAsks(t, a, "club")); !ok || missing.Place != "company.token" {
		t.Fatalf("before anybody signed in a request says %v", missing)
	}
	asked := clubSignIn(t, v, a, b, "club")
	for name, want := range map[string]string{"client_id": "crewlet", "scope": "members.read", "access_type": "offline",
		"club": v.srv.URL, "response_type": "code", "code_challenge_method": "S256", "redirect_uri": a.CallbackURL()} {
		if asked.Get(name) != want {
			t.Errorf("%s is %q in the address, want %q", name, asked.Get(name), want)
		}
	}
	g, found, err := a.backends.Fleet.OAuthGrant(t.Context(), coord.IntegrationGrantFamily, "club")
	if err != nil || !found || g.Fixed || g.By != signingJane.Name || !slices.Equal(g.Scopes, []string{"members.read"}) {
		t.Fatalf("the grant reads %+v, %t, %v", g, found, err)
	}
	for _, e := range []*Engine{a, b} {
		if err := clubAsks(t, e, "club"); err != nil {
			t.Fatalf("%s's request says %v", e.testNode, err)
		}
	}
	if over := overAt(t, a, "club"); over != nil {
		t.Errorf("a sign-in that stands is over: %v", over)
	}
	_, before, _ := v.now()
	v.set(func(v *clubVendor) { v.access = "another" })
	if no, ok := errors.AsType[*call.Error](clubAsks(t, a, "club")); !ok || no.Outcome != module.Refused {
		t.Errorf("a token refused as soon as it was issued is told as %+v", no)
	}
	if _, renewals, _ := v.now(); renewals != before {
		t.Errorf("it was renewed %d times as soon as it was issued", renewals-before)
	}
	clock.advance(oauthFreshWindow)
	if err := clubAsks(t, a, "club"); err != nil {
		t.Fatalf("a token that ended early left %v", err)
	}
	if _, renewals, _ := v.now(); renewals != before+1 {
		t.Errorf("it was renewed %d times for one refusal", renewals-before)
	}
}

// A SIGN-IN THAT THE APP RENEWS NO MORE IS OVER ON EVERY NODE, in the app's own word,
// and nothing is sent with it from then on.
func TestAModulesSignInThatIsNotRenewedIsOver(t *testing.T) {
	t.Parallel()
	v := newClubVendor(t)
	a, b, clock := clubNodes(t, v)
	clubSignIn(t, v, a, b, "club")
	if over := overAt(t, a, "club"); over != nil {
		t.Fatalf("a sign-in that stands is over: %v", over)
	}
	v.set(func(v *clubVendor) { v.refuses, v.access = true, "another" })
	no, ok := errors.AsType[*call.Error](clubAsks(t, a, "club"))
	if !ok || no.Outcome != module.Refused || !no.SignIn {
		t.Fatalf("a refused renewal is told as %+v", no)
	}
	// THE NODE THAT WAS TOLD KNOWS IT AT ONCE, whatever it had read just before.
	if over := overAt(t, a, "club"); over == nil {
		t.Error("the node whose renewal was refused still reads the sign-in as standing")
	}
	clock.advance(seenFor)
	read, renewals, _ := v.now()
	for _, e := range []*Engine{a, b} {
		if over := overAt(t, e, "club"); over == nil || over.Changed || !strings.HasPrefix(over.Says, "invalid_grant") {
			t.Errorf("%s reads the sign-in as %+v", e.testNode, over)
		}
		if _, over := errors.AsType[*call.Over](clubAsks(t, e, "club")); !over {
			t.Errorf("%s sent a request with it", e.testNode)
		}
	}
	if again, renewed, _ := v.now(); again != read || renewed != renewals {
		t.Errorf("the club was asked %d times more, and to renew %d times", again-read, renewed-renewals)
	}
}

// WHAT NOTHING RENEWS IS KEPT UNTIL IT ENDS, since an app may have no other kind: every
// node sends with it, no refusal has it renewed, and past its end it is over.
func TestAModulesFixedSignInIsSentUntilItEnds(t *testing.T) {
	t.Parallel()
	v := newClubVendor(t)
	v.fixed, v.lasts = true, 30*24*3600
	a, b, clock := clubNodes(t, v)
	clubSignIn(t, v, a, b, "club")
	for _, e := range []*Engine{a, b} {
		if err := clubAsks(t, e, "club"); err != nil {
			t.Fatalf("%s's request says %v", e.testNode, err)
		}
	}
	in, err := a.ModuleSignIn(t.Context(), "club")
	if err != nil || in.Over != nil || in.Refused != nil || !in.Ends.Equal(clock.now().Add(30*24*time.Hour)) {
		t.Fatalf("the sign-in reads %+v, %v", in, err)
	}
	v.set(func(v *clubVendor) { v.access = "another" })
	read, _, _ := v.now()
	if no, ok := errors.AsType[*call.Error](clubAsks(t, a, "club")); !ok || no.Outcome != module.Refused || !no.SignIn {
		t.Errorf("a refused one is told as %+v", no)
	}
	if again, renewals, _ := v.now(); again != read+1 || renewals != 0 {
		t.Errorf("a refused one was sent %d times and renewed %d times", again-read, renewals)
	}
	clock.advance(30*24*time.Hour + time.Minute)
	if over := overAt(t, b, "club"); over == nil || over.Changed || over.Says != "" {
		t.Errorf("past its end the sign-in is %+v", over)
	}
	// AND WHAT WAS UNDER WAY BY THEN hears the same.
	if _, err = in.Token(t.Context()); !clubIsOver(err, call.Over{}) {
		t.Errorf("past its end a request that had begun gets %v", err)
	}
}

// clubIsOver reports whether err is that a sign-in is over for that reason.
func clubIsOver(err error, why call.Over) bool {
	over, ok := errors.AsType[*call.Over](err)
	return ok && *over == why
}

// A TOKEN THAT THE APP TAKES NO MORE IS NOT SENT AGAIN, though there is no other yet, and
// requests that went out with it have it renewed once between them, however late the last
// of them hears.
func TestARefusedTokenIsRenewedOnce(t *testing.T) {
	t.Parallel()
	v := newClubVendor(t)
	a, b, clock := clubNodes(t, v)
	clubSignIn(t, v, a, b, "club")
	in, err := a.ModuleSignIn(t.Context(), "club")
	if err != nil {
		t.Fatal(err)
	}
	refused, err := in.Token(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	clock.advance(oauthFreshWindow)
	v.set(func(v *clubVendor) { v.away = true })
	in.Refused(t.Context(), refused)
	if token, no := in.Token(t.Context()); no == nil {
		t.Errorf("with the app away a request goes out with %q, and %q was refused", token, refused)
	}
	v.set(func(v *clubVendor) { v.away = false })
	next, err := in.Token(t.Context())
	if err != nil || next == refused {
		t.Fatalf("after %q comes %q, %v", refused, next, err)
	}
	_, before, _ := v.now()
	clock.advance(2 * oauthFreshWindow)
	in.Refused(t.Context(), refused)
	last, err := in.Token(t.Context())
	if _, renewals, _ := v.now(); err != nil || last != next || renewals != before {
		t.Errorf("a late word of the first refusal leaves %q, %v, renewed %d times", last, err, renewals-before)
	}
}

// WHAT THE APP SAYS IT GAVE IS WHAT THERE IS, whatever was asked for: an agent is told what
// its level lacks by that.
func TestAModulesSignInHasWhatTheAppGave(t *testing.T) {
	t.Parallel()
	v := newClubVendor(t)
	v.grants = "members.names openid"
	a, b, _ := clubNodes(t, v)
	clubSignIn(t, v, a, b, "club")
	in, err := a.ModuleSignIn(t.Context(), "club")
	if err != nil || in == nil || !slices.Equal(in.Scopes, []string{"members.names", "openid"}) {
		t.Errorf("the sign-in reads %+v, %v", in, err)
	}
}

// WHO SIGNED IN IS READ ANEW WITH EACH REVISION, and by the node where somebody did,
// however short ago it was read: a request goes out as whoever signed in last.
func TestAModulesSignInIsReadAnew(t *testing.T) {
	t.Parallel()
	v := newClubVendor(t)
	a, b, _ := clubNodes(t, v)
	clubSignIn(t, v, b, b, "club")
	first, err := a.ModuleSignIn(t.Context(), "club")
	if err != nil || first == nil {
		t.Fatalf("the first sign-in is %+v, %v", first, err)
	}
	clubSignIn(t, v, b, b, "club")
	a.epoch.current.Store(revisedWith(t, a, clubInstalled, v.connections("crewlet"), moduletest.Clubs()))
	second, err := a.ModuleSignIn(t.Context(), "club")
	if err != nil || second == nil || second.ID == first.ID {
		t.Errorf("after another sign-in and a revision it is %+v, %v; the first was %s", second, err, first.ID)
	}
	if err = clubAsks(t, a, "club"); err != nil {
		t.Errorf("a request says %v", err)
	}
	was, err := b.ModuleSignIn(t.Context(), "club")
	if err != nil || was == nil {
		t.Fatalf("where it landed the sign-in is %+v, %v", was, err)
	}
	clubSignIn(t, v, a, b, "club")
	is, err := b.ModuleSignIn(t.Context(), "club")
	if err != nil || is == nil || is.ID == was.ID {
		t.Errorf("where another landed it is %+v, %v; the one before was %s", is, err, was.ID)
	}
}

// A CODE THAT ANOTHER SERVER GAVE IS NEVER SENT TO THIS ONE'S. An app may name itself with
// more than the origin its file has.
func TestAModulesSignInComesBackFromWhereItBegan(t *testing.T) {
	t.Parallel()
	v := newClubVendor(t)
	a, b, _ := clubNodes(t, v)
	for issuer, taken := range map[string]bool{"https://elsewhere.example.com": false, v.srv.URL + "/oauth": true} {
		started, err := a.StartIntegrationSignIn(t.Context(), "club", signingJane)
		if err != nil {
			t.Fatal(err)
		}
		code, asked := v.allows(t, started.AuthorizeURL)
		_, err = b.CompleteSignIn(t.Context(), SignInLanding{State: asked.Get("state"), Code: code, Issuer: issuer})
		if _, refused := errors.AsType[*SignInRefusal](err); refused == taken || taken && err != nil {
			t.Errorf("back from %s it says %v", issuer, err)
		}
		_, found, err := a.backends.Fleet.OAuthGrant(t.Context(), coord.IntegrationGrantFamily, "club")
		if err != nil || found != taken {
			t.Errorf("back from %s somebody is signed in: %t, %v", issuer, found, err)
		}
		if _, err = a.SignOutIntegration(t.Context(), "club", signingJane); taken && err != nil {
			t.Fatal(err)
		}
	}
}

// ONLY AN ADDRESS THAT THE COMPANY GAVE MAY BE ON ITS OWN NETWORK, and the app's secret goes
// where the module's file says.
func TestWhereAModulesSignInIsSent(t *testing.T) {
	in := connection.SignIn{Authorize: "https://club.example.com/authorize", Token: "https://id.example.com/token"}
	for name, c := range map[string]struct {
		change func(*connection.SignIn)
		server string
		method string
	}{
		"the vendor's own address": {func(*connection.SignIn) {}, "", "client_secret_basic"},
		"the company's":            {func(in *connection.SignIn) { in.Given = true }, "https://id.example.com", "client_secret_basic"},
		"the secret in the form":   {func(in *connection.SignIn) { in.InForm = true }, "", "client_secret_post"},
	} {
		one := in
		c.change(&one)
		ep := endpointsOf(&one)
		if ep.Server != c.server || !slices.Equal(ep.TokenAuthMethods, []string{c.method}) || ep.Issuer != "https://club.example.com" {
			t.Errorf("%s: it is sent to %+v", name, ep)
		}
	}
}

// NOTHING IS SENT WITH A SIGN-IN THAT WAS MADE AS ANOTHER APP, OR SOMEWHERE ELSE: what the
// company was given there is no other's to see.
func TestAModulesSignInIsHeldBackOnceTheSetupChanged(t *testing.T) {
	t.Parallel()
	v, elsewhere := newClubVendor(t), newClubVendor(t)
	a, b, _ := clubNodes(t, v)
	clubSignIn(t, v, a, b, "club")
	begun, err := a.ModuleSignIn(t.Context(), "club")
	if err != nil {
		t.Fatal(err)
	}
	for name, integrations := range map[string]string{
		"another app":     v.connections("another"),
		"another address": elsewhere.connections("crewlet"),
	} {
		a.epoch.current.Store(revisedWith(t, a, clubInstalled, integrations, moduletest.Clubs()))
		if over := overAt(t, a, "club"); over == nil || !over.Changed {
			t.Errorf("%s: the sign-in is %+v", name, over)
		}
		if why, over := errors.AsType[*call.Over](clubAsks(t, a, "club")); !over || !why.Changed {
			t.Errorf("%s: a request went out with it", name)
		}
		if _, err = begun.Token(t.Context()); !clubIsOver(err, call.Over{Changed: true}) {
			t.Errorf("%s: a request that had begun gets %v", name, err)
		}
	}
	// WITH ITS APP TAKEN OUT there is nothing to sign in as, so nobody is.
	a.epoch.current.Store(revisedWith(t, a, clubInstalled, "integrations:\n  club: {settings: {url: \""+v.srv.URL+
		"\", client_secret: \"${SECRET}\"}}\n  club_shop: {base: club}\n", moduletest.Clubs()))
	if standing, err := a.IntegrationSignedIn(t.Context(), "club"); standing || err != nil {
		t.Errorf("without its app somebody is signed in: %t, %v", standing, err)
	}
	if read, _, _ := v.now(); read != 0 {
		t.Errorf("the club was asked %d times", read)
	}
	if read, _, _ := elsewhere.now(); read != 0 {
		t.Errorf("the other club was asked %d times", read)
	}
}

// A SIGN-OUT ENDS THE ACCESS AT THE APP, unless that may end another sign-in of the
// company's there: then a person reads which, and how to end it themselves.
func TestAModulesSignOutLeavesTheOthersAtTheApp(t *testing.T) {
	t.Parallel()
	v := newClubVendor(t)
	a, b, _ := clubNodes(t, v)
	clubSignIn(t, v, a, b, "club")
	if asked := clubSignIn(t, v, a, b, "club_shop"); asked.Get("scope") != "orders.read,stock.read" || asked.Get("client_id") != "crewlet" {
		t.Errorf("the shop asks for %v", asked)
	}
	out, err := a.SignOutIntegration(t.Context(), "club", signingJane)
	if err != nil || out.Revocation != RevokeShared || !slices.Equal(out.Shared, []string{"Acme Club Shop"}) {
		t.Fatalf("the first sign-out is %+v, %v", out, err)
	}
	const want = `Crewlet deleted its copy and left the access at Acme Club, since ending that also ends Acme Club Shop's sign-in. ` +
		`Remove Crewlet under your apps (https://club.example.com/apps).`
	if got := out.Sentence(); got != want {
		t.Errorf("it says\n%s\nwant\n%s", got, want)
	}
	if in, err := a.ModuleSignIn(t.Context(), "club"); in != nil || err != nil {
		t.Errorf("after it the sign-in is %+v, %v", in, err)
	}
	// THE SHOP HAS NOWHERE TO END ONE, so its own is forgotten here, and the club's is alone.
	if out, err = a.SignOutIntegration(t.Context(), "club_shop", signingJane); err != nil || out.Revocation == RevokedAtVendor {
		t.Fatalf("the shop's sign-out is %+v, %v", out, err)
	}
	clubSignIn(t, v, a, b, "club")
	if out, err = b.SignOutIntegration(t.Context(), "club", signingJane); err != nil || out.Revocation != RevokedAtVendor {
		t.Fatalf("the last sign-out is %+v, %v", out, err)
	}
	if _, _, revoked := v.now(); !slices.Equal(revoked, []string{"refresh_token"}) {
		t.Errorf("the club was asked to end %q", revoked)
	}
}

// A SIGN-OUT ENDS THE SIGN-IN THAT WAS THERE WHEN IT BEGAN, whatever happens while the app is
// asked: one that a person makes meanwhile stands, one that was only renewed goes all the same,
// and one under way does not land.
//
// Mutation: delete by name, and the new one goes; at the version first read, and the renewed stays.
func TestASignOutEndsTheSignInItBeganWith(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		meanwhile func(t *testing.T, v *clubVendor, a, b *Engine, clock *pairClock)
		stands    bool
	}{
		"somebody signs in again": {func(t *testing.T, v *clubVendor, a, b *Engine, _ *pairClock) { clubSignIn(t, v, a, b, "club") }, true},
		"it is renewed": {func(t *testing.T, _ *clubVendor, _, b *Engine, clock *pairClock) {
			clock.advance(2 * time.Hour)
			if err := clubAsks(t, b, "club"); err != nil {
				t.Errorf("the renewal: %v", err)
			}
		}, false},
		"one under way": {func(t *testing.T, _ *clubVendor, a, _ *Engine, _ *pairClock) {
			if _, found, err := a.backends.Fleet.OAuthSignIn(t.Context(), coord.IntegrationGrantFamily, "club"); found || err != nil {
				t.Errorf("the sign-in under way is still there while the app is asked: %t, %v", found, err)
			}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v := newClubVendor(t)
			a, b, clock := clubNodes(t, v)
			clubSignIn(t, v, a, b, "club")
			first, _, err := a.backends.Fleet.OAuthGrant(t.Context(), coord.IntegrationGrantFamily, "club")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.StartIntegrationSignIn(t.Context(), "club", signingJane); err != nil {
				t.Fatal(err)
			}
			v.set(func(v *clubVendor) { v.revoking = func() { tc.meanwhile(t, v, a, b, clock) } })
			if out, err := a.SignOutIntegration(t.Context(), "club", signingJane); err != nil || out.Revocation != RevokedAtVendor {
				t.Fatalf("the sign-out is %+v, %v", out, err)
			}
			estate, err := a.fleetReady()
			if err != nil {
				t.Fatal(err)
			}
			_, sealed, err := estate.Held(t.Context(), grantRow(coord.IntegrationGrantFamily, "club"))
			if err != nil || sealed != tc.stands {
				t.Errorf("a sealed grant is there: %t (%v), want %t", sealed, err, tc.stands)
			}
			record, found, err := a.backends.Fleet.OAuthGrant(t.Context(), coord.IntegrationGrantFamily, "club")
			if err != nil || found != tc.stands || found && record.Grant == first.Grant {
				t.Errorf("the record is there: %t, of the old grant: %t (%v)", found, record.Grant == first.Grant, err)
			}
			if signedIn, err := a.IntegrationSignedIn(t.Context(), "club"); err != nil || signedIn != tc.stands {
				t.Errorf("somebody is signed in: %t (%v), want %t", signedIn, err, tc.stands)
			}
		})
	}
}

// ONE THAT A RENEWAL MOVED ON BETWEEN THE READ AND THE DELETE IS READ AGAIN, so none is left; one
// that another sign-in replaced there is not touched.
//
// Mutation: try once, and what was renewed just then stays.
func TestAnEndedSignInIsDeletedHoweverOftenItMoves(t *testing.T) {
	t.Parallel()
	old, next := uuid.New(), uuid.New()
	for name, tc := range map[string]struct {
		later uuid.UUID // whose it is once it moved
		gone  bool
	}{"renewed": {old, true}, "replaced": {next, false}} {
		grant, version, gone := old, uint64(1), false
		err := deleteEnded(old, func() (uuid.UUID, uint64, bool, error) {
			return grant, version, !gone, nil
		}, func(at uint64) (bool, error) {
			if version == 1 {
				grant, version = tc.later, 2
			}
			gone = gone || at == version
			return at == version, nil
		})
		if err != nil || gone != tc.gone {
			t.Errorf("%s: gone %t (%v), want %t", name, gone, err, tc.gone)
		}
	}
}

// grantFleet is the fleet store unlistedGrants wraps: embedded as itself, the
// field would hide the store's own Fleet.
type grantFleet interface{ coord.Fleet }

// SIGNING IN AGAIN ENDS NOTHING AT THE APP AND KEEPS NO OLD TOKEN: ending the one before
// may end the new one too, so the new refresh token takes its place and it is held nowhere.
//
// Mutation: let a module's sign-in end the one that it replaces, and the club is asked to.
func TestSigningInAtAModuleAgainEndsNothingAtTheApp(t *testing.T) {
	t.Parallel()
	v := newClubVendor(t)
	a, b, _ := clubNodes(t, v)
	held := func() string {
		t.Helper()
		row, found, err := fleetsecrets.New(a.backends.Fleet, a.cipher).Estate().Held(t.Context(), "integration/club/refresh")
		var g sealedGrant
		if err != nil || !found || json.Unmarshal([]byte(row.Value), &g) != nil || g.Refresh == "" {
			t.Fatalf("what is sealed reads %+v, %t, %v", g, found, err)
		}
		return g.Refresh
	}
	clubSignIn(t, v, a, b, "club")
	first := held()
	clubSignIn(t, v, b, a, "club")
	if _, _, revoked := v.now(); held() == first || len(revoked) != 0 {
		t.Errorf("after another sign-in %q is held (it was %q), and the club was asked to end %q", held(), first, revoked)
	}
}

// unsealed is a fleet that keeps no secret.
type unsealed struct{ grantFleet }

func (unsealed) CreateSecret(context.Context, coord.SecretRecord) (bool, error) {
	return false, errors.New("the store did not answer")
}

func (unsealed) UpdateSecret(context.Context, coord.SecretRecord, uint64) (bool, error) {
	return false, errors.New("the store did not answer")
}

// A SIGN-IN THAT COULD NOT BE KEPT IS ENDED AT THE APP ONLY WHERE THAT ENDS NO OTHER: beside
// one that stands, its own from before or another's, it is left there and a person reads how
// to end it, as they do where nobody can say what else would end.
//
// Mutation: have keepFresh answer "" always, and the shared cases are ended at the club.
func TestAModulesSignInThatIsNotKeptEndsNoOther(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		stands string
		unread bool
		ended  int
		says   string
	}{
		"alone":           {ended: 1},
		"over its own":    {stands: "club", says: "since that would also end Acme Club's sign-in"},
		"beside the shop": {stands: "club_shop", says: "since that would also end Acme Club Shop's sign-in"},
		"others unread":   {unread: true, says: "since the other sign-ins could not be read"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v := newClubVendor(t)
			a, b, _ := clubNodes(t, v)
			if tc.stands != "" {
				clubSignIn(t, v, a, b, tc.stands)
			}
			started, err := a.StartIntegrationSignIn(t.Context(), "club", signingJane)
			if err != nil {
				t.Fatal(err)
			}
			code, asked := v.allows(t, started.AuthorizeURL)
			b.backends.Fleet = unsealed{b.backends.Fleet}
			if tc.unread {
				b.backends.Fleet = unlistedGrants{b.backends.Fleet}
			}
			_, err = b.CompleteSignIn(t.Context(), SignInLanding{State: asked.Get("state"), Code: code})
			no, refused := errors.AsType[*SignInRefusal](err)
			if !refused || !strings.Contains(no.Reason, tc.says) ||
				strings.Contains(no.Reason, "https://club.example.com/apps") != (tc.says != "") {
				t.Errorf("it says %v, want how to end it %t", err, tc.says != "")
			}
			if _, _, revoked := v.now(); len(revoked) != tc.ended {
				t.Errorf("the club was asked to end %q, want %d", revoked, tc.ended)
			}
			if s, err := a.IntegrationSignIn(t.Context(), started.SignIn.ID); err != nil || s.Status != coord.OAuthSignInFailed {
				t.Errorf("the sign-in reads %s, %v", s.Status, err)
			}
			if tc.stands != "" && overAt(t, a, tc.stands) != nil {
				t.Errorf("the sign-in at %s stands no more", tc.stands)
			}
		})
	}
}

// A SIGN-IN THAT FAILED SAYS WHO SAID NO AND WHAT TO DO, in the app's name and its own word.
// Where the app does not know the company's own, signing in again settles nothing: what proves
// it is wrong, which for a product is on its base's page.
//
// Mutation: answer every refusal with "sign in again", or name the product's page.
func TestAFailedSignInSaysWhatToCorrect(t *testing.T) {
	t.Parallel()
	const again = "Sign in again from its page under Company › Integrations"
	for name, tc := range map[string]struct {
		at             string
		forgot         bool
		said           string // on the way back
		reason, remedy string
		settings       string
	}{
		"the app is not known": {at: "club", forgot: true, settings: "club",
			reason: "Acme Club does not take the client secret. It said: invalid_client",
			remedy: "Give the right one on Acme Club's page, then sign in again"},
		"nor at a product": {at: "club_shop", forgot: true, settings: "club",
			reason: "Acme Club Shop does not take the client secret. It said: invalid_client",
			remedy: "Give the right one on Acme Club's page, then sign in again"},
		"the person said no": {at: "club", said: "access_denied",
			reason: "Acme Club reports that the sign-in was turned down. It said: access_denied: Not today",
			remedy: again + " if that was not meant"},
		"the app did": {at: "club", said: "server_error",
			reason: "Acme Club refused the sign-in. It said: server_error: Not today", remedy: again},
		"the code was no good": {at: "club",
			reason: "Acme Club did not finish the sign-in. It said: invalid_grant", remedy: again},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v := newClubVendor(t)
			a, b, _ := clubNodes(t, v)
			started, err := a.StartIntegrationSignIn(t.Context(), integration.Kind(tc.at), signingJane)
			if err != nil {
				t.Fatal(err)
			}
			code, asked := v.allows(t, started.AuthorizeURL)
			landing := SignInLanding{State: asked.Get("state"), Code: code}
			switch {
			case tc.forgot:
				v.set(func(v *clubVendor) { v.forgot = true })
			case tc.said != "":
				landing.Code, landing.Error, landing.Description = "", tc.said, "Not today."
			default:
				landing.Code = "another"
			}
			_, err = b.CompleteSignIn(t.Context(), landing)
			no, ok := errors.AsType[*SignInRefusal](err)
			if !ok || no.Reason != tc.reason || no.Remedy != tc.remedy || no.At != tc.settings {
				t.Errorf("it says %+v, want %q, %q at %q", err, tc.reason, tc.remedy, tc.settings)
			}
		})
	}
}

// unlistedGrants is a fleet that can't say which sign-ins there are.
type unlistedGrants struct{ grantFleet }

func (unlistedGrants) ListOAuthGrants(context.Context, coord.GrantFamily) ([]coord.OAuthGrant, error) {
	return nil, errors.New("the store did not answer")
}

// ONLY A SIGN-IN THAT STANDS IS SPARED: one that the app renews no more keeps nobody from
// ending another. Where nobody can say what else would end, nothing is ended.
func TestAModulesSignOutCountsTheSignInsThatStand(t *testing.T) {
	t.Parallel()
	v := newClubVendor(t)
	a, b, _ := clubNodes(t, v)
	clubSignIn(t, v, a, b, "club")
	clubSignIn(t, v, a, b, "club_shop")
	v.set(func(v *clubVendor) { v.refuses = true })
	if _, over := errors.AsType[*call.Over](clubAsks(t, a, "club_shop")); !over {
		t.Fatal("the shop's sign-in stands")
	}
	v.set(func(v *clubVendor) { v.refuses = false })
	b.backends.Fleet = unlistedGrants{b.backends.Fleet}
	out, err := b.SignOutIntegration(t.Context(), "club", signingJane)
	if _, _, revoked := v.now(); err != nil || out.Revocation != RevokeFailed || len(revoked) != 0 {
		t.Errorf("with the others unread the sign-out is %+v, %v, and the club was asked to end %q", out, err, revoked)
	}
	clubSignIn(t, v, a, a, "club")
	out, err = a.SignOutIntegration(t.Context(), "club", signingJane)
	if _, _, revoked := v.now(); err != nil || out.Revocation != RevokedAtVendor || len(revoked) != 1 {
		t.Errorf("beside one that is over the sign-out is %+v, %v, and the club was asked to end %q", out, err, revoked)
	}
}

// A DISCONNECT ENDS THE SIGN-IN AS THE APP IT WAS MADE AS, which only the document from
// before it names, and whose modules nobody has read yet. What nothing renews is ended by
// the token itself.
func TestADisconnectEndsAModulesSignIn(t *testing.T) {
	t.Parallel()
	v := newClubVendor(t)
	v.fixed = true
	a, b, _ := clubNodes(t, v)
	clubSignIn(t, v, a, b, "club")

	archive, err := pack.Write(pack.Files{Definition: []byte(moduletest.Club), Logo: []byte("<svg/>"), Readme: []byte("# Club\n"), Licence: []byte("MIT\n")})
	if err != nil {
		t.Fatal(err)
	}
	a.modules = &modulekeep.Packages{Dir: filepath.Join(t.TempDir(), "modules"), Log: slog.New(slog.DiscardHandler)}
	digest, _, _, err := a.modules.Add(archive)
	if err != nil {
		t.Fatal(err)
	}
	before, err := config.ParseCompanyDocument([]byte("name: Acme\n" + strings.Replace(clubInstalled, moduletest.Digest, digest, 1) +
		strings.Replace(v.connections("crewlet"), "  club_shop: {base: club}\n", "", 1)))
	if err != nil {
		t.Fatal(err)
	}
	a.epoch.current.Store(companyFor(t, "name: Acme\n"))
	revocation, said, held, err := a.GiveUpIntegrationGrant(t.Context(), before, "club")
	if err != nil || !held || revocation != string(RevokedAtVendor) || said != "Crewlet deleted its copy and Acme Club revoked the access." {
		t.Errorf("the disconnect says %q, %q, %t, %v", revocation, said, held, err)
	}
	if _, _, revoked := v.now(); !slices.Equal(revoked, []string{"access_token"}) {
		t.Errorf("the club was asked to end %q", revoked)
	}
	if _, found, err := a.backends.Fleet.OAuthGrant(t.Context(), coord.IntegrationGrantFamily, "club"); found || err != nil {
		t.Errorf("the grant is still there: %t, %v", found, err)
	}
	if _, _, held, err := a.GiveUpIntegrationGrant(t.Context(), before, "github"); held || err != nil {
		t.Errorf("an app nobody signs in to had a grant: %t, %v", held, err)
	}
}

// A SIGN-IN THAT COULD NOT BE FINISHED IS NOT BEGUN, and says what to do first.
func TestAModulesSignInWaitsForItsSetup(t *testing.T) {
	t.Parallel()
	v := newClubVendor(t)
	a, _, _ := clubNodes(t, v)
	a.epoch.current.Store(revisedWith(t, a, clubInstalled, "integrations:\n  club: {settings: {url: \""+v.srv.URL+"\", client_secret: \"${SECRET}\"}}\n"+
		"  club_shop: {base: club}\n  club_bar: {base: club}\n", moduletest.Clubs()))
	for name, first := range map[string]string{"club": "Fill in Client ID and save it, then sign in", "club_shop": "Give the Client ID on Acme Club's page, then sign in"} {
		_, err := a.StartIntegrationSignIn(t.Context(), integration.Kind(name), signingJane)
		if no, ok := errors.AsType[*SignInRefusal](err); !ok || no.Status != http.StatusConflict || no.Remedy != first {
			t.Errorf("%s: it says %v, want %q", name, err, first)
		}
		if standing, err := a.IntegrationSignedIn(t.Context(), integration.Kind(name)); standing || err != nil {
			t.Errorf("%s: somebody is signed in: %t, %v", name, standing, err)
		}
	}
	for _, name := range []integration.Kind{"club_bar", "club_nobody_connected", "github"} {
		if _, err := a.StartIntegrationSignIn(t.Context(), name, signingJane); !errors.Is(err, ErrNoIntegrationSignIn) {
			t.Errorf("%s: it says %v", name, err)
		}
		if in, err := a.ModuleSignIn(t.Context(), string(name)); in != nil || err != nil {
			t.Errorf("%s: its sign-in is %+v, %v", name, in, err)
		}
	}
	a.epoch.current.Store(revisedWith(t, a, clubInstalled, v.connections("crewlet"), moduletest.Clubs()))
	a.webhookBase, a.externalBase = "", ""
	if _, err := a.StartIntegrationSignIn(t.Context(), "club", signingJane); !errors.Is(err, ErrNoCallbackAddress) {
		t.Errorf("without a public address it says %v", err)
	}
}
