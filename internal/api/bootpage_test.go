package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/pagepolicy"
	"github.com/crewlet/crewlet/internal/browser/chromiumtest"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/iam"
)

// asBrowser is what a browser says it takes as it opens an address.
const asBrowser = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"

// opened is h's answer to whoever holds bearer and opens path in a browser.
func opened(h http.Handler, path, bearer string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Header.Set("Accept", asBrowser)
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

// policyOf is each directive of the policy rec was served under.
func policyOf(rec *httptest.ResponseRecorder) map[string]string {
	directives := map[string]string{}
	for d := range strings.SplitSeq(rec.Header().Get("Content-Security-Policy"), "; ") {
		name, value, _ := strings.Cut(d, " ")
		directives[name] = value
	}
	return directives
}

// A PERSON WHO OPENS A NODE THAT SERVES NOTHING GETS A PAGE that says what it is at and asks
// again by itself, and a program the refusal it can read. Where nobody can do anything about it
// the page only loads itself again, under a policy that allows its own style and that script and
// lets it ask nobody, and says no more than /health does, whoever asks.
//
// Mutation: answer a person with the JSON, or a program with the page; ask again into the
// moment the next engine takes the listener over; print the error, or run the token's script, there.
func TestAPersonWhoOpensANodeThatServesNothingGetsAPage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		refuses := threeListeners()
		refuses.API.Auth.Admin = iam.AdminRefuse
		starting, stopping, ending, failed, adminless := bootFor(t, threeListeners()), bootFor(t, threeListeners()),
			standInFor(t, threeListeners()), standInFor(t, threeListeners()), standInFor(t, refuses)
		stopped := stoppedNode(t, threeListeners(), &fakeDownNode{})
		stopping.Stopping()
		ending.Stopping()
		landing := "/webhooks/mcp-oauth?code=c"
		page := func(listener http.Handler, path, says, asks, retry string) {
			t.Helper()
			rec := opened(listener, path, "secret")
			got, header := rec.Body.String(), rec.Header()
			if rec.Code != http.StatusServiceUnavailable || !strings.Contains(got, says) ||
				!strings.Contains(got, `<html lang="en" data-refresh="`+asks+`">`) ||
				!strings.Contains(got, `<noscript><meta http-equiv="refresh" content="`+asks+`"></noscript>`) ||
				!strings.Contains(got, "core-1") || !strings.HasPrefix(header.Get("Content-Type"), "text/html") ||
				header.Get("Retry-After") != retry || header.Get("Cache-Control") != "no-store" {
				t.Errorf("GET %s = %d (%v)\n%s\nwant a 503 page saying %q that asks again in %s s and a Retry-After of %s",
					path, rec.Code, header, got, says, asks, retry)
			}
			styles, scripts := pagepolicy.InlineBlocks(rec.Body.Bytes())
			if len(styles) != 1 || len(scripts) != 1 || strings.Contains(got, "store.path") || strings.Contains(got, "<form") {
				t.Fatalf("the page holds %d styles and %d scripts, want one of each and nothing of the error or to do:\n%s",
					len(styles), len(scripts), got)
			}
			policy := policyOf(rec)
			if policy["default-src"] != "'none'" || policy["script-src"] != pagepolicy.Hash(scripts[0]) || policy["connect-src"] != "" ||
				policy["style-src"] != pagepolicy.Hash(styles[0]) {
				t.Errorf("the page is served under %v, want its own style and script and nothing else", policy)
			}
		}
		page(starting.Handler(), "/", "Crewlet is starting", "10", "10")
		page(starting.Public(), landing, "Crewlet is starting", "10", "10")
		page(stopping.Handler(), "/", "Crewlet is stopping on this server", "30", "30")
		page(stopping.Public(), landing, "Crewlet is stopping on this server", "30", "30")
		page(ending.Handler(), "/", "Crewlet is stopping on this server", "30", "30")
		page(failed.Public(), landing, "failed 3 times. The next try is in 5 minutes", "10", "300")
		page(adminless.Handler(), "/", "failed 3 times. The next try is in 5 minutes", "10", "300")
		page(stopped.Public(), landing, "It stays so until an administrator starts it.", "10", "60")
		time.Sleep(4*time.Minute + 55*time.Second)
		page(failed.Public(), landing, "The next try is in 5 seconds", "15", "5")

		for _, tc := range []struct{ method, path, accept string }{{http.MethodGet, "/agents", "application/json"},
			{http.MethodGet, "/agents", "*/*"}, {http.MethodPost, "/agents", asBrowser}, {http.MethodGet, "/health", asBrowser}} {
			r := httptest.NewRequest(tc.method, tc.path, nil)
			r.Header.Set("Accept", tc.accept)
			rec := httptest.NewRecorder()
			failed.Handler().ServeHTTP(rec, r)
			if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
				t.Errorf("a program's %s %s got %q: %s", tc.method, tc.path, got, rec.Body)
			}
		}
	})
}

// orderIn is the order a page's button gives.
var orderIn = regexp.MustCompile(`<form data-order="([^"]*)">`)

// shownIn is what of page a person sees.
func shownIn(page string) string {
	_, body, _ := strings.Cut(page, "<body>")
	body, _, _ = strings.Cut(body, "<script>")
	return html.UnescapeString(body)
}

// pageForAdmins holds the page of a node whose engine is down, as stands makes it, to taking a token of
// the node's own: it shows each part to whoever shows says may see it, and gives an admin alone an
// order, which the node takes at the address it names. It runs its one script, which may ask this node
// and nobody else, and without scripts it asks again as every other such page does.
func pageForAdmins(t *testing.T, stands func(*testing.T, config.Bootstrap, *fakeDownNode) *api.Boot,
	shows func(admin bool) map[string]bool) {
	t.Helper()
	b, node := threeListeners(), &fakeDownNode{}
	b.API.Auth.Tokens = append(b.API.Auth.Tokens,
		config.APIToken{ID: "reader", Token: "reads-alone", Grants: []iam.Grant{iam.GrantWorklet}})
	boot := stands(t, b, node)
	// The admin last: the order that the page gives them has the node start.
	for _, bearer := range []string{"", "nobody's", "reads-alone", "secret"} {
		admin := bearer == "secret"
		rec := opened(boot.Handler(), "/a%20page/below", bearer)
		page := rec.Body.String()
		if !strings.Contains(page, `<html lang="en" data-at="/a%20page/below">`) ||
			!strings.Contains(page, `<noscript><meta http-equiv="refresh" content="10"></noscript>`) {
			t.Errorf("the page for bearer %q doesn't say where it was asked for, or never asks again without a script:\n%s",
				bearer, page)
		}
		shown := shownIn(page)
		for part, want := range shows(admin) {
			if strings.Contains(shown, part) != want {
				t.Errorf("the page for bearer %q holds %q: %t, want %t:\n%s", bearer, part, !want, want, shown)
			}
		}
		styles, scripts := pagepolicy.InlineBlocks(rec.Body.Bytes())
		if len(styles) != 1 || len(scripts) != 1 {
			t.Fatalf("the page holds %d styles and %d scripts, want one of each:\n%s", len(styles), len(scripts), page)
		}
		policy := policyOf(rec)
		for name, want := range map[string]string{"default-src": "'none'", "style-src": pagepolicy.Hash(styles[0]),
			"script-src": pagepolicy.Hash(scripts[0]), "connect-src": "'self'", "form-action": "'none'", "frame-ancestors": "'none'"} {
			if policy[name] != want {
				t.Errorf("the page is served under %s %q, want %q", name, policy[name], want)
			}
		}
		order := orderIn.FindStringSubmatch(page)
		if (order != nil) != admin {
			t.Errorf("the page for bearer %q gives the order %q, want one: %t", bearer, order, admin)
		}
		if order == nil {
			continue
		}
		if rec := sendTo(t, boot.Handler(), http.MethodPost, "/"+html.UnescapeString(order[1])); rec.Code !=
			http.StatusAccepted || len(node.orders) != 1 || node.orders[0].Op != engine.NodeStart {
			t.Errorf("the page's order %q = %d %s, and the node was told %+v, want one start", order[1], rec.Code, rec.Body,
				node.orders)
		}
	}
}

// THE PAGE OF A NODE WHOSE ENGINE CAN'T RUN TAKES A TOKEN OF THE NODE'S OWN, where the node takes
// an order, and tells its holder alone why, with a button that starts the next one: the address it
// asks is one the node takes that order at.
//
// Mutation: tell whoever asks, or any token the node knows; have the script unhashed, or let it
// ask anybody; name another node or route in the order.
func TestAFailedNodesPageIsForItsOwnAdmins(t *testing.T) {
	t.Parallel()
	pageForAdmins(t, standInTold, func(admin bool) map[string]bool {
		return map[string]bool{"Its engine has failed 3 times.": true, engineError: admin,
			"Why v9.9.9 failed": admin, "Start now": admin, "Crewlet is starting": admin,
			`<form id="token">`: !admin, "Show why": !admin, "The server's log says why.": !admin}
	})
}

// SO DOES THE PAGE OF ONE THAT SOMEBODY STOPPED: it tells an admin alone who did, and when, and has the
// node started again there, where a company's only node can be. There is nothing it failed at to show.
//
// Mutation: name who stopped it to whoever asks; give the button to anybody; head an empty reason.
func TestAStoppedNodesPageIsForItsOwnAdmins(t *testing.T) {
	t.Parallel()
	pageForAdmins(t, stoppedNode, func(admin bool) map[string]bool {
		return map[string]bool{"Crewlet is stopped on this server": true, stopper + " stopped it 3 hours ago.": admin,
			stopper: admin, "Start now": admin, "Crewlet is starting": admin, "It stays so until somebody starts it.": admin,
			"It stays so until an administrator starts it.": !admin, `<form id="token">`: !admin,
			"It lets you start this server again.": !admin, "failed": false, "<pre>": false, "<h2": false}
	})
}

// front is what a browser reaches at an address: whatever answers there now, and each request
// made of it, as its method, its address and the credential it carried.
type front struct {
	mu     sync.Mutex
	serves http.Handler
	asked  []string
	// heard is each of them as it comes, for a case that waits for one.
	heard chan string
}

func newFront(h http.Handler) *front { return &front{serves: h, heard: make(chan string, 1024)} }

func (f *front) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	request := strings.TrimSpace(r.Method + " " + r.URL.RequestURI() + " " + r.Header.Get("Authorization"))
	f.mu.Lock()
	f.asked = append(f.asked, request)
	serves := f.serves
	f.mu.Unlock()
	f.heard <- request
	serves.ServeHTTP(w, r)
}

// serve has h answer from here on.
func (f *front) serve(h http.Handler) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.serves = h
	for len(f.heard) > 0 {
		<-f.heard
	}
}

// requests is each request made so far.
func (f *front) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

// hears waits until n more requests like this one have come.
func (f *front) hears(d *driver, request string, n int) {
	d.t.Helper()
	for n > 0 {
		select {
		case got := <-f.heard:
			if got == request {
				n--
			}
		case <-d.ctx.Done():
			d.t.Fatalf("no %q came: %q", request, f.requests())
		}
	}
}

// driver is a page of a case's own in a Chromium, which opens another page of the same address
// and does there what a person would. NOT THROUGH DEVTOOLS, which package artifactrender alone
// speaks (internal/devtoolsgate).
type driver struct {
	t    *testing.T
	ctx  context.Context
	asks chan driverAsks
	says chan string
}

// driverAsks is one thing the driver does: evaluate Does, over and over until it is Wants where
// that is set.
type driverAsks struct{ Does, Wants string }

const driverPage = `<!doctype html><title>driver</title><script>
var page;
const $ = (selector) => page.document.querySelector(selector);
const text = (selector) => $(selector)?.textContent.trim() ?? "none";
(async () => {
  for (;;) {
    const asks = await (await fetch("/driver/next")).json();
    let said;
    for (let left = asks.Wants ? 100 : 1; left > 0 && (said === undefined || said !== asks.Wants); left--) {
      if (said !== undefined) await new Promise((r) => setTimeout(r, 20));
      try { said = String((0, eval)(asks.Does)); } catch (err) { said = "error: " + err; }
    }
    await fetch("/driver/said", { method: "POST", body: said });
  }
})();
</script>`

// drive starts chrome beside at, on one address.
func drive(t *testing.T, chrome string, at http.Handler) *driver {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	t.Cleanup(cancel)
	d := &driver{t: t, ctx: ctx, asks: make(chan driverAsks), says: make(chan string)}
	mux := http.NewServeMux()
	mux.Handle("/", at)
	mux.HandleFunc("GET /driver", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, driverPage)
	})
	mux.HandleFunc("GET /driver/next", func(w http.ResponseWriter, r *http.Request) {
		select {
		case asks := <-d.asks:
			_ = json.NewEncoder(w).Encode(asks)
		case <-r.Context().Done():
		}
	})
	mux.HandleFunc("POST /driver/said", func(_ http.ResponseWriter, r *http.Request) {
		if said, err := io.ReadAll(r.Body); err == nil {
			select {
			case d.says <- string(said):
			case <-r.Context().Done():
			}
		}
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	// A page may open another without a press, and no window's clock is slowed for being hidden.
	chromiumtest.LaunchPort(t, chrome, "--disable-popup-blocking", "--disable-background-timer-throttling",
		"--disable-backgrounding-occluded-windows", "--disable-renderer-backgrounding", server.URL+"/driver")
	return d
}

// ask has the driver do one thing, and says what came of it.
func (d *driver) ask(asks driverAsks) (string, error) {
	select {
	case d.asks <- asks:
	case <-d.ctx.Done():
		return "", fmt.Errorf("the driver never came for %q", asks.Does)
	}
	select {
	case said := <-d.says:
		return said, nil
	case <-d.ctx.Done():
		return "", fmt.Errorf("the driver never said what came of %q", asks.Does)
	}
}

// does has the page it opened do something.
func (d *driver) does(js string) {
	d.t.Helper()
	if said, err := d.ask(driverAsks{Does: js}); err != nil || strings.HasPrefix(said, "error: ") {
		d.t.Fatalf("%s: %s, %v", js, said, err)
	}
}

// wants waits until js is want there.
func (d *driver) wants(js, want string) {
	d.t.Helper()
	last := "" // what it was before the time ran out
	for {
		said, err := d.ask(driverAsks{Does: js, Wants: want})
		switch {
		case err != nil:
			d.t.Fatalf("%s is %q, want %q: %v", js, last, want, err)
		case said == want:
			return
		}
		last = said
	}
}

// A PERSON PUTS A FAILED NODE RIGHT ON ITS OWN PAGE, with nothing but a token from its file: the
// page says whose tokens it takes, then why the engine failed, has the next one started, says why
// that one failed without being asked again, and opens what it was opened for once one runs. What
// is typed stays while the page counts down, and so does the page while nobody answers, or only
// a proxy does: one process hands the address to the next, and whoever took the order may be gone
// with its answer. It asks the node's own address alone: a landing's is asked once by each
// opening, since asking spends the code it carries.
//
// Mutation: compare what is on screen in place of what was sent; keep a token the node doesn't
// know; take a proxy's answer for the node's; have the node say that it starts; give an order for
// each press; ask the page's own address.
func TestAPersonPutsAFailedNodeRightOnItsOwnPage(t *testing.T) {
	chromiumtest.Each(t, func(t *testing.T, chrome string) {
		const title, landing = `page.document.title`, "/webhooks/mcp-oauth?code=c"
		node := &fakeDownNode{asked: make(chan struct{}), refuse: engine.ErrNodeStopping}
		at := newFront(standInTold(t, closedPosture(), node).Handler())
		d := drive(t, chrome, at)
		d.does(`page = window.open("` + landing + `")`)
		d.wants(title, "Crewlet can't start on this server")
		d.wants(`getComputedStyle($("#token")).display`, "block")

		d.does(`$("#bearer").value = "nobody's"; $("#token").requestSubmit()`)
		d.wants(`text("#said")`, "That token isn't one of this server's own, or doesn't hold admin.")
		// As an extension of the browser marks a field.
		d.does(`$("#bearer").dataset.extension = "1"`)
		boot := standInAfter(t, closedPosture(), node, 4, engineError).Handler()
		at.serve(boot)
		d.wants(`text("#says").startsWith("Its engine has failed 4 times.")`, "true")
		d.wants(`$("#bearer").value + ", " + text("pre")`, "nobody's, none")

		proxy := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "<h1>502 Bad Gateway</h1>", http.StatusBadGateway)
		})
		at.serve(proxy)
		d.does(`$("#bearer").value = "secret"; $("#token").requestSubmit()`)
		d.wants(`text("#said")`, "The server didn't answer. Try again.")
		at.serve(boot)
		d.does(`$("#bearer").focus(); $("#token button").click()`)
		d.wants(`text("pre")`, engineError)
		d.wants(`text("h2") + ", " + $("#token") + ", " + page.document.activeElement.id`, "Why v9.9.9 failed, null, act")

		d.does(`$("#act button").click()`)
		d.wants(`text("#said")`, "That node is stopping, so it takes no order now.")
		node.takes()
		nobody := func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }
		at.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				nobody(w, r)
			}
			boot.ServeHTTP(w, r)
		}))
		d.does(`$("#act button").click(); $("#act button").click()`)
		d.wants(title+` + ", " + text("#act")`, "Crewlet is starting, ")
		if orders := node.told(); len(orders) != 2 || orders[1].Op != engine.NodeStart ||
			orders[1].By.OperatorID != "token:founder" {
			t.Errorf("the node was told %+v, want one start it refused and one it took, by its own token", orders)
		}

		const asks = "GET / Bearer secret"
		at.serve(http.HandlerFunc(nobody))
		at.hears(d, asks, 1)
		at.serve(proxy)
		at.hears(d, asks, 2)
		d.wants(title, "Crewlet is starting")

		const next = "engine: api.port 8080 is taken"
		at.serve(standInAfter(t, closedPosture(), &fakeDownNode{}, 5, next).Handler())
		d.wants(`text("pre")`, next)

		serving := http.NewServeMux()
		serving.Handle("GET /{$}", http.RedirectHandler("/dashboard", http.StatusFound))
		serving.HandleFunc("GET /webhooks/mcp-oauth", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, "<title>landed</title>")
		})
		at.serve(serving)
		d.wants(title, "landed")
		var opened, orders, wrong int
		for _, request := range at.requests() {
			switch {
			case strings.HasPrefix(request, "GET "+landing):
				opened++
			case strings.HasPrefix(request, "POST "):
				orders++
			case strings.HasSuffix(request, " Bearer nobody's"):
				wrong++
			}
			if uri := strings.Fields(request)[1]; strings.Contains(uri, "secret") || strings.HasPrefix(request, "GET "+landing+" ") {
				t.Errorf("%q carries the token where it isn't to go", request)
			}
		}
		if opened != 2 || orders != 2 || wrong != 1 {
			t.Errorf("the landing was asked %d times, %d orders were given and the wrong token was sent %d times, want 2, "+
				"2 and 1: %q", opened, orders, wrong, at.requests())
		}
	})
}

// WHOEVER OPENS A PAGE OF THE DASHBOARD AS THE NODE STARTS GETS IT, once the node serves, at the
// address they opened: each has a #, at which a meta refresh loads nothing. Every Chromium, since
// what a page's own address loads is the browser's to say. The page waits a second here in place
// of its ten.
//
// Mutation: ask again with the meta refresh, outside its noscript.
func TestAPageOpenedAsTheNodeStartsOpensByItself(t *testing.T) {
	chromiumtest.Each(t, func(t *testing.T, chrome string) {
		const address = "/dashboard#/company/integrations"
		starting := bootFor(t, closedPosture()).Handler()
		at := newFront(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rec := httptest.NewRecorder()
			starting.ServeHTTP(rec, r)
			maps.Copy(w.Header(), rec.Header())
			w.WriteHeader(rec.Code)
			_, _ = io.WriteString(w, soon.ReplaceAllString(rec.Body.String(), `${1}"1"`))
		}))
		d := drive(t, chrome, at)
		d.does(`page = window.open("` + address + `")`)
		d.wants(`page.document.title`, "Crewlet is starting")
		at.serve(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, "<title>serves</title>")
		}))
		d.wants(`page.document.title + " " + page.location.pathname + page.location.hash`, "serves "+address)
	})
}

// soon is each place a page says after how many seconds it loads again.
var soon = regexp.MustCompile(`(data-refresh=|http-equiv="refresh" content=)"\d+"`)

// NOBODY ELSE ON THE HOST GETS THE TOKEN where a proxy serves the node below a path of its own,
// whichever address the page was opened at. The newest Chromium alone, since where the node's own
// paths begin is arithmetic the page does.
//
// Mutation: ask the root of the host.
func TestAFailedNodesPageTellsTheNodeAlone(t *testing.T) {
	stranger, node := newFront(http.NotFoundHandler()), &fakeDownNode{refuse: engine.ErrNodeStopping}
	boot := standInTold(t, closedPosture(), node).Handler()
	host := http.NewServeMux()
	host.Handle("/", stranger)
	host.Handle("/crewlet/", http.StripPrefix("/crewlet", boot))
	// As a proxy does that takes its path off and leaves none.
	host.HandleFunc("/crewlet", func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = "/"
		boot.ServeHTTP(w, r)
	})
	d := drive(t, chromiumtest.Newest(t), host)
	for i, address := range []string{"/crewlet", "/crewlet/", "/crewlet/dashboard", "/crewlet/webhooks/mcp-oauth"} {
		d.does(`page = window.open("` + address + `")`)
		d.wants(`page.location.pathname + " " + text("label")`, address+" API token")
		d.does(`$("#bearer").value = "secret"; $("#token").requestSubmit()`)
		d.wants(`text("pre")`, engineError)
		d.does(`$("#act button").click()`)
		d.wants(`text("#said")`, "That node is stopping, so it takes no order now.")
		if orders := node.told(); len(orders) != i+1 {
			t.Errorf("%s: the node was told %+v, want %d orders", address, orders, i+1)
		}
	}
	for _, request := range stranger.requests() {
		if strings.Contains(request, "secret") {
			t.Errorf("somebody else on the host was sent the token: %s", request)
		}
	}
}
