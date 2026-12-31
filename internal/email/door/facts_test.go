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
	if got := facts(proof, false, "localhost", m, []string{"example.com"}, false); !reflect.DeepEqual(got, want) {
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
func TestWhatGivesACopyAwayIsTold(t *testing.T) {
	t.Parallel()
	to := func(list ...string) (line []mailread.Recipient) {
		for _, a := range list {
			line = append(line, mailread.Recipient{Address: address(a)})
		}
		return line
	}
	signed := mailproof.Result{Writer: address("tom@customer.example"), Proven: mailproof.Yes, Signatures: []mailproof.Proof{holds("customer.example")},
		SPF: mailproof.Proof{Domain: "evil.example", Verdict: mailproof.VerdictPass, Aligned: mailproof.No}}
	brought := signed
	brought.SPF = holds("customer.example")
	const maya = "maya@" + domain
	now := time.Now()
	hundred := slices.Repeat(to("somebody@customer.example"), mailread.MaxRecipients)
	for _, c := range []struct {
		what     string
		proof    mailproof.Result
		unproven []mailproof.Line
		to, cc   []mailread.Recipient
		date     time.Time
		want     []string
	}{
		// Many a signature is not over the Message-ID, and that one changes no word.
		{"honest", signed, []mailproof.Line{mailproof.LineMessageID}, to("tina@customer.example"), to(maya), now, nil},
		{"honest, to the company's address that forwards it", signed, nil, to("help@example.com"), nil, now, nil},
		{"honest, and on its way for five days", signed, nil, to(maya), nil, now.Add(-5 * 24 * time.Hour), nil},
		{"honest, and with a line that is open beside the one that names the agent", signed, []mailproof.Line{mailproof.LineCc}, to(maya), to("tina@customer.example"), now, nil},
		{"his own server brings an old one that names nobody", brought, nil, to("eve@evil.example"), nil, now.Add(-900 * 24 * time.Hour), []string{notToUs, oldDate}},
		{"his own server brings one without a date", brought, nil, to(maya), nil, time.Time{}, nil},
		{"his own server brings what his signature leaves open", brought, mailproof.Lines, to(maya), nil, now, nil},

		{"to Eve", signed, nil, to("eve@evil.example"), nil, now, []string{notToUs}},
		{"to Eve, who wrote Maya over it", signed, []mailproof.Line{mailproof.LineTo}, to(maya), nil, now, []string{openTo}},
		{"to Eve, who put Maya on a Cc line of her own", signed, []mailproof.Line{mailproof.LineCc}, to("eve@evil.example"), to(maya), now, []string{openTo}},
		{"to a hundred, behind whom an agent may stand", signed, nil, hundred, nil, now, nil},
		{"to Eve, who wrote a hundred over it", signed, []mailproof.Line{mailproof.LineTo}, hundred, nil, now, []string{openTo}},
		{"to Eve, who put a hundred on a Cc line of her own", signed, []mailproof.Line{mailproof.LineCc}, to("eve@evil.example"), hundred, now, []string{openTo}},
		{"his own server brings a hundred that his signature leaves open", brought, mailproof.Lines, hundred, nil, now, nil},
		{"old", signed, nil, to(maya), nil, now.Add(-lately - time.Hour), []string{oldDate}},
		{"with a new date that Eve wrote", signed, []mailproof.Line{mailproof.LineDate}, to(maya), nil, now, []string{openDate}},
		{"without a date", signed, nil, to(maya), nil, time.Time{}, []string{openDate}},
		{"divided by Eve", signed, []mailproof.Line{mailproof.LineContentType}, to(maya), nil, now, []string{openText}},
		{"decoded by Eve", signed, []mailproof.Line{mailproof.LineContentTransferEncoding}, to(maya), nil, now, []string{openText}},
	} {
		c.proof.Unproven = c.unproven
		m := mailread.Message{Header: mailread.Header{To: c.to, Cc: c.cc, More: len(c.to)+len(c.cc) >= mailread.MaxRecipients, Date: c.date}}
		var got []string
		for _, f := range facts(c.proof, isFromOwn(c.proof, email.Party{}), "mail.customer.example", m, []string{"example.com"}, false) {
			if got = append(got, f.Name); f.Value != "" {
				t.Errorf("%s: %q has an example", c.what, f.Name)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: the check is told %q, want %q", c.what, got, c.want)
		}
	}
	// To whom, nobody can read, and what can be read names nobody here.
	const unread = notToUs + ", as far as they can be read"
	for what, h := range map[string]mailread.Header{"To": {ToUnread: true, Date: now}, "Cc": {To: to("eve@evil.example"), CcUnread: true, Date: now}} {
		if got := facts(signed, false, "mail.customer.example", mailread.Message{Header: h}, []string{"example.com"}, false); len(got) != 1 || got[0].Name != unread {
			t.Errorf("where nobody can read %s the check is told %+v", what, got)
		}
	}
	// WHERE NOBODY SIGNED ANYTHING no signature leaves anything open.
	unsigned := mailproof.Result{Writer: address("tom@customer.example"), Proven: mailproof.Yes, SPF: holds("customer.example")}
	if got := facts(unsigned, false, "mail.customer.example", mailread.Message{Header: mailread.Header{To: to(maya)}},
		[]string{"example.com"}, false); len(got) != 0 {
		t.Errorf("of an email that SPF alone proves the check is told %+v", got)
	}
}
