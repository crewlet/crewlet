package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/trips"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/browser/chromiumtest"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/secrets"
)

// robotShop is an app that makes a robot from each form it is sent, and tells the page that
// opened it how many it was sent so far.
type robotShop struct {
	*front
	mu   sync.Mutex
	made []string

	// signIn is where it sends somebody to first, empty once they are signed in.
	signIn string
}

func newRobotShop() *robotShop {
	s := &robotShop{}
	s.front = newFront(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost { // its icon, which a browser asks for by itself
			http.NotFound(w, r)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.signIn != "" {
			http.Redirect(w, r, s.signIn, http.StatusSeeOther)
			return
		}
		s.made = append(s.made, r.PostFormValue("manifest"))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><script>onmessage = () => history.back(); opener.postMessage("%d made", "*")</script>`,
			len(s.made))
	}))
	return s
}

func (s *robotShop) asksToSignIn(at string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.signIn = at
}

// leavesFor is the page that somebody signed in leaves from with form for address, and where it is.
func leavesFor(t *testing.T, address string, form map[string]string) (http.Handler, string) {
	t.Helper()
	cipher, err := secrets.NewCipher(secrets.Keyring{ActiveID: "k1", Keys: map[string][]byte{"k1": make([]byte, 32)}})
	if err != nil {
		t.Fatal(err)
	}
	pages, err := trips.New(trips.Options{
		Leg: func(context.Context, trips.Trip) (trips.Leg, error) {
			return trips.Leg{App: "Acme Robots", Button: "Create the robot",
				SetOut: func(context.Context, string) (trips.Way, error) { return trips.Way{URL: address, Form: form}, nil }}, nil
		},
		Cipher: cipher, Claims: coordmemory.NewFleet(), FleetTime: fleettime.New(time.Now, nil),
		Guard:  func(*http.Request, authz.Policy) authz.Decision { return authz.Decision{Allowed: true} },
		Stands: func(context.Context, string) (bool, error) { return true, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	who := iam.Principal{ID: uuid.New(), Login: "ada", Kind: iam.KindPerson, Via: iam.SessionName(uuid.NewString())}
	from, err := pages.Start(t.Context(), trips.Trip{Connection: "robots", Agent: "dev", Name: "create"}, who)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+auth.TripStart("{connection}"), func(w http.ResponseWriter, r *http.Request) {
		pages.Go(w, r.WithContext(iam.WithPrincipal(r.Context(), who)))
	})
	return mux, from
}

// A FORM GOES TO THE APP BY ITSELF ONCE, and arrives as it was written. Somebody who reloads the
// page, or comes back to it, may have made their robot already, so from then on it waits for the
// button. An app that sends them to sign in at another host first is one address too many for the
// page's policy: the browser stays, and the page says what to do.
//
// Mutation: send it however the page is opened; let the policy name every address.
func TestAFormIsSentToTheAppOnceByItself(t *testing.T) {
	chromiumtest.Each(t, func(t *testing.T, chrome string) {
		const manifest = `{"name": "Dev's \"robot\" <1> & co </script>", "url": "https://crewlet.example.com/?a=1&b=é"}`
		const form = "POST /new?state=s"
		shop, door := newRobotShop(), newFront(http.NotFoundHandler())
		app, signIn := httptest.NewServer(shop), httptest.NewServer(door)
		t.Cleanup(app.Close)
		t.Cleanup(signIn.Close)
		pages, from := leavesFor(t, app.URL+"/new?state=s", map[string]string{"manifest": manifest})
		d := drive(t, chrome, pages)
		opens := `page = window.open("` + from + `")`
		d.does(`onmessage = (e) => { told = e.data; }; told = ""; ` + opens)
		d.wants("told", "1 made")

		const here = `page.performance.getEntriesByType("navigation")[0].type + ", " + page.document.readyState + ", " + text("h1")`
		press := func(as string) {
			t.Helper()
			d.does(`$("input").value = "` + as + `"; $("button").click()`)
		}
		shop.asksToSignIn(strings.Replace(signIn.URL, "127.0.0.1", "localhost", 1) + "/login")
		d.does(opens)
		shop.hears(d, form, 2)
		d.wants(here, "navigate, complete, On to Acme Robots")
		d.does(`page.location.reload()`)
		d.wants(here, "reload, complete, On to Acme Robots")
		d.does(`page.document.addEventListener("securitypolicyviolation", (e) => { told = e.effectiveDirective; })`)
		press("signed out")
		d.wants("told", "form-action")
		d.wants(`text("p")`, "Acme Robots opens by itself. If nothing happens, sign in there in another tab, then press the button.")

		shop.asksToSignIn("")
		press("after a reload")
		d.wants("told", "2 made")
		d.does(`page.postMessage("back", "*")`)
		d.wants(here, "back_forward, complete, On to Acme Robots")
		press("after Back")
		d.wants("told", "3 made")

		shop.mu.Lock()
		defer shop.mu.Unlock()
		if want := []string{manifest, "after a reload", "after Back"}; !slices.Equal(shop.made, want) {
			t.Errorf("robots were made of %q, want %q", shop.made, want)
		}
		asked := slices.DeleteFunc(shop.requests(), func(r string) bool { return r == "GET /favicon.ico" })
		if len(asked) != 5 || slices.ContainsFunc(asked, func(r string) bool { return r != form }) {
			t.Errorf("the app was asked %q, want five forms at its one address", asked)
		}
		if asked := door.requests(); len(asked) != 0 {
			t.Errorf("another host was asked %q", asked)
		}
	})
}
