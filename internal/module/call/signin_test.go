package call

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// person is somebody's sign-in, as the engine keeps it: the vendor takes the last of its
// tokens and no other.
type person struct {
	id      string
	tokens  int
	refused []string
	over    *Over
	fails   error
	nobody  bool
}

func (p *person) token() string { return fmt.Sprintf("%s-token-%d", p.id, p.tokens) }

func (p *person) signIn(context.Context) (*SignIn, error) {
	if p.nobody {
		return nil, p.fails
	}
	return &SignIn{
		ID: p.id, Over: p.over,
		Token: func(context.Context) (string, error) { return p.token(), p.fails },
		Refused: func(_ context.Context, token string) {
			p.refused = append(p.refused, token)
			p.tokens++
		},
	}, nil
}

// clubs is the bench of a club with its products, whose vendor takes only the last token of
// whoever signed in there.
func clubs(t *testing.T) (b *bench, products map[string]*Caller, ada *person) {
	t.Helper()
	d, err := module.ParseAll(moduletest.Unbundled(moduletest.Clubs()))
	if err != nil {
		t.Fatal(err)
	}
	b, ada = benchFor(t, d, map[string]any{"company.client_id": "crewlet", "company.client_secret": "secret-of-the-app"}), &person{id: "ada"}
	b.signIn = ada.signIn
	products = map[string]*Caller{}
	for _, p := range d.Products {
		c, err := New(Options{Definition: p, Connection: p.Name, Stored: (&stored{}).get, Base: b.Caller, HTTP: b.http})
		if err != nil {
			t.Fatal(err)
		}
		c.now, c.pause, c.limit.Wait = b.now, b.pause, b.limit.Wait
		products[p.Name] = c
	}
	b.vendor.answer = func(w http.ResponseWriter, r seen, _ int) {
		if r.header.Get("Authorization") != "Bearer "+ada.token() {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprintf(w, `{"error": "no such token: %s"}`, r.header.Get("Authorization"))
			return
		}
		fmt.Fprint(w, `{"members": [{"name": "Cleo"}]}`)
	}
	return b, products, ada
}

// A REQUEST GOES OUT AS WHOEVER SIGNED IN. One whose token the vendor no longer takes goes
// out once more with the next, and no answer shows either.
func TestARequestGoesOutAsWhoeverSignedIn(t *testing.T) {
	b, products, ada := clubs(t)
	if _, err := b.tool(t, "members", "", nil); err != nil || len(ada.refused) != 0 {
		t.Fatalf("a request with a token that is good: %v, %v refused", err, ada.refused)
	}

	was := b.vendor.answer
	ended := func(w http.ResponseWriter, r seen, n int) {
		if n == 1 {
			ada.tokens++ // the vendor ended the last one
		}
		was(w, r, n)
	}
	for name, ask := range map[string]func() error{
		"the club": func() error { _, err := b.tool(t, "members", "", nil); return err },
		"its bar": func() error {
			c := products["club_bar"]
			_, err := c.Send(t.Context(), &c.def.Tools[0].Request, For{Args: map[string]any{"member": "7"}})
			return err
		},
	} {
		before, sent := len(ada.refused), len(b.vendor.requests())
		first := true
		b.vendor.answer = func(w http.ResponseWriter, r seen, n int) {
			if first {
				first, n = false, 1
			}
			ended(w, r, n)
		}
		if err := ask(); err != nil {
			t.Fatalf("%s with a token that had ended: %v", name, err)
		}
		if n := len(b.vendor.requests()) - sent; n != 2 || len(ada.refused) != before+1 {
			t.Errorf("%s took %d requests, and %d tokens were given back", name, n, len(ada.refused)-before)
		}
	}

	// WHOM IT NEVER TAKES IS TOLD ONCE MORE AND NOT AGAIN.
	sent := len(b.vendor.requests())
	b.vendor.answer = func(w http.ResponseWriter, r seen, _ int) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprintf(w, `{"error": "no such token: %s"}`, strings.TrimPrefix(r.header.Get("Authorization"), "Bearer "))
	}
	_, err := b.tool(t, "members", "", nil)
	no := failure(t, err)
	if !no.SignIn || no.Outcome != module.Refused || no.Says != "no such token: "+Withheld {
		t.Errorf("a sign-in the vendor doesn't take is told as %+v", no)
	}
	if n := len(b.vendor.requests()) - sent; n != 2 {
		t.Errorf("it was asked %d times", n)
	}
}

// A REQUEST IS SIGNED WITH ONE TOKEN THROUGHOUT, though there is another by the time a second
// part of it names the sign-in.
func TestEveryPartOfARequestHasTheSameToken(t *testing.T) {
	twice := strings.Replace(moduletest.Club, `{Authorization: "Bearer {company.token}"}`,
		`{Authorization: "Bearer {company.token}", X-Member: "{company.token}"}`, 1)
	b, n := benchOf(t, twice, map[string]any{"company.client_id": "crewlet"}), 0
	b.signIn = func(context.Context) (*SignIn, error) {
		return &SignIn{ID: "ada", Token: func(context.Context) (string, error) {
			n++
			return fmt.Sprintf("token-%d", n), nil
		}}, nil
	}
	if _, err := b.tool(t, "members", "", nil); err != nil {
		t.Fatal(err)
	}
	for _, r := range b.vendor.requests() {
		if one, two := r.header.Get("Authorization"), r.header.Get("X-Member"); two == "" || one != "Bearer "+two {
			t.Errorf("a request went out with %q and %q", one, two)
		}
	}
}

// WITH A SIGN-IN THAT IS NO GOOD NOTHING IS SENT, and what is told of it says who can help:
// a person where it is over, and nobody where the vendor may be there the next time.
func TestWithoutASignInNothingIsSent(t *testing.T) {
	b, products, ada := clubs(t)
	ask := func() error {
		_, err := b.tool(t, "members", "", nil)
		return err
	}
	tab := func() error {
		c := products["club_bar"]
		_, err := c.Send(t.Context(), &c.def.Tools[0].Request, For{Args: map[string]any{"member": "7"}})
		return err
	}

	ada.nobody = true
	if missing, ok := errors.AsType[*module.Missing](ask()); !ok || missing.Place != "company.token" {
		t.Errorf("nobody signed in: %+v", missing)
	}
	if missing, ok := errors.AsType[*module.Missing](tab()); !ok || missing.Place != "base.token" {
		t.Errorf("nobody signed in to the club, told by its bar: %+v", missing)
	}
	ada.fails = errors.New("the store is away")
	if err := ask(); !errors.Is(err, ada.fails) {
		t.Errorf("whether somebody did can't be read: %v", err)
	}

	ada.nobody, ada.fails = false, errors.New("the vendor is away")
	if no := failure(t, ask()); no.Outcome != module.Down || !no.SignIn || !errors.Is(no, ada.fails) {
		t.Errorf("no token just now: %+v", no)
	}
	over := &Over{Says: "invalid_grant: who?"}
	for name, set := range map[string]func(){
		"found over":               func() { ada.over, ada.fails = over, nil },
		"over as it was asked for": func() { ada.over, ada.fails = nil, fmt.Errorf("renewing it: %w", over) },
	} {
		set()
		err := ask()
		no := failure(t, err)
		if no.Outcome != module.Refused || !no.SignIn || no.OfBase || no.Says != over.Says || !errors.Is(no, over) {
			t.Errorf("%s: %+v", name, no)
		}
		if a := Unissued(err); a == nil || a.Status != http.StatusUnauthorized {
			t.Errorf("%s: a program reads it as %+v", name, a)
		}
		if of := failure(t, tab()); !of.OfBase || !of.SignIn || of.Outcome != module.Refused {
			t.Errorf("%s: the bar tells it as %+v", name, of)
		}
	}
	if sent := b.vendor.requests(); len(sent) != 0 {
		t.Errorf("%d requests went out", len(sent))
	}
	shop := products["club_shop"]
	if missing, ok := errors.AsType[*module.Missing](func() error {
		_, err := shop.Send(t.Context(), &shop.def.Tools[0].Request, For{})
		return err
	}()); !ok || missing.Place != "company.session" {
		t.Errorf("the shop, which nobody signed in to for itself: %+v", missing)
	}
}

// WHAT IS REMEMBERED OF A SIGN-IN IS OF THAT ONE: a credential fetched with it serves on
// while its token is renewed, and is fetched anew once somebody else signed in.
func TestAFetchedCredentialIsOfOneSignIn(t *testing.T) {
	b, _, ada := clubs(t)
	d, err := module.Parse([]byte(strings.NewReplacer(
		"    club: {label: Club}\n", "    club: {label: Club}\n    pass: {secret: true, issued: {post: \"{company.url}/api/passes\", as: company, value: pass, lasts: 1h}}\n",
		"auth:\n", "auth:\n  gate: {headers: {X-Pass: \"{company.pass}\"}}\n",
		"    about: Who is in the club.\n    as: company\n", "    about: Who is in the club.\n    as: gate\n",
	).Replace(moduletest.Club)))
	if err != nil {
		t.Fatal(err)
	}
	b.Caller, err = New(Options{Definition: d, Connection: "club", Stored: b.stored.get, HTTP: b.http, SignIn: ada.signIn})
	if err != nil {
		t.Fatal(err)
	}
	given := 0
	b.vendor.answer = func(w http.ResponseWriter, r seen, _ int) {
		if strings.HasSuffix(r.url, "/api/passes") {
			given++
			fmt.Fprintf(w, `{"pass": "pass-%d"}`, given)
			return
		}
		fmt.Fprint(w, `{"members": []}`)
	}
	var passes []string
	for _, change := range []func(){
		func() {}, func() { ada.tokens++ }, func() { ada.id = "bob" }, func() {},
	} {
		change()
		if _, err := b.tool(t, "members", "", nil); err != nil {
			t.Fatal(err)
		}
		all := b.vendor.requests()
		passes = append(passes, all[len(all)-1].header.Get("X-Pass"))
	}
	if want := []string{"pass-1", "pass-1", "pass-2", "pass-2"}; !slices.Equal(passes, want) {
		t.Errorf("the requests went out with %v, not %v", passes, want)
	}
}

// A TOOL SERVER THAT NO LONGER TAKES THE PERSON'S TOKEN is asked once more with the next, within
// the session its client has: only another person's sign-in makes it another server.
func TestAServerIsAskedWithThePersonsNextToken(t *testing.T) {
	d, err := module.Parse([]byte(strings.Replace(moduletest.Club, "\nagent:\n", "\nagent:\n  servers:\n    all: {url: \"{company.url}/mcp\", as: company}\n", 1)))
	if err != nil {
		t.Fatal(err)
	}
	b, ada := benchFor(t, d, map[string]any{"company.client_id": "crewlet", "company.client_secret": "secret-of-the-app"}), &person{id: "ada"}
	b.signIn = ada.signIn
	server := func() Server {
		t.Helper()
		s, err := b.Server(t.Context(), &d.Agent.Servers[0], "bo")
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	b.vendor.answer = func(w http.ResponseWriter, r seen, _ int) {
		if r.header.Get("Authorization") != "Bearer ada-token-1" {
			w.WriteHeader(http.StatusUnauthorized)
		}
	}
	first := server()
	status, _, err := post(t, first)
	if err != nil || status != http.StatusOK || len(b.vendor.requests()) != 2 || !slices.Equal(ada.refused, []string{"ada-token-0"}) {
		t.Errorf("with a token that had ended it answers %d (%v) after %d requests, and %q were given back", status, err, len(b.vendor.requests()), ada.refused)
	}
	if server() != first {
		t.Error("the next token makes it another server, whose session begins anew")
	}
	b.signIn = (&person{id: "cleo"}).signIn
	if server() == first {
		t.Error("another person's sign-in is asked for with the first one's session")
	}
}
