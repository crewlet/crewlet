package ask

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// mail is a bench of the made-up suite's product whose agents its program makes accounts,
// with each old text of replace a new one.
func mail(t *testing.T, replace ...string) *bench {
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
	b := benchFor(t, d.Product("suite_mail"))
	b.stored = map[string]any{"base.account": "acme", "base.region": "us", "base.key": "the-key-of-the-suite", "company.domain": "acme.example"}
	b.answer = func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sessions") {
			fmt.Fprintf(w, `{"token":"a-session-for-%d"}`, len(r.Header.Get("X-Key")))
			return
		}
		fmt.Fprintf(w, `{"signed":%q,"with":%q}`, r.Header.Get("Authorization"), "the-key-of-the-suite")
	}
	return b
}

// A PRODUCT'S PROGRAM IS TOLD WHICH PRODUCT IT IS ASKED FOR, and what the company answered
// where its module is connected, as of its own: every answer, and of a secret only that
// there is one.
func TestAProductsQuestionSaysWhatItRestsOn(t *testing.T) {
	b := mail(t)
	var asked json.RawMessage
	var read string
	if _, err := b.company(t, nil, func(ctx context.Context, q asktest.Question) (any, error) {
		asked = q.Raw
		reply, err := q.Post(ctx, "https://mail-us.suite.example.com/v1/search", "company", map[string]string{"account": "acme"}, nil)
		read = reply.Body
		return CompanyAnswer{}, err
	}); err != nil {
		t.Fatal(err)
	}
	same(t, "the question", asked, `{"do":"company","now":"2026-12-27T05:00:00Z","until":"2026-12-27T05:01:00Z",
		"module":{"name":"suite","version":"1.0.0"},"product":"suite_mail","connection":"meter_eu","test":true,
		"company":{"domain":"acme.example"},"base":{"account":"acme","region":"us","region.host":"us","key":true}}`)
	if want := `{"signed":"Bearer ` + call.Withheld + `","with":"` + call.Withheld + `"}`; read != want {
		t.Errorf("the program reads %s, want %s", read, want)
	}
	if got := b.requests(); !strings.HasPrefix(got, "POST https://api.suite.example.com/v1/sessions") ||
		!strings.HasSuffix(got, "Bearer a-session-for-20") {
		t.Errorf("the vendor got\n%s", got)
	}
}

// WHAT A PRODUCT KEEPS IS ITS OWN: nothing it finds is sealed among what the company gave
// the module, which every other product reads.
func TestAProductKeepsNothingAtItsModule(t *testing.T) {
	// Where the module's own part of the program brings a value, that is not this one's either.
	const session, check = "    session:\n", "  check:\n    get: https://api.suite.example.com/v1/accounts/{company.account}\n"
	for place, b := range map[string]*bench{
		"base.session": mail(t),
		"base.found":   mail(t, session, "    found: {label: Found, by: program}\n"+session, check, "  check: {by: program}\n"),
	} {
		sealed := &vault{}
		_, err := b.company(t, sealed.keep, func(ctx context.Context, q asktest.Question) (any, error) {
			_, err := q.Post(ctx, "https://mail-us.suite.example.com/v1/search", "company", nil, map[string]string{place: "with"})
			return nil, err
		})
		if run := failed(t, err); !strings.HasPrefix(run.Why, `"`+place+`" is no value the program brings`) {
			t.Errorf("it says %q", run.Why)
		}
		if got := b.requests(); got != "" || len(sealed.what) > 0 {
			t.Errorf("the vendor got %s, and the engine kept %v", got, sealed.what)
		}
	}
}

// WHAT A PROGRAM REMEMBERS IT LEARNT WITH THE MODULE'S KEY TOO, so another key there has it
// begin with nothing.
func TestAProductForgetsWhenItsModulesKeyIsAnother(t *testing.T) {
	b := mail(t)
	with := func() uint64 {
		t.Helper()
		q, err := b.question(t.Context(), DoCompany, 0)
		if err != nil {
			t.Fatal(err)
		}
		return q.with
	}
	was := with()
	if with() != was {
		t.Error("the same answers count as others")
	}
	b.stored["base.key"] = "another-key"
	if with() == was {
		t.Error("another key of the module's counts as the same")
	}
}
