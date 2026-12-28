package engine

import (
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
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/mcp/oauth"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/modulekeep"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/module/pack"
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
	// renewed, and refuses that it renews none any more.
	lasts          int
	fixed, refuses bool
}

func newClubVendor(t *testing.T) *clubVendor {
	t.Helper()
	v := &clubVendor{challenges: map[string]string{}, refresh: map[string]bool{}, lasts: 3600}
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/token", v.token)
	mux.HandleFunc("/oauth/revoke", func(_ http.ResponseWriter, r *http.Request) {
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
	id, secret, ok := r.BasicAuth()
	if !ok {
		id, secret = r.PostFormValue("client_id"), r.PostFormValue("client_secret")
	}
	if id != "crewlet" || secret != "sh-1" {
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

// clubNodes are two nodes of a company that is connected to the club, sharing
// one fleet and one clock.
func clubNodes(t *testing.T, v *clubVendor) (*Engine, *Engine, *consentClock) {
	t.Helper()
	a, b, clock := consentNodes(t, newFakeGoogle(t))
	for _, e := range []*Engine{a, b} {
		e.environ = config.MapSource{"SECRET": "sh-1"}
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
	g, found, err := a.IntegrationGrant(t.Context(), "club")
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
	v.set(func(v *clubVendor) { v.refuses, v.access = true, "another" })
	no, ok := errors.AsType[*call.Error](clubAsks(t, a, "club"))
	if !ok || no.Outcome != module.Refused || !no.SignIn {
		t.Fatalf("a refused renewal is told as %+v", no)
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
}

// NOTHING IS SENT WITH A SIGN-IN THAT WAS MADE AS ANOTHER APP, OR SOMEWHERE ELSE: what the
// company was given there is no other's to see.
func TestAModulesSignInIsHeldBackOnceTheSetupChanged(t *testing.T) {
	t.Parallel()
	v, elsewhere := newClubVendor(t), newClubVendor(t)
	a, b, _ := clubNodes(t, v)
	clubSignIn(t, v, a, b, "club")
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
	if _, found, err := a.IntegrationGrant(t.Context(), "club"); found || err != nil {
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
	for name, first := range map[string]string{"club": "Fill in Client ID and save it, then sign in", "club_shop": "Finish the company's own setup of Acme Club, then sign in"} {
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
