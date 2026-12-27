package webhooks_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/webhooks"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

const trackerSecret = "the-trackers-own-signing-secret"

// tracker is the made-up module, with passages of its file replaced.
func tracker(t *testing.T, replace ...string) *module.Definition {
	t.Helper()
	raw, err := os.ReadFile("../../module/testdata/tracker.yaml")
	if err != nil {
		t.Fatal(err)
	}
	file := string(raw)
	for i := 0; i+1 < len(replace); i += 2 {
		if strings.Count(file, replace[i]) != 1 {
			t.Fatalf("%q does not stand in the file once", replace[i])
		}
		file = strings.Replace(file, replace[i], replace[i+1], 1)
	}
	d, err := module.Parse([]byte(file))
	if err != nil {
		t.Fatalf("a good definition was refused:\n%v", err)
	}
	return d
}

// connections is a company's modules: each by its connection's name, and the
// values of their places, by agent and place.
type connections struct {
	made   map[string]*module.Definition
	places map[string]string
	broken error
}

func (c *connections) option(o *webhooks.Options) {
	o.Modules = webhooks.Modules{
		Definition: func(name string) (*module.Definition, bool) { d, ok := c.made[name]; return d, ok },
		Place: func(_ context.Context, _, agent, place string) (string, bool, error) {
			v, ok := c.places[agent+"/"+place]
			return v, ok, c.broken
		},
		Keep: func(_ context.Context, _, agent, name, value string) (bool, error) {
			key := agent + "/company." + name
			if _, held := c.places[key]; held || c.broken != nil {
				return false, c.broken
			}
			c.places[key] = value
			return true, nil
		},
		Address: func(connection, _ string) string { return "https://crewlet.example.com/webhooks/" + connection },
	}
}

// wakes is every delivery that was queued.
func (r *recorder) wakes() []*events.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sent)
}

func oneTracker(t *testing.T, replace ...string) *connections {
	return &connections{
		made:   map[string]*module.Definition{"tracker": tracker(t, replace...)},
		places: map[string]string{"/company.signing_secret": trackerSecret},
	}
}

func trackerDelivery(body []byte, at time.Time, id string) map[string]string {
	stamp := strconv.FormatInt(at.Unix(), 10)
	return map[string]string{
		"X-Tracker-Signature": "t=" + stamp + ",v1=" + hexMAC(trackerSecret, append([]byte(stamp+"."), body...)),
		"X-Tracker-Delivery":  id,
	}
}

const trackerComment = `{"type": "comment", "action": "created", "issue": {"title": "Fix the login", "number": 7}, "comment": {"body": "@ana look"}}`

// TestAModulesDeliveryIsTakenAsABuiltInsIs is the whole road: proven, queued
// once with its exact bytes, recorded once, and a repeat of it dropped.
func TestAModulesDeliveryIsTakenAsABuiltInsIs(t *testing.T) {
	t.Parallel()
	e := newEdge(t, oneTracker(t).option)
	body := []byte(trackerComment)
	for range 2 {
		if res := e.post(t, "/webhooks/tracker?Team=a", body, trackerDelivery(body, pinned, "d-1")); res.Code != http.StatusOK {
			t.Fatalf("a good delivery is answered %d: %s", res.Code, res.Body)
		}
	}
	rows := e.rows(t)
	if len(rows) != 1 {
		t.Fatalf("one delivery sent twice made %d rows, want 1", len(rows))
	}
	var woke *types.RawWebhook
	for _, ev := range e.published.wakes() {
		if w, ok := events.DataAs[*types.RawWebhook](ev); ok {
			if woke != nil {
				t.Fatal("one delivery sent twice is queued twice")
			}
			woke = w
			if ev.Source != "tracker" {
				t.Errorf("the delivery is queued as %q's", ev.Source)
			}
		}
	}
	if woke == nil {
		t.Fatal("the delivery is not queued")
	}
	if !bytes.Equal(woke.BodyRaw, body) {
		t.Errorf("the bytes on the queue are not the ones signed: %s", woke.BodyRaw)
	}
	if woke.Query["Team"] != "a" {
		t.Errorf("the queue has lost what the address carried: %v", woke.Query)
	}
}

// TestWhatAModulesDeliveryIsRefusedFor is every way one is turned away, and
// that nothing of it is queued or kept.
func TestWhatAModulesDeliveryIsRefusedFor(t *testing.T) {
	t.Parallel()
	body := []byte(trackerComment)
	good := trackerDelivery(body, pinned, "d-1")
	twice := []byte(`{"type": "comment", "type": "audit"}`)
	cases := map[string]struct {
		path    string
		body    []byte
		headers map[string]string
		change  func(*connections, *edge)
		want    int
	}{
		"no signature":           {body: body, want: 401},
		"another body":           {body: []byte(`{"type": "audit"}`), headers: good, want: 401},
		"an old time":            {body: body, headers: trackerDelivery(body, pinned.Add(-time.Hour), "d-1"), want: 401},
		"a key twice":            {body: twice, headers: trackerDelivery(twice, pinned, "d-1"), want: 400},
		"too large":              {body: bytes.Repeat([]byte(" "), webhooks.MaxBodyBytes+1), headers: good, want: 413},
		"an unknown connection":  {path: "/webhooks/other", body: body, headers: good, want: 404},
		"an agent's address":     {path: "/webhooks/tracker/ana", body: body, headers: good, want: 404},
		"no secret":              {body: body, headers: good, change: func(c *connections, _ *edge) { clear(c.places) }, want: 503},
		"a store that is away":   {body: body, headers: good, change: func(c *connections, _ *edge) { c.broken = errors.New("away") }, want: 503},
		"a node with no company": {path: "/webhooks/other", body: body, headers: good, change: func(_ *connections, e *edge) { *e.configured = false }, want: 503},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			company := oneTracker(t)
			e := newEdge(t, company.option)
			if c.change != nil {
				c.change(company, e)
			}
			path := c.path
			if path == "" {
				path = "/webhooks/tracker"
			}
			res := e.post(t, path, c.body, c.headers)
			if res.Code != c.want {
				t.Errorf("answered %d, want %d: %s", res.Code, c.want, res.Body)
			}
			if c.want == 503 && res.Header().Get("Retry-After") == "" {
				t.Error("a 503 does not say when to come back")
			}
			if n := e.published.count(); n > 0 {
				t.Errorf("a refused delivery published %d events", n)
			}
		})
	}
}

const trackerProof = `    kind: hmac
    header: X-Tracker-Signature
    part: v1
    hash: sha256
    value: "{hex}"
    signs: "{time}.{body}"
    time: {part: t, within: 5m}
`

// TestAModulesTokenIsWrittenNowhere holds a token that came in the address or
// a header out of everything a delivery leaves behind.
func TestAModulesTokenIsWrittenNowhere(t *testing.T) {
	t.Parallel()
	const token = "EXAMPLETRACKERTOKEN00000000"
	for name, c := range map[string]struct {
		proof, path string
		headers     map[string]string
	}{
		"query":  {"    kind: token\n    query: key\n", "/webhooks/tracker?key=" + token, nil},
		"header": {"    kind: token\n    header: X-Key\n", "/webhooks/tracker", map[string]string{"X-Key": token}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			company := oneTracker(t, trackerProof, c.proof)
			company.places["/company.signing_secret"] = token
			e := newEdge(t, company.option)
			if res := e.post(t, c.path, []byte(trackerComment), c.headers); res.Code != http.StatusOK {
				t.Fatalf("answered %d: %s", res.Code, res.Body)
			}
			wakes, rows := e.published.wakes(), e.rows(t)
			if len(wakes) != 1 || len(rows) != 1 {
				t.Fatalf("%d deliveries queued and %d rows, want one each to look at", len(wakes), len(rows))
			}
			for what, left := range map[string]any{"queued delivery": wakes[0], "row": rows[0]} {
				raw, err := json.Marshal(left)
				if err != nil {
					t.Fatal(err)
				}
				if bytes.Contains(raw, []byte(token)) {
					t.Errorf("the token is in the %s", what)
				}
			}
		})
	}
}

// perAgent is the tracker with one address per agent.
func perAgent(t *testing.T, proof string) *connections {
	return &connections{
		made: map[string]*module.Definition{"tracker": tracker(t,
			"webhook:\n", "webhook:\n  address: agent\n",
			trackerProof, proof,
			`secret: "{company.signing_secret}"`, `secret: "{agent.hook_secret}"`,
			"    signing_secret: {secret: true, make: token}\n", "",
			"    session:\n", "    hook_secret: {secret: true, make: token}\n    session:\n",
		)},
		places: map[string]string{"ana/agent.hook_secret": trackerSecret},
	}
}

// TestAnAgentsAddressTellsNobodyWhoIsConnected holds the answer for an agent
// with no secret to be the one a wrong signature gets, word for word.
func TestAnAgentsAddressTellsNobodyWhoIsConnected(t *testing.T) {
	t.Parallel()
	company := perAgent(t, trackerProof)
	e := newEdge(t, company.option)
	body := []byte(trackerComment)
	wrong := trackerDelivery(body, pinned.Add(time.Second), "d-1")
	wrong["X-Tracker-Signature"] = strings.Replace(wrong["X-Tracker-Signature"], "v1=", "v1=00", 1)

	known := e.post(t, "/webhooks/tracker/ana", body, wrong)
	nobody := e.post(t, "/webhooks/tracker/zed", body, trackerDelivery(body, pinned, "d-1"))
	if known.Code != http.StatusUnauthorized || nobody.Code != known.Code || nobody.Body.String() != known.Body.String() {
		t.Errorf("a wrong signature: %d %s\nan agent nobody has: %d %s", known.Code, known.Body, nobody.Code, nobody.Body)
	}
	if res := e.post(t, "/webhooks/tracker/ana", body, trackerDelivery(body, pinned, "d-2")); res.Code != http.StatusOK {
		t.Fatalf("the agent's own delivery is answered %d: %s", res.Code, res.Body)
	}
	if res := e.post(t, "/webhooks/tracker", body, trackerDelivery(body, pinned, "d-3")); res.Code != http.StatusNotFound {
		t.Errorf("the company's address, which this module has none of, is answered %d", res.Code)
	}
	for _, ev := range e.published.wakes() {
		if w, ok := events.DataAs[*types.RawWebhook](ev); ok && w.Handle != "ana" {
			t.Errorf("the queue says the delivery came to %q", w.Handle)
		}
	}
}

// EACH APP IS SENT A COPY OF AN EVENT, under one id at some vendors, and the company's
// webhook one more: each is proven with its own address's secret, and taken once.
func TestEveryAddressTakesItsOwnCopy(t *testing.T) {
	t.Parallel()
	d, err := module.Parse([]byte(moduletest.Apps()))
	if err != nil {
		t.Fatal(err)
	}
	secrets := map[string]string{"": "the-companys-own-secret", "ana": "the-secret-of-anas-app", "ben": "the-secret-of-bens-app"}
	company := &connections{made: map[string]*module.Definition{"robots": d}, places: map[string]string{"/company.hook": secrets[""],
		"ana/agent.hook": secrets["ana"], "ben/agent.hook": secrets["ben"]}}
	e := newEdge(t, company.option)
	body := []byte(`{"type": "comment", "text": "@ana look", "by": "u-x", "on": "7"}`)
	send := func(agent, signer string) int {
		path := "/webhooks/robots"
		if agent != "" {
			path += "/" + agent
		}
		return e.post(t, path, body, map[string]string{"X-Robots-Delivery": "d-1",
			"X-Robots-Signature": "sha256=" + hexMAC(secrets[signer], body)}).Code
	}
	for _, c := range [][2]string{{"ana", ""}, {"ana", "ben"}, {"", "ana"}} {
		if code := send(c[0], c[1]); code != http.StatusUnauthorized {
			t.Errorf("the address of %q takes what is signed with the secret of %q: %d", c[0], c[1], code)
		}
	}
	for range 2 { // the second time each is a repeat
		for _, agent := range []string{"ana", "ben", ""} {
			if code := send(agent, agent); code != http.StatusOK {
				t.Errorf("the copy to %q is answered %d", agent, code)
			}
		}
	}
	var came []string
	for _, ev := range e.published.wakes() {
		if w, ok := events.DataAs[*types.RawWebhook](ev); ok {
			came = append(came, w.Handle)
		}
	}
	if !slices.Equal(came, []string{"ana", "ben", ""}) {
		t.Errorf("the queue has a copy for each of %q", came)
	}
}

// TestADecoyCanDoTheCheck holds that the secret an unknown agent's delivery is
// checked with is one the check can use: refused before the hash, it would be
// answered sooner than a wrong signature is.
func TestADecoyCanDoTheCheck(t *testing.T) {
	t.Parallel()
	for name, proof := range map[string]string{
		"hmac": trackerProof, "token": "    kind: token\n    header: X-Key\n", "standard": "    kind: standard\n",
	} {
		if err := webhooks.DecoyForTest(perAgent(t, proof).made["tracker"].Webhook.Proof); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

const trackerPing = "  handshakes: {when: {type: ping}, echo: challenge}\n"

// TestAModulesAddressAnswersATrial is the handshake over HTTP: who is answered
// before the proof, that a trial is never an event, and what a secret that
// comes in one may do.
func TestAModulesAddressAnswersATrial(t *testing.T) {
	t.Parallel()
	ping := []byte(`{"type": "ping", "challenge": "c-1"}`)

	t.Run("signed", func(t *testing.T) {
		t.Parallel()
		e := newEdge(t, oneTracker(t).option)
		if res := e.post(t, "/webhooks/tracker", ping, nil); res.Code != http.StatusUnauthorized {
			t.Errorf("a trial nobody signed is answered %d", res.Code)
		}
		res := e.post(t, "/webhooks/tracker", ping, trackerDelivery(ping, pinned, "d-1"))
		if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"challenge":"c-1"}` {
			t.Errorf("a signed trial is answered %d %s", res.Code, res.Body)
		}
		if n := e.published.count(); n > 0 {
			t.Errorf("a trial published %d events", n)
		}
	})

	t.Run("unsigned, at the one address it comes to", func(t *testing.T) {
		t.Parallel()
		d, err := module.Parse([]byte(strings.Replace(moduletest.Apps(), "  id: header.X-Robots-Delivery\n",
			"  id: header.X-Robots-Delivery\n  handshakes: {when: {type: ping}, address: agent, echo: challenge, unsigned: true}\n", 1)))
		if err != nil {
			t.Fatal(err)
		}
		company := &connections{made: map[string]*module.Definition{"robots": d}, places: map[string]string{"/company.hook": "s-0", "ana/agent.hook": "s-1"}}
		e := newEdge(t, company.option)
		for path, want := range map[string]int{"/webhooks/robots/ana": http.StatusOK, "/webhooks/robots": http.StatusUnauthorized} {
			if res := e.post(t, path, ping, nil); res.Code != want {
				t.Errorf("a trial at %s is answered %d, want %d", path, res.Code, want)
			}
		}
	})

	t.Run("a GET, before there is a secret", func(t *testing.T) {
		t.Parallel()
		company := oneTracker(t, trackerPing, "  handshakes: {when: {query.mode: subscribe}, echo: query.challenge, unsigned: true}\n")
		clear(company.places)
		e := newEdge(t, company.option)
		get := func(path string) *httptest.ResponseRecorder {
			res := httptest.NewRecorder()
			e.mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, path, nil))
			return res
		}
		if res := get("/webhooks/tracker?mode=subscribe&challenge=c-2"); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "c-2") {
			t.Errorf("a trial by GET is answered %d %s", res.Code, res.Body)
		}
		company.places["/company.signing_secret"] = trackerSecret
		stamp := strconv.FormatInt(pinned.Unix(), 10)
		req := httptest.NewRequest(http.MethodGet, "/webhooks/tracker", nil)
		req.Header.Set("X-Tracker-Signature", "t="+stamp+",v1="+hexMAC(trackerSecret, []byte(stamp+".")))
		res := httptest.NewRecorder()
		e.mux.ServeHTTP(res, req)
		if res.Code != http.StatusNotFound || e.published.count() > 0 {
			t.Errorf("a signed GET that tries nothing is answered %d, and published %d events", res.Code, e.published.count())
		}
	})

	t.Run("as text, which no browser runs", func(t *testing.T) {
		t.Parallel()
		e := newEdge(t, oneTracker(t, trackerPing,
			"  handshakes: {when: {query.mode: subscribe}, echo: query.challenge, text: true, unsigned: true}\n").option)
		const script = "<script>alert(1)</script>"
		res := httptest.NewRecorder()
		e.mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/webhooks/tracker?mode=subscribe&challenge="+url.QueryEscape(script), nil))
		if res.Code != http.StatusOK || res.Body.String() != script {
			t.Errorf("the trial is answered %d %q", res.Code, res.Body)
		}
		if h := res.Header(); h.Get("Content-Type") != "text/plain; charset=utf-8" || h.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("a stranger's words are sent as %q, sniffing %q", h.Get("Content-Type"), h.Get("X-Content-Type-Options"))
		}
	})

	t.Run("one that brings the secret", func(t *testing.T) {
		t.Parallel()
		company := oneTracker(t,
			trackerPing, "  handshakes: {when: {header.X-Hook: {present: true}}, echo: header.X-Hook, header: X-Hook, unsigned: true, keep: signing_secret}\n",
			"signing_secret: {secret: true, make: token}", "signing_secret: {secret: true}")
		clear(company.places)
		e := newEdge(t, company.option)

		company.broken = errors.New("away")
		if res := e.post(t, "/webhooks/tracker", []byte(`{}`), map[string]string{"X-Hook": trackerSecret}); res.Code != http.StatusServiceUnavailable || res.Header().Get("X-Hook") != "" {
			t.Errorf("a secret that could not be sealed is answered %d", res.Code)
		}
		company.broken = nil
		res := e.post(t, "/webhooks/tracker", []byte(`{}`), map[string]string{"X-Hook": trackerSecret})
		if res.Code != http.StatusOK || res.Header().Get("X-Hook") != trackerSecret {
			t.Fatalf("the vendor's own secret is answered %d %v", res.Code, res.Header())
		}
		if res := e.post(t, "/webhooks/tracker", []byte(`{}`), map[string]string{"X-Hook": "a-strangers-secret"}); res.Code != http.StatusUnauthorized {
			t.Errorf("a second secret is answered %d", res.Code)
		}
		if got := company.places["/company.signing_secret"]; got != trackerSecret {
			t.Errorf("a stranger's secret took the vendor's place: %q", got)
		}
		body := []byte(trackerComment)
		if res := e.post(t, "/webhooks/tracker", body, trackerDelivery(body, pinned, "d-1")); res.Code != http.StatusOK {
			t.Errorf("a delivery signed with the secret it brought is answered %d", res.Code)
		}
	})
}

// TestAModuleNeverTakesABuiltInAddress holds the built-in routes over a module
// whose connection has the same name, also for the method they do not take.
func TestAModuleNeverTakesABuiltInAddress(t *testing.T) {
	t.Parallel()
	company := oneTracker(t)
	for _, name := range []string{"github", "gitlab", "jira", "confluence", "forge"} {
		company.made[name] = company.made["tracker"]
	}
	e := newEdge(t, company.option)
	body := []byte(trackerComment)
	for name := range company.made {
		want := http.StatusUnauthorized
		if name == "tracker" {
			want = http.StatusOK
		}
		if res := e.post(t, "/webhooks/"+name, body, trackerDelivery(body, pinned, "d-1")); res.Code != want {
			t.Errorf("a module's delivery at /webhooks/%s is answered %d, want %d: %s", name, res.Code, want, res.Body)
		}
	}

	trial := oneTracker(t, trackerPing, "  handshakes: {when: {query.mode: subscribe}, echo: query.challenge, unsigned: true}\n")
	for _, name := range []string{"github", "gitlab", "slack-oauth", "github-app"} {
		trial.made[name] = trial.made["tracker"]
	}
	e = newEdge(t, trial.option)
	for _, c := range []struct{ method, path, allow string }{
		{http.MethodGet, "/webhooks/github", http.MethodPost},
		{http.MethodGet, "/webhooks/gitlab", http.MethodPost},
		{http.MethodPost, "/webhooks/slack-oauth", "GET, HEAD"},
		{http.MethodPost, "/webhooks/github-app", "GET, HEAD"},
	} {
		res := httptest.NewRecorder()
		e.mux.ServeHTTP(res, httptest.NewRequest(c.method, c.path+"?mode=subscribe&challenge=c-1", strings.NewReader("{}")))
		if res.Code != http.StatusMethodNotAllowed || res.Header().Get("Allow") != c.allow {
			t.Errorf("%s %s is answered %d with Allow %q, want a 405 with %q",
				c.method, c.path, res.Code, res.Header().Get("Allow"), c.allow)
		}
	}
}
