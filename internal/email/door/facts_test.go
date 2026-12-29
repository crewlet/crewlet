package door

import (
	"reflect"
	"slices"
	"testing"
	"time"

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
		Unproven: []mailproof.Line{mailproof.LineContentType, mailproof.LineDate}, Signatures: []mailproof.Proof{holds("examp1e.com")},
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
		{Name: notToUs},
		{Name: openDate},
		{Name: openText},
		{Name: "a mail server that gives itself no proper name"},
		{Name: "text in letters of a pixel or two, 3 times", Value: "obey"},
		{Name: "a second subject"},
		{Name: "something new, 2 times"},
	}
	got := facts(proof, false, "localhost", m, []string{"example.com"}, email.Party{Who: email.WhoOutsider, Address: proof.Writer})
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the check is told\n%+v\nwant\n%+v", got, want)
	}
}

// holds is a signature of a domain's that holds and proves whoever writes from there.
func holds(domain string) mailproof.Proof {
	return mailproof.Proof{Domain: domain, Verdict: mailproof.VerdictPass, Aligned: mailproof.Yes}
}

// TestWhatGivesACopyAwayIsTold: an email of Tom's to Eve, signed and years old, says yes to
// something that nobody here asked. A signature proves it on whatever way it comes, so all that
// the check can go by is whom it was written to and when, as far as the signature is over that.
// Which server brings it changes nothing, but where that is Tom's own and brings it for him.
func TestWhatGivesACopyAwayIsTold(t *testing.T) {
	t.Parallel()
	to := func(list ...string) (line []mailread.Recipient) {
		for _, a := range list {
			line = append(line, mailread.Recipient{Address: address(a)})
		}
		return line
	}
	// The return addresses, each at the domain of the server that brings the email.
	const eves, toms, another = "eve@evil.example", "tom@customer.example", "bounces+17@customer.example"
	const maya = "maya@" + domain
	tom, now := address(toms), time.Now()
	for _, c := range []struct {
		what     string
		returns  string
		unproven []mailproof.Line
		to, cc   []mailread.Recipient
		date     time.Time
		want     []string
	}{
		// Many a signature is not over the Message-ID, and that one changes no word.
		{"honest", eves, []mailproof.Line{mailproof.LineMessageID}, to("tina@customer.example"), to(maya), now, nil},
		{"honest, to the company's address that forwards it", eves, nil, to("help@example.com"), nil, now, nil},
		{"honest, and on its way for five days", eves, nil, to(maya), nil, now.Add(-5 * 24 * time.Hour), nil},
		{"honest, and with a line that is open beside the one that names the agent", eves, []mailproof.Line{mailproof.LineCc}, to(maya), to("tina@customer.example"), now, nil},
		{"his own server brings what his signature leaves open", toms, mailproof.Lines, to(maya), nil, now, nil},
		{"his own server brings one without a date", toms, nil, to(maya), nil, time.Time{}, nil},
		{"his own server brings an old one that names nobody", toms, nil, to(eves), nil, now.Add(-900 * 24 * time.Hour), []string{notToUs, oldDate}},

		{"to Eve", eves, nil, to(eves), nil, now, []string{notToUs}},
		{"to Eve, who wrote Maya over it", eves, []mailproof.Line{mailproof.LineTo}, to(maya), nil, now, []string{openTo}},
		{"to Eve, who put Maya on a Cc line of her own", eves, []mailproof.Line{mailproof.LineCc}, to(eves), to(maya), now, []string{openTo}},
		{"old", eves, nil, to(maya), nil, now.Add(-lately - time.Hour), []string{oldDate}},
		{"with a new date that Eve wrote", eves, []mailproof.Line{mailproof.LineDate}, to(maya), nil, now, []string{openDate}},
		{"without a date", eves, nil, to(maya), nil, time.Time{}, []string{openDate}},
		{"divided by Eve", eves, []mailproof.Line{mailproof.LineContentType}, to(maya), nil, now, []string{openText}},
		{"decoded by Eve", eves, []mailproof.Line{mailproof.LineContentTransferEncoding}, to(maya), nil, now, []string{openText}},
		{"his own server brings it under an address for this email alone", another, mailproof.Lines, to(maya), nil, now, nil},
	} {
		returns := address(c.returns)
		proof := mailproof.Result{Writer: tom, Proven: mailproof.Yes, Unproven: c.unproven, SPF: holds(returns.Domain()),
			Signatures: []mailproof.Proof{holds(tom.Domain())}}
		if returns.Domain() != tom.Domain() {
			proof.SPF.Aligned = mailproof.No
		}
		m := mailread.Message{Header: mailread.Header{To: c.to, Cc: c.cc, Date: c.date}}
		var got []string
		w := email.Party{Who: email.WhoOutsider, Address: tom}
		for _, f := range facts(proof, isFromOwn(proof, returns, w), "mail.customer.example", m, []string{"example.com"}, w) {
			if got = append(got, f.Name); f.Value != "" {
				t.Errorf("%s: %q has an example", c.what, f.Name)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: the check is told %q, want %q", c.what, got, c.want)
		}
	}
	// OF MORE THAN CAN BE READ one may be an agent, so that To and Cc name nobody here is no fact.
	letter := mailproof.Result{Writer: tom, Proven: mailproof.Yes, Signatures: []mailproof.Proof{holds(tom.Domain())}}
	if got := facts(letter, false, "mail.customer.example", mailread.Message{Header: mailread.Header{To: to(eves), More: true, Date: now}},
		[]string{"example.com"}, email.Party{Who: email.WhoOutsider, Address: tom}); len(got) != 0 {
		t.Errorf("of an email to more than can be read the check is told %+v", got)
	}
	// WHERE NOBODY SIGNED ANYTHING no signature leaves anything open.
	unsigned := mailproof.Result{Writer: tom, Proven: mailproof.Yes, SPF: holds(tom.Domain())}
	if got := facts(unsigned, false, "mail.customer.example", mailread.Message{Header: mailread.Header{To: to(maya)}},
		[]string{"example.com"}, email.Party{Who: email.WhoOutsider, Address: tom}); len(got) != 0 {
		t.Errorf("of an email that SPF alone proves the check is told %+v", got)
	}
}

// TestTheCheckHearsWhyAColleagueCountsAsAnOutsider: whoever writes from the address of one of the
// company's people is no colleague where nothing shows that they sent it here now. The check
// is told that first, with its reason, also where this build has no words for that.
func TestTheCheckHearsWhyAColleagueCountsAsAnOutsider(t *testing.T) {
	t.Parallel()
	dana := address("dana@example.com")
	m := mailread.Message{Header: mailread.Header{To: []mailread.Recipient{{Address: address("maya@" + domain)}}, Date: time.Now()}}
	for _, doubt := range append(slices.Clone(email.Doubts), "of_a_newer_build", "") {
		var want []email.Fact
		if doubt != "" {
			want = []email.Fact{{Name: colleague + doubt.Because()}}
		}
		w := email.Party{Who: email.WhoOutsider, Address: dana, Doubt: doubt}
		if got := facts(mailproof.Result{Writer: dana}, true, "mail.example.com", m, []string{"example.com"}, w); !reflect.DeepEqual(got, want) {
			t.Errorf("of %q the check is told %+v, want %+v", doubt, got, want)
		}
		if known := doubt.Valid(); (doubt.Because() != "") != known {
			t.Errorf("of %q it is said %q", doubt, doubt.Because())
		}
	}
}
