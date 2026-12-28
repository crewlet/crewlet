package call

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// suite is the made-up module with products, and what sends its requests.
type suite struct {
	*bench
	products map[string]*Caller
}

// newSuite is the module as its files stand, but for each old text that replace says is new.
func newSuite(t *testing.T, replace ...string) *suite {
	t.Helper()
	bundle := moduletest.Suite()
	for i := 0; i < len(replace); i += 2 {
		if strings.Count(bundle, replace[i]) != 1 {
			t.Fatalf("%q stands %d times in the suite", replace[i], strings.Count(bundle, replace[i]))
		}
		bundle = strings.Replace(bundle, replace[i], replace[i+1], 1)
	}
	d, err := module.ParseAll(moduletest.Unbundled(bundle))
	if err != nil {
		t.Fatal(err)
	}
	s := &suite{bench: benchFor(t, d, map[string]any{"company.account": "acme", "company.key": "key-of-the-company"}), products: map[string]*Caller{}}
	for _, p := range d.Products {
		own := &stored{values: map[string]any{"company.domain": "acme.example", "agent.token": "token-of-an-agent"}}
		c, err := New(Options{Definition: p, Connection: p.Name, Stored: own.get, Base: s.Caller, HTTP: s.http})
		if err != nil {
			t.Fatal(err)
		}
		c.now, c.pause, c.limit.Wait = s.now, s.pause, s.limit.Wait
		s.products[p.Name] = c
	}
	return s
}

// search is what mail's program sends as the company.
func (s *suite) search(t *testing.T) error {
	t.Helper()
	_, err := s.products["suite_mail"].Pass(t.Context(), Passed{Method: http.MethodPost, URL: "https://mail-eu.suite.example.com/v1/search", As: "company"})
	return err
}

// sessions answers a fetch of the company's session with one of its own count, and
// refuses every other request whose session is not the last one.
func sessions(given *int) func(http.ResponseWriter, seen, int) {
	return func(w http.ResponseWriter, r seen, _ int) {
		switch {
		case strings.HasSuffix(r.url, "/v1/sessions"):
			*given++
			fmt.Fprintf(w, `{"token": "session-%d"}`, *given)
		case r.header.Get("Authorization") != fmt.Sprintf("Bearer session-%d", *given):
			w.WriteHeader(http.StatusUnauthorized)
		default:
			fmt.Fprint(w, `{}`)
		}
	}
}

// A PRODUCT SIGNS IN WITH WHAT THE COMPANY GAVE ITS MODULE, which is asked for once and
// held there, for every product that uses it.
func TestAProductSignsInAsItsModuleDoes(t *testing.T) {
	s, given := newSuite(t), 0
	s.vendor.answer = sessions(&given)
	for range 2 {
		if err := s.search(t); err != nil {
			t.Fatal(err)
		}
	}
	got := s.vendor.requests()
	if given != 1 || got[0].header.Get("X-Key") != "key-of-the-company" || got[0].body != `{"account":"acme"}` {
		t.Fatalf("the session was asked for %d times, first with %+v", given, got[0])
	}
	if n := len(s.fetches.held); n != 1 || len(s.products["suite_mail"].fetches.held) != 0 {
		t.Errorf("the module holds %d sessions, and the product %d", n, len(s.products["suite_mail"].fetches.held))
	}
	// One that the vendor ended meanwhile, and one asked for with a key replaced since.
	given++
	if err := s.search(t); err != nil || given != 3 {
		t.Errorf("a session that had ended left %v, after %d", err, given)
	}
	s.stored.set("company.key", "key-replaced")
	if err := s.search(t); err != nil || given != 4 {
		t.Errorf("with another key: %v, after %d sessions", err, given)
	}
}

// WHAT A PRODUCT FETCHES WITH ITS MODULE'S KEY is another credential once the key is another,
// though nothing of the product's own changed.
func TestAProductFetchesAgainWithAnotherKeyOfItsModules(t *testing.T) {
	const hosts, agents, costs = "hosts: [ads.suite.example.com]\n",
		"    headers: {X-Account: \"{base.account}\", Authorization: \"Bearer {agent.token}\"}\n",
		"    get: https://ads.suite.example.com/v1/costs/{args.month}\n"
	s, given := newSuite(t, hosts, hosts+"\ncompany:\n  keeps:\n    ticket: {secret: true, issued: {post: https://ads.suite.example.com/v1/tickets, "+
		"as: signed, value: token, lasts: 1h}}\n",
		agents, agents+"  signed: {headers: {X-Key: \"{base.key}\"}}\n  company: {headers: {Authorization: \"Bearer {company.ticket}\"}}\n",
		costs, costs+"    as: company\n"), 0
	s.vendor.answer = func(w http.ResponseWriter, r seen, _ int) {
		if strings.HasSuffix(r.url, "/v1/tickets") {
			given++
			fmt.Fprintf(w, `{"token": "ticket-%d"}`, given)
			return
		}
		fmt.Fprint(w, `{}`)
	}
	ads := s.products["suite_ads"]
	for i, key := range []string{"key-of-the-company", "key-of-the-company", "key-replaced"} {
		s.stored.set("company.key", key)
		if _, err := ads.Send(t.Context(), &ads.def.Tools[0].Request, For{Agent: "ada", Args: map[string]any{"month": "2026-11"}}); err != nil {
			t.Fatal(err)
		}
		if want := 1 + i/2; given != want {
			t.Errorf("after request %d with %s a ticket was fetched %d times, want %d", i+1, key, given, want)
		}
	}
}

// WHAT IS MISSING OR REFUSED THERE IS THE MODULE'S OWN, and said so: nothing on the
// product's form puts it right.
func TestWhatAProductLacksOfItsModuleIsTheModules(t *testing.T) {
	s, given := newSuite(t), 0
	s.vendor.answer = func(w http.ResponseWriter, r seen, n int) {
		if strings.HasSuffix(r.url, "/v1/sessions") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		sessions(&given)(w, r, n)
	}
	no := failure(t, s.search(t))
	if !no.OfBase || no.Outcome != module.Forbidden || !strings.HasSuffix(no.Address, "/v1/sessions") {
		t.Errorf("a refused session is told as %+v", no)
	}
	// THE MODULE HEARS THE SAME NO, held for whoever asks next, as one of its own.
	issued, place, _ := s.def.Issued("company.session")
	_, _, err := s.fetch(t.Context(), For{}, place, issued, use{needs: aRequest})
	if no := failure(t, err); no.OfBase || no.Outcome != module.Forbidden {
		t.Errorf("the module itself is told of its refused session as %+v", no)
	}
	s.stored.set("company.key", nil)
	missing, ok := errors.AsType[*module.Missing](s.search(t))
	if !ok || missing.Place != "base.key" || !missing.OfBase() {
		t.Errorf("a key nobody gave is told as %+v", missing)
	}
	// ITS OWN ARE ITS OWN.
	s.vendor.answer = func(w http.ResponseWriter, r seen, _ int) { w.WriteHeader(http.StatusForbidden) }
	ads := s.products["suite_ads"]
	_, err = ads.Send(t.Context(), &ads.def.Tools[0].Request, For{Agent: "ada", Args: map[string]any{"month": "2026-11"}})
	if no := failure(t, err); no.OfBase || no.Outcome != module.Forbidden {
		t.Errorf("a no of the product's own vendor is told as %+v", no)
	}
	if got := s.vendor.requests(); got[len(got)-1].header.Get("X-Account") != "acme" {
		t.Errorf("the company's account stands in no header: %v", got[len(got)-1].header)
	}
}

// A KEY OF ITS MODULE'S THAT THE PRODUCT'S OWN VENDOR DOESN'T TAKE is put right where it was
// typed. What the key may not do there, and a key of the product's own, are the product's.
func TestARefusedKeyIsWhoseItIs(t *testing.T) {
	s, status := newSuite(t), http.StatusUnauthorized
	s.vendor.answer = func(w http.ResponseWriter, r seen, _ int) {
		if strings.HasSuffix(r.url, "/v1/sessions") {
			fmt.Fprint(w, `{"token": "session"}`)
			return
		}
		w.WriteHeader(status)
	}
	mail := s.products["suite_mail"]
	sent := func(as string) *Error {
		t.Helper()
		r := mail.def.Tools[0].Request
		r.As = as
		_, err := mail.Send(t.Context(), &r, For{Agent: "ada", Args: map[string]any{"to": "bob", "text": "Hello"}})
		return failure(t, err)
	}
	if no := sent("company"); !no.OfBase || no.Outcome != module.Refused {
		t.Errorf("a session that the product's vendor refuses is told as %+v", no)
	}
	if no := sent("agent"); no.OfBase || no.Outcome != module.Refused {
		t.Errorf("an agent's own token that it refuses is told as %+v", no)
	}
	status = http.StatusForbidden
	if no := sent("company"); no.OfBase || no.Outcome != module.Forbidden {
		t.Errorf("a session that may not send is told as %+v", no)
	}
}

// NO REQUEST OF A PRODUCT'S GOES OUT WITHOUT ITS MODULE: a caller made with a half of the
// two would find that out where a request is already on its way.
func TestAProductsCallerHasItsModules(t *testing.T) {
	s := newSuite(t)
	for name, o := range map[string]Options{
		"a product alone":        {Definition: s.def.Products[0]},
		"a module above nothing": {Definition: s.def, Base: s.Caller},
	} {
		o.Connection, o.Stored = "it", s.stored.get
		if _, err := New(o); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
}
