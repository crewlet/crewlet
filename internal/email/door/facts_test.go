package door

import (
	"reflect"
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
		"exarnple.com", "examp1e.com", "exampie.com", "3xamp1e.com", "exmaple.com", "examplle.com", "exampl.com", "exbmple.com", // signs
		"example.net", "example.co.uk", "acme.net", // another ending
		"example-billing.com", "examplebilling.com", "my-example.com", "ex-ample.com", "acme-help.com", "ac-me.com", // a part of a name
		"example.com.customer.net", "acme.customer.net", // a name below another's
		"xn--xmple-rqa5d.com",    // with an accent on the e, and one on the a
		"xn--ml-6kctd8d6a.com",   // with Cyrillic letters for five of the seven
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

// TestEveryOddSignIsTold: what mailread finds odd reaches the check in words, one that this
// package has none for in mailread's own, and so does what mailproof saw beside the writer.
func TestEveryOddSignIsTold(t *testing.T) {
	t.Parallel()
	for kind := range oddities {
		if !kind.Valid() {
			t.Errorf("%s is no sign of mailread's", kind)
		}
	}

	proof := mailproof.Result{
		Writer: address("tom@examp1e.com"), Shown: address("jane@example.com"),
		Sender: address("list@customer.example"), ReplyTo: address("eve@customer.example"),
		Unproven: []mailproof.Line{mailproof.LineContentType, mailproof.LineDate},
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
		{Name: leftOpen},
		{Name: "a mail server that gives itself no proper name"},
		{Name: "text in letters of a pixel or two, 3 times", Value: "obey"},
		{Name: "a second subject"},
		{Name: "something new, 2 times"},
	}
	if got := facts(proof, "localhost", m, []string{"example.com"}); !reflect.DeepEqual(got, want) {
		t.Errorf("the check is told\n%+v\nwant\n%+v", got, want)
	}
}

// TestAnHonestEmailHasNoFacts: a check that hears of something odd in every email hears it
// of none.
func TestAnHonestEmailHasNoFacts(t *testing.T) {
	t.Parallel()
	for what, to := range map[string][]mailread.Recipient{
		"the agent":                              {{Address: address("tina@customer.example")}, {Address: address("maya@" + domain)}},
		"the company's address that forwards it": {{Address: address("help@example.com")}},
	} {
		// Many a signature is not over these two, and none of them changes a word.
		proof := mailproof.Result{Writer: address("tom@customer.example"), Unproven: []mailproof.Line{mailproof.LineDate, mailproof.LineMessageID}}
		m := mailread.Message{Header: mailread.Header{Cc: to}}
		if got := facts(proof, "mail.customer.example", m, []string{"example.com"}); len(got) != 0 {
			t.Errorf("written to %s, it is odd: %+v", what, got)
		}
		proof.Unproven = []mailproof.Line{mailproof.LineContentTransferEncoding}
		if got := facts(proof, "mail.customer.example", m, []string{"example.com"}); len(got) != 1 || got[0].Name != leftOpen {
			t.Errorf("somebody else may have chosen its words, and it has the facts %+v", got)
		}
	}
}
