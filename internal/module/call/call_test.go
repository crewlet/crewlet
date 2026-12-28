package call

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/module"
)

// desk is a made-up support desk whose requests go out in every way there is.
const desk = `
format: 1
name: desk
version: 1.0.0
title: Acme Desk
summary: A support desk nobody runs.
category: support
hosts: [api.desk.example, "{company.url}"]
company:
  settings:
    url: {kind: url, label: Address}
    key: {kind: secret, label: Key}
    seat: {kind: secret, label: Seat key, optional: true}
    plan: {kind: choice, label: Plan, default: team, options: [team, enterprise]}
    audit: {kind: secret, label: Audit key, only: {plan: enterprise}}
    pass: {kind: secret, label: Passphrase, only: {plan: enterprise}}
    org: {kind: text, label: Organization, optional: true}
    signer: {kind: secret, label: Signing key}
agent:
  settings:
    refresh: {kind: secret, label: Refresh token}
  keeps:
    access:
      secret: true
      issued:
        post: https://api.desk.example/oauth/token
        as: trade
        form: {grant_type: refresh_token}
        value: access_token
        expires: expires_in
auth:
  company: {headers: {X-Api-Key: "{company.key}", X-Seat: "{company.seat}", X-Audit: "{company.audit}"}}
  agent: {headers: {Authorization: "Bearer {agent.access}"}}
  trade: {form: {refresh_token: "{agent.refresh}"}, basic: {user: "{company.key}"}}
  asked: {query: {api_key: "{company.key}"}}
  basic: {basic: {user: "{company.key}", password: "{company.pass}"}}
  told: {json: {token: "{company.key}"}}
  signed:
    headers: {Authorization: "Bearer {jwt}"}
    jwt: {algorithm: HS256, key: "{company.signer}", key_id: "{company.org}", issuer: desk, subject: "{agent.handle}", lasts: 10m, claims: {scope: all}}
answers:
  busy: {status: 403, when: {header.X-Left: "0"}}
  says: error.message
  wait: X-Reset
tools:
  read: {about: Read a ticket., args: {id: {about: Its id}}, get: "https://api.desk.example/v1/tickets/{args.id}?all=1"}
  write: {about: Open a ticket., args: {text: {about: What it says}}, post: https://api.desk.example/v1/tickets, json: {text: "{args.text}"}}
  search:
    about: Search tickets.
    args: {q: {about: Words}, tags: {about: Tags, kind: list, optional: true}, limit: {about: How many, kind: number, optional: true}}
    post: https://api.desk.example/v1/search
    as: company
    writes: false
    json: {q: "{args.q} <&>", tags: "{args.tags}", limit: "{args.limit}"}
  list:
    about: List tickets.
    args: {tags: {about: Tags, kind: list, optional: true}, page: {about: The page, kind: number, optional: true}}
    get: https://api.desk.example/v1/tickets?all=1
    as: asked
    query: {tag: "{args.tags}", page: "{args.page}", org: "{company.org}"}
  bare: {about: List tickets., get: https://api.desk.example/v1/tickets, as: asked}
  form: {about: Label a ticket., args: {tags: {about: Tags, kind: list}}, post: https://api.desk.example/v1/labels, as: company, form: {label: "{args.tags}"}}
  tell: {about: Tell the desk., args: {text: {about: Words}}, post: https://api.desk.example/v1/tell, as: told, json: {text: "{args.text}"}}
  ping: {about: Ping the desk., post: https://api.desk.example/v1/ping, as: told}
  own: {about: Read the company's own., get: "{company.url}/api/me", as: company}
  token: {about: Read as the app., get: https://api.desk.example/v1/app, as: signed}
  upload: {about: Upload a table., args: {table: {about: CSV}}, put: https://api.desk.example/v1/table, as: company, headers: {Content-Type: text/csv, X-Note: "{args.table}"}, text: "{args.table}"}
  open: {about: Read the status., get: https://api.desk.example/status, as: nobody}
  audit: {about: Read the audit log., get: https://api.desk.example/v1/audit, as: basic}
`

// seen is a request as the vendor got it.
type seen struct {
	method, url, body string
	header            http.Header
}

// vendor is the app at the other end: it notes each request and answers by
// what the test says, a plain yes unless it does.
type vendor struct {
	mu     sync.Mutex
	got    []seen
	answer func(w http.ResponseWriter, r seen, n int)
}

func (v *vendor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s := seen{r.Method, "https://" + r.Host + r.URL.RequestURI(), string(body), r.Header.Clone()}
	v.mu.Lock()
	v.got = append(v.got, s)
	n := len(v.got)
	v.mu.Unlock()
	switch {
	case v.answer != nil:
		v.answer(w, s, n)
	case strings.HasSuffix(s.url, "/oauth/token"):
		fmt.Fprintf(w, `{"access_token": "access-%d", "expires_in": 3600}`, n)
	default:
		fmt.Fprint(w, `{"id": 12345678901234567890}`)
	}
}

func (v *vendor) requests() []seen {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.got)
}

// to counts the requests whose address ends in end.
func (v *vendor) to(end string) int {
	n := 0
	for _, s := range v.requests() {
		if strings.HasSuffix(s.url, end) {
			n++
		}
	}
	return n
}

// clock is a time that moves only when something waits.
type clock struct {
	mu    sync.Mutex
	now   time.Time
	waits []time.Duration
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Wait(_ context.Context, d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now, c.waits = c.now.Add(d), append(c.waits, d)
	return nil
}

// stored is what the company filled in, by place.
type stored struct {
	mu     sync.Mutex
	values map[string]any
}

func (s *stored) set(place string, v any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.values = maps.Clone(s.values)
	if v == nil {
		delete(s.values, place)
	} else {
		s.values[place] = v
	}
}

func (s *stored) get(_ context.Context, agent, place string) (any, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if place == "agent.handle" {
		return agent, true, nil
	}
	if v, ok := s.values[place+" of "+agent]; ok {
		return v, true, nil
	}
	v, ok := s.values[place]
	return v, ok, nil
}

// bench is a caller with a vendor, a clock and settings of the test's own.
type bench struct {
	*Caller
	vendor *vendor
	clock  *clock
	stored *stored
	http   *http.Client // the way to the vendor
}

func newBench(t *testing.T) *bench {
	t.Helper()
	return benchOf(t, desk, map[string]any{
		"company.url": "https://desk.internal:8443/base/", "company.key": "key-of-the-company", "company.signer": "a-signing-secret",
		"agent.refresh": "refresh-of-an-agent",
	})
}

// benchOf is a bench of another definition's, with what is stored for it.
func benchOf(t *testing.T, definition string, values map[string]any) *bench {
	t.Helper()
	d, err := module.Parse([]byte(definition))
	if err != nil {
		t.Fatal(err)
	}
	return benchFor(t, d, values)
}

func benchFor(t *testing.T, d *module.Definition, values map[string]any) *bench {
	t.Helper()
	b := &bench{
		vendor: &vendor{},
		clock:  &clock{now: time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)},
		stored: &stored{values: values},
	}
	b.http = httpxtest.InProcess(t, b.vendor)
	var err error
	if b.Caller, err = New(Options{Definition: d, Connection: d.Name, Stored: b.stored.get, HTTP: b.http}); err != nil {
		t.Fatal(err)
	}
	b.now, b.pause, b.limit.Wait = b.clock.Now, b.clock.Wait, b.clock.Wait
	return b
}

// goSilent has the vendor take each request whole over a real connection, and hang up.
func (b *bench) goSilent(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = conn.Close()
	}))
	t.Cleanup(srv.Close)
	b.public = unfollowed(&http.Client{Transport: httpxtest.Rewrite(t, srv)})
}

// tool sends one of the definition's tools as an agent.
func (b *bench) tool(t *testing.T, name, agent string, args map[string]any) (*Answer, error) {
	t.Helper()
	return b.Send(t.Context(), b.request(name), For{Agent: agent, Args: args})
}

// request is what a tool of the definition sends.
func (b *bench) request(tool string) *module.Request {
	i := slices.IndexFunc(b.def.Tools, func(t module.Tool) bool { return t.Name == tool })
	return &b.def.Tools[i].Request
}

// failure is err as the package's own, which every request without a yes is.
func failure(t *testing.T, err error) *Error {
	t.Helper()
	failed, ok := errors.AsType[*Error](err)
	if !ok {
		t.Fatalf("it said %v, which is no *Error", err)
	}
	return failed
}

// TestARequestGoesOutAsItsDefinitionSays holds what a vendor gets for each way
// a request is written and signed.
func TestARequestGoesOutAsItsDefinitionSays(t *testing.T) {
	const jsonType, formType = "application/json", "application/x-www-form-urlencoded"
	for name, c := range map[string]struct {
		tool   string
		args   map[string]any
		want   seen
		absent []string // headers that must not be there
	}{
		"a read as an agent": {"read", map[string]any{"id": "7/a/8"}, seen{method: "GET", url: "https://api.desk.example/v1/tickets/7%2Fa%2F8?all=1",
			header: http.Header{"Authorization": {"Bearer access-1"}, "Accept": {jsonType}, "User-Agent": {"crewlet-engine"}}}, []string{"Content-Type", "X-Api-Key"}},
		"a body with its types": {"search", map[string]any{"q": "late", "limit": json.Number("5"), "tags": []any{"a", "b"}}, seen{method: "POST", url: "https://api.desk.example/v1/search",
			body: `{"limit":5,"q":"late <&>","tags":["a","b"]}`, header: http.Header{"X-Api-Key": {"key-of-the-company"}, "Content-Type": {jsonType}}}, []string{"X-Seat", "Authorization"}},
		"a body without what is absent": {"search", map[string]any{"q": "late"}, seen{method: "POST", url: "https://api.desk.example/v1/search", body: `{"q":"late <&>"}`}, nil},
		"a query and a key in it": {"list", map[string]any{"tags": []any{"a b", "c&d"}, "page": 2.0}, seen{method: "GET",
			url: "https://api.desk.example/v1/tickets?all=1&api_key=key-of-the-company&page=2&tag=a+b&tag=c%26d"}, []string{"Authorization", "X-Api-Key"}},
		"a query of the key alone":  {"bare", nil, seen{method: "GET", url: "https://api.desk.example/v1/tickets?api_key=key-of-the-company"}, nil},
		"a form":                    {"form", map[string]any{"tags": []any{"x", "y"}}, seen{method: "POST", url: "https://api.desk.example/v1/labels", body: "label=x&label=y", header: http.Header{"Content-Type": {formType}}}, nil},
		"a key in the body":         {"tell", map[string]any{"text": "hi"}, seen{method: "POST", url: "https://api.desk.example/v1/tell", body: `{"text":"hi","token":"key-of-the-company"}`}, nil},
		"a key as all of the body":  {"ping", nil, seen{method: "POST", url: "https://api.desk.example/v1/ping", body: `{"token":"key-of-the-company"}`, header: http.Header{"Content-Type": {jsonType}}}, nil},
		"the company's own address": {"own", nil, seen{method: "GET", url: "https://desk.internal:8443/base/api/me"}, nil},
		"a text of its own kind":    {"upload", map[string]any{"table": "a;b"}, seen{method: "PUT", url: "https://api.desk.example/v1/table", body: "a;b", header: http.Header{"Content-Type": {"text/csv"}, "X-Note": {"a;b"}}}, nil},
		"nobody's":                  {"open", nil, seen{method: "GET", url: "https://api.desk.example/status"}, []string{"Authorization", "X-Api-Key"}},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			answer, err := b.tool(t, c.tool, "ada", c.args)
			if err != nil {
				t.Fatal(err)
			}
			if id := answer.Doc.Body.(map[string]any)["id"]; id != json.Number("12345678901234567890") {
				t.Errorf("the id came back as %v", id)
			}
			all := b.vendor.requests()
			got := all[len(all)-1]
			if got.method != c.want.method || got.url != c.want.url || got.body != c.want.body {
				t.Errorf("the vendor got\n%s %s\n%s\nwant\n%s %s\n%s", got.method, got.url, got.body, c.want.method, c.want.url, c.want.body)
			}
			for name, want := range c.want.header {
				if !slices.Equal(got.header[name], want) {
					t.Errorf("the header %s is %q, want %q", name, got.header[name], want)
				}
			}
			for _, name := range c.absent {
				if _, there := got.header[name]; there {
					t.Errorf("the header %s was sent as %q", name, got.header[name])
				}
			}
		})
	}
	b := newBench(t)
	if _, err := b.tool(t, "read", "ada", map[string]any{"id": "7"}); err != nil {
		t.Fatal(err)
	}
	trade := b.vendor.requests()[0]
	if user, password, ok := (&http.Request{Header: trade.header}).BasicAuth(); !ok || user != "key-of-the-company" || password != "" {
		t.Errorf("the credential was fetched as %q with %q", user, password)
	}
	if trade.body != "grant_type=refresh_token&refresh_token=refresh-of-an-agent" {
		t.Errorf("the credential was fetched with %s", trade.body)
	}
}

// TestAKeyThatIsNotAskedForIsLeftOut holds that a plan without a key signs its
// requests without it, whatever an earlier plan left behind, and that a plan
// with one sends nothing until it is there.
func TestAKeyThatIsNotAskedForIsLeftOut(t *testing.T) {
	for _, c := range []struct {
		tool, key, header, team, enterprise string
	}{
		{"search", "company.audit", "X-Audit", "", "a-second-key"},
		{"audit", "company.pass", "Authorization", "Basic a2V5LW9mLXRoZS1jb21wYW55Og==", "Basic a2V5LW9mLXRoZS1jb21wYW55OmEtc2Vjb25kLWtleQ=="},
	} {
		b := newBench(t)
		send := func() error {
			_, err := b.tool(t, c.tool, "ada", map[string]any{"q": "x"})
			return err
		}
		for _, left := range []any{nil, "a-second-key"} {
			b.stored.set(c.key, left)
			if err := send(); err != nil {
				t.Fatalf("%s with %v stored: %v", c.tool, left, err)
			}
			all := b.vendor.requests()
			if got := all[len(all)-1].header.Get(c.header); got != c.team {
				t.Errorf("%s with %v stored was signed with %q, want %q", c.tool, left, got, c.team)
			}
		}
		b.stored.set("company.plan", "enterprise")
		if err := send(); err != nil {
			t.Fatal(err)
		}
		all := b.vendor.requests()
		if got := all[len(all)-1].header.Get(c.header); got != c.enterprise {
			t.Errorf("%s on the plan that asks was signed with %q, want %q", c.tool, got, c.enterprise)
		}
		b.stored.set(c.key, nil)
		if missing, ok := errors.AsType[*module.Missing](send()); !ok || missing.Place != c.key || len(b.vendor.requests()) != len(all) {
			t.Errorf("%s without a key that is asked for says %v after %d requests", c.tool, missing, len(b.vendor.requests())-len(all))
		}
	}
}

// TestAMissingValueSendsNothing holds that a request is sent whole or not at
// all, and that only a value the definition calls optional is left out.
func TestAMissingValueSendsNothing(t *testing.T) {
	for name, c := range map[string]struct {
		tool, without, want string
		args                map[string]any
	}{
		"a key":              {"search", "company.key", "company.key", map[string]any{"q": "x"}},
		"a key in a query":   {"bare", "company.key", "company.key", nil},
		"a key in a body":    {"ping", "company.key", "company.key", nil},
		"a user":             {"read", "company.key", "company.key", map[string]any{"id": "1"}},
		"what fetches a key": {"read", "agent.refresh", "agent.refresh", map[string]any{"id": "1"}},
		"a signing key":      {"token", "company.signer", "company.signer", nil},
		"an address":         {"own", "company.url", "company.url", nil},
		"an argument":        {"read", "", "args.id", nil},
	} {
		b := newBench(t)
		if c.without != "" {
			b.stored.set(c.without, nil)
		}
		_, err := b.tool(t, c.tool, "ada", c.args)
		missing, ok := errors.AsType[*module.Missing](err)
		if !ok || missing.Place != c.want {
			t.Errorf("without %s it said %v, want that {%s} is missing", name, err, c.want)
		}
		if got := b.vendor.requests(); len(got) != 0 {
			t.Errorf("without %s the vendor still got %+v", name, got)
		}
	}
	b := newBench(t)
	b.stored.set("company.seat", "seat-of-the-company")
	if _, err := b.tool(t, "search", "ada", map[string]any{"q": "x"}); err != nil {
		t.Fatal(err)
	}
	if got := b.vendor.requests()[0].header.Get("X-Seat"); got != "seat-of-the-company" {
		t.Errorf("an optional key that is there was sent as %q", got)
	}
	if _, err := b.tool(t, "upload", "ada", map[string]any{"table": "a\nb"}); err == nil || !strings.Contains(err.Error(), "the header X-Note") {
		t.Errorf("a line break in a header said %v", err)
	}
	down := errors.New("the store did not answer")
	b.Caller.stored = func(context.Context, string, string) (any, bool, error) { return nil, false, down }
	for _, tool := range []string{"read", "search", "list", "own", "token"} {
		if _, err := b.tool(t, tool, "ada", map[string]any{"id": "1", "q": "x"}); !errors.Is(err, down) {
			t.Errorf("%s with a store that is down said %v", tool, err)
		}
	}
}

// TestAKeyIsNeverHandedBack holds that a vendor quoting the request does not
// put a key where an agent or a log reads it.
func TestAKeyIsNeverHandedBack(t *testing.T) {
	for _, tool := range []string{"read", "search", "list", "bare", "tell", "token", "own"} {
		for _, status := range []int{200, 400} {
			b := newBench(t)
			b.stored.set("company.key", `key/of "the" company`)
			b.vendor.answer = func(w http.ResponseWriter, r seen, n int) {
				if strings.HasSuffix(r.url, "/oauth/token") {
					fmt.Fprint(w, `{"access_token": "access-secret", "expires_in": 3600}`)
					return
				}
				quoted, _ := json.Marshal(fmt.Sprintf("%s %s %v", r.url, r.body, r.header))
				w.WriteHeader(status)
				fmt.Fprintf(w, `{"error": {"message": %s}}`, quoted)
			}
			answer, err := b.tool(t, tool, "ada", map[string]any{"id": "1", "q": "x", "text": "x"})
			var said string
			if err != nil {
				said = err.Error() + failure(t, err).Says
			} else {
				quote, _ := answer.Doc.Body.(map[string]any)["error"].(map[string]any)["message"].(string)
				said = answer.Body + quote
			}
			for _, secret := range []string{"access-secret", "of \"the\" company", `of \"the\" company`, "of+%22the%22", "eyJ"} {
				if strings.Contains(said, secret) {
					t.Errorf("%s with a %d handed back %q in %s", tool, status, secret, said)
				}
			}
			if !strings.Contains(said, "[withheld]") {
				t.Errorf("%s with a %d says %s, which hides that something was taken out", tool, status, said)
			}
		}
	}
	b := newBench(t)
	b.stored.set("company.key", "id")
	if answer, err := b.tool(t, "bare", "ada", nil); err != nil || !strings.Contains(answer.Body, `"id"`) {
		t.Errorf("a key too short to be one was taken out of %+v, %v", answer, err)
	}
}

// TestAnAnswerMeansWhatItsVendorMeans holds what a caller is told of an answer
// that is no yes.
func TestAnAnswerMeansWhatItsVendorMeans(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		header map[string]string
		body   string
		want   Error
	}{
		"a key it takes no more":  {401, nil, `{"error": {"message": "Bad  key"}}`, Error{Outcome: module.Refused, Says: "Bad key"}},
		"a key that may not":      {403, nil, `{"error": {"message": "Not yours"}}`, Error{Outcome: module.Forbidden, Says: "Not yours"}},
		"something not there":     {404, nil, `{"title": "Nothing here"}`, Error{Outcome: module.Gone, Says: `{"title":"Nothing here"}`}},
		"a request it never does": {422, map[string]string{"Content-Type": "text/html"}, `<html><title>No</title><body>long</body></html>`, Error{Outcome: module.Wrong, Says: "No"}},
		"its own way of busy":     {403, map[string]string{"X-Left": "0", "X-Reset": "1798279320"}, `{}`, Error{Outcome: module.Busy, Wait: 2 * time.Minute, Says: "{}"}},
		"busy":                    {429, map[string]string{"Retry-After": "90"}, ``, Error{Outcome: module.Busy, Wait: 90 * time.Second}},
		"another address":         {302, map[string]string{"Location": "https://elsewhere.example/"}, ``, Error{Outcome: module.Wrong}},
	} {
		b := newBench(t)
		b.vendor.answer = func(w http.ResponseWriter, _ seen, _ int) {
			for k, v := range c.header {
				w.Header().Set(k, v)
			}
			w.WriteHeader(c.status)
			fmt.Fprint(w, c.body)
		}
		_, err := b.tool(t, "tell", "ada", map[string]any{"text": "x"})
		got := failure(t, err)
		if got.Outcome != c.want.Outcome || got.Says != c.want.Says || got.Wait != c.want.Wait || got.Status != c.status || got.Unsure {
			t.Errorf("%s is %+v, want %+v", name, got, c.want)
		}
		if n := len(b.vendor.requests()); n != 1 {
			t.Errorf("%s was asked for %d times", name, n)
		}
	}
	b := newBench(t)
	b.vendor.answer = func(w http.ResponseWriter, _ seen, _ int) { fmt.Fprint(w, strings.Repeat(" ", maxAnswer+1)) }
	if _, err := b.tool(t, "bare", "ada", nil); failure(t, err).Outcome != module.Wrong || !strings.Contains(err.Error(), "longer than the 8 MB") {
		t.Errorf("an answer without an end said %v", err)
	}
	for text, want := range map[string]any{"": nil, "plain": nil, `{"a": 1} {"b": 2}`: nil, "[1]": []any{json.Number("1")}} {
		if got := module.Decode(text); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%q was read as %v, want %v", text, got, want)
		}
	}
}

// TestOnlyAReadIsTriedAgain holds that a write is sent once whatever comes of
// it, and that its caller is told when nobody knows whether it was done.
func TestOnlyAReadIsTriedAgain(t *testing.T) {
	broken := func(until int) func(http.ResponseWriter, seen, int) {
		return func(w http.ResponseWriter, _ seen, n int) {
			if n <= until {
				w.WriteHeader(http.StatusBadGateway)
			}
			fmt.Fprint(w, `{}`)
		}
	}
	b := newBench(t)
	b.vendor.answer = broken(2)
	if _, err := b.tool(t, "bare", "ada", nil); err != nil {
		t.Errorf("a read that worked the third time said %v", err)
	}
	if !slices.Equal(b.clock.waits, pauses) {
		t.Errorf("it paused %v, want %v", b.clock.waits, pauses)
	}
	b = newBench(t)
	b.vendor.answer = broken(9)
	if _, err := b.tool(t, "bare", "ada", nil); failure(t, err).Unsure || len(b.vendor.requests()) != 3 {
		t.Errorf("a read of a broken vendor said %v after %d tries", err, len(b.vendor.requests()))
	}
	b = newBench(t)
	b.vendor.answer = broken(9)
	if _, err := b.tool(t, "search", "ada", map[string]any{"q": "x"}); failure(t, err).Unsure || len(b.vendor.requests()) != 3 {
		t.Errorf("a search, which is a POST that reads, said %v after %d tries", err, len(b.vendor.requests()))
	}
	b = newBench(t)
	b.vendor.answer = broken(9)
	_, err := b.tool(t, "tell", "ada", map[string]any{"text": "x"})
	if !failure(t, err).Unsure || len(b.vendor.requests()) != 1 || !strings.Contains(err.Error(), "may have been done") {
		t.Errorf("a write said %v after %d tries, and a gateway's answer does not say whether it was done", err, len(b.vendor.requests()))
	}
}

// TestAWriteThatLeftMayHaveBeenDone tells a write that never went out from one
// that did and got no answer, over a real connection.
func TestAWriteThatLeftMayHaveBeenDone(t *testing.T) {
	b := newBench(t)
	b.goSilent(t)
	_, err := b.tool(t, "tell", "ada", map[string]any{"text": "x"})
	if failed := failure(t, err); !failed.Unsure || failed.Outcome != module.Down || failed.Status != 0 {
		t.Errorf("a write whose answer never came said %+v", failed)
	}
	if _, err := b.tool(t, "write", "ada", map[string]any{"text": "x"}); failure(t, err).Unsure || !strings.Contains(err.Error(), "fetching {agent.access}") {
		t.Errorf("a write whose credential could not be fetched, so it never went out, said %v", err)
	}
	if _, err := b.tool(t, "bare", "ada", nil); err == nil || strings.Contains(err.Error(), "key-of") {
		t.Errorf("a read with the key in its address, which got no answer, said %v", err)
	}

	b = newBench(t)
	b.given = unfollowed(httpx.Client(time.Second))
	b.stored.set("company.url", "http://"+httpxtest.Refusing(t))
	if _, err := b.tool(t, "own", "ada", nil); failure(t, err).Outcome != module.Down || !strings.Contains(err.Error(), "no answer") {
		t.Errorf("a server that is not there said %v", err)
	}
	put := module.Request{Method: "PUT", URL: b.request("own").URL, As: "company", Writes: true}
	if _, err := b.Send(t.Context(), &put, For{}); failure(t, err).Unsure {
		t.Errorf("a write that never went out said %v", err)
	}
}

// TestAVendorThatAsksToWaitIsWaitedFor holds that a short wait is taken inside
// the call, that a long one is handed back, and that until it is over nobody
// else of the same account asks.
func TestAVendorThatAsksToWaitIsWaitedFor(t *testing.T) {
	b := newBench(t)
	b.vendor.answer = func(w http.ResponseWriter, _ seen, n int) {
		if n == 1 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
		}
		fmt.Fprint(w, `{}`)
	}
	if _, err := b.tool(t, "tell", "ada", map[string]any{"text": "x"}); err != nil {
		t.Errorf("a write the vendor asked to send later said %v", err)
	}
	if want := []time.Duration{7 * time.Second}; !slices.Equal(b.clock.waits, want) {
		t.Errorf("it waited %v, want %v", b.clock.waits, want)
	}

	b = newBench(t)
	busy := true
	b.vendor.answer = func(w http.ResponseWriter, r seen, _ int) {
		switch {
		case strings.HasSuffix(r.url, "/oauth/token"):
			fmt.Fprintf(w, `{"access_token": "access of %s", "expires_in": 86400}`, r.body)
		case busy:
			w.Header().Set("Retry-After", "86400")
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			fmt.Fprint(w, `{}`)
		}
	}
	b.stored.set("agent.refresh of bob", "refresh-of-bob")
	read := func(agent string) error {
		_, err := b.tool(t, "read", agent, map[string]any{"id": "1"})
		return err
	}
	if failed := failure(t, read("ada")); failed.Wait != 24*time.Hour {
		t.Errorf("a day's wait was handed back as %+v", failed)
	}
	before := len(b.vendor.requests())
	if failed := failure(t, read("ada")); failed.Outcome != module.Busy || failed.Status != 0 || failed.Wait != maxHold || len(b.vendor.requests()) != before {
		t.Errorf("the same agent asked again: %+v after %d requests more", failed, len(b.vendor.requests())-before)
	}
	busy = false
	if err := read("bob"); err != nil {
		t.Errorf("another agent, whom the vendor counts apart, said %v", err)
	}
	_ = b.clock.Wait(t.Context(), maxHold)
	if err := read("ada"); err != nil {
		t.Errorf("after the wait it said %v", err)
	}

	b = newBench(t)
	b.vendor.answer = func(w http.ResponseWriter, _ seen, _ int) { w.WriteHeader(http.StatusTooManyRequests) }
	_, err := b.tool(t, "list", "ada", nil)
	if failed := failure(t, err); failed.Outcome != module.Busy || failed.Wait != httpx.DefaultRetryAfter || len(b.vendor.requests()) != 1+b.limit.Retries {
		t.Errorf("a vendor that is busy for good said %+v after %d tries", failed, len(b.vendor.requests()))
	}
	if want := "GET https://api.desk.example/v1/tickets: 429, the vendor asks to wait for " + httpx.DefaultRetryAfter.String(); err.Error() != want {
		t.Errorf("it reads\n%v\nwant\n%s", err, want)
	}
}

// TestACallerThatLeavesEndsTheTries holds that nothing is sent for a caller
// that is gone, whatever the vendor's answer would have earned.
func TestACallerThatLeavesEndsTheTries(t *testing.T) {
	for _, status := range []int{http.StatusBadGateway, http.StatusTooManyRequests, http.StatusUnauthorized} {
		b := newBench(t)
		ctx, leave := context.WithCancel(t.Context())
		b.vendor.answer = func(w http.ResponseWriter, r seen, _ int) {
			if strings.HasSuffix(r.url, "/oauth/token") {
				fmt.Fprint(w, `{"access_token": "access"}`)
				return
			}
			leave()
			w.WriteHeader(status)
		}
		if _, err := b.Send(ctx, b.request("read"), For{Agent: "ada", Args: map[string]any{"id": "1"}}); err == nil {
			t.Errorf("a %d was no failure", status)
		}
		if n := len(b.vendor.requests()); n != 2 {
			t.Errorf("after a %d to a caller that left, the vendor had %d requests, want the fetch and the read", status, n)
		}
	}
}

// WHAT IS DRAWN IS WHAT IS SENT, but for what signs it: an administrator reads the one
// and allows the other. No secret stands in it, and to draw it sends nothing, not even
// for the credential.
func TestWhatIsDrawnIsWhatIsSent(t *testing.T) {
	args := map[string]any{"id": "7/8", "q": "late <", "text": "hi", "table": "a;b", "tags": []any{"x y", "z"}, "limit": 3.0, "page": 2.0}
	for name, c := range map[string]struct {
		as     string
		own    bool
		signed bool // in its address or its body, where it can't be told from the rest
	}{
		"read": {"agent", true, false}, "write": {"agent", true, false}, "search": {"company", false, false},
		"form": {"company", false, false}, "own": {"company", false, false}, "upload": {"company", false, false},
		"token": {"signed", true, false}, "open": {"nobody", false, false},
		"list": {"asked", false, true}, "tell": {"told", false, true}, "ping": {"told", false, true},
	} {
		b := newBench(t)
		drawn, err := b.Draw(t.Context(), b.request(name), For{Agent: "ada", Args: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := b.vendor.requests(); len(got) != 0 {
			t.Errorf("to draw %s sent %+v", name, got)
		}
		if drawn.As != c.as || drawn.Own != c.own {
			t.Errorf("%s is drawn as %q, in the agent's own name %v, want %q, %v", name, drawn.As, drawn.Own, c.as, c.own)
		}
		for _, secret := range []string{"key-of-the-company", "a-signing-secret", "refresh-of-an-agent"} {
			if strings.Contains(fmt.Sprintf("%+v", *drawn), secret) {
				t.Errorf("%s is drawn with a secret: %+v", name, *drawn)
			}
		}
		if _, err := b.tool(t, name, "ada", args); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		all := b.vendor.requests()
		sent := all[len(all)-1]
		if drawn.Method != sent.method || !c.signed && (drawn.Address != sent.url || drawn.Body != sent.body) {
			t.Errorf("%s is drawn as\n%s %s\n%s\nand sent as\n%s %s\n%s", name, drawn.Method, drawn.Address, drawn.Body, sent.method, sent.url, sent.body)
		}
		for header, v := range drawn.Header {
			if sent.header.Get(header) != v {
				t.Errorf("%s is drawn with %s %q, and sent with %q", name, header, v, sent.header.Get(header))
			}
		}
	}

	b := newBench(t)
	drawn, err := b.Draw(t.Context(), b.request("upload"), For{Agent: "ada", Args: args})
	if err != nil || len(drawn.Header) != 2 || drawn.Header["X-Note"] != "a;b" {
		t.Errorf("the headers of its own are drawn as %v, %v", drawn, err)
	}
	if drawn, err = b.Draw(t.Context(), b.request("list"), For{Agent: "ada", Args: args}); err != nil ||
		drawn.Address != "https://api.desk.example/v1/tickets?all=1&page=2&tag=x+y&tag=z" {
		t.Errorf("a query whose key is left out is drawn as %+v, %v", drawn, err)
	}
	if _, err := b.Draw(t.Context(), b.request("read"), For{Agent: "ada"}); err == nil {
		t.Error("a request without what it needs was drawn")
	}
}
