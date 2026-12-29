package door

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailread"
)

// TestOnlyWhatIsSentHereNowIsSentHereNow takes from an email that Dana sent to Maya a minute ago one
// thing after another that says so. A signature holds on every copy of it, and SPF says no more
// than which server brought one.
//
// Mutations, each red: leave out any part of the rule.
func TestOnlyWhatIsSentHereNowIsSentHereNow(t *testing.T) {
	t.Parallel()
	const dana, maya, ben, eve = "dana@example.com", "maya@" + domain, "ben@" + domain, "eve@evil.example"
	now := time.Now()
	const date, inTo, inCc = mailproof.LineDate, mailproof.LineTo, mailproof.LineCc
	open := func(lines ...mailproof.Line) []mailproof.Line { return lines }
	to := func(list ...string) (line []mailread.Recipient) {
		for _, a := range list {
			line = append(line, mailread.Recipient{Address: address(a)})
		}
		return line
	}
	for _, c := range []struct {
		what     string
		returns  string
		to, cc   []mailread.Recipient
		more     bool // there are others on those lines
		date     time.Time
		unproven []mailproof.Line
		want     email.Doubt
	}{
		{"as she sent it", dana, to(maya), nil, false, now, nil, ""},
		{"with other lines that nobody signed", dana, to(maya), nil, false, now, open(mailproof.LineContentType, mailproof.LineMessageID), ""},

		{"her address in capitals", "Dana@Example.COM", to(maya), nil, false, now, nil, ""},
		{"with her company's tag in front", "prvs=0123abcdef=dana@example.com", to(maya), nil, false, now, nil, ""},
		{"with such a tag in capitals", "PRVS=0123ABCDEF=Dana@example.com", to(maya), nil, false, now, nil, ""},
		{"with such a tag and another's name", "prvs=0123abcdef=omar@example.com", to(maya), nil, false, now, nil, email.DoubtReturn},
		{"with half such a tag", "prvs=dana@example.com", to(maya), nil, false, now, nil, email.DoubtReturn},
		{"another mailbox at her company", "help@example.com", to(maya), nil, false, now, nil, email.DoubtReturn},
		{"her name at another domain", "dana@mail.example.com", to(maya), nil, false, now, nil, email.DoubtReturn},
		{"an address of hers with a tag behind", "dana+maya=agents.example.com@example.com", to(maya), nil, false, now, nil, email.DoubtReturn},
		{"no return address", "", to(maya), nil, false, now, nil, email.DoubtReturn},

		{"with Maya on Cc", dana, to(ben), to(maya), false, now, nil, ""},
		{"with Maya in capitals", dana, to("Maya@Agents.Example.Com"), nil, false, now, nil, ""},
		{"to more than can be read, Maya among those who can", dana, to(maya), nil, true, now, nil, ""},
		{"to more than can be read", dana, to(ben), nil, true, now, nil, email.DoubtUnread},
		{"to another agent", dana, to(ben), nil, false, now, nil, email.DoubtReceiver},
		{"to nobody", dana, nil, nil, false, now, nil, email.DoubtReceiver},

		// By a service that signs neither line, as Microsoft 365, and one that signs To alone, as iCloud.
		{"on To, where neither is signed", dana, to(maya), to(ben), false, now, open(inCc, inTo), ""},
		{"on Cc, where neither is signed", dana, to(ben), to(maya), false, now, open(inCc, inTo), ""},
		{"on a To line that isn't signed, without a Cc line", dana, to(maya), nil, false, now, open(inTo), ""},
		{"on a To line that is signed, beside a Cc line that isn't", dana, to(maya), to(ben), false, now, open(inCc), ""},
		{"on a Cc line put on top of what she wrote to somebody else", dana, to(eve), to(maya), false, now, open(inCc), email.DoubtUnsigned},
		{"on a Cc line put on top of what she wrote to nobody that it names", dana, nil, to(maya), false, now, open(inCc), email.DoubtUnsigned},
		{"on another To line, beside a Cc line that is signed", dana, to(maya), to(eve), false, now, open(inTo), email.DoubtUnsigned},

		{"nearly a week ago", dana, to(maya), nil, false, now.Add(-7*24*time.Hour + time.Hour), nil, ""},
		{"over a week ago", dana, to(maya), nil, false, now.Add(-7*24*time.Hour - time.Hour), nil, email.DoubtDate},
		{"by a clock that runs ahead", dana, to(maya), nil, false, now.Add(23 * time.Hour), nil, ""},
		{"in a day and an hour", dana, to(maya), nil, false, now.Add(25 * time.Hour), nil, email.DoubtDate},
		{"without a date", dana, to(maya), nil, false, time.Time{}, nil, email.DoubtDate},
		{"with a date that nobody signed", dana, to(maya), nil, false, now, open(date), email.DoubtDate},
	} {
		proof := mailproof.Result{Writer: address(dana), Unproven: c.unproven}
		if got := doubt(proof, address(c.returns), address(maya), mailread.Header{To: c.to, Cc: c.cc, More: c.more, Date: c.date}); got != c.want {
			t.Errorf("%s: what speaks against it is %q, want %q", c.what, got, c.want)
		}
	}
	for what, h := range map[string]mailread.Header{"To": {ToUnread: true, Date: now}, "Cc": {CcUnread: true, Date: now}} {
		if got := doubt(mailproof.Result{Writer: address(dana)}, address(dana), address(maya), h); got != email.DoubtUnread {
			t.Errorf("where nobody can read %s what speaks against it is %q, want %q", what, got, email.DoubtUnread)
		}
	}
}

// TestAStrayIsWhatNothingShowsWasSentHere: two things show that Tom sent an email to the company, his own
// way out under his own address, and a line of his that names an address of the company's. A signature
// and a server of his domain are none of them, however well they prove who wrote it.
//
// Mutations, each red: leave out any part of the rule.
func TestAStrayIsWhatNothingShowsWasSentHere(t *testing.T) {
	t.Parallel()
	const tom, help, eve = "tom@customer.example", "help@example.com", "eve@evil.example"
	const inTo, inCc = mailproof.LineTo, mailproof.LineCc
	open := func(lines ...mailproof.Line) []mailproof.Line { return lines }
	to := func(list ...string) (line []mailread.Recipient) {
		for _, a := range list {
			line = append(line, mailread.Recipient{Address: address(a)})
		}
		return line
	}
	const yes, no, unknown = mailproof.Yes, mailproof.No, mailproof.Unknown
	his := holds("customer.example")
	unlisted := mailproof.Proof{Domain: "customer.example", Verdict: mailproof.VerdictSoftFail, Aligned: mailproof.Yes}
	silent := mailproof.Proof{Domain: "customer.example", Verdict: mailproof.VerdictTempError, Aligned: mailproof.Yes}
	cut, noTo, noCc := func(h *mailread.Header) { h.More = true }, func(h *mailread.Header) { h.ToUnread = true }, func(h *mailread.Header) { h.CcUnread = true }
	for _, c := range []struct {
		what     string
		spf      mailproof.Proof
		returns  string
		to, cc   []mailread.Recipient
		rest     func(*mailread.Header) // what of the two lines isn't read, where any isn't
		unproven []mailproof.Line
		want     mailproof.Answer // to whether anything shows it
	}{
		{"his own server brings it for him", his, tom, to(help), nil, nil, nil, yes},
		{"and he has the agent on Bcc", his, tom, to(eve), nil, nil, nil, yes},
		{"and he names nobody", his, "prvs=0123abcdef=Tom@customer.example", nil, nil, nil, nil, yes},
		{"a server of his domain sends it on for somebody else", his, "eve@customer.example", to(eve), nil, nil, nil, no},
		{"or without a return address", his, "", to(eve), nil, nil, nil, no},
		{"a server that his domain doesn't list says it is his", unlisted, tom, to(eve), nil, nil, nil, no},
		{"nobody can tell whether his domain lists it", silent, tom, to(eve), nil, nil, nil, unknown},
		{"nor has to, since he names the company", silent, tom, to(help), nil, nil, nil, yes},
		{"nor has to, since it sends that on for somebody else", silent, "eve@customer.example", to(eve), nil, nil, nil, no},

		{"to the company's own domain, which sends it on", unlisted, eve, to(help), nil, nil, nil, yes},
		{"to an agent", unlisted, eve, to("Maya@Agents.Example.Com"), nil, nil, nil, yes},
		{"with the company on Cc", unlisted, eve, to(eve), to(help), nil, nil, yes},
		{"to the company among others", unlisted, eve, to(eve, help), nil, nil, nil, yes},
		{"to nobody at the company", unlisted, eve, to(eve), to("ann@customer.example"), nil, nil, no},
		{"to nobody", unlisted, eve, nil, nil, nil, nil, no},
		{"to a domain that ends as the company's does", unlisted, eve, to("help@notexample.com"), nil, nil, nil, no},
		{"to more than can be read", unlisted, eve, to(eve), nil, cut, nil, yes},

		// By a service that signs neither line, as Microsoft 365, and one that signs To alone, as iCloud.
		{"on To, where neither is signed", unlisted, eve, to(help), nil, nil, open(inTo, inCc), yes},
		{"on Cc, where neither is signed", unlisted, eve, to(eve), to(help), nil, open(inTo, inCc), yes},
		{"among more than can be read, where neither is signed", unlisted, eve, to(eve), nil, cut, open(inTo, inCc), yes},
		{"on a To line that isn't signed, without a Cc line", unlisted, eve, to(help), nil, nil, open(inTo), yes},
		{"on a To line that is signed, beside a Cc line that isn't", unlisted, eve, to(help), to(eve), nil, open(inCc), yes},
		{"on a Cc line put on top of what he wrote to Eve", unlisted, eve, to(eve), to(help), nil, open(inCc), no},
		{"on one too long to be read", unlisted, eve, to(eve), to(eve), cut, open(inCc), no},
		{"on another To line, beside a Cc line that is signed", unlisted, eve, to(help), to(eve), nil, open(inTo), no},
		{"on one too long to be read, beside that", unlisted, eve, to(eve), to(eve), cut, open(inTo), no},

		// Whoever gets an email can have a name or an address that no program reads.
		{"to whom, nobody can read", unlisted, eve, nil, nil, noTo, nil, no},
		{"to whom, nobody can read, where neither line is signed", unlisted, eve, nil, to(eve), noTo, open(inTo, inCc), no},
		{"to the company, by a program that forgets quotes", unlisted, eve, to(help), nil, noTo, nil, yes},
		{"on another To line, beside a Cc line that is signed and that nobody can read", unlisted, eve, to(help), nil, noCc, open(inTo), no},
	} {
		proof, h := mailproof.Result{Writer: address(tom), SPF: c.spf, Unproven: c.unproven}, mailread.Header{To: c.to, Cc: c.cc}
		if c.rest != nil {
			c.rest(&h)
		}
		if got := sentHere(proof, address(c.returns), []string{"example.com"}, h); got != c.want {
			t.Errorf("%s: whether anything shows that it was sent here is %q, want %q", c.what, got, c.want)
		}
	}
}

// TestTheirOwnServerBringsItForThem: a server that the writer's domain lists, whatever the return
// address is, since many an honest one is made for that email alone. Only what is a colleague's can
// be sent on under another one, which is the doubt then.
func TestTheirOwnServerBringsItForThem(t *testing.T) {
	t.Parallel()
	listed := holds("example.com")
	unlisted := mailproof.Proof{Domain: "example.com", Verdict: mailproof.VerdictSoftFail, Aligned: mailproof.Yes}
	for _, c := range []struct {
		spf   mailproof.Proof
		doubt email.Doubt
		want  bool
	}{
		{listed, "", true}, {listed, email.DoubtReceiver, true}, {listed, email.DoubtReturn, false}, {unlisted, "", false}, {unlisted, email.DoubtProof, false},
	} {
		if got := isFromOwn(mailproof.Result{Writer: address("dana@example.com"), SPF: c.spf}, email.Party{Doubt: c.doubt}); got != c.want {
			t.Errorf("with %+v and the doubt %q her own server brought it for her: %v", c.spf, c.doubt, got)
		}
	}
}
