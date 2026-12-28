package ask

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// clubs is the made-up club with a program that looks it up as whoever of the company signed
// in there, and does the same at its bar.
func clubs(t *testing.T) *module.Definition {
	t.Helper()
	file, products := moduletest.Unbundled(moduletest.Clubs())
	products["club_bar"] = bytes.Replace(products["club_bar"], []byte("  check:\n    get: \"{base.url}/api/bar\"\n"), []byte("  check: {by: program}\n"), 1)
	d, err := module.ParseAll([]byte(strings.NewReplacer(
		"\nhosts:", "\nprogram: {protocol: 1}\nhosts:",
		"{label: Club}", "{label: Club, by: program}",
		"  check:\n    get: \"{company.url}/api/club\"\n    keeps: {club: name}\n", "  check: {by: program}\n",
	).Replace(string(file))), products)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// club is a bench of the club itself.
func club(t *testing.T) *bench {
	t.Helper()
	b := benchFor(t, clubs(t))
	b.stored = map[string]any{"company.client_id": "crewlet", "company.client_secret": "the-secret-of-the-app"}
	b.signIn = signedIn("first")
	b.answer = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"signed":%q}`, r.Header.Get("Authorization"))
	}
	return b
}

// signedIn is a sign-in with this id, whose token names it.
func signedIn(id string) *call.SignIn {
	return &call.SignIn{ID: id, Token: func(context.Context) (string, error) { return "the-token-of-the-" + id, nil }}
}

// A PROGRAM IS TOLD THAT SOMEBODY SIGNED IN, as of a secret, and its requests go out with
// that. It is told of nobody where nobody did, and where the vendor takes that sign-in no
// longer.
func TestAProgramIsToldThatSomebodySignedIn(t *testing.T) {
	const without = `{"url":"https://club.example.com","client_id":"crewlet","client_secret":true`
	over := signedIn("last")
	over.Over = &call.Over{Says: "revoked"}
	for name, c := range map[string]struct {
		in   *call.SignIn
		want string
	}{
		"somebody did":  {signedIn("first"), without + `,"token":true}`},
		"nobody did":    {nil, without + `}`},
		"it is no more": {over, without + `}`},
	} {
		b := club(t)
		b.signIn = c.in
		var asked struct{ Company json.RawMessage }
		var reply asktest.Reply
		if _, err := b.company(t, nil, func(ctx context.Context, q asktest.Question) (_ any, err error) {
			err = q.Into(&asked)
			if c.in != nil && c.in.Over == nil {
				reply, err = q.Get(ctx, "https://club.example.com/api/club", "company")
			}
			return CompanyAnswer{}, err
		}); err != nil {
			t.Fatalf("where %s: %v", name, err)
		}
		same(t, "where "+name+", what the company gave", asked.Company, c.want)
		if want := `{"signed":"Bearer ` + call.Withheld + `"}`; c.in != nil && c.in.Over == nil && reply.Body != want {
			t.Errorf("the program reads %s, want %s", reply.Body, want)
		}
		if got := b.requests(); (got != "") != strings.HasSuffix(got, "Bearer the-token-of-the-first") {
			t.Errorf("where %s, the vendor got %q", name, got)
		}
	}
}

// NOT KNOWING WHETHER SOMEBODY SIGNED IN IS NO ANSWER: a program that was told of nobody
// would say so to the company.
func TestASignInThatCannotBeReadAsksNothing(t *testing.T) {
	b := club(t)
	b.signIn, b.unread = nil, errors.New("the store is away")
	_, err := b.company(t, nil, func(context.Context, asktest.Question) (any, error) {
		t.Error("the program was asked")
		return CompanyAnswer{}, nil
	})
	if !errors.Is(err, b.unread) || !strings.Contains(err.Error(), "company.token") {
		t.Errorf("it says %v", err)
	}
}

// WHAT A PROGRAM REMEMBERS IT LEARNT AS WHOEVER SIGNED IN, for its module's products too: a
// sign-in that takes that one's place has it begin with nothing, and a new token does not.
func TestAProgramForgetsWhenSomebodySignsInAnew(t *testing.T) {
	bar := benchFor(t, clubs(t).Product("club_bar"))
	bar.stored = map[string]any{"base.client_id": "crewlet", "base.client_secret": "the-secret-of-the-app"}
	for name, b := range map[string]*bench{"the club": club(t), "its bar": bar} {
		with := func(in *call.SignIn) uint64 {
			t.Helper()
			b.signIn = in
			q, err := b.question(t.Context(), DoCompany, 0)
			if err != nil {
				t.Fatal(err)
			}
			return q.with
		}
		first := with(signedIn("first"))
		renewed := signedIn("first")
		renewed.Token = func(context.Context) (string, error) { return "another-token", nil }
		if with(renewed) != first {
			t.Errorf("%s: a renewed token counts as another sign-in", name)
		}
		if with(signedIn("second")) == first || with(nil) == first {
			t.Errorf("%s: another sign-in, or none, counts as the first", name)
		}
	}
}
