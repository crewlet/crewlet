package door

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailread"
)

// TestADomainThatLooksLikeOursIsSeen tries the ways to pass for example.com, and names that
// only share something with it.
func TestADomainThatLooksLikeOursIsSeen(t *testing.T) {
	t.Parallel()
	own := []string{"example.com", "acme.org", "not a domain"}
	for _, like := range []string{
		"exarnple.com", "examp1e.com", "exampie.com", "exmaple.com", "examplle.com", "exampl.com", "exbmple.com", // signs
		"example.net", "example.co.uk", "acme.net", // another ending
		"example-billing.com", "examplebilling.com", "my-example.com", "ex-ample.com", "acme-help.com", "ac-me.com", // a part of a name
		"example.com.customer.net", "acme.customer.net", // a name below another's
		"xn--exmple-cua.com",     // with an accent on the a
		"xn--exampl-8of.com",     // with a Cyrillic e
		"agents-example-com.net", // with other signs between
	} {
		if !resembles(like, own) {
			t.Errorf("%s does not look like one of ours", like)
		}
	}
	for _, other := range []string{
		"example.com", "mail.example.com", "acme.org", // are ours
		"customer.example", "gmail.com", "sample.com", "exam.com", "acne.com", "acmes.com", "maple.com", "notadomain.com",
	} {
		if resembles(other, own) {
			t.Errorf("%s looks like one of ours", other)
		}
	}
}

// TestEveryOddSignIsTold: what mailread finds odd reaches the check in words, and so does
// what mailproof saw beside the writer.
func TestEveryOddSignIsTold(t *testing.T) {
	t.Parallel()
	for _, kind := range signKinds(t) {
		if oddities[kind] == "" {
			t.Errorf("nothing says what %s is", kind)
		}
	}
	for kind := range oddities {
		if !kind.Valid() {
			t.Errorf("%s is no sign of mailread's", kind)
		}
	}

	proof := mailproof.Result{
		Writer: address("tom@examp1e.com"), Shown: address("jane@example.com"),
		Sender: address("list@customer.example"), ReplyTo: address("eve@customer.example"),
	}
	m := mailread.Message{
		Header: mailread.Header{To: []mailread.Recipient{{Address: address("victim@customer.example")}}},
		Signs: []mailread.Sign{
			{Kind: mailread.SignTiny, Count: 3, Example: "obey"}, {Kind: mailread.SignSecondSubject, Count: 1},
			{Kind: "something_new", Count: 2},
		},
	}
	want := []email.Fact{
		{Name: "a writer whose domain looks like one of the company's own", Value: "examp1e.com"},
		{Name: "another address in the writer's name", Value: "jane@example.com"},
		{Name: "a Sender line with another address than the writer's", Value: "list@customer.example"},
		{Name: "a Reply-To line with another address than the writer's", Value: "eve@customer.example"},
		{Name: "To and Cc name nobody at the company"},
		{Name: "a mail server that gives itself no proper name"},
		{Name: "text in letters of a pixel or two, 3 times", Value: "obey"},
		{Name: "a second subject"},
		{Name: "something new, 2 times"},
	}
	if got := facts(proof, "localhost", m, domain, []string{"example.com"}); !reflect.DeepEqual(got, want) {
		t.Errorf("the check is told\n%+v\nwant\n%+v", got, want)
	}
}

// TestAnHonestEmailHasNoFacts: a check that hears of something odd in every email hears it
// of none.
func TestAnHonestEmailHasNoFacts(t *testing.T) {
	t.Parallel()
	proof := mailproof.Result{Writer: address("tom@customer.example")}
	for what, to := range map[string][]mailread.Recipient{
		"the agent":                              {{Address: address("tina@customer.example")}, {Address: address("maya@" + domain)}},
		"the company's address that forwards it": {{Address: address("help@example.com")}},
	} {
		m := mailread.Message{Header: mailread.Header{Cc: to}}
		if got := facts(proof, "mail.customer.example", m, domain, []string{"example.com"}); len(got) != 0 {
			t.Errorf("written to %s, it is odd: %+v", what, got)
		}
	}
}

// signKinds are all the signs that mailread has, by its source: it names them nowhere else.
func signKinds(t *testing.T) (kinds []mailread.SignKind) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "../mailread/message.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	ast.Inspect(file, func(n ast.Node) bool {
		if v, ok := n.(*ast.ValueSpec); ok && len(v.Names) == 1 && len(v.Values) == 1 {
			if of, ok := v.Type.(*ast.Ident); ok && of.Name == "SignKind" {
				name, err := strconv.Unquote(v.Values[0].(*ast.BasicLit).Value)
				if err != nil {
					t.Fatal(err)
				}
				kinds = append(kinds, mailread.SignKind(name))
			}
		}
		return true
	})
	if len(kinds) < 10 || slices.ContainsFunc(kinds, func(k mailread.SignKind) bool { return !k.Valid() || strings.Contains(string(k), " ") }) {
		t.Fatalf("the signs of mailread are read as %v", kinds)
	}
	return kinds
}
